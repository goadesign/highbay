// This file restarts, for an interactive launcher, a running project server
// whose build has no replace_build and so cannot switch builds in place. It
// is a compatibility path for one release: delete it, with the server's
// stop_for_upgrade, in the release after replace_build ships.
package main

import (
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
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/project"
)

type (
	// upgradeAgent names one terminal and the role and client the person saw.
	upgradeAgent struct {
		terminal hc.Terminal
		role     string
		client   string
	}
	// upgradeEndings separates the agents the person approved from idle cleanup.
	upgradeEndings struct {
		approved []upgradeAgent
		idle     []hc.Terminal
	}
)

// upgradeStateUnknown is the server's refusal when an agent has no current status.
const upgradeStateUnknown = "agent_state_unknown"

// errEarlierServerKept is the answer to a declined, unanswered or
// non-interactive restart of a server whose build cannot switch builds.
var errEarlierServerKept = errors.New("This build wasn't started. The project is still running. " + switchBuildStep)

// restartEarlierServer restarts on this build a project server whose build
// has no replace_build, once the person agrees to what the restart loses:
// sign-ins in open pages, a model chosen on the page, model settings other
// shells handed over, and the project's agent terminals. It acts only on the server lifetime and build that answered
// replace_build with a missing route (observed), checks them again under the
// start lock before and after the question, and closes only the terminals
// the question named. It asks only on an interactive terminal and otherwise
// leaves everything running.
func (runtime projectRuntime) restartEarlierServer(
	ctx context.Context, state *project.State, observed serverInstance, out io.Writer,
) (*genproject.Client, error) {
	var ended upgradeEndings
	var stopped bool
	stop := func(ctx context.Context, state *project.State, client *genproject.Client, _ *genproject.ProjectIdentity) error {
		var err error
		ended, err = runtime.stopEarlierServer(ctx, state, client, observed, out)
		stopped = err == nil
		return err
	}
	client, _, err := runtime.attachProject(ctx, state, createOrLoadProject, confirmBuild, stop)
	if err != nil {
		if len(ended.approved) > 0 {
			return nil, fmt.Errorf("%s %w", approvedAgentNotice(ended.approved), err)
		}
		return nil, err
	}
	if !stopped {
		return client, nil
	}
	return client, writeUpgradeRestartNotice(out, ended)
}

// stopEarlierServer asks before stopping the observed server and closing the
// project's agent terminals, and stops them only if the same server lifetime
// and the same terminals are there after the answer. The caller holds the
// start lock.
func (runtime projectRuntime) stopEarlierServer(
	ctx context.Context, state *project.State, client *genproject.Client, observed serverInstance, out io.Writer,
) (upgradeEndings, error) {
	in, interactive := runtime.consoleInput()
	if !interactive {
		return upgradeEndings{}, errEarlierServerKept
	}
	agents, err := runtime.observeEarlierServer(ctx, state, client, observed)
	if err != nil {
		return upgradeEndings{}, err
	}
	if err := confirmEarlierServerRestart(in, out, agents); err != nil {
		return upgradeEndings{}, err
	}
	current, err := runtime.observeEarlierServer(ctx, state, client, observed)
	if err != nil {
		return upgradeEndings{}, err
	}
	if !slices.EqualFunc(agents, current, sameUpgradeTerminal) {
		return upgradeEndings{}, errors.New("An agent changed while you were deciding. Highbay stopped nothing. Run this same command again")
	}
	return runtime.stopForUpgrade(ctx, state, client, observed.identity, agents, out)
}

// observeEarlierServer checks that the observed server lifetime still runs
// its build and lists, in address order, the project's agent terminals a
// restart closes: none when Herdr Core is not installed.
func (runtime projectRuntime) observeEarlierServer(
	ctx context.Context, state *project.State, client *genproject.Client, observed serverInstance,
) (agents []hc.Terminal, err error) {
	check, cancel := context.WithTimeout(ctx, companionProbeTimeout)
	defer cancel()
	current, err := observeServer(check, state, client)
	if err != nil {
		return nil, err
	}
	if !current.same(observed) {
		return nil, errServerChanged
	}
	core, err := runtime.stopHerdr(check)
	if err != nil || core == nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, core.Close()) }()
	terminals, err := core.List(check, hc.ListRequest{All: true})
	if err != nil {
		return nil, fmt.Errorf("list Highbay terminals in Herdr Core: %w", err)
	}
	agents = projectAgentTerminals(terminals, state.Record.ID)
	slices.SortFunc(agents, func(a, b hc.Terminal) int { return strings.Compare(a.Address, b.Address) })
	return agents, nil
}

// stopForUpgrade asks the identified server to stop and closes the idle
// managed terminals the person agreed to close (consented) before any launch;
// it closes none if another terminal of the project is listed. It asks before
// ending a terminal that has never reported status. The caller holds the
// start lock.
func (runtime projectRuntime) stopForUpgrade(
	parent context.Context, state *project.State, client *genproject.Client, identity *genproject.ProjectIdentity,
	consented []hc.Terminal, out io.Writer,
) (ended upgradeEndings, err error) {
	const manual = "the running Highbay could not confirm that it can restart safely. Once its work has finished, run highbay stop, then run this same command again"
	payload := &genproject.StopForUpgradePayload{Build: identity.Build}
	check, cancelCheck := context.WithTimeout(parent, projectStopTimeout)
	cause, err := requestUpgradeStop(check, client, payload)
	cancelCheck()
	if err != nil {
		return ended, fmt.Errorf("%s: %w", manual, err)
	}
	switch cause {
	case "":
	case upgradeStateUnknown:
		ended.approved, err = runtime.approveSilentAgents(parent, state, client, payload, out)
		if err != nil {
			return ended, err
		}
	default:
		return ended, upgradeBlockedError(cause)
	}

	ctx, cancel := context.WithTimeout(parent, projectStopTimeout)
	defer cancel()
	if err := waitForProjectStop(ctx, state); err != nil {
		return ended, err
	}
	var approved []hc.Terminal
	for _, agent := range ended.approved {
		approved = append(approved, agent.terminal)
	}
	ended.idle, err = stopProjectAgents(ctx, state, approved, func(ctx context.Context) (herdrDownClient, error) {
		core, err := runtime.stopHerdr(ctx)
		if core == nil && err == nil {
			return nil, errors.New("Herdr Core could not be found")
		}
		return core, err
	}, func(agents []hc.Terminal) error {
		for _, agent := range agents {
			if !slices.ContainsFunc(consented, func(terminal hc.Terminal) bool { return sameUpgradeTerminal(terminal, agent) }) {
				return fmt.Errorf("the %s terminal started while Highbay was restarting, so Highbay left the project's terminals running",
					project.ManagedTerminalRoleTitle(agent))
			}
		}
		return nil
	}, removeIdleProjectAgent)
	if err != nil {
		return ended, fmt.Errorf("the old server stopped but managed agent cleanup did not finish. Check the project terminals, then run this same command again: %w", err)
	}
	return ended, nil
}

// approveSilentAgents gathers a single consent for the observed terminals.
// It checks the old server again before ending any of them.
func (runtime projectRuntime) approveSilentAgents(
	parent context.Context, state *project.State, client *genproject.Client,
	payload *genproject.StopForUpgradePayload, out io.Writer,
) (ended []upgradeAgent, err error) {
	check, cancelCheck := context.WithTimeout(parent, projectStopTimeout)
	defer cancelCheck()
	core, err := runtime.stopHerdr(check)
	if err != nil {
		return nil, err
	}
	if core == nil {
		return nil, upgradeBlockedError(upgradeStateUnknown)
	}
	defer func() { err = errors.Join(err, core.Close()) }()
	shell := os.Getenv("SHELL")
	silent, err := silentUpgradeTerminals(check, core, state.Record.ID, shell)
	if err != nil {
		return nil, err
	}
	if len(silent) == 0 {
		return nil, upgradeBlockedError(upgradeStateUnknown)
	}
	agents := nameUpgradeAgents(check, client, silent)
	cancelCheck()
	in, interactive := runtime.consoleInput()
	if err := confirmSilentAgentUpgrade(in, out, interactive, agents); err != nil {
		return nil, err
	}

	// Start a fresh deadline after the person's answer. Only the already
	// running server can authorize closing its requests and owned work.
	ctx, cancel := context.WithTimeout(parent, projectStopTimeout)
	defer cancel()
	cause, err := requestUpgradeStop(ctx, client, payload)
	if err != nil || cause == "" {
		return nil, err
	}
	if cause != upgradeStateUnknown {
		return nil, upgradeBlockedError(cause)
	}
	current, err := silentUpgradeTerminals(ctx, core, state.Record.ID, shell)
	if err != nil {
		return nil, err
	}
	if !slices.EqualFunc(silent, current, sameUpgradeTerminal) {
		return nil, errors.New("An agent changed while you were deciding. Highbay ended no agents. Run this same command again.")
	}

	// End only agents for which the person gave consent, and then let the
	// running server decide when its observations and work permit shutdown.
	for _, agent := range agents {
		stopped, err := endApprovedAgent(ctx, core, agent, shell)
		if stopped {
			ended = append(ended, agent)
		}
		if err != nil {
			return ended, err
		}
	}
	return ended, waitForGuardedUpgradeStop(ctx, client, payload, core, state.Record.ID, shell)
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

// removeIdleProjectAgent rechecks ownership and activity immediately before
// removing an idle terminal. An agent that resumed work remains running.
func removeIdleProjectAgent(
	ctx context.Context, client herdrDownClient, listed hc.Terminal,
) (bool, error) {
	readCtx, cancel := context.WithTimeout(ctx, companionProbeTimeout)
	current, err := client.Get(readCtx, listed.Address)
	cancel()
	if errors.Is(err, hc.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read Highbay terminal %s: %w", listed.Address, err)
	}
	if current.Address != listed.Address || managedAgentProject(current) != managedAgentProject(listed) {
		return false, errors.New("managed terminal ownership changed")
	}
	if blocker := project.UpgradeAgentBlocker(current, os.Getenv("SHELL")); blocker != "" {
		return false, upgradeBlockedError(blocker)
	}
	return removeHighbayTerminal(ctx, client, current)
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

// writeUpgradeRestartNotice reports the verified replacement and gives each
// closed managed terminal's role in the project.
func writeUpgradeRestartNotice(out io.Writer, ended upgradeEndings) error {
	var names []string
	for _, terminal := range ended.idle {
		names = append(names, project.ManagedTerminalRoleTitle(terminal))
	}
	slices.Sort(names)
	report := "Restarted Highbay with the current build."
	if len(ended.approved) > 0 {
		report += " " + approvedAgentNotice(ended.approved)
	}
	if len(names) > 0 {
		report += " Closed idle agent terminals (" + strings.Join(slices.Compact(names), ", ") + ")."
	}
	_, err := fmt.Fprintln(out, report)
	return err
}
