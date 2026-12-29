// This file drives StartBuild through the production Git and generation owners.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/goadesign/highbay/internal/shquote"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// buildProbeDesign imports a real generator dependency. Without its go.sum,
// the module-loading owner returns an authored failure before publication.
const buildProbeDesign = `package design

import . "goa.design/goa/v3/dsl"

var _ = Service("shop", func() {
	Method("read", func() { Result(String) })
})
`

var (
	// reviewEval is a minimal test module used by the production build-start tests.
	reviewEval = map[string]string{
		"go.mod":           "module example.com/shop/eval\n\ngo 1.27.3\n",
		"design/design.go": "package design\n",
	}

	// cachedProductionBuildProjects memoizes initialized Git repositories by subdir and eval files.
	cachedProductionBuildProjects sync.Map
)

// TestStartBuildUsesTheProductionCopy checks the real production copies for
// a system at the Git root or nested inside it. Reading the tester's copy
// reports its missing go.sum without changing the original repository.
func TestStartBuildUsesTheProductionCopy(t *testing.T) {
	t.Parallel()
	for _, subdir := range []string{".", "apps/shop"} {
		t.Run(subdir, func(t *testing.T) {
			repo, project, cp, card := studioProjectWithoutEvaluatorSums(t, subdir, studioOwner)
			ready, err := addSingleAgreement(cp, asCaller(studioOwner, CallerUser), &genhighbay.BuildAgreement{
				ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			})
			require.NoError(t, err)
			assert.Equal(t, genhighbay.WrittenTestProgressKindAssigned, ready.Build.TestWriter.Tests.Kind())
			saved := mustOpenBuildFile(t, cp)
			g0 := saved.BaseCommits[0]
			builder := filepath.Join(project, testwriter.BuilderSlotRole(0).Folder, subdir)
			tester := filepath.Join(project, testwriter.TestsRole.Folder, subdir)
			for folder, branch := range map[string]string{
				builder: testwriter.SliceBranch(saved.Number, "alpha"),
				tester:  testwriter.TestsRole.Branch(saved.Number),
			} {
				assert.Equal(t, g0, productionBuildGit(t, folder, "rev-parse", "HEAD"))
				assert.Equal(t, branch, productionBuildGit(t, folder, "symbolic-ref", "--short", "HEAD"))
			}
			assignment, err := getTestWriterMaterial(cp, asCaller(studioOwner, CallerTestWriter))
			require.NoError(t, err)
			finding, ok := assignment.Progress.Tests.AsNeedsChanges()
			require.True(t, ok)
			assert.Equal(t, 1, finding.FindingCount)
			require.Len(t, assignment.Findings, 1)
			assert.Contains(t, assignment.Findings[0], "go.sum")
			assert.True(t, strings.HasSuffix(assignment.Findings[0], "Correct the problem in the test module, then report_tests_finished."))
			assert.Equal(t, tester, assignment.WorkingFolder)
			assert.Empty(t, productionBuildGit(t, repo, "status", "--porcelain", "--untracked-files=all"))
		})
	}
}

// TestStartBuildPreSaveInspectRefusals verifies that a file occupying either
// worker's folder refuses a start before saving or making a copy.
func TestStartBuildPreSaveInspectRefusals(t *testing.T) {
	t.Parallel()
	for _, role := range []testwriter.Role{testwriter.BuilderSlotRole(0), testwriter.TestsRole} {
		t.Run(role.Folder, func(t *testing.T) {
			repo, team, cp := newStudioBuildHarness(t)
			card := confirmTwoServiceBuild(t, cp, repo, "chg")
			path := filepath.Join(repo, role.Folder)
			require.NoError(t, os.WriteFile(path, []byte("occupied"), 0o600))

			_, err := addSingleAgreement(cp, asCaller(studioOwner, CallerUser), &genhighbay.BuildAgreement{
				ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			})
			assertRefused(t, err, "copy_folder_in_use")
			assert.ErrorContains(t, err, shquote.Quote(path)+" is not a folder")
			assert.ErrorContains(t, err, "move it out of the project, then try again")
			assertNoBuildSaved(t, cp, card.ChangeID)
			assert.Nil(t, team.lastRegisteredFolders())
			assert.Empty(t, productionBuildGit(t, repo, "for-each-ref", "refs/heads/highbay/"))
			assert.Equal(t, 1, strings.Count(productionBuildGit(t, repo, "worktree", "list", "--porcelain"), "worktree "))
		})
	}
}

// TestFirstUseBuildStartsFromCheckedCode admits a new build in first use only
// at its save, from the commit and module folder whose first-use checks pass
// then. Each refusal names where the person takes the next step and leaves no
// build, worker or branch behind.
func TestFirstUseBuildStartsFromCheckedCode(t *testing.T) {
	t.Parallel()
	type afterReadKey struct{}
	const model = "diagram/model/model.go"
	const story = "design/stories/flows.go"
	projectDesign := studioTwoServiceFiles()
	projectDesign[model] = studioModelWithContext(t, projectDesign[model])
	draftDesign := maps.Clone(projectDesign)
	draftDesign[story] = strings.Replace(projectDesign[story], "Alpha recorded item", "Alpha reports the saved ping", 1)
	goMod, goSum := studioManifests(t)
	commitProjectDesign := func(t *testing.T, repo string) {
		t.Helper()
		writeWorkspaceFiles(t, repo, projectDesign)
		productionBuildGit(t, repo, "add", "--", "design", "diagram", "docs", "services")
		productionBuildGit(t, repo, "commit", "-m", "Commit the existing project design")
	}
	// Evaluate the same authored draft and resolve its service locations once.
	// Each case still opens its own checkout and reads its own committed baseline.
	seedRepo, _, seed := newStudioBuildHarness(t)
	commitProjectDesign(t, seedRepo)
	seedCommit := productionBuildGit(t, seedRepo, "rev-parse", "HEAD")
	evaluated, plan, err := seed.evaluateSystemPackagePlanAt(t.Context(), seedRepo, "", seedCommit, "",
		designeval.SystemSnapshot{Authored: draftDesign, Manifests: map[string]string{"go.mod": goMod, "go.sum": goSum}},
	)
	require.NoError(t, err)
	require.NoError(t, seed.resolveProposalServices(t.Context(), seedRepo, "", seedCommit, "design", evaluated))
	require.Equal(t, designeval.OutcomeSucceeded, evaluated.Outcome)
	require.Nil(t, plan.Failure)
	draftDesign["go.sum"] = goSum
	// savePassed saves passing first-use checks for target, with scan as the
	// service-import outcome and findings as the imports it found.
	savePassed := func(
		t *testing.T, cp *ControlPlane, target adoptionTarget, scan importScanOutcome,
		findings []importguard.SourceFinding,
	) {
		t.Helper()
		opID := newOperationID()
		dir := filepath.Join(cp.checkWorkDir, opID)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		require.NoError(t, (serviceImportScan{Outcome: scan, Findings: findings}).save(openTestEvidenceRoot(t, dir)))
		review, err := serviceImportSummary(findings)
		require.NoError(t, err)
		cp.mu.Lock()
		defer cp.mu.Unlock()
		require.NoError(t, cp.cards.saveAdoption(savedAdoption{
			Baseline: &genhighbay.BaselineCheck{
				OpID: opID, Commit: target.Commit, ModulePath: target.Module, State: "passed",
			},
			BaselineTarget: target, ImportScan: scan, ServiceImports: review,
			Dependencies: &adoptionDependencies{
				Target: target, Policy: cp.moduleFloorPolicy, OpID: newOperationID(), State: "passed",
			},
		}))
	}
	for _, tc := range []struct {
		name string
		// scan is the import outcome of the checks saved for the new commit,
		// or "" when Highbay has not checked it, and findings the imports
		// that check found.
		scan     importScanOutcome
		findings []importguard.SourceFinding
		// unreadableHistory gives the fresh Build no evidence of a landing.
		unreadableHistory bool
		// beforeCommit changes the project tree after Agreement.
		beforeCommit func(t *testing.T, repo string)
		// afterRead changes the project once the start has read its checks.
		afterRead func(t *testing.T, repo string)
		// beforeSave changes the project after the start read its base,
		// before the build's save.
		beforeSave func(t *testing.T, cp *ControlPlane, repo string)
		refusal    string
		message    string
		// step and page are Discover's step and the change page's action.
		step string
		page string
	}{
		{
			name: "unchecked commit", refusal: "unprocessable", message: firstUseBuildInDiscover,
			step: "run_baseline",
		},
		{
			name: "unreadable history and unchecked commit", unreadableHistory: true,
			refusal: "unprocessable", message: firstUseBuildInDiscover, step: "run_baseline",
		},
		{
			name: "import check due", scan: needsDesignInventory, refusal: "unprocessable",
			message: firstUseBuildChecksOnTheChange, step: "prepare_service_imports", page: "start",
		},
		{
			name: "imports to review", scan: importsChecked,
			findings: []importguard.SourceFinding{{
				SourceIssue: importguard.SourceIssue{
					Rule: importguard.RuleOtherService, Service: "alpha", File: "services/alpha/alpha.go",
				},
				Message: "imports another service's package",
			}},
			refusal: "unprocessable", message: firstUseBuildImportsOnTheChange,
			step: "review_service_imports", page: "start",
		},
		{
			name: "check failed before the save", scan: importsChecked,
			beforeSave: func(t *testing.T, cp *ControlPlane, _ string) {
				cp.mu.Lock()
				defer cp.mu.Unlock()
				saved, err := cp.cards.loadAdoption()
				require.NoError(t, err)
				saved.Dependencies.OpID, saved.Dependencies.State = newOperationID(), "failed"
				saved.Dependencies.Message = "go mod download failed"
				require.NoError(t, cp.cards.saveAdoption(saved))
			},
			refusal: "unprocessable", message: firstUseBuildChecksOnTheChange,
			step: "retry_design_dependencies", page: "start",
		},
		{
			name: "project module changed after Agreement", scan: importsChecked,
			beforeCommit: func(t *testing.T, repo string) {
				mod, err := os.ReadFile(filepath.Join(repo, "go.mod"))
				require.NoError(t, err)
				writeWorkspaceFiles(t, repo, map[string]string{
					"go.mod": string(mod) + "\nexclude example.com/unused v1.0.0\n",
				})
				productionBuildGit(t, repo, "add", "--", "go.mod")
			},
			refusal: "design_changed_outside", message: "go.mod",
		},
		{
			name: "commit after the reading", scan: importsChecked,
			afterRead: func(t *testing.T, repo string) {
				productionBuildGit(t, repo, "commit", "--allow-empty", "-m", "Commit after the reading")
			},
			refusal: "conflict", message: "The project checkout changed.", step: "run_baseline",
		},
		{
			name: "folder replaced at the same commit", scan: importsChecked,
			beforeSave: func(t *testing.T, _ *ControlPlane, repo string) {
				require.NoError(t, os.Rename(repo, repo+".before"))
				require.NoError(t, os.CopyFS(repo, os.DirFS(repo+".before")))
			},
			refusal: "unprocessable", message: "was replaced or removed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, team, cp := newStudioBuildHarness(t, func(opts *Options) {
				opts.ObserveWorkspace = func(ctx context.Context, dir string) (WorkspaceObservation, error) {
					view, err := ObserveLocalWorkspace(ctx, dir)
					if after, ok := ctx.Value(afterReadKey{}).(func()); ok && err == nil {
						after()
					}
					return view, err
				}
			})
			commitProjectDesign(t, repo)
			user := asCaller(studioOwner, CallerUser)
			guide := asCaller(studioOwner, CallerGuide)
			_, c0, err := cp.inspectAdoption(user)
			require.NoError(t, err)
			require.Equal(t, repoclass.ClassGoaGoldenPath, c0.Class)
			savePassed(t, cp, c0, importsChecked, nil)
			brief, err := cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
				Progress: "start", SubmissionKey: "5a4b3c2d-1e0f-4a9b-8c7d-6e5f4a3b2c1d", Commit: c0.Commit,
				Brief: "Describe the saved Alpha ping in the example.", Attachments: []*genhighbay.TeamMessageAttachment{},
			})
			require.NoError(t, err)
			cp.work.wait(checkWork)
			opened, err := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: brief.ChangeID})
			require.NoError(t, err)
			key, op := prepareStudioDraftFixture(t, cp, brief.ChangeID, string(c0.Commit),
				draftDesign, goMod, evaluated.DesignDeps, evaluated)
			op.entryDir = "design"
			op.packagePlan = plan
			card := confirmStudioDraftFixture(t, cp, key, op, genhighbay.ProposeChangePayload{
				ChangeID: brief.ChangeID, OutcomesRevision: opened.Revision, Analysis: studioCP1Analysis(),
			})
			// The project moves to C1 after the agreement.
			if tc.beforeCommit != nil {
				tc.beforeCommit(t, repo)
			}
			productionBuildGit(t, repo, "commit", "--allow-empty", "-m", "Next commit")
			_, c1, err := cp.inspectAdoption(user)
			require.NoError(t, err)
			if tc.scan != "" {
				savePassed(t, cp, c1, tc.scan, tc.findings)
			}
			if tc.unreadableHistory {
				path := filepath.Join(cp.cards.dir, openBuildRecordFile)
				require.NoError(t, os.WriteFile(path, []byte(`{} {}`), 0o600))
			}
			start := user
			if tc.afterRead != nil {
				var once sync.Once
				start = context.WithValue(user, afterReadKey{}, func() { once.Do(func() { tc.afterRead(t, repo) }) })
			}
			if tc.beforeSave != nil {
				cp.buildIdentityCheck = func(context.Context, string) error {
					tc.beforeSave(t, cp, repo)
					return nil
				}
			}

			agreement := &genhighbay.BuildAgreement{
				ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			}
			_, err = addSingleAgreement(cp, start, agreement)
			assertRefusalSays(t, err, tc.refusal, tc.message)
			assertNoBuildSaved(t, cp, card.ChangeID)
			assert.Nil(t, team.lastRegisteredFolders())
			assert.Empty(t, productionBuildGit(t, repo, "for-each-ref", "refs/heads/highbay/"))
			if tc.step != "" {
				workspace, err := cp.GetWorkspace(user)
				require.NoError(t, err)
				require.NotNil(t, workspace.Adoption)
				assert.Equal(t, tc.step, string(workspace.Adoption.NextAction), "Discover's step")
			}
			if tc.page != "" {
				saved, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: card.ChangeID})
				require.NoError(t, err)
				assert.Equal(t, tc.page, offeredActions(saved.Actions), "the change's page offers its Start")
			}
			if tc.unreadableHistory {
				savePassed(t, cp, c1, importsChecked, nil)
				retried, err := cp.AddToBuild(user, &genhighbay.AddToBuildPayload{
					Agreements: []*genhighbay.BuildAgreement{agreement},
					Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
				})
				require.NoError(t, err)
				assert.Equal(t, string(c1.Commit), retried.Target.ProjectCommit)
			}
		})
	}
}

// TestStartBuildCanceledDuringBaseGeneration cancels compilation after the
// agreement has been accepted. Build setup stops with the phase that was
// running and leaves its target available to retry, without any published refs
// or registered workers.
func TestStartBuildCanceledDuringBaseGeneration(t *testing.T) {
	for _, tc := range []struct {
		name           string
		previousDesign bool
		phase          string
	}{
		{name: "generate_base", phase: "generate base contracts and clients"},
		{
			name:           "evaluate_previous_design",
			previousDesign: true,
			phase:          "evaluate the previous design at the build base",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertBasePreparationCancellation(t, tc.previousDesign, tc.phase)
		})
	}
}

// TestBuildSetupKeepsUnconfirmedStopPrivate exercises the saved setup after
// generation returns a StopError and a second failure from releasing files.
func TestBuildSetupKeepsUnconfirmedStopPrivate(t *testing.T) {
	var opts Options
	repo, team, cp := newStudioBuildHarness(t, func(options *Options) { opts = *options })
	card := confirmTwoServiceBuild(t, cp, repo, "chg")
	var generations atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	allowReturn := sync.OnceFunc(func() { close(release) })
	defer allowReturn()
	cp.studioGenerate = func(ctx context.Context, _ designeval.ModuleSnapshot) (map[string][]byte, error) {
		if generations.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return nil, errors.Join(
			&procgroup.StopError{PGID: 4242, Err: errors.New("group 4242 remains")},
			errors.New("close retained module /private/kept-build"),
		)
	}
	owner := asCaller(studioOwner, CallerUser)
	accepted, err := cp.AddToBuild(owner, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}},
		Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	})
	require.NoError(t, err)
	receive(t, entered)
	queued, finish, err := cp.admitBuildStart(owner)
	require.NoError(t, err)
	queuedResult := make(chan error, 1)
	go func() {
		defer finish()
		queuedResult <- cp.prepareTargetTransitions(queued, team)
	}()
	allowReturn()
	require.NoError(t, receive(t, queuedResult))
	assert.EqualValues(t, 1, generations.Load(), "an already accepted preparation observes the stopped result")

	progress := mustStartedBuild(t, cp, owner, card.ChangeID).TargetProgress
	require.NotNil(t, progress)
	stopped, ok := progress.Setup.Progress.AsStopped()
	require.True(t, ok)
	assert.Equal(t, "prepare_base", stopped.Step)
	assert.Equal(t, "Highbay could not confirm that the Build setup's Go commands stopped, so it kept their files. "+
		"The person running Highbay must make sure none of them is still running before the Build setup runs again.", stopped.Reason)
	assert.Empty(t, productionBuildGit(t, repo, "for-each-ref", "refs/heads/highbay/"))
	assert.Nil(t, team.lastRegisteredFolders())

	require.NoError(t, cp.Close())
	reopened, err := newControlPlaneFixture(opts)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
	assert.Equal(t, progress, mustStartedBuild(t, reopened, owner, card.ChangeID).TargetProgress)
	reopened.studioGenerate = func(context.Context, designeval.ModuleSnapshot) (map[string][]byte, error) {
		generations.Add(1)
		return nil, errors.New("owner retry reached generation")
	}
	retried, err := reopened.FinishBuildSetup(owner, &genhighbay.FinishBuildSetupPayload{TargetID: accepted.Target.ID})
	require.NoError(t, err)
	require.NotNil(t, retried)
	afterRetry, ok := retried.Setup.Progress.AsStopped()
	require.True(t, ok)
	assert.Contains(t, afterRetry.Reason, "owner retry reached generation")
	assert.EqualValues(t, 2, generations.Load(), "only the owner's exact-target action retries generation")
}

// TestBuildSetupRecordsUnconfirmedStopDuringShutdown checks the state Close
// leaves for startup when cancellation could not stop the generator.
func TestBuildSetupRecordsUnconfirmedStopDuringShutdown(t *testing.T) {
	repo, _, cp := newStudioBuildHarness(t)
	card := confirmTwoServiceBuild(t, cp, repo, "chg")
	cp.studioGenerate = func(context.Context, designeval.ModuleSnapshot) (map[string][]byte, error) {
		cp.cancelServer()
		return nil, errors.Join(context.Canceled, &procgroup.StopError{PGID: 4242, Err: errors.New("group remains")})
	}
	_, err := cp.AddToBuild(asCaller(studioOwner, CallerUser), &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}},
		Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	})
	require.NoError(t, err)
	cp.work.wait(buildStartWork)
	setup := mustOpenBuildFile(t, cp).TargetSetup
	assert.Equal(t, "stopped", setup.State)
	assert.Contains(t, setup.Reason, "could not confirm that the Build setup's Go commands stopped")
	assert.NotContains(t, setup.Reason, "4242")
	assert.Empty(t, productionBuildGit(t, repo, "for-each-ref", "refs/heads/highbay/"))
}

// TestPreviousBuildDesignStopPreventsFallback keeps a failed evaluation that
// may still be running separate from an old design that simply cannot compile.
func TestPreviousBuildDesignStopPreventsFallback(t *testing.T) {
	stop := &procgroup.StopError{PGID: 4242, Err: errors.New("group 4242 remains")}
	for _, contextErr := range []error{nil, context.Canceled} {
		previous, err := usablePreviousBuildDesign(nil, errors.Join(errors.New("compiler failed"), stop), contextErr)
		assert.Nil(t, previous)
		assert.ErrorIs(t, err, stop)
	}
	previous, err := usablePreviousBuildDesign(nil, errors.New("old design does not compile"), nil)
	assert.Nil(t, previous)
	assert.NoError(t, err)
}

// assertBasePreparationCancellation verifies the saved failure names the phase
// canceled by the server and leaves no published work.
func assertBasePreparationCancellation(t *testing.T, previousDesign bool, expectedPhase string) {
	t.Helper()
	repo, team, cp := newStudioBuildHarness(t)
	if previousDesign {
		const previous = "design/previous.go"
		writeWorkspaceFiles(t, repo, map[string]string{previous: "package design\n"})
		productionBuildGit(t, repo, "add", previous)
		productionBuildGit(t, repo, "commit", "-m", "Record previous design")
	}
	card := confirmTwoServiceBuild(t, cp, repo, "chg")
	bin := t.TempDir()
	reached := filepath.Join(bin, "compiler-started")
	script := "#!/bin/sh\n: > " + shquote.Quote(reached) + "\nexec sleep 60\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	phase := make(chan context.CancelFunc, 4)
	cp.buildStartWithTimeout = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		work, cancel := context.WithCancel(ctx)
		phase <- cancel
		return work, cancel
	}
	started, err := cp.AddToBuild(asCaller(studioOwner, CallerUser), &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		}},
		Base: genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	})
	require.NoError(t, err)
	require.Equal(t, genhighbay.BuildSetupStateKindPreparing, started.Setup.Progress.Kind(),
		"AddToBuild must return immediately while base generation runs asynchronously")
	prep, ok := started.Setup.Progress.AsPreparing()
	require.True(t, ok)
	assert.Equal(t, "prepare_base", prep.Step)

	// First deadline belongs to startStudioBuild admission; second belongs to prepareTargetTransitions.
	admissionCancel := receive(t, phase)
	defer admissionCancel()
	prepCancel := receive(t, phase)
	defer prepCancel()
	require.Eventually(t, func() bool {
		_, err := os.Stat(reached)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond, "the compiler was reached during initial base generation")
	prepCancel()

	require.Eventually(t, func() bool {
		view, readErr := cp.GetBuild(asCaller(studioOwner, CallerUser), &genhighbay.GetBuildPayload{
			ChangeID: card.ChangeID,
		})
		if readErr != nil {
			return false
		}
		build, startedOK := view.Build.AsStarted()
		if !startedOK || build.TargetProgress == nil ||
			build.TargetProgress.Setup.Progress.Kind() != genhighbay.BuildSetupStateKindStopped {
			return false
		}
		stopped, stoppedOK := build.TargetProgress.Setup.Progress.AsStopped()
		if !stoppedOK {
			return false
		}
		assert.Equal(t, "prepare_base", stopped.Step)
		assert.Contains(t, stopped.Reason, expectedPhase)
		if previousDesign {
			assert.Contains(t, stopped.Reason, context.Canceled.Error())
		}
		return true
	}, 10*time.Second, 20*time.Millisecond, "canceled initial preparation must transition setup to stopped at prepare_base")
	assert.Empty(t, productionBuildGit(t, repo, "for-each-ref", "refs/heads/highbay/"))
	assert.Nil(t, team.lastRegisteredFolders())
}

// studioProjectWithoutEvaluatorSums provides the agreed system and a test
// module that cannot prepare or check until its author adds go.sum.
func studioProjectWithoutEvaluatorSums(t *testing.T, subdir, owner string) (
	string, string, *ControlPlane, *genhighbay.ChangeCard,
) {
	t.Helper()
	files, system, deps, goMod := studioTwoServiceDesign(t)
	eval := map[string]string{
		"go.mod":           "module example.com/studiobuild/eval\n\ngo 1.27.3\n\nreplace example.com/studiobuild => ..\n",
		"design/design.go": "package design\n",
	}
	repo, project := productionBuildProject(t, subdir, eval)
	writeWorkspaceFiles(t, project, map[string]string{"go.mod": goMod, "go.sum": studioBuildSeed.goSum})
	productionBuildGit(t, project, "add", "go.mod", "go.sum")
	productionBuildGit(t, repo, "commit", "--quiet", "-m", "Pin the system module")
	cp := newControlPlane(t, Options{
		WorkspaceDir: project, Team: &TeamBinding{Owner: owner, Service: &teamServiceFixture{}},
	})
	base := productionBuildGit(t, repo, "rev-parse", "HEAD")
	card := confirmStudioChange(t, cp, "chg", base, files, goMod, deps, system)
	return repo, project, cp, card
}

// productionBuildProject creates and commits only trusted fixture files, with
// explicit local identity and no hooks/signing, for the real production owners.
func productionBuildProject(
	t *testing.T, subdir string, eval map[string]string,
) (string, string) {
	t.Helper()
	h := sha256.New()
	h.Write([]byte(subdir))
	h.Write([]byte{0})
	for _, k := range slices.Sorted(maps.Keys(eval)) {
		h.Write([]byte(k))
		h.Write([]byte{0})
		h.Write([]byte(eval[k]))
		h.Write([]byte{0})
	}
	key := hex.EncodeToString(h.Sum(nil))
	actual, _ := cachedProductionBuildProjects.LoadOrStore(key, &cachedFixtureTree{})
	entry := actual.(*cachedFixtureTree)
	entry.once.Do(func() {
		entry.owner = t.Name()
		seedRepo, err := os.MkdirTemp("", "highbay-prod-build-fixture-*")
		if err != nil {
			entry.err = err
			return
		}
		defer os.RemoveAll(seedRepo)
		seedProject := filepath.Join(seedRepo, subdir)
		files := map[string]string{"go.mod": "module example.com/shop\n\ngo 1.27.3\n"}
		for name, content := range eval {
			files["eval/"+name] = content
		}
		for rel, content := range files {
			target := filepath.Join(seedProject, rel)
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				entry.err = err
				return
			}
			if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
				entry.err = err
				return
			}
		}
		if err := initCommittedFixtureGit(seedRepo); err != nil {
			entry.err = err
			return
		}
		entry.entries, entry.err = snapshotFixtureTree(seedRepo)
		entry.ready = entry.err == nil
	})
	require.NoError(t, entry.err)
	require.Truef(t, entry.ready, "production build fixture setup failed in %s", entry.owner)
	repo := realTempDir(t)
	require.NoError(t, materializeFixtureTree(repo, entry.entries))
	return repo, filepath.Join(repo, subdir)
}

// productionBuildGit reads the real owner's Git postconditions without shell
// interpretation. It starts no authored program and receives no standard input.
func productionBuildGit(t *testing.T, repo string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(
		t.Context(),
		"git",
		append([]string{
			"-C", repo,
			"-c", "user.name=Highbay Test",
			"-c", "user.email=test@example.com",
			"-c", "commit.gpgsign=false",
			"-c", "maintenance.auto=false",
			"-c", "gc.auto=0",
		}, args...)...,
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

// waitForGitRef waits for an asynchronously synthesized branch ref to appear
// and returns its commit hash. Build start launches base synthesis in the
// background, so a test that reads the base ref right after starting a build
// must wait for the ref instead of assuming synthesis has already finished.
func waitForGitRef(t *testing.T, repo string, ref string) string {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		cmd := exec.CommandContext(t.Context(), "git", "-C", repo, "rev-parse", ref)
		out, err := cmd.CombinedOutput()
		if err == nil {
			return strings.TrimSpace(string(out))
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for git ref %s in %s: %v: %s", ref, repo, err, out)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// reviewProject makes a production project and control plane for assignment and report tests.
func reviewProject(t *testing.T, opts Options) (string, string, *ControlPlane) {
	t.Helper()
	repo, project := productionBuildProject(t, ".", reviewEval)
	opts.WorkspaceDir = project
	opts.Team = &TeamBinding{Owner: "alice@example.com", Service: &teamServiceFixture{}}
	cp := newControlPlane(t, opts)
	return repo, project, cp
}
