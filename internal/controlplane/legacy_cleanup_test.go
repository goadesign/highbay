package controlplane

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/server"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLegacyCleanupDiscardRetainsDetachedWorktree checks that discard saves
// the retained path and that only the original folder can settle the cleanup.
func TestLegacyCleanupDiscardRetainsDetachedWorktree(t *testing.T) {
	t.Run("with feature", func(t *testing.T) { checkDiscardedCleanup(t, true, true) })
	t.Run("standalone", func(t *testing.T) { checkDiscardedCleanup(t, false, true) })
}

// TestDiscardedCleanupRemainsReviewableAfterSkip checks the owner's later
// settlement is kept when they try to reopen the original cleanup.
func TestDiscardedCleanupRemainsReviewableAfterSkip(t *testing.T) {
	checkDiscardedCleanup(t, false, false)
}

// checkDiscardedCleanup uses real linked worktrees for both owners of the
// cleanup authorization.
func checkDiscardedCleanup(t *testing.T, withFeature, replaceCheckout bool) {
	t.Helper()
	parent := realTempDir(t)
	repo := filepath.Join(parent, "checkout")
	original := filepath.Join(parent, "original")
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": "module example.com/service\n", "service.go": "package service\n"})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "--", "go.mod", "service.go")
	adoptionTestGit(t, repo, "commit", "-m", "Migrated service")
	fixture := &teamServiceFixture{}
	runs, reports := realTempDir(t), realTempDir(t)
	opts := Options{
		WorkspaceDir: repo, CardsDir: t.TempDir(), RunsDir: runs, ObserveWorkspace: ObserveLocalWorkspace,
		Team: &TeamBinding{Owner: "owner", Service: fixture},
	}
	cp := newControlPlane(t, opts)
	user := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
	_, target, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	cleanup := &legacyCleanupRecord{ID: genhighbay.LegacyCleanupID(newOperationID()), Base: target.Commit, State: "setup_failed"}
	acceptedAt := time.Now().UTC()
	binding := &repositoryMigration{
		Repo: repo, Ref: "refs/heads/main", Target: target, Notice: "sent", Cleanup: cleanup,
	}
	migrationID := "standalone-migration"
	const featureID = "feature"
	if withFeature {
		feature := briefRecord{
			ChangeID: featureID, Owner: cp.team.Owner, SubmissionKey: featureID, Brief: "Add a report.",
			Attachments: []briefAttachment{}, SubmittedAt: acceptedAt,
			Delivery: queuedRepositoryDelivery(target.Commit, genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."})),
		}
		feature.Delivery.Strategy = new(genhighbay.RepositoryStrategy("migrate_first"))
		feature.Delivery.Migration = binding
		migrationID = migrationChangeID(feature)
		require.NoError(t, cp.cards.saveBrief(feature, nil))
	} else {
		require.NoError(t, cp.cards.saveStandaloneMigration(standaloneMigration{
			ChangeID: migrationID, Owner: cp.team.Owner, Migration: *binding,
		}, true))
	}
	require.NoError(t, cp.cards.saveBrief(briefRecord{
		ChangeID: migrationID, Owner: cp.team.Owner, SubmissionKey: migrationID, Brief: "Migrate the service.",
		Attachments: []briefAttachment{}, SubmittedAt: acceptedAt,
	}, nil))
	targetID := strings.Repeat("a", 32)
	revision := strings.Repeat("b", 64)
	run := verifyrun.Request{
		RunID: verifyrun.NewRunID(), Owner: cp.team.Owner, ChangeID: migrationID, AcceptedAt: acceptedAt,
		Plan: verify.Plan{
			Tests: verify.TestsEvaluator, CandidateRepo: repo, CandidateCommit: string(target.Commit), CandidateModule: ".",
			Binaries: map[string]string{"api": "./cmd/api"}, RequestRevision: revision,
			SuiteRepo: repo, SuiteCommit: string(target.Commit), SuiteModule: ".", SuiteCommand: "./eval/cmd/check",
			ReportDir: reports,
		},
		StoryContext: verifyrun.StoryContext{
			State: verifyrun.StoryRecorded, BuildNumber: 1, BuildStartedAt: acceptedAt, TargetID: targetID,
			BaseGeneration: new(0),
			Agreements:     []verifyrun.AgreementEvidence{{ChangeID: migrationID, RequestRevision: revision, Summary: "Migrate the service."}},
		},
	}
	run.Plan.WorkDir = filepath.Join(runs, run.RunID, "work")
	writePassedCleanupStory(t, run, runs, reports)
	require.NoError(t, cp.cards.saveProjectBuilds(projectBuilds{Finished: []finishedBuild{{
		Number: 1, ChangeID: migrationID, StartedAt: acceptedAt,
		Targets: []buildTarget{{ID: targetID, ProjectCommit: string(target.Commit), DesignCommit: string(target.Commit),
			Agreements: []buildAgreement{{ChangeID: migrationID, RequestRevision: revision}}, Cause: buildTargetAgreement}},
		Merge: &buildMerge{
			TargetID: targetID, RunID: run.RunID,
			Landing: &genhighbay.BranchCommit{Branch: "main", HeadCommit: string(target.Commit)},
		},
	}}}))
	checkout := cleanup.checkout(cp.cards.dir, *binding)
	require.NoError(t, checkout.create(user, string(target.Commit)))
	notes := filepath.Join(checkout.Directory, "worker-notes.txt")
	require.NoError(t, os.WriteFile(notes, []byte("cleanup notes"), 0o600))
	if !replaceCheckout {
		_, err := cp.DiscardLegacyCleanup(user, &genhighbay.DiscardLegacyCleanupPayload{CleanupID: cleanup.ID})
		require.NoError(t, err)
		view, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		require.Len(t, view.DiscardedRepairs, 1)
		kept := view.DiscardedRepairs[0]
		assert.True(t, kept.CopyAvailable)
		assert.Nil(t, kept.ReopenBlocker)
		_, err = cp.SkipLegacyCleanup(user, &genhighbay.SkipLegacyCleanupPayload{MigrationChangeID: migrationID})
		require.NoError(t, err)
		view, err = cp.GetWorkspace(user)
		require.NoError(t, err)
		require.Len(t, view.DiscardedRepairs, 1)
		assert.True(t, view.DiscardedRepairs[0].CopyAvailable)
		require.NotNil(t, view.DiscardedRepairs[0].ReopenBlocker)
		assert.Contains(t, *view.DiscardedRepairs[0].ReopenBlocker, "skipped")
		err = cp.ReopenDiscardedRepair(user, &genhighbay.ReopenDiscardedRepairPayload{ID: kept.ID, RetentionID: kept.RetentionID})
		assertServiceError(t, err, "conflict")
		assert.FileExists(t, notes)
		preview, err := cp.PreviewDiscardedRepairDeletion(user, &genhighbay.PreviewDiscardedRepairDeletionPayload{
			ID: kept.ID, RetentionID: kept.RetentionID,
		})
		require.NoError(t, err)
		require.NoError(t, cp.DeleteDiscardedRepair(user, &genhighbay.DeleteDiscardedRepairPayload{
			ID: kept.ID, RetentionID: kept.RetentionID, Version: preview.Version,
		}))
		assert.NoFileExists(t, notes)
		settled, err := cp.loadMigrationAuthorization(migrationID)
		require.NoError(t, err)
		require.NotNil(t, settled.binding.Cleanup)
		assert.Equal(t, "skipped", settled.binding.Cleanup.State)
		return
	}
	require.NoError(t, os.Rename(repo, original))
	adoptionTestGit(t, parent, "clone", "--quiet", "--no-local", "--", original, repo)
	require.Error(t, checkout.inspect(user))

	request := &genhighbay.DiscardLegacyCleanupPayload{CleanupID: cleanup.ID}
	result, err := cp.DiscardLegacyCleanup(user, request)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.LegacyCleanupState("discarded"), result.State)
	require.NotNil(t, result.Message)
	assert.Contains(t, *result.Message, checkout.Directory)
	assert.FileExists(t, notes)
	assert.Equal(t, string(target.Commit), adoptionTestGit(t, original, "rev-parse", "refs/heads/"+checkout.Branch))
	assert.Empty(t, adoptionTestGit(t, repo, "branch", "--list", checkout.Branch))

	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Migration)
	require.NotNil(t, view.Migration.Cleanup)
	assert.Equal(t, result.CleanupID, view.Migration.Cleanup.CleanupID)
	assert.Equal(t, result.State, view.Migration.Cleanup.State)
	assert.Equal(t, result.Message, view.Migration.Cleanup.Message)
	assert.Equal(t, "original_folder_required", view.Migration.State)
	assert.Equal(t, adoptionTestGit(t, repo, "branch", "--show-current"), view.Migration.TargetBranch)
	assert.Equal(t, adoptionTestGit(t, repo, "rev-parse", "HEAD"), string(view.Migration.CheckoutCommit))
	if withFeature {
		assertMigrationBriefAction(t, cp, user, featureID, "none")
	}
	skip := &genhighbay.SkipLegacyCleanupPayload{MigrationChangeID: migrationID}
	_, err = cp.SkipLegacyCleanup(user, skip)
	require.ErrorIs(t, err, ErrWorkspaceReplaced)
	require.ErrorContains(t, err, "Restore the original project folder")

	require.NoError(t, cp.Close())
	replacement := filepath.Join(parent, "replacement")
	require.NoError(t, os.Rename(repo, replacement))
	require.NoError(t, os.Rename(original, repo))
	cp = newControlPlane(t, opts)
	view, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Migration)
	require.NotNil(t, view.Migration.Cleanup)
	assert.Equal(t, "cleanup", view.Migration.State)
	assert.Equal(t, result.Message, view.Migration.Cleanup.Message)
	settled, err := cp.SkipLegacyCleanup(user, skip)
	require.NoError(t, err)
	assert.Equal(t, "ready", settled.State)
	if !withFeature {
		assert.Nil(t, settled.FeatureChangeID)
		assert.Nil(t, settled.FeatureCommit)
		require.NoError(t, cp.Close())
		cp = newControlPlane(t, opts)
		view, err = cp.GetWorkspace(user)
		require.NoError(t, err)
		assert.Nil(t, view.Migration, "the completed standalone migration releases its hold")
		replayed, err := cp.SkipLegacyCleanup(user, skip)
		require.NoError(t, err)
		assert.Equal(t, settled, replayed)
		return
	}
	assert.Equal(t, new(featureID), settled.FeatureChangeID)
	assert.Equal(t, &target.Commit, settled.FeatureCommit)
	assertMigrationBriefAction(t, cp, user, featureID, "start")

	require.NoError(t, cp.Close())
	require.NoError(t, os.Rename(repo, original))
	require.NoError(t, os.Rename(replacement, repo))
	cp = newControlPlane(t, opts)
	view, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Migration)
	assert.Equal(t, "original_folder_required", view.Migration.State)
	assert.Equal(t, settled.FeatureCommit, view.Migration.FeatureCommit)
	if withFeature {
		assertMigrationBriefAction(t, cp, user, featureID, "none")
	}
}

// TestLegacyCleanupRequiresTheMigrationStory follows a verified landing through
// the real isolated Git operations and run store. Only the check engines are faked.
func TestLegacyCleanupRequiresTheMigrationStory(t *testing.T) {
	t.Parallel()

	daemon := newFakeCheckGo(t)

	daemon.setOnRun(func(container *checkGoCommand) (string, string, int) {
		if container.Args[0] == "test" {
			return "{\"Action\":\"pass\",\"Package\":\"example.com/migration\"}\n", "", 0
		}
		return "", "", 0
	})
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod":          "module example.com/migration\n\ngo 1.27\n",
		"cmd/old/main.go": "package main\nfunc main() {}\n",
		"tools/go.mod":    "module example.com/tools\n\ngo 1.27\n",
		"tools/old.go":    "package tools\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "--", "go.mod", "cmd/old/main.go", "tools/go.mod", "tools/old.go")
	adoptionTestGit(t, repo, "commit", "-m", "Original command")
	initial := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	writeWorkspaceFiles(t, repo, map[string]string{
		"design/design.go":              "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = API(\"migration\", func() {})\n",
		"services/api/design/design.go": "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = Service(\"api\", func() {})\n",
		"services/api/cmd/api/main.go":  "package main\nimport \"net/http\"\nfunc main() { http.ListenAndServe(\":8080\", nil) }\n",
	})
	adoptionTestGit(t, repo, "add", "--", "design/design.go", "services/api/design/design.go", "services/api/cmd/api/main.go")
	adoptionTestGit(t, repo, "commit", "-m", "Migrated service")
	migrated := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))

	fixture := &teamServiceFixture{}
	team := &TeamBinding{Owner: "owner", Service: fixture}
	runs, reports := realTempDir(t), realTempDir(t)
	cfg := &VerificationConfig{
		RunsDir: runs, Timeout: time.Minute, Command: []string{"/bin/sh", "-c", "exit 0", "fixture"},
		Plan: verify.Plan{CandidateRepo: repo, CandidateModule: ".", Binaries: map[string]string{"api": "./services/api/cmd/api"},
			SuiteRepo: repo, SuiteCommit: string(migrated), SuiteModule: ".", SuiteCommand: "./eval/cmd/check", ReportDir: reports},
	}
	startCheck := daemon.checkHelper(t)
	var holdNext atomic.Bool
	opts := Options{
		WorkspaceDir: repo, CardsDir: t.TempDir(), Team: team, Verification: cfg,
		CheckTimeout: time.Minute,
		CheckHelper: func() *exec.Cmd {
			cmd := startCheck()
			if holdNext.Swap(false) {
				cmd.Env = append(cmd.Env, checkHelperScratchFaultEnv+"="+checkScratchFaultReceiptRemoved)
			}
			return cmd
		},
	}
	cp := newControlPlane(t, opts)
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	service := genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "cmd/old"})
	feature := briefRecord{
		ChangeID: "feature", Owner: team.Owner, SubmissionKey: "feature", Brief: "Add a report.",
		Attachments: []briefAttachment{}, SubmittedAt: time.Now().UTC(),
		Delivery: queuedRepositoryDelivery(initial, service),
	}
	feature.Delivery.Strategy = new(genhighbay.RepositoryStrategy("migrate_first"))
	feature.Delivery.Migration = &repositoryMigration{
		Repo: repo, Ref: "refs/heads/main", Notice: "sent",
		Target: adoptionTarget{Directory: repo, Device: cp.boundWorkspaceDev, Inode: cp.boundWorkspaceIno,
			Class: repoclass.ClassGo, Module: "example.com/migration", Commit: initial},
	}
	migrationID := migrationChangeID(feature)
	scope := briefRecord{
		ChangeID: migrationID, Owner: team.Owner, SubmissionKey: migrationID, Brief: "Preserve the old command's behavior.",
		Attachments: []briefAttachment{}, SubmittedAt: time.Now().UTC(),
	}
	targetID := strings.Repeat("a", 32)
	revision := strings.Repeat("f", 64)
	otherRevision := strings.Repeat("e", 64)
	startedAt := time.Now().UTC()
	original := verifyrun.Request{
		RunID: verifyrun.NewRunID(), Owner: team.Owner, ChangeID: "another-agreement", AcceptedAt: startedAt, Plan: cfg.Plan,
		StoryContext: verifyrun.StoryContext{
			State: verifyrun.StoryRecorded, BuildNumber: 1, BuildStartedAt: startedAt,
			TargetID: targetID, BaseGeneration: new(0),
			Agreements: []verifyrun.AgreementEvidence{
				{ChangeID: "another-agreement", RequestRevision: otherRevision, Summary: "A separate agreement"},
				{ChangeID: migrationID, RequestRevision: revision, Summary: "Migrate service"},
			},
		},
	}
	original.Plan.Tests, original.Plan.CandidateCommit, original.Plan.RequestRevision = verify.TestsEvaluator, string(migrated), otherRevision
	original.Plan.WorkDir = filepath.Join(runs, original.RunID, "work")
	writePassedCleanupStory(t, original, runs, reports)
	builds := projectBuilds{Finished: []finishedBuild{{
		Number: 1, ChangeID: "another-agreement", StartedAt: startedAt,
		Targets: []buildTarget{{ID: targetID, ProjectCommit: string(initial), DesignCommit: string(migrated),
			Agreements: []buildAgreement{
				{ChangeID: "another-agreement", RequestRevision: otherRevision},
				{ChangeID: migrationID, RequestRevision: revision},
			}, Cause: buildTargetAgreement}},
		Merge: &buildMerge{TargetID: targetID, RunID: original.RunID, Landing: &genhighbay.BranchCommit{
			Branch: "main", HeadCommit: string(migrated),
		}},
	}}}
	cp.mu.Lock()
	featureErr := cp.cards.saveBrief(feature, nil)
	scopeErr := cp.cards.saveBrief(scope, nil)
	buildErr := cp.cards.saveProjectBuilds(builds)
	cp.mu.Unlock()
	require.NoError(t, featureErr)
	require.NoError(t, scopeErr)
	require.NoError(t, buildErr)

	skip := &genhighbay.SkipLegacyCleanupPayload{MigrationChangeID: migrationID}
	start := &genhighbay.StartLegacyCleanupPayload{MigrationChangeID: migrationID}
	adoptionTestGit(t, repo, "switch", "-c", "different-branch")
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Migration)
	assert.Equal(t, "checkout_changed", workspace.Migration.State)
	assert.Equal(t, "main", workspace.Migration.TargetBranch)
	assert.Equal(t, &migrated, workspace.Migration.MigrationCommit)
	assert.Equal(t, migrated, workspace.Migration.CheckoutCommit)
	_, err = cp.StartLegacyCleanup(user, start)
	require.ErrorIs(t, err, errMigrationCheckoutMoved)
	_, err = cp.SkipLegacyCleanup(user, skip)
	require.ErrorIs(t, err, errMigrationCheckoutMoved)
	adoptionTestGit(t, repo, "switch", "main")

	// Local Git rules can block the cleanup checkout after a migration lands.
	const localAttributes = ".git/info/attributes"
	writeWorkspaceFiles(t, repo, map[string]string{localAttributes: "# Local checkout rules\n"})
	started, err := cp.StartLegacyCleanup(user, start)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Migration)
	require.NotNil(t, workspace.Migration.Cleanup)
	assert.Equal(t, started.CleanupID, workspace.Migration.Cleanup.CleanupID)
	assert.Equal(t, genhighbay.LegacyCleanupState("setup_failed"), workspace.Migration.Cleanup.State)
	assert.Equal(t, genhighbay.RepairWorkerAction("retry"), workspace.Migration.Cleanup.WorkerAction)
	assert.Equal(t, new("Git attribute rules blocked the isolated checkout. Review .gitattributes and local Git attribute rules before retrying."), workspace.Migration.Cleanup.Message)
	assert.Equal(t, migrated, genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD")))

	require.NoError(t, os.Remove(filepath.Join(repo, localAttributes)))
	retried, err := cp.StartLegacyCleanup(user, start)
	require.NoError(t, err)
	assert.Equal(t, started.CleanupID, retried.CleanupID)
	cp.work.wait(checkWork)
	handle := "cleanup-" + string(started.CleanupID[:24])
	fixture.mu.Lock()
	fixture.stoppedRepositoryWorker = handle
	fixture.mu.Unlock()
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Migration)
	require.NotNil(t, workspace.Migration.Cleanup)
	assert.Equal(t, genhighbay.RepairWorkerAction("resume"), workspace.Migration.Cleanup.WorkerAction)
	resumed, err := cp.StartLegacyCleanup(user, start)
	require.NoError(t, err)
	assert.Equal(t, started.CleanupID, resumed.CleanupID)
	cp.work.wait(checkWork)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Migration)
	require.NotNil(t, workspace.Migration.Cleanup)
	assert.Equal(t, genhighbay.RepairWorkerAction("none"), workspace.Migration.Cleanup.WorkerAction)

	_, err = cp.SkipLegacyCleanup(user, skip)
	require.ErrorContains(t, err, "discard the isolated cleanup")
	worker := WithPrincipal(t.Context(), Principal{
		ID: team.Owner, Kind: CallerLegacyCleanup, CallerID: handle,
	})
	assignment, err := cp.GetLegacyCleanupAssignment(worker)
	require.NoError(t, err)
	adoptionTestGit(t, assignment.Folder, "rm", "--", "cmd/old/main.go")
	adoptionTestGit(t, assignment.Folder, "commit", "-m", "Remove the retired command")
	if checkClaimsShortScratch(t, cp.checkWorkDir) {
		holdNext.Store(true)
		checking, err := cp.CheckLegacyCleanup(worker)
		require.NoError(t, err)
		scratch := ownHeldCheckScratch(t, checking.Candidate.ModuleCheck.OpID)
		cp.work.wait(checkWork)
		require.DirExists(t, scratch)
		readHeld := func() *genhighbay.LegacyCleanupCandidate {
			t.Helper()
			view, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			held := view.Migration.Cleanup
			require.NotNil(t, held)
			assert.EqualValues(t, "working", held.State)
			require.NotNil(t, held.Message)
			assert.Contains(t, *held.Message, "could not verify removal")
			_, available := held.Approval.AsAvailable()
			assert.False(t, available)
			assigned, err := cp.GetLegacyCleanupAssignment(worker)
			require.NoError(t, err)
			assert.Equal(t, held.Candidate, assigned.Candidate)
			assert.Nil(t, assigned.Candidate.StoryRunID)
			assert.Equal(t, "not_started", assigned.Candidate.StoryState)
			check := assigned.Candidate.ModuleCheck
			assert.Equal(t, checking.Candidate.ModuleCheck.OpID, check.OpID)
			assert.Equal(t, "passed", check.State)
			require.NotNil(t, check.Message)
			assert.Contains(t, *check.Message, "Run a fresh check")
			return held.Candidate
		}
		held := readHeld()
		require.NoError(t, cp.Close())
		cp = newControlPlane(t, opts)
		cp.work.wait(checkWork)
		assert.Equal(t, held, readHeld())
	}
	_, err = cp.CheckLegacyCleanup(worker)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	checked, err := cp.GetLegacyCleanupAssignment(worker)
	require.NoError(t, err)
	require.NotNil(t, checked.Candidate.StoryRunID)
	runID := *checked.Candidate.StoryRunID
	require.NoError(t, verifyrun.Wait(runs, runID))
	replay, _, err := verifyrun.Read(runs, runID)
	require.NoError(t, err)
	assert.Equal(t, original.RunID, replay.ReplaysRunID)
	assert.Equal(t, original.StoryContext, replay.StoryContext)
	expected := original.Plan
	expected.CandidateCommit, expected.WorkDir = string(checked.Candidate.Commit), filepath.Join(runs, runID, "work")
	assert.Equal(t, expected, replay.Plan)
	latest, found, err := verifyrun.LatestTargetRequest(runs, team.Owner, targetID)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, original.RunID, latest.RunID)
	history, _, err := verifyrun.ListBuild(runs, team.Owner, original.StoryContext.BuildNumber, startedAt)
	require.NoError(t, err)
	require.Len(t, history, 1)
	assert.Equal(t, original.RunID, history[0].Request.RunID)

	cp.mu.RLock()
	readback, err := cp.loadMigrationAuthorization(migrationID)
	cp.mu.RUnlock()
	require.NoError(t, err)
	readback.binding.Cleanup.Candidate.StoryRunID = new(verifyrun.NewRunID())
	_, candidateWithoutRun := cp.legacyCleanupProof(readback)
	assert.Nil(t, candidateWithoutRun.StoryRunID)
	assert.Equal(t, "interrupted", candidateWithoutRun.StoryState)

	approval := &genhighbay.ApproveLegacyCleanupPayload{
		CleanupID: started.CleanupID, CandidateCommit: checked.Candidate.Commit,
		CheckOpID: checked.Candidate.ModuleCheck.OpID,
	}
	_, err = cp.ApproveLegacyCleanup(user, approval)
	require.ErrorContains(t, err, "passing Go module tests and migration Story verification")

	replacement := replay
	replacement.Plan.SuiteCommit = strings.Repeat("b", 40)
	writePassedCleanupStory(t, replacement, runs, reports)
	_, err = cp.ApproveLegacyCleanup(user, approval)
	require.ErrorContains(t, err, "accepted migration Story and test suite")
	writePassedCleanupStory(t, replay, runs, reports)
	getRun := &genhighbay.GetVerificationPayload{RunID: runID}
	verification, err := cp.GetVerification(user, getRun)
	require.NoError(t, err)
	assert.Equal(t, runID, verification.RunID)
	assert.Equal(t, replay.Plan.CandidateCommit, verification.CandidateCommit)
	_, err = cp.GetVerification(worker, getRun)
	require.ErrorContains(t, err, "only the project owner")
	adoptionTestGit(t, repo, "switch", "different-branch")
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Migration)
	assert.Equal(t, "checkout_changed", workspace.Migration.State)
	require.NotNil(t, workspace.Migration.Cleanup)
	assert.Equal(t, &runID, workspace.Migration.Cleanup.Candidate.StoryRunID)
	assert.True(t, workspace.Migration.Cleanup.DiffAvailable)
	selectedSource := &genhighbay.GetLegacyCleanupFileSourcePayload{
		CleanupID: started.CleanupID, CandidateCommit: checked.Candidate.Commit, Path: "cmd/old/main.go",
	}
	source, err := cp.GetLegacyCleanupFileSource(user, selectedSource)
	require.NoError(t, err)
	assert.Equal(t, workspace.Migration.Cleanup.BaseCommit, source.Commit)
	assert.Equal(t, selectedSource.Path, source.Path)
	retiredText, ok := source.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, "package main\nfunc main() {}\n", string(retiredText))
	_, err = cp.GetLegacyCleanupFileSource(worker, selectedSource)
	assert.Equal(t, "forbidden", goaErrorName(err))
	staleSource := *selectedSource
	staleSource.CandidateCommit = source.Commit
	_, err = cp.GetLegacyCleanupFileSource(user, &staleSource)
	assert.Equal(t, "conflict", goaErrorName(err))
	_, err = cp.ApproveLegacyCleanup(user, approval)
	require.ErrorIs(t, err, errMigrationCheckoutMoved)
	adoptionTestGit(t, repo, "switch", "main")

	// Missing patch evidence blocks approval even after the exact Go and
	// Story runs pass. The owner can restore it without replacing either run.
	recovery := &genhighbay.RecoverRepositoryDiffPayload{
		Review:          genhighbay.NewRepositoryReviewCleanup(started.CleanupID),
		CandidateCommit: approval.CandidateCommit, CheckOpID: approval.CheckOpID,
	}
	patchName := filepath.Join(cp.checkWorkDir, approval.CheckOpID, repositoryDiffFile)
	require.NoError(t, os.Remove(patchName))
	_, err = cp.ApproveLegacyCleanup(user, approval)
	assertServiceError(t, err, "unavailable")
	require.NoError(t, cp.RecoverRepositoryDiff(user, recovery))
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	restored := workspace.Migration.Cleanup
	assert.True(t, restored.DiffAvailable)
	assert.Equal(t, approval.CheckOpID, restored.Candidate.ModuleCheck.OpID)
	assert.Equal(t, &runID, restored.Candidate.StoryRunID)
	_, ready := restored.Approval.AsAvailable()
	assert.True(t, ready)

	// A saved review can list a separate module's file the commit never deleted.
	// The approval control and the action refuse it the same way, and the
	// candidate and its diff stay until the owner discards the cleanup.
	branchBefore := adoptionTestGit(t, repo, "rev-parse", "refs/heads/main")
	cp.mu.Lock()
	saved, err := cp.loadMigrationAuthorization(migrationID)
	require.NoError(t, err)
	checkedCandidate := *saved.binding.Cleanup.Candidate
	widened := checkedCandidate
	widened.RetiredFiles = append(slices.Clone(checkedCandidate.RetiredFiles), "tools/old.go")
	saved.binding.Cleanup.Candidate = &widened
	require.NoError(t, saved.save(cp.cards))
	cp.mu.Unlock()
	const mismatch = "the saved cleanup file list does not match the checked commit"
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	unavailable, ok := workspace.Migration.Cleanup.Approval.AsUnavailable()
	require.True(t, ok)
	assert.Contains(t, unavailable.Reason, mismatch)
	assert.Contains(t, unavailable.Reason, "discard it and start again")
	_, err = cp.ApproveLegacyCleanup(user, approval)
	require.ErrorContains(t, err, mismatch)
	diff, err := cp.GetLegacyCleanupDiff(user, &genhighbay.GetLegacyCleanupDiffPayload{CleanupID: started.CleanupID})
	require.NoError(t, err)
	assert.Equal(t, checked.Candidate.ModuleCheck.OpID, diff.CheckOpID)
	assert.Equal(t, ".", diff.ModuleDirectory, "a module at the repository root is named by a dot")
	// The page names a saved module folder exactly as Git does.
	cp.mu.Lock()
	rootDirectory := saved.binding.Target.Directory
	saved.binding.Prefix = `svc\v2`
	saved.binding.Target.Directory = filepath.Join(rootDirectory, `svc\v2`)
	require.NoError(t, saved.save(cp.cards))
	cp.mu.Unlock()
	diff, err = cp.GetLegacyCleanupDiff(user, &genhighbay.GetLegacyCleanupDiffPayload{CleanupID: started.CleanupID})
	require.NoError(t, err)
	assert.Equal(t, `svc\v2`, diff.ModuleDirectory)
	cp.mu.Lock()
	saved.binding.Prefix, saved.binding.Target.Directory = "", rootDirectory
	require.NoError(t, saved.save(cp.cards))
	cp.mu.Unlock()
	unrelated := *selectedSource
	unrelated.Path = "tools/old.go"
	_, err = cp.GetLegacyCleanupFileSource(user, &unrelated)
	assert.Equal(t, "conflict", goaErrorName(err))
	assert.Equal(t, branchBefore, adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	// A saved cleanup that lists no files cannot land either.
	cp.mu.Lock()
	empty := checkedCandidate
	empty.RetiredFiles = []string{}
	saved.binding.Cleanup.Candidate = &empty
	require.NoError(t, saved.save(cp.cards))
	cp.mu.Unlock()
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	unavailable, ok = workspace.Migration.Cleanup.Approval.AsUnavailable()
	require.True(t, ok)
	assert.Contains(t, unavailable.Reason, "lists no changed files; discard it and start again")
	_, err = cp.ApproveLegacyCleanup(user, approval)
	require.ErrorContains(t, err, "lists no changed files")
	// A repeat approval after interruption must still match the saved deletions.
	cp.mu.Lock()
	incomplete := checkedCandidate
	incomplete.RetiredFiles = []string{"other.go"}
	saved.binding.Cleanup.Candidate = &incomplete
	saved.binding.Cleanup.State = "merging"
	require.NoError(t, saved.save(cp.cards))
	cp.mu.Unlock()
	_, err = cp.ApproveLegacyCleanup(user, approval)
	require.ErrorContains(t, err, "does not match the checked commit")
	assert.Equal(t, branchBefore, adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	cp.mu.Lock()
	saved, err = cp.loadMigrationAuthorization(migrationID)
	require.NoError(t, err)
	assert.Equal(t, "verifying_story", saved.binding.Cleanup.State)
	assert.NotEmpty(t, saved.binding.Cleanup.Message, "the refused attempt's failure stays saved")
	saved.binding.Cleanup.Candidate = &checkedCandidate
	saved.binding.Cleanup.State = "merging"
	require.NoError(t, saved.save(cp.cards))
	cp.mu.Unlock()

	// A pending cleanup must not advance over an unrelated tracked edit.
	edited := filepath.Join(repo, "tools", "old.go")
	const draft = "package tools\n// Local edit\n"
	require.NoError(t, os.WriteFile(edited, []byte(draft), 0o600))
	_, err = cp.ApproveLegacyCleanup(user, approval)
	require.ErrorContains(t, err, "tools/old.go")
	assert.Equal(t, branchBefore, adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	data, err := os.ReadFile(edited)
	require.NoError(t, err)
	assert.Equal(t, draft, string(data))
	require.NoError(t, os.WriteFile(edited, []byte("package tools\n"), 0o600))

	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Nil(t, workspace.Migration.Cleanup.Message, "the old worktree error does not belong to the current review")
	adoptionTestGit(t, repo, "config", "--local", "core.hooksPath", ".githooks")
	refusal := postRepositoryApproval(t, cp, user, genhighbayhttp.ApproveLegacyCleanupHighbayPath(string(approval.CleanupID)),
		string(approval.CandidateCommit), approval.CheckOpID)
	assert.Contains(t, refusal.Message, "hooks outside this working tree")
	assert.NotContains(t, refusal.Message, "manually")
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	refused := workspace.Migration.Cleanup
	assert.EqualValues(t, "ready_for_approval", refused.State)
	assert.Equal(t, approval.CheckOpID, refused.Candidate.ModuleCheck.OpID)
	assert.Equal(t, &refusal.Message, refused.Message)
	assert.Equal(t, branchBefore, adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	adoptionTestGit(t, repo, "config", "--local", "--unset", "core.hooksPath")

	// A file Git ignores in the cleanup's working copy, such as a build log,
	// keeps the copy and its branch for the owner. The merge still lands.
	cleanupCopy := filepath.Join(cp.cards.dir, legacyCleanupFolderPrefix+string(started.CleanupID))
	cleanupBranch := "highbay/cleanup-" + string(started.CleanupID)
	adoptionTestGit(t, repo, "switch", "-c", "newer-cleanup-tip")
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Advance the migration")
	newerTip := adoptionTestGit(t, repo, "rev-parse", "HEAD")
	_, err = cp.ApproveLegacyCleanup(user, approval)
	require.ErrorContains(t, err, "Expected commit "+branchBefore)
	require.ErrorContains(t, err, "Found commit "+newerTip)
	adoptionTestGit(t, repo, "switch", "main")

	_, err = cp.DiscardLegacyCleanup(user, &genhighbay.DiscardLegacyCleanupPayload{CleanupID: approval.CleanupID})
	require.NoError(t, err)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, workspace.DiscardedRepairs, 1)
	kept := workspace.DiscardedRepairs[0]
	require.NoError(t, cp.ReopenDiscardedRepair(user, &genhighbay.ReopenDiscardedRepairPayload{ID: kept.ID, RetentionID: kept.RetentionID}))
	originalCopy := cleanupCopy + "-original"
	require.NoError(t, os.Rename(cleanupCopy, originalCopy))
	require.NoError(t, os.CopyFS(cleanupCopy, os.DirFS(originalCopy)))
	require.NoError(t, saved.binding.Cleanup.checkout(cp.cards.dir, *saved.binding).inspect(user))
	_, err = cp.ApproveLegacyCleanup(user, approval)
	require.ErrorContains(t, err, "original repair copy")
	assert.Equal(t, branchBefore, adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	require.NoError(t, os.Rename(filepath.Join(cleanupCopy, ".git"), filepath.Join(cleanupCopy, "saved-git-link")))
	discardedAgain, err := cp.DiscardLegacyCleanup(user, &genhighbay.DiscardLegacyCleanupPayload{
		CleanupID: approval.CleanupID, ReopenedFrom: &kept.RetentionID,
	})
	require.NoError(t, err)
	assert.EqualValues(t, "discarded", discardedAgain.State)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, workspace.DiscardedRepairs, 1)
	second := workspace.DiscardedRepairs[0]
	assert.False(t, second.CopyAvailable)
	assertServiceError(t, cp.ReopenDiscardedRepair(user, &genhighbay.ReopenDiscardedRepairPayload{
		ID: second.ID, RetentionID: second.RetentionID,
	}), "conflict")
	require.NoError(t, os.Rename(cleanupCopy, cleanupCopy+"-replacement"))
	require.NoError(t, os.Rename(originalCopy, cleanupCopy))
	require.NoError(t, cp.ReopenDiscardedRepair(user, &genhighbay.ReopenDiscardedRepairPayload{ID: second.ID, RetentionID: second.RetentionID}))

	exclude := filepath.Join(adoptionTestGit(t, repo, "rev-parse", "--path-format=absolute", "--git-common-dir"), "info", "exclude")
	require.NoError(t, os.WriteFile(exclude, []byte("*.log\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cleanupCopy, "build.log"), []byte("local output"), 0o600))
	merged, err := cp.ApproveLegacyCleanup(user, approval)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.LegacyCleanupState("merged"), merged.State)
	assert.Equal(t, string(approval.CandidateCommit), adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	assert.NoFileExists(t, filepath.Join(repo, "cmd/old/main.go"))
	assert.FileExists(t, filepath.Join(repo, "services/api/cmd/api/main.go"))
	assert.NotContains(t, fixture.calls, "wake:"+feature.ChangeID)
	keptIgnored := "Highbay kept this working copy and branch " + cleanupBranch + " because removing the copy " +
		"would delete files Git ignores in it. Check both for work you want to keep before you remove them.\n" +
		cleanupCopy
	assert.Equal(t, &keptIgnored, merged.Message)
	output, err := os.ReadFile(filepath.Join(cleanupCopy, "build.log"))
	require.NoError(t, err)
	assert.Equal(t, "local output", string(output))
	assert.Equal(t, string(approval.CandidateCommit), adoptionTestGit(t, repo, "rev-parse", "refs/heads/"+cleanupBranch))
	overview, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, overview.Migration)
	require.NotNil(t, overview.Migration.Cleanup)
	assert.Equal(t, &keptIgnored, overview.Migration.Cleanup.Message)
	// A record an earlier build merged can still hold the failure of an
	// attempt that later succeeded, and no kept notice. It reports nothing.
	cp.mu.Lock()
	earlierBuild, err := cp.loadMigrationAuthorization(migrationID)
	require.NoError(t, err)
	mergedRecord := *earlierBuild.binding.Cleanup
	earlierBuild.binding.Cleanup.Message = "git merge failed: exit status 128"
	earlierBuild.binding.Cleanup.KeptNotice = ""
	require.NoError(t, earlierBuild.save(cp.cards))
	cp.mu.Unlock()
	overview, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Nil(t, overview.Migration.Cleanup.Message, "a merged cleanup reports no earlier failure")
	cp.mu.Lock()
	*earlierBuild.binding.Cleanup = mergedRecord
	require.NoError(t, earlierBuild.save(cp.cards))
	cp.mu.Unlock()

	// If Git already moved, later edits cannot prevent recording that fact.
	cp.mu.Lock()
	require.NoError(t, saved.save(cp.cards))
	cp.mu.Unlock()
	require.NoError(t, os.WriteFile(edited, []byte(draft), 0o600))
	// The kept copy's branch gained a commit before the restart finished.
	require.NoError(t, os.WriteFile(filepath.Join(cleanupCopy, "later.go"), []byte("package migration\n"), 0o600))
	adoptionTestGit(t, cleanupCopy, "add", "later.go")
	adoptionTestGit(t, cleanupCopy, "commit", "-m", "Later work")
	laterTip := adoptionTestGit(t, cleanupCopy, "rev-parse", "HEAD")
	cp.reconcileLegacyCleanupWrite(saved)
	cp.mu.RLock()
	recovered, err := cp.loadMigrationAuthorization(migrationID)
	cp.mu.RUnlock()
	require.NoError(t, err)
	assert.Equal(t, "merged", recovered.binding.Cleanup.State)
	assert.Equal(t, "Highbay kept this working copy and branch "+cleanupBranch+
		" because the branch changed after the approval. Check both for work you want to keep.\n"+cleanupCopy,
		recovered.binding.Cleanup.KeptNotice)
	assert.Empty(t, recovered.binding.Cleanup.Message, "the merge clears the earlier attempt's failure")
	assert.Equal(t, laterTip, adoptionTestGit(t, repo, "rev-parse", "refs/heads/"+cleanupBranch))
	data, err = os.ReadFile(edited)
	require.NoError(t, err)
	assert.Equal(t, draft, string(data))

	adoptionTestGit(t, repo, "switch", "different-branch")
	settled, err := cp.SkipLegacyCleanup(user, skip)
	require.NoError(t, err)
	assert.Equal(t, "checkout_changed", settled.State)
	assert.Equal(t, &approval.CandidateCommit, settled.FeatureCommit)
	assert.Equal(t, approval.CandidateCommit, settled.CheckoutCommit)
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "none")
	adoptionTestGit(t, repo, "switch", "main")
	adoptionTestGit(t, repo, "rm", "--", "design/design.go")
	adoptionTestGit(t, repo, "commit", "-m", "Remove the top-level Goa design")
	newer := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		ChangeID: feature.ChangeID, Commit: newer,
	})
	require.ErrorContains(t, err, "the commit where migration and cleanup finished")

	// Exercise the layout gate even when the requested commit matches the
	// saved settlement. An accepted Story can pass on a non-Golden-Path tree.
	offPath := *feature.Delivery.Migration
	offPath.Cleanup = &legacyCleanupRecord{State: "skipped", Commit: newer}
	offPathFeature := feature
	delivery := *feature.Delivery
	delivery.Migration = &offPath
	offPathFeature.Delivery = &delivery
	insp, err := repoclass.Inspect(user, repo)
	require.NoError(t, err)
	require.Equal(t, repoclass.ClassGoaOffPath, insp.Class)
	err = cp.prepareMigratedFeature(user, offPathFeature, queuedRepositoryDelivery(newer, genhighbay.AdoptionService{}))
	require.ErrorContains(t, err, "verified Golden Path repository")

	// Keep the newer test commit on a separate ref and reopen the verified tip.
	adoptionTestGit(t, repo, "branch", "later-work", string(newer))
	adoptionTestGit(t, repo, "switch", "different-branch")
	adoptionTestGit(t, repo, "update-ref", "refs/heads/main", string(approval.CandidateCommit), string(newer))
	adoptionTestGit(t, repo, "switch", "main")
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "start")
	_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		ChangeID: feature.ChangeID, Commit: approval.CandidateCommit, Service: service,
	})
	require.ErrorContains(t, err, "already has a serving entry point")
	released, err := cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		ChangeID: feature.ChangeID, Commit: approval.CandidateCommit,
	})
	require.NoError(t, err)
	assert.Equal(t, feature.ChangeID, released.ChangeID)
	assert.Equal(t, feature.Brief, released.Brief)
	cp.work.wait(checkWork)
	assert.Contains(t, fixture.calls, "wake:"+feature.ChangeID)
	// The landed migration gave the project its design, so the sent feature
	// offers no second Start, also after a restart.
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "none")
	sent := slicesCount(fixture.calls, "wake:"+feature.ChangeID)

	guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerGuide, CallerID: "architect"})
	replayed, err := cp.BeginMigrationChange(guide, &genhighbay.BeginMigrationChangePayload{
		ChangeID: migrationID, StartingCommit: initial, Brief: scope.Brief,
	})
	require.NoError(t, err)
	assert.Equal(t, migrationID, replayed.ChangeID)
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	cp.work.wait(checkWork)
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "none")
	assert.Equal(t, sent, slicesCount(fixture.calls, "wake:"+feature.ChangeID), "reopening sends the request once")
}

// writePassedCleanupStory records the evaluator verdict at the existing run-store seam.
func writePassedCleanupStory(t *testing.T, request verifyrun.Request, runs, reports string) {
	t.Helper()
	report := passingReport(t, request.Plan.RequestRevision, request.Plan.CandidateCommit, reportSpec{
		SuiteID: "migration", SuiteCommit: request.Plan.SuiteCommit, Environment: "sim",
		Artifacts: map[string]string{"api": "artifact"},
	})
	writeStudioRunOnDisk(t, runs, reports, verifyrun.Run{
		Request: request, State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: report},
	})
}
