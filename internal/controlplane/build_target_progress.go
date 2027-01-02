// This file derives one build phase from saved setup and verification records.
package controlplane

import (
	"context"
	"slices"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	suitecmd "github.com/goadesign/highbay/verify/suite"
)

// targetProgress renders the saved setup and verification history. It returns
// the same worker facts separately so the workspace can compose agent states.
func (c *ControlPlane) targetProgress(
	ctx context.Context, workspace string, state projectBuilds, tester testerCheckReading,
	record storedChangeCard, team WorkspaceTeam, evidence buildVerificationEvidence,
	disposition genhighbay.BuildDispositionKind,
) (*genhighbay.BuildTargetProgress, roleAttentionContext, error) {
	var work roleAttentionContext
	if state.Current == nil || state.Current.newestAcceptedTarget() == nil {
		return nil, work, nil
	}
	build := *state.Current
	activeDisposition := disposition != genhighbay.BuildDispositionKindDropped &&
		disposition != genhighbay.BuildDispositionKindMerged
	if activeDisposition {
		var err error
		work, err = c.buildAgentWork(state, record, evidence, team)
		if err != nil {
			return nil, work, err
		}
	}
	if build.TargetSetup.State != "ready" {
		if err := c.testerRestartWorkAt(ctx, workspace, team, &work); err != nil {
			return nil, work, err
		}
		return build.targetProgress(team, work), work, nil
	}
	if disposition == genhighbay.BuildDispositionKindVerificationUnreadable {
		work.testerOwesWork = c.testerAbsencePreventsProgress(state, tester, nil)
		if err := c.testerRestartWorkAt(ctx, workspace, team, &work); err != nil {
			return nil, work, err
		}
		progress := build.targetProgress(team, work)
		progress.Phase = "verification_unreadable"
		return progress, work, nil
	}
	reviewReady := disposition == genhighbay.BuildDispositionKindPassed
	ready, err := c.verificationReadinessAt(ctx, workspace, build, build.AssembledCommit, build.startup)
	if err != nil {
		return nil, work, err
	}
	startup := startupStatusResult(ready, build.startup.Approved)
	work.testerOwesWork = activeDisposition && c.testerAbsencePreventsProgress(state, tester, startup)
	if work.restartAllowed && team.hasEndedWorker("test_writer") {
		testWork := c.testWriterWork(ctx, state, madeFromRecord{}, false).withStartup(ready)
		if err := work.addTesterRestartWork(testWork); err != nil {
			return nil, work, err
		}
	}
	progress := build.targetProgress(team, work)
	progress.ServiceStartup = startup
	runs := evidence.runs
	var latest, repair *genhighbay.VerificationAttempt
	var currentRunning, currentFailed bool
	for i, run := range runs {
		if run.Request.StoryContext.TargetID != string(progress.Target.ID) {
			continue
		}
		current := c.verificationInputsCurrent(record, build, true, run.Request)
		if current {
			currentRunning = currentRunning || run.State.Kind == verifyrun.StateRunning
			currentFailed = currentFailed || run.State.Kind == verifyrun.StateNotCompleted ||
				(run.State.Kind == verifyrun.StateCompleted && !run.Passed())
		}
		causedRepair := run.Request.RunID == build.LastRepairedRunID
		if latest != nil && (!causedRepair || reviewReady) {
			continue
		}
		attempt, err := buildVerificationAttempt(build, run, len(runs)-i, current)
		if err != nil {
			return nil, work, err
		}
		if causedRepair && !reviewReady {
			design, err := c.buildDesign(build, record)
			if err != nil {
				return nil, work, err
			}
			for _, failure := range attempt.FailureReasons {
				if failure.Check == nil {
					continue
				}
				builder, err := verificationRepairBuilder(build, record.owner, design, run, failure.Check.ScenarioID)
				if err != nil {
					return nil, work, err
				}
				if builder != nil && team.Snapshot != nil && slices.ContainsFunc(team.Snapshot.Roles, func(role *genhighbay.TeamRoleState) bool {
					return role.Role == "builder" && role.Handle == builder.Handle
				}) {
					failure.Builder = builder
				}
			}
		}
		if latest == nil {
			latest = attempt
		}
		if causedRepair {
			repair = attempt
		}
	}
	if latest != nil {
		progress.Verification = &genhighbay.BuildVerificationProgress{LatestAttempt: latest}
		if repair != nil && repair.RunID != latest.RunID {
			progress.Verification.RepairAttempt = repair
		}
	}
	switch {
	case reviewReady:
		progress.Phase = "review_ready"
	case currentRunning:
		progress.Phase = "verifying"
	case progress.AutoVerifyFailure != nil:
		progress.Phase = "verification_blocked"
	case latest != nil && latest.InputsCurrent && latest.StartupFailure != nil:
		progress.Phase = "verification_blocked"
	case currentFailed && (repair == nil || repair.RunID != latest.RunID):
		progress.Phase = "verification_failed"
	case repair != nil:
		progress.Phase = "repairing"
	}
	return progress, work, nil
}

// buildVerificationAttempt projects a saved attempt and the failure reasons the team can read.
func buildVerificationAttempt(
	build buildFile, run verifyrun.Run, number int, current bool,
) (*genhighbay.VerificationAttempt, error) {
	reasons, err := verificationFailureReasons(build, run)
	if err != nil {
		return nil, err
	}
	var missingCount *int
	if missing, err := run.MissingStoryTests(); err == nil && len(missing) > 0 {
		missingCount = new(len(missing))
	}
	return &genhighbay.VerificationAttempt{
		Number: number, RunID: run.Request.RunID, TargetID: genhighbay.BuildTargetID(run.Request.StoryContext.TargetID),
		State: verificationRunOutcome(run), InputsCurrent: current, FailureReasons: reasons,
		AcceptedAt:               run.Request.AcceptedAt.UTC().Format(time.RFC3339Nano),
		Progress:                 verificationProgress(run.State),
		StartupFailure:           verificationStartupFailureResult(run.State),
		MissingRequiredTestCount: missingCount,
	}, nil
}

// verificationFailureReasons gives the Build summary and Builder repair up to
// three recorded failure reasons. Missing Story tests have a separate count
// in the Build summary. A holdout contributes only an anonymous reason.
func verificationFailureReasons(build buildFile, run verifyrun.Run) ([]*genhighbay.VerificationFailure, error) {
	const maxReasons = 3
	reasons := make([]*genhighbay.VerificationFailure, 0, maxReasons)
	switch run.State.Kind {
	case verifyrun.StateNotCompleted:
		return append(reasons, &genhighbay.VerificationFailure{Reason: conciseVerificationReason(run.State.Result.Summary)}), nil
	case verifyrun.StateCompleted:
		if _, err := run.MissingStoryTests(); err != nil {
			return append(reasons, &genhighbay.VerificationFailure{Reason: requiredStoryVerification}), nil
		}
		if run.State.Report.Passed {
			return reasons, nil
		}
	default:
		return reasons, nil
	}
	scenarios, _, err := designeval.StoryScenarios(run.Request.StoryContext.Stories)
	if err != nil {
		return nil, err
	}
	report := run.State.Report
	if report.SuiteError != "" || (report.SuiteExit != suitecmd.ExitPassed && report.SuiteExit != suitecmd.ExitFailed) {
		reasons = append(reasons, &genhighbay.VerificationFailure{Reason: "The test suite could not finish."})
	}
	hiddenFailure := false
	for _, scenario := range report.ForBuilders().Scenarios {
		if scenario.Outcome == verify.OutcomePassed {
			continue
		}
		if scenario.Holdout {
			hiddenFailure = true
			continue
		}
		reason, check := scenarioFailureReason(scenario)
		failure := &genhighbay.VerificationFailure{Reason: reason, Check: check}
		if i := slices.IndexFunc(scenarios, func(s designeval.StoryScenario) bool { return s.Scenario == scenario.ID }); i >= 0 {
			failure.FlowKey = &scenarios[i].Key
		}
		if services := matchScenarioServicePaths(build.Slices, run.Request.StoryContext.ServiceLocations, scenario); len(services) == 1 {
			for service := range services {
				if slices.Contains(run.Request.StoryContext.CheckedServices, service) {
					failure.ServiceKey = &service
				}
			}
		}
		reasons = append(reasons, failure)
		if len(reasons) == maxReasons {
			return reasons, nil
		}
	}
	if hiddenFailure {
		reasons = append(reasons, &genhighbay.VerificationFailure{Reason: "A private acceptance test did not pass."})
	}
	if len(reasons) == 0 {
		// A suite can exit with a failure even after every scenario passes.
		reasons = append(reasons, &genhighbay.VerificationFailure{Reason: "The test suite reported a failure."})
	}
	return reasons, nil
}

// scenarioFailureReason gives the same line for the UI and the quoted post.
// Only a public failed assertion can carry a location in the saved check list.
func scenarioFailureReason(s verify.BuilderScenario) (string, *genhighbay.VerificationCheckLocation) {
	switch {
	case strings.TrimSpace(s.Error) != "":
		return conciseVerificationReason(s.Error), nil
	case s.Outcome == verify.OutcomeNotRun:
		return "An acceptance test did not run.", nil
	case s.Outcome == verify.OutcomeHarnessError:
		return "An acceptance test could not finish.", nil
	}
	for i, check := range s.Checks {
		if !check.Passed {
			line := check.Diagnostic
			if strings.TrimSpace(line) == "" {
				line = "Check failed: " + check.Name
			}
			return conciseVerificationReason(line), &genhighbay.VerificationCheckLocation{ScenarioID: s.ID, CheckIndex: i}
		}
	}
	return "An acceptance test did not pass.", nil
}

// conciseVerificationReason keeps detailed diagnostics in the full result.
func conciseVerificationReason(reason string) string {
	runes := []rune(strings.Join(strings.Fields(reason), " "))
	if len(runes) > 240 {
		return string(runes[:239]) + "…"
	}
	return string(runes)
}
