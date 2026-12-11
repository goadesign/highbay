// This file replaces a running project server for an interactive launcher.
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

// upgradeStateUnknown is the old server's refusal when an agent has no current status.
const upgradeStateUnknown = "agent_state_unknown"

// stopForUpgrade asks the identified server to stop and closes its idle
// managed terminals before any launch. It asks before ending a terminal that
// has never reported status. The caller holds the start lock.
func (runtime projectRuntime) stopForUpgrade(
	parent context.Context, state *project.State, client *genproject.Client, identity *genproject.ProjectIdentity,
	out io.Writer,
) (ended upgradeEndings, err error) {
	const manual = "the running Highbay could not confirm that it can restart safely. Once its work has finished, run highbay stop, then highbay"
	if identity.Build == nil {
		return ended, errors.New(manual)
	}
	payload := &genproject.StopForUpgradePayload{Build: *identity.Build}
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
	}, removeIdleProjectAgent)
	if err != nil {
		return ended, fmt.Errorf("the old server stopped but managed agent cleanup did not finish. Check the project terminals, then run highbay again: %w", err)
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
	in, interactive := runtime.upgradeInput()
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
		return nil, errors.New("An agent changed while you were deciding. Highbay ended no agents. Run highbay again.")
	}

	// End only agents for which the person gave consent, and then let the
	// older server decide when its observations and work permit shutdown.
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

// requestUpgradeStop preserves the older server's typed refusal for the
// launcher to evaluate. An unexpected response cannot authorize shutdown.
func requestUpgradeStop(
	ctx context.Context, client *genproject.Client, payload *genproject.StopForUpgradePayload,
) (string, error) {
	err := client.StopForUpgrade(ctx, payload)
	var blocked *genproject.UpgradeStopRefusal
	if errors.As(err, &blocked) && blocked.Cause != "" {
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
		return false, fmt.Errorf("The %s changed after you confirmed. Highbay left it running. Run highbay again.",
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

// upgradeBlockedError turns the generated refusal code into local recovery
// text without printing an older server's arbitrary response body.
func upgradeBlockedError(cause string) error {
	switch cause {
	case upgradeStateUnknown:
		return errors.New("Highbay could not confirm that its managed agents are idle. Check the project terminals in Herdr, then run highbay again")
	case "work_state_unknown":
		return errors.New("Highbay could not confirm what work the project server owns. Check the project, then run highbay again")
	case "build_changed":
		return errors.New("The running Highbay build changed while it was being checked. Run highbay again")
	case "requests_active":
		return errors.New("Highbay is handling another project request. Run highbay again when it finishes")
	}
	work := map[string]string{
		"agent_active":      "a managed agent is active",
		"team_active":       "a team operation is running",
		"check":             "a check or repair is running",
		"build_preparation": "a build is being prepared",
		"story_refresh":     "a Story refresh is running",
		"test_report":       "a test report is being evaluated",
		"initialization":    "the project is being initialized",
		"live_target":       "a live target is running or starting",
		"verification":      "verification is running",
	}[cause]
	if work == "" {
		return errors.New("Highbay could not confirm an idle project. Check its current work and run highbay again")
	}
	return fmt.Errorf("Highbay cannot restart while %s. Run highbay again when it finishes", work)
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
