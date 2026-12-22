// This file runs the failed verification, missing-worker recovery, and
// successful rerun without substituting the workspace or verdict APIs.
package uxplayer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// prepareRepairBuild opens the Build page while the two concurrent kinds of
// work are underway, with the checklists that precede the failed verification.
func prepareRepairBuild(ctx context.Context, ws *workspace) error {
	if err := prepareBuild(ctx, ws); err != nil {
		return err
	}
	return reportWorkerProgress(ctx, ws)
}

// checkInitialServices puts an actual candidate commit on each service branch
// and submits it through check_project before the Tester finishes its tests.
func checkInitialServices(ctx context.Context, ws *workspace) error {
	if len(ws.run.workers) == 0 {
		if err := ws.readAssignments(ctx); err != nil {
			return err
		}
	}
	for _, worker := range ws.run.workers {
		if worker.role == "builder" {
			if err := ws.progress(ctx, worker, 6); err != nil {
				return err
			}
		}
	}
	if err := ws.checkFixtureServices(ctx, "Awaiting confirmation"); err != nil {
		return err
	}
	for _, worker := range ws.run.workers {
		if worker.role == "builder" {
			if err := ws.setTerminalStatus(worker.handle, "idle"); err != nil {
				return err
			}
		}
	}
	want := len(libraryServices(ws.run.name))
	ws.run.summary = "The services are checked; the acceptance tests are still in progress."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return view.OpenBuild != nil && view.OpenBuild.CheckedSlices != nil && *view.OpenBuild.CheckedSlices == want
	})
}

// endBuilders ends one managed terminal and parks the other as a user-owned
// session so repair exercises both ownership cases.
func endBuilders(ctx context.Context, ws *workspace) error {
	for _, worker := range ws.run.workers {
		if worker.role != "builder" {
			continue
		}
		term, ok := ws.team.Terminal(worker.handle)
		if !ok {
			return fmt.Errorf("no terminal for the %s Builder", worker.service)
		}
		if worker.service == "catalog" {
			if err := ws.team.EndTerminal(term.Address); err != nil {
				return err
			}
		} else if worker.service == "loans" {
			if err := ws.team.LabelTerminal(term.Address, map[string]string{"highbay.managed": ""}); err != nil {
				return err
			}
			if err := ws.team.SetStatus(term.Address, "blocked"); err != nil {
				return err
			}
		}
	}
	ws.run.summary = "The managed Catalog Builder exited. The Loans Builder is in a user-owned terminal."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		var ended, attached bool
		for _, role := range view.Team.Roles {
			if role.ServiceKey != nil && role.Role == "builder" {
				ended = ended || (*role.ServiceKey == "catalog" && role.State == "ended")
				attached = attached || (*role.ServiceKey == "loans" && role.HasTerminal && !role.TerminalManaged)
			}
		}
		return ended && attached
	})
}

// acceptFixtureTests sends the test writer's module to the real test admission
// process. The control plane starts verification when it accepts that suite.
func acceptFixtureTests(ctx context.Context, ws *workspace) error {
	for _, worker := range ws.run.workers {
		if worker.role != "test_writer" {
			continue
		}
		if err := ws.progress(ctx, worker, 6); err != nil {
			return err
		}
		file := filepath.Join(worker.folder, "eval", "acceptance", "acceptance.go")
		if err := os.WriteFile(file, []byte(acceptanceHooks+"\n// Coverage includes the availability shown to members.\n"), 0o600); err != nil {
			return err
		}
		if _, err := command(ctx, filepath.Join(worker.folder, "eval"), "go", "mod", "tidy"); err != nil {
			return fmt.Errorf("resolve the generated acceptance suite's imports: %w", err)
		}
		_, err := worker.api.ReportTestsFinished()(ctx, &genhighbay.ReportTestsFinishedPayload{
			ChangeID: ws.run.changeID, RequestRevision: worker.revision,
			CoverageStatements: []*genhighbay.TestCoverageStatement{},
		})
		if err != nil {
			return fmt.Errorf("report the fixture tests: %w", err)
		}
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			build, err := invoke[genhighbay.ChangeBuild](ctx, ws.user.GetBuild(),
				&genhighbay.GetBuildPayload{ChangeID: ws.run.changeID})
			if err != nil {
				return err
			}
			if started, ok := build.Build.AsStarted(); ok {
				switch started.TestWriter.Tests.Kind() {
				case genhighbay.WrittenTestProgressKindAccepted:
					ws.run.summary = "Highbay accepted the written tests and can now verify the candidate."
					return ws.setTerminalStatus(worker.handle, "idle")
				case genhighbay.WrittenTestProgressKindNeedsChanges, genhighbay.WrittenTestProgressKindCouldNotRun:
					findings, err := invoke[genhighbay.TestFindings](ctx, ws.user.GetTestFindings(),
						&genhighbay.GetTestFindingsPayload{ChangeID: ws.run.changeID})
					return errors.Join(fmt.Errorf("fixture tests ended %s: %+v", started.TestWriter.Tests.Kind(), findings), err)
				}
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
		}
	}
	return errors.New("the build has no scripted Tester")
}

// awaitFailedFixtureRun waits for the evaluator's saved failure and the
// Loans Builder's request for input after the repair assignment is observed.
func awaitFailedFixtureRun(ctx context.Context, ws *workspace) error {
	run, err := ws.completedVerification(ctx, "")
	if err != nil {
		return err
	}
	details, err := invoke[genhighbay.VerificationRun](ctx, ws.user.GetVerification(),
		&genhighbay.GetVerificationPayload{RunID: run.RunID})
	if err != nil {
		return err
	}
	if incomplete, ok := details.State.AsNotCompleted(); ok {
		return fmt.Errorf("the first candidate did not reach acceptance: %s", incomplete.Summary)
	}
	if run.State != "failed" {
		return fmt.Errorf("the first candidate should fail acceptance, got %s", run.State)
	}
	completed, ok := details.State.AsCompleted()
	if !ok || completed.Report.Counts.Failed == 0 || completed.Report.Counts.HarnessError != 0 {
		return errors.New("fixture verification needs a failed public assertion and a working harness")
	}
	if err := ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.Waiting, func(item *genhighbay.WorkspaceAttention) bool {
			request, ok := item.Request.AsAgent()
			return ok && request.Role == "builder" && textOrEmpty(request.ServiceKey) == "loans" && request.Kind == "unknown"
		})
	}); err != nil {
		return fmt.Errorf("observe the Loans Builder's request for input: %w", err)
	}
	ws.run.failedRun = run.RunID
	ws.run.summary = "Verification found that the checked services still show unavailable reservations."
	return nil
}

// awaitRepairAssignment waits for the managed Catalog Builder to take its
// repair. Neither the script nor the browser starts the replacement.
func awaitRepairAssignment(ctx context.Context, ws *workspace) error {
	if err := ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.Team.Roles, func(role *genhighbay.TeamRoleState) bool {
			return role.Role == "builder" && textOrEmpty(role.ServiceKey) == "catalog" &&
				role.Assignment == "unread" && role.HasTerminal && role.TerminalManaged
		})
	}); err != nil {
		return err
	}
	ws.run.summary = "Highbay restarted the managed Catalog Builder for the repair."
	return nil
}

// reopenFixtureSlices connects to the replacement managed Builders and reads
// their assignments. A Builder taken over by the user keeps its original relay.
func reopenFixtureSlices(ctx context.Context, ws *workspace) error {
	for i := range ws.run.workers {
		worker := &ws.run.workers[i]
		if worker.role != "builder" {
			continue
		}
		terminal, ok := ws.team.Terminal(worker.handle)
		if !ok {
			return errAwaitInput
		}
		if terminal.Labels["highbay.managed"] == "true" {
			api, err := ws.managedAgentClient(worker.handle)
			if err != nil {
				return err
			}
			worker.api = api
		}
	}
	for i, worker := range ws.run.workers {
		if worker.role != "builder" {
			continue
		}
		if err := ws.setTerminalStatus(worker.handle, "working"); err != nil {
			return err
		}
		assignment, err := worker.readBuilderMaterial(ctx)
		if err != nil {
			return err
		}
		ws.run.workers[i].folder = assignment.WorkingFolder
	}
	ws.run.summary = "The Builders read the repair assignments. Their previous checklists no longer apply."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		for _, role := range view.Team.Roles {
			if role.Role == "builder" && (role.Assignment != "nothing_owed" || role.Progress != nil) {
				return false
			}
		}
		return true
	})
}

// reportRepairProgress publishes the replacement checklists for the reopened slices.
func reportRepairProgress(ctx context.Context, ws *workspace) error {
	for _, worker := range ws.run.workers {
		if worker.role != "builder" {
			continue
		}
		if err := ws.progress(ctx, worker, 1); err != nil {
			return err
		}
	}
	ws.run.summary = "The Builders read the repair assignments and verification remains in the run history."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		builders := 0
		for _, role := range view.Team.Roles {
			if role.Role == "builder" && role.Progress != nil && role.Progress.Stage == "fixing" {
				builders++
			}
		}
		return builders == ws.builderCount()
	})
}

// pauseRepairProgress ends the active turn while keeping each repair assignment open.
func pauseRepairProgress(ctx context.Context, ws *workspace) error {
	for _, worker := range ws.run.workers {
		if worker.role != "builder" {
			continue
		}
		if err := ws.progress(ctx, worker, 6); err != nil {
			return err
		}
		if err := ws.setTerminalStatus(worker.handle, "idle"); err != nil {
			return err
		}
	}
	ws.run.summary = "The Builders completed their repair checklists and are waiting between turns."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		count := 0
		for _, role := range view.Team.Roles {
			if role.Role != "builder" || role.State != "waiting" || role.Progress == nil ||
				role.Progress.Stage != "fixing" || len(role.Progress.Steps) != 6 {
				continue
			}
			if !slices.ContainsFunc(role.Progress.Steps, func(step *genhighbay.ProgressStep) bool { return step.Status != "done" }) {
				count++
			}
		}
		return count == ws.builderCount()
	})
}

// checkRepairedServices commits a second working candidate and lets the
// control plane run its normal automatic check of the pinned accepted suite.
func checkRepairedServices(ctx context.Context, ws *workspace) error {
	if err := ws.checkFixtureServices(ctx, "Available"); err != nil {
		return err
	}
	if err := ws.setWorkerStatus("idle"); err != nil {
		return err
	}
	run, err := ws.completedVerification(ctx, ws.run.failedRun)
	if err != nil {
		return err
	}
	if run.State != "passed" {
		return fmt.Errorf("the repaired candidate should pass acceptance, got %s", run.State)
	}
	ws.run.summary = "The repaired build passed verification. Review and merge it in the browser."
	return ws.awaitWorkspace(ctx, workersBetweenTurns)
}

// acceptAnotherFixtureCheck starts a check from the second owner session while
// the browser reads the build's existing evidence.
func acceptAnotherFixtureCheck(ctx context.Context, ws *workspace) error {
	view, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), &genhighbay.GetWorkspacePayload{})
	if err != nil {
		return err
	}
	if view.OpenBuild == nil || view.OpenBuild.TargetProgress == nil {
		return errors.New("the fixture has no open build target to check")
	}
	run, err := invoke[genhighbay.VerificationRun](ctx, ws.user.VerifyBuildTarget(),
		&genhighbay.VerifyBuildTargetPayload{TargetID: view.OpenBuild.TargetProgress.Target.ID})
	if err != nil {
		return err
	}
	ws.run.summary = "The build has another check while the earlier evidence stays open."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		if view.OpenBuild == nil || view.OpenBuild.TargetProgress == nil {
			return false
		}
		verification := view.OpenBuild.TargetProgress.Verification
		return verification != nil && verification.LatestAttempt != nil && verification.LatestAttempt.RunID == run.RunID
	})
}

// observeMergedBuild confirms that the person's approval landed in Git, then
// leaves an Architect error report for a completed project to reopen.
func observeMergedBuild(ctx context.Context, ws *workspace) error {
	view, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), &genhighbay.GetWorkspacePayload{})
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(view.Merged, func(change *genhighbay.MergedChange) bool {
		return change.ChangeID == ws.run.changeID && change.Landing != nil
	}) {
		return errAwaitInput
	}
	if err := ws.startGuide(ctx); err != nil {
		return err
	}
	if err := ws.setTerminalStatus(ws.guideHandle, "error"); err != nil {
		return err
	}
	if err := ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.Team.Roles, func(role *genhighbay.TeamRoleState) bool {
			return role.Handle == ws.guideHandle && role.State == "error"
		})
	}); err != nil {
		return err
	}
	ws.run.summary = "The verified library change is merged into the project."
	return nil
}

// submitBriefAfterMerge gives the same Architect work after the browser has
// reopened the completed project. Its current error now requires recovery.
func submitBriefAfterMerge(ctx context.Context, ws *workspace) error {
	const brief = "Let members receive a reminder before their reservation expires."
	_, err := invoke[genhighbay.SubmittedBrief](ctx, ws.user.SubmitBrief(), &genhighbay.SubmitBriefPayload{
		SubmissionKey: "2e6656e3-4d02-4f42-8360-110fd975e186",
		Brief:         brief,
		Attachments:   []*genhighbay.TeamMessageAttachment{},
	})
	if err != nil {
		return err
	}
	ws.run.summary = "The Architect has a new request and needs recovery."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.Waiting, func(attention *genhighbay.WorkspaceAttention) bool {
			request, ok := attention.Request.AsAgent()
			return ok && request.Handle == ws.guideHandle && request.Kind == "error"
		})
	})
}

// checkService commits a worker's implementation and awaits the server-owned
// check for the exact slice and branch.
func (ws *workspace) checkService(ctx context.Context, worker scriptedWorker, availability string) error {
	file := filepath.Join("services", worker.service, "service.go")
	if err := os.WriteFile(filepath.Join(worker.folder, file), []byte(libraryService(worker.service, availability)), 0o600); err != nil {
		return err
	}
	if err := commit(ctx, worker.folder, "Set reservation availability", file); err != nil {
		return err
	}
	for {
		result, err := invoke[genhighbay.CheckProjectResult](ctx, worker.api.CheckProject(), nil)
		if err != nil {
			return err
		}
		if completed, ok := result.Outcome.AsCompleted(); ok {
			if !completed.Passed {
				return fmt.Errorf("the %s fixture check failed: %s", worker.service, completed.Message)
			}
			return nil
		}
	}
}

// completedVerification waits for the current target's newer accepted run to
// produce a terminal outcome, independent of when the worker request ends.
func (ws *workspace) completedVerification(ctx context.Context, earlier string) (*genhighbay.VerificationAttempt, error) {
	var run *genhighbay.VerificationAttempt
	var startFailure string
	err := ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		if view.OpenBuild == nil || view.OpenBuild.TargetProgress == nil {
			return false
		}
		target := view.OpenBuild.TargetProgress
		if target.AutoVerifyFailure != nil {
			startFailure = target.AutoVerifyFailure.Reason
			return true
		}
		if target.Verification == nil {
			return false
		}
		candidate := target.Verification.LatestAttempt
		if candidate != nil && candidate.RunID != earlier && candidate.State != "running" {
			run = candidate
			return true
		}
		return false
	})
	if startFailure != "" {
		return nil, fmt.Errorf("automatic fixture verification could not start: %s", startFailure)
	}
	return run, err
}

// checkFixtureServices follows the Builder assignments through the shared
// slot or parallel slots and checks each service once on its own branch.
func (ws *workspace) checkFixtureServices(ctx context.Context, availability string) error {
	remaining := len(libraryServices(ws.run.name))
	seen := make(map[string]bool, remaining)
	for remaining > 0 {
		prior := remaining
		for _, worker := range ws.run.workers {
			if worker.role != "builder" {
				continue
			}
			assign, err := worker.readBuilderMaterial(ctx)
			if err != nil {
				return err
			}
			worker.folder, worker.service = assign.WorkingFolder, textOrEmpty(assign.ServiceKey)
			if seen[worker.service] {
				continue
			}
			if err := ws.checkService(ctx, worker, availability); err != nil {
				return err
			}
			seen[worker.service] = true
			remaining--
		}
		if remaining == prior {
			return fmt.Errorf("no assignment advanced, %d service checks are still owed", remaining)
		}
	}
	return nil
}
