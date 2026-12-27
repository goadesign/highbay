// This file opens a real Highbay project with isolated fixture storage and
// substitutes only the external agent, terminal, and execution dependencies.
package uxplayer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/client"
	genprojecthttp "github.com/goadesign/highbay/gen/http/project/client"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/uxplayer/teamfixture"
	goahttp "goa.design/goa/v3/http"
)

type (
	// Config names the test-owned directories and executable used by one player.
	Config struct {
		// Root owns scratch projects and is outside their Git repositories.
		Root string
		// Source contains the checkout's Go modules used by the fixture.
		Source string
		// BuildCache is shared by this run's Go design evaluations.
		BuildCache string
		// Executable runs the fixture check and verification subprocesses. The
		// program must dispatch RunFixtureCommand before entering its normal path.
		Executable string
	}

	// workspace owns one scenario's HTTP server, project, and current script.
	workspace struct {
		dir         string
		state       *project.State
		project     *project.Server
		plane       *controlplane.ControlPlane
		team        *teamfixture.Team
		owner       string
		user        *genhighbayhttp.Client
		guide       *genhighbayhttp.Client
		guideHandle string
		// suiteVersion pins the runtime used by this fixture across server restarts.
		suiteVersion string
		// guideQuestion is the exact channel entry a browser reply should address.
		guideQuestion int
		listener      net.Listener
		cancel        context.CancelFunc
		finished      chan error
		run           scenarioRun
	}

	// requestAuth adds the same browser origin or agent credential as its real caller.
	requestAuth struct {
		bearer string
		origin string
		// program is the ID sent by the real relay for this attachment or launch.
		program string
		// terminal is the address Herdr gave this managed launch.
		terminal string
	}
)

// scriptedArchitectProgram is the attach_guide program_id of the scripted
// Architect, the one program a workspace attaches as its guide.
const scriptedArchitectProgram = "5c41f7ed0a6b4e2d9c3f8a1b7e6d5c40"

// openWorkspace initializes the project using its normal state owner and
// starts the actual views and service handlers. Setup and each later mutation
// touch only this allocated workspace.
func (p *Player) openWorkspace(ctx context.Context, name string) (_ *workspace, err error) {
	definition, ok := scenarios[name]
	if !ok {
		return nil, fmt.Errorf("unknown scenario %q", name)
	}
	suiteVersion, err := definition.readSuiteVersion(p.config.Source)
	if err != nil {
		return nil, err
	}
	root, err := os.MkdirTemp(p.config.Root, "scenario-")
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, "project")
	operator := filepath.Join(root, "operator")
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Mkdir(operator, 0o700); err != nil {
		return nil, err
	}
	if err := prepareRepository(ctx, p.config.Source, dir, name, p.config.BuildCache, suiteVersion, definition); err != nil {
		return nil, fmt.Errorf("prepare fixture: %w", err)
	}
	state, err := project.Discover(operator, dir)
	if err != nil {
		return nil, err
	}
	owner := fmt.Sprintf("uid:%d", os.Geteuid())
	start, err := state.StartLock(ctx)
	if err != nil {
		return nil, err
	}
	_, err = state.Initialize(owner)
	if err := errors.Join(err, start.Close()); err != nil {
		return nil, err
	}
	ws := &workspace{
		dir: dir, state: state, owner: owner, team: teamfixture.New(),
		run: scenarioRun{name: name, steps: definition.steps}, suiteVersion: suiteVersion,
	}
	if err := p.startWorkspace(ws); err != nil {
		return nil, err
	}
	if err := ws.connectCallers(ctx); err != nil {
		ws.cancel()
		return nil, errors.Join(err, <-ws.finished)
	}
	return ws, nil
}

// startWorkspace boots a new server on the fixture's saved address. The caller
// must drain any previous server for this workspace before calling it.
func (p *Player) startWorkspace(ws *workspace) (err error) {
	life, cancel := context.WithCancel(p.lifetime)
	defer func() {
		if err != nil {
			cancel()
		}
	}()
	server, err := project.NewServer(ws.state, cancel, ws.team.Dependencies(life))
	if err != nil {
		return err
	}
	opts := controlplane.Options{
		CardsDir: ws.state.CardsDir(), WorkspaceDir: ws.dir,
		ObserveWorkspace:  controlplane.ObserveLocalWorkspace,
		HighbayVersion:    ws.suiteVersion,
		Team:              &controlplane.TeamBinding{Owner: ws.owner, Service: server},
		OperationObserver: server.BeginOperation,
		CheckHelper:       checkCommand(p.config.Executable),
		CheckTimeout:      30 * time.Second,
		BuildCacheDir:     p.config.BuildCache,
		RunsDir:           filepath.Join(filepath.Dir(ws.dir), "runs"),
		WrittenTestRuns: &controlplane.WrittenTestRuns{
			ReportDir: filepath.Join(filepath.Dir(ws.dir), "reports"), Command: []string{p.config.Executable},
			Timeout: 75 * time.Second,
		},
		Stopping: life,
	}
	plane, err := controlplane.New(opts)
	if err != nil {
		return errors.Join(err, server.Close())
	}
	planeInUse := false
	defer func() {
		if err != nil && !planeInUse {
			err = errors.Join(err, plane.Close())
		}
	}()
	server.BindStatusReader(plane.ProjectStatus)
	server.BindArchitectTaskReader(plane.NextArchitectTask)
	server.BindShutdownWork(plane)
	listener, err := net.Listen("tcp", ws.state.Address())
	if err != nil {
		return fmt.Errorf("listen on fixture loopback address: %w", err)
	}
	ws.project, ws.plane = server, plane
	ws.cancel, ws.listener = cancel, listener
	ws.finished = make(chan error, 1)
	app := http.NewServeMux()
	app.Handle("GET /views", controlplane.ViewsPage())
	app.Handle("/", controlplane.NewHTTPHandler(plane, server.Authenticate))
	httpServer := &http.Server{
		Handler: p.routes(ws, server.Handler(app)), ReadHeaderTimeout: 5 * time.Second,
	}
	planeInUse = true
	go ws.serve(life, httpServer)
	return nil
}

// reopenWorkspace starts the same project from disk after the previous server
// releases the store. The fake Chorus and Herdr instances live across the
// restart, like their real services. The successor signs in only the user.
func (p *Player) reopenWorkspace(ctx context.Context, ws *workspace) error {
	stopErr := ws.project.Stop(ws.management(ctx))
	if stopErr != nil {
		ws.cancel()
	}
	if err := errors.Join(stopErr, <-ws.finished); err != nil {
		return fmt.Errorf("drain the fixture project: %w", err)
	}
	dir, err := filepath.EvalSymlinks(ws.state.Dir)
	if err != nil {
		return err
	}
	state, err := project.Open(dir)
	if err != nil {
		return err
	}
	ws.state = state
	if err := p.startWorkspace(ws); err != nil {
		return err
	}
	if err := ws.connectUser(ctx); err != nil {
		ws.cancel()
		return errors.Join(err, <-ws.finished)
	}
	return nil
}

// serve drains browser requests and stops the real control plane before it
// announces that this fixture can be removed.
func (ws *workspace) serve(life context.Context, server *http.Server) {
	served := make(chan error, 1)
	go func() { served <- server.Serve(ws.listener) }()
	var serveErr error
	select {
	case <-life.Done():
	case serveErr = <-served:
		ws.cancel()
	}
	drain, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	shutdownErr := server.Shutdown(drain)
	if shutdownErr != nil {
		shutdownErr = errors.Join(shutdownErr, server.Close())
	}
	ws.finished <- errors.Join(serveErr, shutdownErr, ws.plane.Close())
}

// connectCallers attaches the scripted Architect and creates a separate
// authenticated user client to drive steps that precede a browser assertion.
func (ws *workspace) connectCallers(ctx context.Context) error {
	management := ws.management(ctx)
	attached, err := ws.project.AttachGuide(management, &genproject.AttachGuidePayload{ProgramID: scriptedArchitectProgram})
	if err != nil {
		return fmt.Errorf("attach scripted Architect: %w", err)
	}
	ws.guideHandle = attached.Handle
	ws.guide, err = ws.agentClient(attached.Handle, requestAuth{program: scriptedArchitectProgram})
	if err != nil {
		return err
	}
	return ws.connectUser(ctx)
}

// connectUser exchanges its own one-use link without reattaching an agent or
// consuming the sign-in the scripted browser receives.
func (ws *workspace) connectUser(ctx context.Context) error {
	link, err := ws.project.BrowserLink(ws.management(ctx))
	if err != nil {
		return err
	}
	page := genprojecthttp.NewClient("http", ws.state.Address(),
		requestAuth{origin: ws.state.Origin()}, goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	session, err := invoke[genproject.BrowserSession](ctx, page.ExchangeBrowserLink(),
		&genproject.ExchangeBrowserLinkPayload{Link: strings.TrimPrefix(link.URL, ws.state.Origin()+"/views#link=")})
	if err != nil {
		return fmt.Errorf("exchange fixture link: %w", err)
	}
	ws.user = ws.apiClient(requestAuth{origin: ws.state.Origin(), bearer: session.Session})
	return nil
}

// startGuide starts the Architect through the real user endpoint when no
// managed Architect terminal is already running, then binds the scripted
// Architect client to the observed launch identity.
func (ws *workspace) startGuide(ctx context.Context) error {
	if term, ok := ws.team.Terminal(ws.guideHandle); !ok || term.Labels["highbay.managed"] != "true" {
		if _, err := ws.user.StartTeamRole()(ctx, &genhighbay.StartTeamRolePayload{Role: "guide"}); err != nil {
			return err
		}
	}
	return ws.connectManagedGuide()
}

// connectManagedGuide makes the fixture's Architect client represent the
// launch observed after startup or replacement.
func (ws *workspace) connectManagedGuide() error {
	guide, err := ws.managedAgentClient(ws.guideHandle)
	if err != nil {
		return err
	}
	ws.guide = guide
	return nil
}

// management identifies the local test owner to the real project server.
func (ws *workspace) management(ctx context.Context) context.Context {
	return controlplane.WithPrincipal(ctx, controlplane.Principal{
		ID: ws.owner, CallerID: "management", Kind: controlplane.CallerManagement,
	})
}

// managedAgentClient binds a scripted agent to the launch observed by Herdr.
func (ws *workspace) managedAgentClient(handle string) (*genhighbayhttp.Client, error) {
	terminal, program, err := ws.team.ManagedLaunch(handle)
	if err != nil {
		return nil, err
	}
	return ws.agentClient(handle, requestAuth{program: program, terminal: terminal})
}

// agentClient adds the role credential to the caller's attachment or launch.
func (ws *workspace) agentClient(handle string, auth requestAuth) (*genhighbayhttp.Client, error) {
	credential, err := ws.state.AgentCredential(handle)
	if err != nil {
		return nil, fmt.Errorf("read scripted agent credential: %w", err)
	}
	auth.bearer = credential
	return ws.apiClient(auth), nil
}

// apiClient uses the generated transport for all workspace API calls.
func (ws *workspace) apiClient(auth requestAuth) *genhighbayhttp.Client {
	return genhighbayhttp.NewClient("http", ws.state.Address(), auth,
		goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
}

// Do adds a credential or same-origin page headers to a generated request.
func (auth requestAuth) Do(req *http.Request) (*http.Response, error) {
	if auth.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+auth.bearer)
	}
	if auth.origin != "" {
		req.Header.Set("Origin", auth.origin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set(controlplane.BrowserBuildHeader, controlplane.ViewsPageScriptSHA256)
	}
	if auth.program != "" {
		req.Header.Set(project.ProgramHeader, auth.program)
	}
	if auth.terminal != "" {
		req.Header.Set(project.ManagedTerminalHeader, auth.terminal)
	}
	return http.DefaultClient.Do(req)
}

// invoke unwraps a generated endpoint's typed result.
func invoke[T any](
	ctx context.Context, endpoint func(context.Context, any) (any, error), payload any,
) (*T, error) {
	result, err := endpoint(ctx, payload)
	if err != nil {
		return nil, err
	}
	value, ok := result.(*T)
	if !ok {
		return nil, fmt.Errorf("unexpected scenario result type %T", result)
	}
	return value, nil
}
