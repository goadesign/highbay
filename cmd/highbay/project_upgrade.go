// This file replaces a running project server for an interactive launcher.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/project"
)

// stopForUpgrade asks the identified server to stop and closes its idle
// managed terminals before any launch. The caller holds the start lock.
func (runtime projectRuntime) stopForUpgrade(
	parent context.Context, state *project.State, client *genproject.Client, identity *genproject.ProjectIdentity,
) ([]hc.Terminal, error) {
	const manual = "the running Highbay could not confirm that it can restart safely. Once its work has finished, run highbay stop, then highbay"
	if identity.Build == nil {
		return nil, errors.New(manual)
	}
	ctx, cancel := context.WithTimeout(parent, projectStopTimeout)
	defer cancel()
	if err := client.StopForUpgrade(ctx, &genproject.StopForUpgradePayload{Build: *identity.Build}); err != nil {
		var blocked *genproject.UpgradeStopRefusal
		if errors.As(err, &blocked) {
			return nil, upgradeBlockedError(blocked.Cause)
		}
		return nil, fmt.Errorf("%s: %w", manual, err)
	}
	if err := waitForProjectStop(ctx, state); err != nil {
		return nil, err
	}
	ended, err := stopProjectAgents(ctx, state, func(ctx context.Context) (herdrDownClient, error) {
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
	case "agent_state_unknown":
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
func writeUpgradeRestartNotice(out io.Writer, ended []hc.Terminal) error {
	var names []string
	for _, terminal := range ended {
		names = append(names, project.ManagedTerminalRoleTitle(terminal))
	}
	slices.Sort(names)
	report := "Restarted Highbay with the current build."
	if len(names) > 0 {
		report += " Closed idle agent terminals (" + strings.Join(slices.Compact(names), ", ") + ")."
	}
	_, err := fmt.Fprintln(out, report)
	return err
}
