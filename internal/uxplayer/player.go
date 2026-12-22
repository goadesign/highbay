// Package uxplayer drives named browser-review scenarios through the real
// Highbay project server with scripted agents and an isolated Git workspace.
package uxplayer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/uxplayer/teamfixture"
)

type (
	// Player owns the current scenario and any previous server still draining.
	// Only its test listener serves the milestone controls.
	Player struct {
		mu            sync.Mutex
		config        Config
		lifetime      context.Context
		current       *workspace
		retiring      sync.WaitGroup
		retirementMu  sync.Mutex
		retirementErr error
	}

	// State names the latest accepted milestone and the facts observed by the
	// scripted boundaries. Browser checks read the page independently.
	State struct {
		Scenario         string                    `json:"scenario"`
		Origin           string                    `json:"origin"`
		WorkspaceVersion string                    `json:"workspace_version,omitempty"`
		StepIndex        int                       `json:"step_index"`
		StepName         string                    `json:"step_name"`
		Steps            []string                  `json:"steps"`
		Done             bool                      `json:"done"`
		Summary          string                    `json:"summary"`
		WakeLog          []teamfixture.Observation `json:"wake_log"`
		ChangeID         string                    `json:"change_id,omitempty"`
	}

	// step is one named transition observed after the script's calls finish.
	step struct {
		name string
		run  func(context.Context, *workspace) error
	}

	// scenarioRun holds the accepted transitions of one fresh fixture.
	scenarioRun struct {
		name      string
		steps     []step
		index     int
		failure   error
		changeID  string
		workers   []scriptedWorker
		failedRun string
		// endedArchitect identifies the original terminal used in the reopen scenario.
		endedArchitect string
		// answerDraftRefresh names the evaluated draft before its ordinary revision is published.
		answerDraftRefresh *string
		summary            string
	}
)

const stepDeadline = 2 * time.Minute

var errAwaitInput = errors.New("complete the current browser action before advancing")

// New starts a fresh test project and performs the scenario's initial step.
// The caller owns its cache root and must Close the player before removing it.
func New(ctx context.Context, config Config, name string) (*Player, error) {
	p := &Player{config: config, lifetime: ctx}
	scope, cancel := context.WithTimeout(ctx, stepDeadline)
	defer cancel()
	if err := p.replace(scope, name); err != nil {
		return nil, err
	}
	return p, nil
}

// Current returns the progress and current workspace version of the active scenario.
func (p *Player) Current(ctx context.Context) (State, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	scope, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return p.current.snapshot(scope)
}

// Advance drives one step, or reports the browser interaction it still needs.
// A step that failed after writes may only be replayed in a fresh scenario.
func (p *Player) Advance(ctx context.Context) (State, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, stepDeadline)
	defer cancel()
	return p.current.advance(ctx)
}

// Switch replaces the scenario with a new project at a new loopback origin.
// Both reset and switch create a clean room for browser and Git state.
func (p *Player) Switch(ctx context.Context, name string) (State, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, stepDeadline)
	defer cancel()
	if name == "" {
		name = p.current.run.name
	}
	if err := p.replace(ctx, name); err != nil {
		return State{}, err
	}
	return p.current.snapshot(ctx)
}

// Link issues one browser sign-in through the project's session owner.
func (p *Player) Link(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.current.link(ctx)
}

// Close stops the active scenario and waits for every replaced server to drain.
func (p *Player) Close() error {
	p.mu.Lock()
	current := p.current
	p.current = nil
	p.mu.Unlock()
	if current == nil {
		return nil
	}
	current.cancel()
	err := <-current.finished
	p.retiring.Wait()
	return errors.Join(err, p.retirementErr)
}

// replace prepares the successor before retiring the previous test server.
// The caller holds the player lock or has not yet exposed the player.
func (p *Player) replace(ctx context.Context, name string) error {
	ws, err := p.openWorkspace(ctx, name)
	if err != nil {
		return err
	}
	initial := ws.run.steps[0]
	if err := initial.run(ctx, ws); err != nil {
		ws.cancel()
		return errors.Join(fmt.Errorf("%s: %w", initial.name, err), <-ws.finished)
	}
	if name == reopenArchitectScenario {
		if err := p.reopenWorkspace(ctx, ws); err != nil {
			return err
		}
	}
	if old := p.current; old != nil {
		old.cancel()
		p.retiring.Go(func() { p.waitForRetirement(old) })
	}
	p.current = ws
	return nil
}

// waitForRetirement collects the drained fixture's error without retaining
// completed workspace objects in a long interactive session.
func (p *Player) waitForRetirement(ws *workspace) {
	err := <-ws.finished
	p.retirementMu.Lock()
	defer p.retirementMu.Unlock()
	p.retirementErr = errors.Join(p.retirementErr, err)
}

// routes serves controls outside the project handler, on its precise local
// origin. The normal application still authenticates all browser requests.
func (p *Player) routes(ws *workspace, app http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/__ux/") {
			app.ServeHTTP(w, r)
			return
		}
		if r.Host != ws.state.Address() ||
			(r.Header.Get("Origin") != "" && r.Header.Get("Origin") != ws.state.Origin()) ||
			(r.Header.Get("Sec-Fetch-Site") != "" && r.Header.Get("Sec-Fetch-Site") != "same-origin") {
			http.Error(w, "use the active scenario origin", http.StatusForbidden)
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if ws != p.current {
			http.Error(w, "the scenario moved to a new origin", http.StatusGone)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), stepDeadline)
		defer cancel()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		p.serveControl(ctx, w, r, ws)
	})
}

// serveControl dispatches only scenario operations. The owning caller holds mu.
func (p *Player) serveControl(ctx context.Context, w http.ResponseWriter, r *http.Request, ws *workspace) {
	var response any
	var err error
	switch r.Method + " " + r.URL.Path {
	case "GET /__ux/state":
		response, err = ws.snapshot(ctx)
	case "POST /__ux/step":
		response, err = ws.advance(ctx)
	case "POST /__ux/reset":
		if err = p.replace(ctx, ws.run.name); err == nil {
			response, err = p.current.snapshot(ctx)
		}
	case "POST /__ux/scenario":
		var selection struct {
			Name string `json:"name"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&selection); err != nil {
			http.Error(w, "send a scenario name", http.StatusBadRequest)
			return
		}
		if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
			http.Error(w, "send one scenario name", http.StatusBadRequest)
			return
		}
		if _, known := scenarios[selection.Name]; !known {
			http.Error(w, "unknown scenario", http.StatusBadRequest)
			return
		}
		if err = p.replace(ctx, selection.Name); err == nil {
			response, err = p.current.snapshot(ctx)
		}
	case "POST /__ux/link":
		var link string
		link, err = ws.link(ctx)
		response = struct {
			URL string `json:"url"`
		}{URL: link}
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		writeControlError(w, r.Method == http.MethodGet, err)
		return
	}
	body, err := json.Marshal(response)
	if err != nil {
		http.Error(w, "encode scenario state", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if _, err := w.Write(body); err != nil {
		return
	}
}

// writeControlError encodes scenario control errors as JSON, marking
// retryable waiting-for-browser-input responses with awaiting_input=true so
// automated harnesses never match on error text.
func writeControlError(w http.ResponseWriter, readOnly bool, err error) {
	status := http.StatusConflict
	awaiting := errors.Is(err, errAwaitInput)
	if readOnly && !awaiting {
		status = http.StatusInternalServerError
	}
	body, marshalErr := json.Marshal(struct {
		Error         string `json:"error"`
		AwaitingInput bool   `json:"awaiting_input,omitempty"`
	}{
		Error:         err.Error(),
		AwaitingInput: awaiting,
	})
	if marshalErr != nil {
		http.Error(w, err.Error(), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, writeErr := w.Write(body); writeErr != nil {
		return
	}
}

// snapshot reads the agreed browser-harness state and current workspace
// digest from the active project server.
func (ws *workspace) snapshot(ctx context.Context) (State, error) {
	run := ws.run
	names := make([]string, len(run.steps))
	for i, current := range run.steps {
		names[i] = current.name
	}
	view, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), &genhighbay.GetWorkspacePayload{})
	if err != nil {
		return State{}, fmt.Errorf("read workspace version: %w", err)
	}
	return State{
		Scenario: run.name, Origin: ws.state.Origin(), WorkspaceVersion: view.Version,
		StepIndex: run.index, StepName: names[run.index], Steps: names,
		Done: run.index == len(names)-1, Summary: run.summary,
		ChangeID: run.changeID, WakeLog: ws.team.Observations(),
	}, nil
}

// advance records one successful transition and refuses to replay a failed mutation.
func (ws *workspace) advance(ctx context.Context) (State, error) {
	run := &ws.run
	if run.failure != nil {
		return State{}, run.failure
	}
	if run.index == len(run.steps)-1 {
		return ws.snapshot(ctx)
	}
	next := run.steps[run.index+1]
	if err := next.run(ctx, ws); err != nil {
		err = fmt.Errorf("%s: %w", next.name, err)
		if !errors.Is(err, errAwaitInput) {
			run.failure = err
		}
		return State{}, err
	}
	run.index++
	return ws.snapshot(ctx)
}

// link returns the unmodified, one-use address issued by the project server.
func (ws *workspace) link(ctx context.Context) (string, error) {
	link, err := ws.project.BrowserLink(ws.management(ctx))
	if err != nil {
		return "", err
	}
	return link.URL, nil
}

// Names returns the accepted scenario names in stable order for the command menu.
func Names() []string {
	names := make([]string, 0, len(scenarios))
	for name := range scenarios {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
