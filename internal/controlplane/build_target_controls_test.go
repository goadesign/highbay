// This file tests owner actions on saved targets using temporary Git copies.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	goa "goa.design/goa/v3/pkg"
)

// TestRebuildFromScratch checks each refusal before allowing the owner to
// replace the selected copies. A refusal after the build paused keeps it
// paused with every copy, and the terminal owner reads the terminals only
// after the request stopped Highbay's own workers. A saved merge of the
// build refuses while the checkout is not as the merge found it, with the
// recovery that fits a confirmed or an unconfirmed merge. A removal Git
// cannot finish after another copy went stops the rebuild with the build
// paused.
// The rebuild that succeeds drops the saved merge, which changed nothing,
// and records build 1 as not merged. Earlier branch commits remain available.
func TestRebuildFromScratch(t *testing.T) {
	t.Parallel()
	cp, team, card := newRebuildProject(t)
	user := asCaller("alice@example.com", CallerUser)
	repo := cp.currentWorkspaceDir()
	saved := numberedTargetFixture(t, cp, card, 1)
	saved.Roles = buildRolesBuilderOnly
	saved.Targets[0].UsesExistingSuite = true
	saved.AssembledCommit = saved.Base
	saved.Slices[0].State = "checked"
	saved.Slices[0].SliceCommit = saved.Base
	tree := productionBuildGit(t, repo, "rev-parse", saved.Base+"^{tree}")
	saved.Slices[0].TreeDigest = tree
	saved.Slices[0].ProofDigest = computeSliceProofDigest(saved.AttemptID, 0, "shop", saved.Base, tree, "fixture")
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	target := saved.newestAcceptedTarget()
	ownerRequest := &genhighbay.RebuildFromScratchPayload{TargetID: genhighbay.BuildTargetID(target.ID)}
	_, err := cp.VerifyBuildTarget(user, &genhighbay.VerifyBuildTargetPayload{TargetID: ownerRequest.TargetID})
	assertRefusalSays(t, err, "conflict", errStartupReviewNeeded.Error())
	blocked := mustStartedBuild(t, cp, user, card.ChangeID)
	require.NotNil(t, blocked.TargetProgress)
	require.NotNil(t, blocked.TargetProgress.ServiceStartup)
	builder, err := testwriter.MakeCopy(user, repo, testwriter.BuilderSlotRole(0), testwriter.SliceBranch(1, "shop"), saved.Base)
	require.NoError(t, err)
	tester, err := testwriter.MakeCopy(user, repo, testwriter.TestsRole, testwriter.TestsRole.Branch(1), saved.Base)
	require.NoError(t, err)
	writeWorkspaceFiles(t, builder.Project(), map[string]string{"kept.txt": "previous committed work\n"})
	productionBuildGit(t, builder.Project(), "add", "kept.txt")
	productionBuildGit(t, builder.Project(), "commit", "-m", "Keep the earlier Builder work")
	kept := productionBuildGit(t, builder.Project(), "rev-parse", "HEAD")
	writeWorkspaceFiles(t, builder.Project(), map[string]string{"unfinished.txt": "damaged Builder copy\n"})
	writeWorkspaceFiles(t, tester.Project(), map[string]string{"unfinished.txt": "damaged Tester copy\n"})
	writeWorkspaceFiles(t, repo, map[string]string{"operator.txt": "the project owner's file\n"})
	parent := t

	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, *genhighbay.RebuildFromScratchPayload)
		message string
	}{
		{name: "stale target", prepare: func(_ *testing.T, p *genhighbay.RebuildFromScratchPayload) {
			p.TargetID = genhighbay.BuildTargetID(strings.Repeat("f", 32))
		}},
		{name: "incomplete setup", prepare: func(t *testing.T, _ *genhighbay.RebuildFromScratchPayload) {
			preparing := saved
			preparing.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_base"}
			saveProjectTargetFixture(t, cp, projectBuilds{Current: &preparing})
			t.Cleanup(func() { saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved}) })
		}, message: "Finish setup for this target"},
		{name: "moved checkout", prepare: func(t *testing.T, _ *genhighbay.RebuildFromScratchPayload) {
			productionBuildGit(t, repo, "switch", "-c", "other")
			t.Cleanup(func() { productionBuildGit(parent, repo, "switch", target.ProjectBranch) })
		}, message: "The project checkout changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := *ownerRequest
			tc.prepare(t, &request)
			before := readBuildFile(t, cp, card.ChangeID)
			_, err := cp.RebuildFromScratch(user, &request)
			if tc.message == "" {
				var changed *genhighbay.BuildTargetChanged
				require.ErrorAs(t, err, &changed)
				assert.Equal(t, ownerRequest.TargetID, changed.Target.ID)
			} else {
				assertRefusalSays(t, err, "conflict", tc.message)
			}
			assert.Equal(t, before, readBuildFile(t, cp, card.ChangeID))
			assert.Empty(t, team.stopped)
			assert.FileExists(t, filepath.Join(builder.Project(), "unfinished.txt"))
			assert.FileExists(t, filepath.Join(tester.Project(), "unfinished.txt"))
		})
	}

	team.onStop = func(context.Context) error { return errors.New("fixture could not stop managed workers") }
	_, err = cp.RebuildFromScratch(user, ownerRequest)
	assertRefusalSays(t, err, "unavailable", "could not stop managed workers")
	team.onStop = nil
	team.workersOpen = ErrWorkersRunning
	_, err = cp.RebuildFromScratch(user, ownerRequest)
	assertRefusalSays(t, err, "conflict", "A Builder or Tester session is still running in this build's working copies, "+
		"so Highbay kept every copy and the build stays paused.")
	team.workersOpen = errors.New("fixture could not list terminals")
	_, err = cp.RebuildFromScratch(user, ownerRequest)
	assertRefusalSays(t, err, "unavailable", "Highbay could not check whether a Builder or Tester session is still "+
		"running, so it kept every working copy and the build stays paused. Try again: fixture could not list terminals")
	refused := mustOpenBuildFile(t, cp)
	assert.Equal(t, 1, refused.Number)
	assert.True(t, refused.Paused)
	assert.FileExists(t, filepath.Join(builder.Project(), "unfinished.txt"))
	assert.FileExists(t, filepath.Join(tester.Project(), "unfinished.txt"))

	// An Approve and merge of build 1 that stopped before Highbay recorded
	// its result is settled first. With a tracked file changed in the
	// checkout, the merge may have changed the project, so the rebuild keeps
	// the build, every copy and the saved merge, and says how to recover.
	team.workersOpen = nil
	state, err := cp.cards.loadProjectBuilds()
	require.NoError(t, err)
	attempt := mergeAttempt{
		ReviewID: "fixture-review", TargetID: target.ID, RunID: "fixture-run", Branch: target.ProjectBranch,
		BaseCommit: target.ProjectCommit, Tree: productionBuildGit(t, repo, "rev-parse", target.ProjectCommit+"^{tree}"),
	}
	restore := fmt.Sprintf(", or check out %s at %s with no uncommitted tracked change and no Git operation in "+
		"progress, then choose Rebuild from scratch again.", attempt.Branch, attempt.BaseCommit)
	for _, tc := range []struct {
		name        string
		unconfirmed bool
		says        string
	}{
		{name: "confirmed merge", says: "Build 1's merge into " + attempt.Branch + " may have changed the project " +
			"checkout, so Highbay kept the build paused with its working copies. Open Review changes in Validate " +
			"to record the merge if it reached Git" + restore},
		{name: "unconfirmed merge", unconfirmed: true, says: "Highbay could not confirm what build 1's merge into " +
			attempt.Branch + " changed, so it kept the build paused with its working copies. Check " +
			attempt.Branch + ", then merge again from Review changes in Validate" + restore},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorded := attempt
			recorded.Unconfirmed = tc.unconfirmed
			state.Current.MergeAttempt = &recorded
			saveProjectTargetFixture(t, cp, state)
			writeWorkspaceFiles(t, repo, map[string]string{"eval/go.mod": "module example.com/shop/eval\n"})
			t.Cleanup(func() { productionBuildGit(parent, repo, "checkout", "--", "eval/go.mod") })
			_, err := cp.RebuildFromScratch(user, ownerRequest)
			assertRefusalSays(t, err, "conflict", tc.says)
			paused := mustOpenBuildFile(t, cp)
			assert.Equal(t, 1, paused.Number)
			assert.True(t, paused.Paused)
			assert.Equal(t, &recorded, paused.MergeAttempt)
			assert.FileExists(t, filepath.Join(builder.Project(), "unfinished.txt"))
			assert.FileExists(t, filepath.Join(tester.Project(), "unfinished.txt"))
		})
	}
	state.Current.MergeAttempt = &attempt
	saveProjectTargetFixture(t, cp, state)

	// Git cannot delete a folder the owner made read-only in the Tester's
	// copy, so the rebuild stops after removing the Builder's copy: build 1
	// stays current and paused, and the refusal says how many copies were
	// removed. The owner then clears what Git left of the Tester's copy.
	stuck := filepath.Join(tester.Project(), "read-only")
	writeWorkspaceFiles(t, stuck, map[string]string{"kept": "a file Git cannot delete\n"})
	require.NoError(t, os.Chmod(stuck, 0o500))
	_, err = cp.RebuildFromScratch(user, ownerRequest)
	require.NoError(t, os.Chmod(stuck, 0o700))
	assertRefusalSays(t, err, "unavailable", "Highbay removed 1 working copy of build 1, then stopped. Build 1 "+
		"stays paused; choosing Rebuild from scratch again checks the remaining copies before removing any. "+
		"Why it stopped:")
	assert.NoFileExists(t, filepath.Join(builder.Project(), "unfinished.txt"))
	assert.FileExists(t, filepath.Join(stuck, "kept"))
	stopped := mustOpenBuildFile(t, cp)
	assert.Equal(t, 1, stopped.Number)
	assert.True(t, stopped.Paused)
	root := productionBuildGit(t, repo, "rev-parse", "--show-toplevel")
	require.NoError(t, os.RemoveAll(filepath.Join(root, testwriter.TestsRole.Folder)))

	// A managed worker still runs until the request stops it.
	team.workersOpen = ErrWorkersRunning
	team.onStop = func(context.Context) error {
		team.workersOpen = nil
		return nil
	}
	progress, err := cp.RebuildFromScratch(user, ownerRequest)
	require.NoError(t, err)
	team.onStop = nil
	identity := BuildIdentity{ChangeID: saved.ChangeID, StartedAt: saved.StartedAt}
	assert.Equal(t, slices.Repeat([]BuildIdentity{identity}, 7), team.stopped)
	assert.NotEqual(t, ownerRequest.TargetID, progress.Target.ID)
	assert.Equal(t, genhighbay.BuildSetupStateKindReady, progress.Setup.Progress.Kind())
	assert.Equal(t, target.Agreements, buildAgreements(progress.Target.Agreements))
	current := mustOpenBuildFile(t, cp)
	assert.Equal(t, 2, current.Number)
	assert.Equal(t, buildRolesBuilderAndTestWriter, current.Roles)
	assert.Nil(t, current.MergeAttempt)
	history, err := cp.cards.loadProjectBuilds()
	require.NoError(t, err)
	require.Len(t, history.Finished, 1)
	assert.Equal(t, 1, history.Finished[0].Number)
	assert.Nil(t, history.Finished[0].Merge, "the dropped merge changed nothing, so build 1 is not merged")
	assert.Empty(t, current.existingSuiteCommit())
	outcome, err := cp.GetTestWriterAssignment(asCaller("alice@example.com", CallerTestWriter))
	require.NoError(t, err)
	startup, ok := outcome.Work.AsStartup()
	require.True(t, ok)
	assert.Equal(t, progress.Target.ID, startup.TargetID)
	assert.Equal(t, kept, productionBuildGit(t, repo, "rev-parse", testwriter.SliceBranch(1, "shop")))
	assert.Equal(t, testwriter.SliceBranch(2, "shop"), productionBuildGit(t, builder.Project(), "branch", "--show-current"))
	assert.Equal(t, testwriter.TestsRole.Branch(2), productionBuildGit(t, tester.Project(), "branch", "--show-current"))
	assert.NoFileExists(t, filepath.Join(builder.Project(), "unfinished.txt"))
	assert.NoFileExists(t, filepath.Join(tester.Project(), "unfinished.txt"))
	assert.FileExists(t, filepath.Join(repo, "operator.txt"))
}

// TestRebuildFromScratchKeepsEarlierBuildsWork rebuilds a Builder and Tester
// build whose Builder has joined it and whose Tester has not, so the Tester's
// working copy is still on build 1's branch with build 1's uncommitted work.
// The rebuild removes only build 2's copy, and an agent's branch numbered 3
// makes the new build number 4. Build 2's merge comparison, which cannot be
// removed, stays without stopping the rebuild. The Tester's first read
// reviews service startup and leaves its copy in place. When the owner then
// rebuilds build 4 with the Tester's copy detached, the request refuses
// before removing any copy or writing a record. Once the copy is back on its
// branch, a new record
// that cannot be written also refuses before removing any copy, with build 4
// current and paused. Choosing the rebuild again removes nothing of the
// earlier build's work, drops an unconfirmed merge of build 4 that left the
// checkout as it found it, and a save whose folder flush fails after its
// rename has still replaced build 4: build 5 is prepared.
func TestRebuildFromScratchKeepsEarlierBuildsWork(t *testing.T) {
	t.Parallel()
	cp, team, card := newRebuildProject(t)
	var failFlush atomic.Bool
	cp.cards.syncBuildDir = func(dir *os.File) error {
		if failFlush.CompareAndSwap(true, false) {
			return errors.New("fixture flush failure")
		}
		return dir.Sync()
	}
	user := asCaller("alice@example.com", CallerUser)
	repo := cp.currentWorkspaceDir()
	saved := numberedTargetFixture(t, cp, card, 2)
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	builder, err := testwriter.MakeCopy(user, repo, testwriter.BuilderSlotRole(0), testwriter.SliceBranch(2, "shop"), saved.Base)
	require.NoError(t, err)
	tester, err := testwriter.MakeCopy(user, repo, testwriter.TestsRole, testwriter.TestsRole.Branch(1), saved.Base)
	require.NoError(t, err)
	unfinished := filepath.Join(builder.Project(), "unfinished.txt")
	require.NoError(t, os.WriteFile(unfinished, []byte("build 2's unfinished work\n"), 0o600))
	earlier := filepath.Join(tester.Project(), "earlier.txt")
	require.NoError(t, os.WriteFile(earlier, []byte("build 1's uncommitted tests\n"), 0o600))
	productionBuildGit(t, repo, "branch", testwriter.SliceBranch(3, "shop"), saved.Base)
	assertEarlierWorkKept := func(t *testing.T) {
		t.Helper()
		assert.Equal(t, testwriter.TestsRole.Branch(1), productionBuildGit(t, tester.Project(), "branch", "--show-current"))
		content, err := os.ReadFile(earlier)
		assert.NoError(t, err)
		assert.Equal(t, "build 1's uncommitted tests\n", string(content))
	}

	spans := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	// rebuild runs Rebuild from scratch in its own recorded span and returns
	// the status the request left on it.
	rebuild := func(p *genhighbay.RebuildFromScratchPayload) (*genhighbay.BuildTargetProgress, sdktrace.Status, error) {
		ctx, span := provider.Tracer("test").Start(user, "rebuild")
		progress, err := cp.RebuildFromScratch(ctx, p)
		span.End()
		ended := spans.Ended()
		return progress, ended[len(ended)-1].Status(), err
	}
	comparison := filepath.Join(cp.cards.dir, mergeReviewDirectory, mergeReviewBuildKey(saved.Number, saved.StartedAt))
	writeWorkspaceFiles(t, comparison, map[string]string{"HEAD": "build 2's comparison\n", "objects/pack": "objects\n"})
	objects := filepath.Join(comparison, "objects")
	require.NoError(t, os.Chmod(objects, 0o500))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(objects, 0o700)) })

	progress, status, err := rebuild(&genhighbay.RebuildFromScratchPayload{
		TargetID: genhighbay.BuildTargetID(saved.newestAcceptedTarget().ID),
	})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuildSetupStateKindReady, progress.Setup.Progress.Kind())
	assert.Equal(t, 4, mustOpenBuildFile(t, cp).Number)
	assert.Equal(t, sdktrace.Status{
		Code: codes.Error, Description: "remove the replaced build's merge comparison",
	}, status)
	assert.NoFileExists(t, filepath.Join(comparison, "HEAD"))
	assert.FileExists(t, filepath.Join(objects, "pack"), "the comparison Git refused to remove stays for the next start")
	assert.Equal(t, testwriter.SliceBranch(4, "shop"), productionBuildGit(t, builder.Project(), "branch", "--show-current"))
	assert.NoFileExists(t, unfinished)
	assertEarlierWorkKept(t)
	outcome, err := cp.GetTestWriterAssignment(asCaller("alice@example.com", CallerTestWriter))
	require.NoError(t, err)
	_, startup := outcome.Work.AsStartup()
	assert.True(t, startup, "the Tester's first read reviews service startup without joining its copy")
	assertEarlierWorkKept(t)

	require.NoError(t, os.WriteFile(unfinished, []byte("build 4's unfinished work\n"), 0o600))
	productionBuildGit(t, tester.Project(), "switch", "--quiet", "--detach")
	again := &genhighbay.RebuildFromScratchPayload{TargetID: progress.Target.ID}
	_, err = cp.RebuildFromScratch(user, again)
	var kept *goa.ServiceError
	require.ErrorAs(t, err, &kept)
	assert.Equal(t, "conflict", kept.Name)
	assert.True(t, strings.HasPrefix(kept.Message, ".highbay-tests has no branch checked out"), kept.Message)
	assert.FileExists(t, unfinished, "a kept copy stops the rebuild before any copy is removed")
	staging := filepath.Join(cp.cards.dir, openBuildStagingFile)
	assert.NoFileExists(t, staging, "a refused rebuild writes no new record")
	refused := mustOpenBuildFile(t, cp)
	assert.Equal(t, 4, refused.Number)
	assert.True(t, refused.Paused)

	productionBuildGit(t, tester.Project(), "switch", "--quiet", testwriter.TestsRole.Branch(1))
	team.onStop = func(context.Context) error { return os.Mkdir(staging, 0o700) }
	_, err = cp.RebuildFromScratch(user, again)
	team.onStop = nil
	require.NoError(t, os.Remove(staging))
	assertRefusalSays(t, err, "unavailable", "save project builds:")
	assert.NotContains(t, err.Error(), "Highbay removed")
	assert.FileExists(t, unfinished, "a new record that cannot be written stops the rebuild before any copy is removed")
	assertEarlierWorkKept(t)
	stopped := mustOpenBuildFile(t, cp)
	assert.Equal(t, 4, stopped.Number)
	assert.True(t, stopped.Paused)

	// An unconfirmed merge of build 4 whose checkout is again exactly as it
	// found it left nothing in the project, so the rebuild drops it.
	state, err := cp.cards.loadProjectBuilds()
	require.NoError(t, err)
	head := productionBuildGit(t, repo, "rev-parse", "HEAD")
	state.Current.MergeAttempt = &mergeAttempt{
		ReviewID: "fixture-review", TargetID: state.Current.newestAcceptedTarget().ID, RunID: "fixture-run",
		Branch: productionBuildGit(t, repo, "branch", "--show-current"), BaseCommit: head,
		Tree: productionBuildGit(t, repo, "rev-parse", head+"^{tree}"), Unconfirmed: true,
	}
	saveProjectTargetFixture(t, cp, state)
	team.onStop = func(context.Context) error {
		failFlush.Store(true)
		return nil
	}
	progress, status, err = rebuild(again)
	team.onStop = nil
	require.NoError(t, err)
	assert.False(t, failFlush.Load(), "the new build's save met the failed flush")
	assert.Equal(t, sdktrace.Status{Code: codes.Error, Description: "flush the rebuilt build record"}, status)
	assert.Equal(t, genhighbay.BuildSetupStateKindReady, progress.Setup.Progress.Kind())
	rebuilt := mustOpenBuildFile(t, cp)
	assert.Equal(t, 5, rebuilt.Number)
	assert.Nil(t, rebuilt.MergeAttempt)
	assert.NoFileExists(t, unfinished)
	assert.Equal(t, testwriter.SliceBranch(5, "shop"), productionBuildGit(t, builder.Project(), "branch", "--show-current"))
	assertEarlierWorkKept(t)
}

// TestVerifyBuildTargetRecordsCurrentInputs verifies that the owner can
// produce fresh evidence for the exact saved candidate when the previous
// result is damaged. An obsolete target cannot start a check.
func TestVerifyBuildTargetRecordsCurrentInputs(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	saveAssembledCandidateFixture(t, f.cp, f.req.Plan.CandidateCommit)
	build := mustOpenBuildFile(t, f.cp)
	target := build.newestAcceptedTarget()
	user := asCaller("alice@example.com", CallerUser)
	request := &genhighbay.VerifyBuildTargetPayload{TargetID: genhighbay.BuildTargetID(target.ID)}
	require.NoError(t, os.WriteFile(filepath.Join(f.cfg.RunsDir, f.req.RunID, "result.json"), []byte("{"), 0o600))
	listRequest := &genhighbay.ListTargetVerificationsPayload{TargetID: request.TargetID}
	before, err := f.cp.ListTargetVerifications(user, listRequest)
	require.NoError(t, err)
	assert.True(t, before.UnreadableHoldsApproval)

	stale := *request
	stale.TargetID = genhighbay.BuildTargetID(strings.Repeat("f", 32))
	_, err = f.cp.VerifyBuildTarget(user, &stale)
	var changed *genhighbay.BuildTargetChanged
	require.ErrorAs(t, err, &changed)
	assert.Equal(t, request.TargetID, changed.Target.ID)

	run, err := f.cp.VerifyBuildTarget(user, request)
	require.NoError(t, err)
	assert.NotEqual(t, f.req.RunID, run.RunID)
	assert.Equal(t, request.TargetID, run.TargetID)
	assert.Equal(t, f.req.Plan.CandidateCommit, run.CandidateCommit)
	assert.Equal(t, f.req.Plan.SuiteCommit, run.SuiteCommit)
	require.NoError(t, verifyrun.Wait(f.cfg.RunsDir, run.RunID))
	saved, _, err := verifyrun.Read(f.cfg.RunsDir, run.RunID)
	require.NoError(t, err)
	assert.Equal(t, f.req.StoryContext.Agreements, saved.StoryContext.Agreements)
	assert.Equal(t, []string{"shop"}, saved.StoryContext.CheckedServices)

	history, err := f.cp.ListTargetVerifications(user, listRequest)
	require.NoError(t, err)
	assert.False(t, history.UnreadableHoldsApproval)
	require.Len(t, history.Runs, 1)
	assert.Equal(t, run.RunID, history.Runs[0].RunID)
	require.Len(t, history.UnreadableRuns, 1)
	assert.Equal(t, f.req.RunID, history.UnreadableRuns[0].RunID)
}

// TestApproveAndMergeExistingSuite binds approval and merge to the committed
// project suite selected by a specification-only build without a Tester.
func TestApproveAndMergeExistingSuite(t *testing.T) {
	t.Parallel()
	layout := newLayoutRepo(t, filepath.Join(realTempDir(t), "repo"))
	productionBuildGit(t, layout.workspace, "switch", "-c", "project", layout.candidate)
	cp := newBuildControlPlane(t, Options{
		WorkspaceDir: layout.workspace, RunsDir: realTempDir(t), BuildCacheDir: realTempDir(t),
		WrittenTestRuns: &WrittenTestRuns{ReportDir: realTempDir(t), Timeout: time.Minute},
	})
	user := asCaller("alice@example.com", CallerUser)
	card := buildableChange(t, cp, "keep-existing-suite")
	build := numberedTargetFixture(t, cp, card, 1)
	build.Roles = buildRolesBuilderOnly
	build.Targets[0].UsesExistingSuite = true
	repo := filepath.Dir(filepath.Dir(layout.workspace))
	candidate := commitStudioMutation(t, repo, build.Base, testwriter.BuilderRole.Branch(1), map[string]string{
		"services/shop/updated.txt": "Apply the updated specification.\n",
	})
	tree := productionBuildGit(t, repo, "rev-parse", candidate+"^{tree}")
	build.AssembledCommit = candidate
	build.Slices[0].State = "checked"
	build.Slices[0].SliceCommit = candidate
	build.Slices[0].TreeDigest = tree
	build.Slices[0].ProofDigest = computeSliceProofDigest(build.AttemptID, 0, "shop", candidate, tree, "fixture")
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})

	request := func(suiteCommit string) *mergeSelection {
		report := passingReport(t, card.RequestRevision, candidate, reportSpec{
			SuiteID: "shop_acceptance", SuiteCommit: suiteCommit, Environment: "sim",
			Artifacts: map[string]string{"shop": "d1"},
		})
		run := writeTargetVerificationFixture(t, cp, build, report)
		return &mergeSelection{
			ChangeID: run.ChangeID, RequestRevision: run.Plan.RequestRevision,
			CandidateCommit: candidate, ReportDigest: report.Digest, TargetBranch: "project",
			TargetID: genhighbay.BuildTargetID(run.StoryContext.TargetID), RunID: run.RunID, ExpectedHeadCommit: build.Base,
		}
	}
	_, err := testApproveMerge(t, cp, user, request(layout.tests))
	assertRefusalSays(t, err, "unprocessable", "The saved verification ran a different suite")
	require.Equal(t, build.Base, productionBuildGit(t, repo, "rev-parse", "refs/heads/project"))

	selected := request(build.Base)
	landing, err := testApproveMerge(t, cp, user, selected)
	require.NoError(t, err)
	assert.Equal(t, selected.RunID, landing.RunID)
	assert.Equal(t, landing.HeadCommit, productionBuildGit(t, repo, "rev-parse", "refs/heads/project"))
	assert.FileExists(t, filepath.Join(layout.workspace, "updated.txt"))
	assertNoBuildSaved(t, cp, card.ChangeID)
}

// TestRunChecksAgain recognizes exact prior merges and keeps the original
// merge when the current checkout starts a new checks-only build.
func TestRunChecksAgain(t *testing.T) {
	t.Parallel()
	layout := newLayoutRepo(t, filepath.Join(realTempDir(t), "repo"))
	productionBuildGit(t, layout.workspace, "switch", "-c", "project", layout.candidate)
	runsDir, reportDir := t.TempDir(), t.TempDir()
	opts := Options{
		WorkspaceDir: layout.workspace, CardsDir: t.TempDir(), RunsDir: runsDir,
		BuildCacheDir: t.TempDir(), HighbayVersion: testHighbayVersion,
		WrittenTestRuns: &WrittenTestRuns{
			ReportDir: reportDir, Timeout: time.Minute,
			Command: []string{"/bin/sh", "-c", "exit 0", "sh"},
		},
	}
	cp := newBuildControlPlane(t, opts)
	user := asCaller("alice@example.com", CallerUser)
	checksCard := buildableChange(t, cp, "check-refunds")
	serviceCard := buildableChange(t, cp, "implement-refunds")
	checks := numberedTargetFixture(t, cp, checksCard, 1)
	services := numberedTargetFixture(t, cp, serviceCard, 2)
	prior := projectBuilds{Finished: []finishedBuild{
		{Number: 1, ChangeID: checks.ChangeID, StartedAt: checks.StartedAt, Merge: &buildMerge{TargetID: checks.Targets[0].ID, RunID: "passed-checks"}, ChecksOnly: true,
			Targets: []buildTarget{*checks.newestAcceptedTarget()}},
		{Number: 2, ChangeID: services.ChangeID, StartedAt: services.StartedAt, Merge: &buildMerge{TargetID: services.Targets[0].ID, RunID: "passed-services"},
			Targets: []buildTarget{*services.newestAcceptedTarget()}},
	}}
	saveProjectTargetFixture(t, cp, prior)
	request := &genhighbay.RunChecksAgainPayload{TargetID: genhighbay.BuildTargetID(checks.AttemptID)}
	priorLanding := &genhighbay.MergedChange{
		ChangeID: checksCard.ChangeID, RequestRevision: checksCard.RequestRevision, Summary: checksCard.Summary,
		TargetID: request.TargetID, RunID: "passed-checks",
	}

	// Restart with the operator's evaluator after a recorded written-test
	// landing. A request cannot open work for a Tester this project won't use.
	require.NoError(t, cp.Close())
	stored := opts
	stored.WrittenTestRuns = nil
	stored.Verification = &VerificationConfig{RunsDir: runsDir}
	cp = newBuildControlPlane(t, stored)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, view.CheckableMerges)
	assert.Contains(t, view.Merged, priorLanding)
	assertChecksAgainRefusesWithoutChanges(t, cp, user, request, "conflict", "uses a stored evaluator")
	require.NoError(t, cp.Close())
	cp = newBuildControlPlane(t, opts)
	view, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, view.CheckableMerges, 1)
	assert.Equal(t, request.TargetID, view.CheckableMerges[0].ID)
	assert.Contains(t, view.Merged, priorLanding)

	for _, tc := range []struct{ name, id, refusal string }{
		{"missing", strings.Repeat("f", 32), "not_found"},
		{"merged service", services.AttemptID, "conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cp.RunChecksAgain(user, &genhighbay.RunChecksAgainPayload{TargetID: genhighbay.BuildTargetID(tc.id)})
			assertRefused(t, err, tc.refusal)
			assertNoBuildSaved(t, cp, checks.ChangeID)
		})
	}
	repo := cp.currentWorkspaceDir()
	writeWorkspaceFiles(t, repo, map[string]string{"current.txt": "check the current project\n"})
	productionBuildGit(t, repo, "add", "current.txt")
	productionBuildGit(t, repo, "commit", "-m", "Advance the project after the merge")
	commit := productionBuildGit(t, repo, "rev-parse", "HEAD")
	result, err := cp.RunChecksAgain(user, request)
	require.NoError(t, err)
	assert.NotEqual(t, request.TargetID, result.Target.ID)
	assert.Equal(t, commit, result.Target.ProjectCommit)
	assert.Equal(t, genhighbay.BuildSetupStateKindReady, result.Setup.Progress.Kind())
	view, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Contains(t, view.Merged, priorLanding)
	current := mustOpenBuildFile(t, cp)
	assert.Equal(t, 3, current.Number)
	assert.True(t, current.TestWriterOnly)
	assert.Equal(t, commit, current.AssembledCommit)
	before := readBuildFile(t, cp, checks.ChangeID)
	_, err = cp.RunChecksAgain(user, request)
	assertRefusalSays(t, err, "conflict", "Finish the open build")
	assert.Equal(t, before, readBuildFile(t, cp, checks.ChangeID))

	testRequest := &genhighbay.VerifyBuildTargetPayload{TargetID: result.Target.ID}
	_, err = cp.VerifyBuildTarget(user, testRequest)
	assertRefusalSays(t, err, "conflict", "the tests of this build are not accepted")
	testsCopy, err := testwriter.MakeCopy(user, repo, testwriter.TestsRole, testwriter.TestsRole.Branch(current.Number), commit)
	require.NoError(t, err)
	writeWorkspaceFiles(t, testsCopy.Project(), map[string]string{"eval/acceptance/recheck.go": "package acceptance\n"})
	productionBuildGit(t, testsCopy.Project(), "add", "eval/acceptance/recheck.go")
	productionBuildGit(t, testsCopy.Project(), "commit", "-m", "Record the repeated check")
	tests := productionBuildGit(t, testsCopy.Project(), "rev-parse", "HEAD")
	acceptTests(t, cp, checks.ChangeID, tests)

	run, err := cp.VerifyBuildTarget(user, testRequest)
	require.NoError(t, err)
	assert.Equal(t, commit, run.CandidateCommit)
	assert.Equal(t, tests, run.SuiteCommit)
	require.NoError(t, verifyrun.Wait(runsDir, run.RunID))
	saved, _, err := verifyrun.Read(runsDir, run.RunID)
	require.NoError(t, err)
	report := passingReport(t, run.RequestRevision, commit, reportSpec{
		SuiteID: "shop_acceptance", SuiteCommit: tests, Environment: "sim",
		Artifacts: map[string]string{"shop": "d1"},
	})
	writeStudioRunOnDisk(t, runsDir, reportDir, verifyrun.Run{
		Request: saved, State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: report},
	})
	landing, err := testApproveMerge(t, cp, user, &mergeSelection{
		ChangeID: checks.ChangeID, RequestRevision: run.RequestRevision,
		CandidateCommit: commit, ReportDigest: report.Digest, TargetBranch: "project",
		TargetID: result.Target.ID, RunID: run.RunID, ExpectedHeadCommit: commit,
	})
	require.NoError(t, err)
	assert.Equal(t, run.RunID, landing.RunID)
	assert.FileExists(t, filepath.Join(repo, "eval", "acceptance", "recheck.go"))
	history, err := cp.ListTargetVerifications(user, &genhighbay.ListTargetVerificationsPayload{TargetID: result.Target.ID})
	require.NoError(t, err)
	assert.Equal(t, landing, history.MergedBranch)

	// Git took a checks-only target after Add published a second target
	// that needs a Builder. The first target's own run governs fresh checks.
	head := productionBuildGit(t, repo, "rev-parse", "HEAD")
	later := buildableChange(t, cp, "check-receipts")
	taken := current
	taken.Number, taken.StartedAt, taken.MergeAttempt = 4, time.Now().UTC(), nil
	taken.AttemptID, err = newStudioAttemptID()
	require.NoError(t, err)
	first := buildTarget{
		ID: taken.AttemptID, Agreements: []buildAgreement{{ChangeID: checksCard.ChangeID, RequestRevision: checksCard.RequestRevision}},
		DesignCommit: taken.DesignCommit, ProjectBranch: "project", ProjectCommit: head, Cause: buildTargetAgreement,
	}
	taken.Targets = []publishedBuildTarget{{buildTarget: first, BaseCommit: head}}
	taken.Base, taken.AssembledCommit, taken.BaseCommits = head, head, map[int]string{0: head}
	taken.TargetSetup = buildTargetSetup{State: "ready"}
	writeTargetVerificationFixture(t, cp, taken, passingReport(t, checksCard.RequestRevision, head, reportSpec{
		SuiteID: "shop_acceptance", SuiteCommit: tests, Environment: "sim", Artifacts: map[string]string{"shop": "d1"},
	}))
	second := first
	second.ID, err = newStudioAttemptID()
	require.NoError(t, err)
	second.Agreements = append(slices.Clone(first.Agreements), buildAgreement{
		ChangeID: later.ChangeID, RequestRevision: later.RequestRevision,
	})
	taken.Targets = append(taken.Targets, publishedBuildTarget{buildTarget: second, BaseCommit: head})
	taken.ChangeID, taken.RequestRevision = later.ChangeID, later.RequestRevision
	taken.AttemptID, taken.AssembledCommit = second.ID, ""
	taken.Roles, taken.TestWriterOnly = buildRolesBuilderAndTestWriter, false
	taken.WorkerSlots, taken.Slices = services.WorkerSlots, services.Slices
	taken.TestWriter, taken.ReportNumber = testWriterAssignment{State: testsAssigned}, 0
	cp.mu.RLock()
	builds, err := cp.cards.loadProjectBuilds()
	cp.mu.RUnlock()
	require.NoError(t, err)
	builds.Current = &taken
	saveProjectTargetFixture(t, cp, builds)
	view, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	var checkable []genhighbay.BuildTargetID
	for _, target := range view.CheckableMerges {
		checkable = append(checkable, target.ID)
	}
	assert.Equal(t, []genhighbay.BuildTargetID{
		genhighbay.BuildTargetID(checks.AttemptID), genhighbay.BuildTargetID(first.ID),
	}, checkable)
	assert.Contains(t, view.AgreementSummaries, &genhighbay.AgreedChangeSummary{
		ChangeID: checksCard.ChangeID, RequestRevision: checksCard.RequestRevision, Summary: checksCard.Summary,
	})
	_, err = cp.RunChecksAgain(user, &genhighbay.RunChecksAgainPayload{TargetID: genhighbay.BuildTargetID(second.ID)})
	assertRefused(t, err, "conflict")
	_, err = cp.RunChecksAgain(user, &genhighbay.RunChecksAgainPayload{TargetID: genhighbay.BuildTargetID(first.ID)})
	require.NoError(t, err)
	reopened := mustOpenBuildFile(t, cp)
	assert.Equal(t, 5, reopened.Number)
	assert.Equal(t, first.Agreements, reopened.newestAcceptedTarget().Agreements)

	require.NoError(t, cp.Close())
	_, err = cp.RunChecksAgain(user, request)
	assertRefusalSays(t, err, "unavailable", "the server is shutting down")
}

// newRebuildProject starts a control plane whose project records its own
// project command and existing test suite, with the change "refunds" ready to
// build, as the rebuild tests start from.
func newRebuildProject(t *testing.T) (*ControlPlane, *mergeLifecycleTeam, *genhighbay.ChangeCard) {
	t.Helper()
	team := &mergeLifecycleTeam{teamServiceFixture: &teamServiceFixture{}}
	cp := newBuildControlPlane(t, Options{
		Team: &TeamBinding{Owner: "alice@example.com", Service: team}, HighbayVersion: "v0.4.1",
		BuildCacheDir: t.TempDir(), RunsDir: t.TempDir(),
		WrittenTestRuns: &WrittenTestRuns{ReportDir: t.TempDir(), Timeout: time.Minute},
	})
	repo := cp.currentWorkspaceDir()
	inventory := strings.Replace(shopInventoryFixture, `"composition":"highbay"`, `"composition":"project"`, 1)
	writeWorkspaceFiles(t, repo, map[string]string{
		"eval/go.mod":              "module example.com/shop/eval\n\ngo 1.27.3\n\nrequire github.com/goadesign/highbay v0.4.0\n",
		"gen/highbay_imports.json": inventory,
	})
	productionBuildGit(t, repo, "add", "--", "eval/go.mod", "gen/highbay_imports.json")
	productionBuildGit(t, repo, "commit", "-m", "Record the project command and existing test suite")
	return cp, team, buildableChange(t, cp, "refunds")
}

// numberedTargetFixture binds a ready single-slice target to the fixture's
// actual checkout and saved agreement without compiling a service.
func numberedTargetFixture(t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard, number int) buildFile {
	t.Helper()
	saved := fixtureOpenBuild(t, cp, card, buildRolesBuilderAndTestWriter)
	saved.Number = number
	saved.Answers, saved.Examples = nonNilSlice(saved.Answers), nonNilSlice(saved.Examples)
	saved.PreservedBehaviors = nonNilSlice(saved.PreservedBehaviors)
	saved.BaseCommits = map[int]string{0: saved.Base}
	saved.WorkerSlots = []savedBuilderWorkerSlot{{Slot: 0, Handle: "builder"}}
	saved.Slices = []sliceAssignment{{ServiceKey: "shop", WorkerSlot: 0, WorkerHandle: "builder", State: "active"}}
	id, err := newStudioAttemptID()
	require.NoError(t, err)
	saved.AttemptID = id
	branch := productionBuildGit(t, cp.currentWorkspaceDir(), "branch", "--show-current")
	saved.Targets = []publishedBuildTarget{{buildTarget: buildTarget{
		ID: id, ProjectBranch: branch, ProjectCommit: saved.Base, DesignCommit: saved.DesignCommit,
		Agreements: []buildAgreement{{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}}, Cause: buildTargetAgreement,
	}, BaseCommit: saved.Base}}
	saved.TargetSetup = buildTargetSetup{State: "ready"}
	return saved
}

// saveProjectTargetFixture writes an explicit fixture record through the
// same validation and persistence owner as production build actions.
func saveProjectTargetFixture(t *testing.T, cp *ControlPlane, state projectBuilds) {
	t.Helper()
	cp.mu.Lock()
	err := cp.cards.saveProjectBuilds(state)
	cp.mu.Unlock()
	require.NoError(t, err)
}
