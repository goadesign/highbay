// This file restarts, for an interactive launcher, a running project server
// whose build has no replace_build and so cannot switch builds in place. It
// is a compatibility path for one release: delete it, with the server's
// stop_for_upgrade, in the release after replace_build ships.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/project"
)

// upgradeAgent names one terminal and the role and client the person saw.
type upgradeAgent struct {
	terminal hc.Terminal
	role     string
	client   string
}

// upgradeStateUnknown is the server's refusal when an agent has no current status.
const upgradeStateUnknown = "agent_state_unknown"

// errEarlierServerKept is the answer to a declined, unanswered or
// non-interactive restart of a server whose build cannot switch builds.
var errEarlierServerKept = errors.New("This build wasn't started. The project is still running. " + switchBuildStep)

// errSilentAgentsUnanswered ends a stop attempt that found agents which never
// reported whether they are busy, before the person said whether to close
// their terminals. The attempt closed nothing and left the server running.
var errSilentAgentsUnanswered = errors.New("Highbay needs your answer before it closes an agent's terminal")

// restartEarlierServer restarts on this build a project server whose build
// has no replace_build, once the person agrees to what the restart loses:
// sign-ins in open pages, a model chosen on the page and model settings
// other shells handed over. Agents keep their terminals, as when the server
// stops after an idle period, and their relays reach the new server. It asks
// only on an interactive terminal and otherwise leaves everything running.
//
// The person answers with nothing held: no start lock and no deadline, so
// they can step away and come back. Each attempt to stop then holds the
// start lock with attach's own time limit, and acts only on the server
// lifetime and build that answered replace_build with a missing route
// (observed). When that server cannot tell whether some agents are busy,
// the first attempt names them and stops nothing; the person is asked
// whether to close their terminals, and a second attempt closes exactly
// those terminals if they are unchanged.
func (runtime projectRuntime) restartEarlierServer(
	ctx context.Context, state *project.State, observed serverInstance, out io.Writer,
) (*genproject.Client, error) {
	console, interactive := runtime.consoleInput()
	if !interactive {
		return nil, errEarlierServerKept
	}
	// Both questions read one buffer, so a line typed early stays for the
	// question after the one it arrived during.
	in := bufio.NewReader(console)
	if err := confirmEarlierServerRestart(in, out); err != nil {
		return nil, err
	}

	var silent, approved, ended []upgradeAgent
	var stopped bool
	stop := func(ctx context.Context, state *project.State, client *genproject.Client, _ *genproject.ProjectIdentity) error {
		var err error
		silent, ended, err = runtime.stopEarlierServer(ctx, state, client, observed, approved)
		stopped = err == nil
		return err
	}
	client, _, err := runtime.attachProject(ctx, state, createOrLoadProject, confirmBuild, stop)
	if errors.Is(err, errSilentAgentsUnanswered) {
		if err := confirmSilentAgentClose(in, out, silent); err != nil {
			return nil, err
		}
		approved = silent
		client, _, err = runtime.attachProject(ctx, state, createOrLoadProject, confirmBuild, stop)
	}
	if err != nil {
		if len(ended) > 0 {
			return nil, fmt.Errorf("%s %w", approvedAgentNotice(ended), err)
		}
		return nil, err
	}
	if !stopped {
		return client, nil
	}
	return client, writeUpgradeRestartNotice(out, ended)
}

// stopEarlierServer stops the observed server once it has checked that the
// same server lifetime still runs. approved lists the agents whose terminals
// the person agreed to close; without them, a server that cannot tell whether
// some agents are busy is left running, and their names are returned with
// errSilentAgentsUnanswered. It returns the agents whose terminals it closed.
// The caller holds the start lock.
func (runtime projectRuntime) stopEarlierServer(
	ctx context.Context, state *project.State, client *genproject.Client, observed serverInstance,
	approved []upgradeAgent,
) (silent, ended []upgradeAgent, err error) {
	if err := confirmEarlierServer(ctx, state, client, observed); err != nil {
		return nil, nil, err
	}
	return runtime.stopForUpgrade(ctx, state, client, observed.identity, approved)
}

// confirmEarlierServer checks that the observed server lifetime still runs
// its build.
func confirmEarlierServer(
	ctx context.Context, state *project.State, client *genproject.Client, observed serverInstance,
) error {
	check, cancel := context.WithTimeout(ctx, companionProbeTimeout)
	defer cancel()
	current, err := observeServer(check, state, client)
	if err != nil {
		return err
	}
	if !current.same(observed) {
		return errServerChanged
	}
	return nil
}

// stopForUpgrade asks the identified server to stop. When the server cannot
// tell whether an agent is busy because the agent never reported, only the
// terminals in approved may be closed (see closeSilentAgents). It never
// closes another terminal. Once the server has released the project, it
// records the ends the person agreed to. The caller holds the start lock.
func (runtime projectRuntime) stopForUpgrade(
	parent context.Context, state *project.State, client *genproject.Client, identity *genproject.ProjectIdentity,
	approved []upgradeAgent,
) (silent, ended []upgradeAgent, err error) {
	const manual = "the running Highbay could not confirm that it can restart safely. Once its work has finished, run highbay stop, then run this same command again"
	payload := &genproject.StopForUpgradePayload{Build: identity.Build}
	check, cancelCheck := context.WithTimeout(parent, projectStopTimeout)
	cause, err := requestUpgradeStop(check, client, payload)
	cancelCheck()
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", manual, err)
	}
	switch cause {
	case "":
	case upgradeStateUnknown:
		silent, ended, err = runtime.closeSilentAgents(parent, state, client, payload, approved)
		if err != nil {
			return silent, ended, err
		}
	default:
		return nil, nil, upgradeBlockedError(cause)
	}

	ctx, cancel := context.WithTimeout(parent, projectStopTimeout)
	defer cancel()
	if err := waitForProjectStop(ctx, state); err != nil {
		return nil, ended, err
	}
	return nil, ended, recordApprovedEnds(state, ended)
}

// recordApprovedEnds records the end of each agent the person agreed to end,
// after the earlier server released the project's card store. Every other
// agent's saved terminal stays as it was. While that server ran, it recorded
// each end it observed itself; the next server checks the rest when it starts.
func recordApprovedEnds(state *project.State, ended []upgradeAgent) error {
	if len(ended) == 0 {
		return nil
	}
	terminals := make([]hc.Terminal, len(ended))
	for i, agent := range ended {
		terminals[i] = agent.terminal
	}
	idle, err := controlplane.WithIdleCardStore(state.CardsDir(), func() error {
		return state.RecordStoppedManagedTerminals(terminals)
	})
	if err != nil {
		return err
	}
	if !idle {
		return errors.New("project restarted during shutdown")
	}
	return nil
}

// closeSilentAgents handles a stop the server refused because some agents
// never reported whether they are busy. Without approved, it names those
// agents and returns them with errSilentAgentsUnanswered, closing nothing.
// With approved, it closes each approved terminal only when the agents that
// never reported are exactly the ones the person answered about, then lets
// the server decide when its work permits shutdown.
func (runtime projectRuntime) closeSilentAgents(
	parent context.Context, state *project.State, client *genproject.Client,
	payload *genproject.StopForUpgradePayload, approved []upgradeAgent,
) (silent, ended []upgradeAgent, err error) {
	ctx, cancel := context.WithTimeout(parent, projectStopTimeout)
	defer cancel()
	core, err := runtime.stopHerdr(ctx)
	if err != nil {
		return nil, nil, err
	}
	if core == nil {
		return nil, nil, upgradeBlockedError(upgradeStateUnknown)
	}
	defer func() { err = errors.Join(err, core.Close()) }()
	shell := os.Getenv("SHELL")
	current, err := silentUpgradeTerminals(ctx, core, state.Record.ID, shell)
	if err != nil {
		return nil, nil, err
	}
	if len(current) == 0 {
		return nil, nil, upgradeBlockedError(upgradeStateUnknown)
	}
	if len(approved) == 0 {
		return nameUpgradeAgents(ctx, client, current), nil, errSilentAgentsUnanswered
	}
	if !slices.EqualFunc(approved, current, func(agent upgradeAgent, terminal hc.Terminal) bool {
		return sameUpgradeTerminal(agent.terminal, terminal)
	}) {
		return nil, nil, errors.New("An agent changed while you were deciding. Highbay closed no terminals. Run this same command again.")
	}

	// Close only terminals the person agreed to close, and then let the
	// running server decide when its observations and work permit shutdown.
	for _, agent := range approved {
		closed, err := endApprovedAgent(ctx, core, agent, shell)
		if closed {
			ended = append(ended, agent)
		}
		if err != nil {
			return nil, ended, err
		}
	}
	return nil, ended, waitForGuardedUpgradeStop(ctx, client, payload, core, state.Record.ID, shell)
}

// requestUpgradeStop preserves the server's typed refusal for the
// launcher to evaluate. An unexpected response cannot authorize shutdown.
func requestUpgradeStop(
	ctx context.Context, client *genproject.Client, payload *genproject.StopForUpgradePayload,
) (string, error) {
	err := client.StopForUpgrade(ctx, payload)
	var blocked *genproject.UpgradeStopRefusal
	if errors.As(err, &blocked) {
		return blocked.Cause, nil
	}
	return "", err
}

// silentUpgradeTerminals lists the exact local managed terminals that can
// be presented for consent. A different blocker takes precedence.
func silentUpgradeTerminals(
	ctx context.Context, core herdrDownClient, projectID, shell string,
) ([]hc.Terminal, error) {
	live, err := listLiveLocalHerdrTerminals(ctx, core)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var silent []hc.Terminal
	var unknown bool
	for _, terminal := range live {
		if managedAgentProject(terminal) != projectID {
			continue
		}
		switch blocker := project.UpgradeAgentBlocker(terminal, shell); blocker {
		case "":
		case upgradeStateUnknown:
			if project.SilentAgentTerminal(terminal, shell, now) {
				silent = append(silent, terminal)
			} else {
				unknown = true
			}
		default:
			return nil, upgradeBlockedError(blocker)
		}
	}
	if unknown {
		return nil, upgradeBlockedError(upgradeStateUnknown)
	}
	slices.SortFunc(silent, func(a, b hc.Terminal) int { return strings.Compare(a.Address, b.Address) })
	return silent, nil
}

// sameUpgradeTerminal ties consent to the same terminal, process and labels.
func sameUpgradeTerminal(before, after hc.Terminal) bool {
	if before.Address != after.Address || before.CreatedMS != after.CreatedMS || before.PID != after.PID ||
		!maps.Equal(before.Labels, after.Labels) {
		return false
	}
	if before.Foreground == nil || after.Foreground == nil {
		return before.Foreground == nil && after.Foreground == nil
	}
	return before.Foreground.PID == after.Foreground.PID &&
		slices.Equal(before.Foreground.Argv, after.Foreground.Argv)
}

// endApprovedAgent rechecks identity and status immediately before removal.
// A replacement or newly reported activity requires a fresh decision.
func endApprovedAgent(
	ctx context.Context, core herdrDownClient, agent upgradeAgent, shell string,
) (bool, error) {
	approved := agent.terminal
	check, cancel := context.WithTimeout(ctx, companionProbeTimeout)
	current, err := core.Get(check, approved.Address)
	cancel()
	if errors.Is(err, hc.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read Highbay terminal %s: %w", approved.Address, err)
	}
	if !sameUpgradeTerminal(approved, current) || !project.SilentAgentTerminal(current, shell, time.Now()) {
		return false, fmt.Errorf("The %s changed after you confirmed. Highbay left it running. Run this same command again.",
			agent.displayName())
	}
	return removeHighbayTerminal(ctx, core, current)
}

// waitForGuardedUpgradeStop lets terminal events reach the old server while
// preserving its authority over project work and newly started agents.
func waitForGuardedUpgradeStop(
	ctx context.Context, client *genproject.Client, payload *genproject.StopForUpgradePayload,
	core herdrDownClient, projectID, shell string,
) error {
	for {
		cause, err := requestUpgradeStop(ctx, client, payload)
		if err != nil || cause == "" {
			return err
		}
		if cause != upgradeStateUnknown {
			return upgradeBlockedError(cause)
		}
		silent, err := silentUpgradeTerminals(ctx, core, projectID, shell)
		if err != nil {
			return err
		}
		if len(silent) > 0 {
			return upgradeBlockedError(upgradeStateUnknown)
		}
		select {
		case <-ctx.Done():
			return upgradeBlockedError(upgradeStateUnknown)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// upgradeBlockedError maps a stop refusal to the next step the operator can take.
func upgradeBlockedError(cause string) error {
	switch cause {
	case upgradeStateUnknown:
		return errors.New("Highbay could not confirm that its managed agents are idle. Check the project terminals in Herdr, then run this same command again")
	case "work_state_unknown":
		return errors.New("Highbay could not confirm what work the project server owns. Check the project, then run this same command again")
	case "build_changed":
		return errors.New("The running Highbay build changed while it was being checked. Run this same command again")
	case "requests_active":
		return errors.New("Highbay is handling another project request. Run this same command again when it finishes")
	}
	work := project.BlockedWorkPhrase(cause)
	if work == "" {
		return errors.New("Highbay could not confirm an idle project. Check its current work and run this same command again")
	}
	return fmt.Errorf("Highbay cannot restart while %s. Run this same command again when it finishes", work)
}

// writeUpgradeRestartNotice reports the verified replacement and the agents
// whose terminals the person agreed to close, by role and client.
func writeUpgradeRestartNotice(out io.Writer, ended []upgradeAgent) error {
	report := "Restarted Highbay with the current build."
	if len(ended) > 0 {
		report += " " + approvedAgentNotice(ended)
	}
	_, err := fmt.Fprintln(out, report)
	return err
}
