// This file tests security, concurrency, and lifecycle invariants of Studio
// multi-service builds: check-to-seal TOCTOU prevention, dirty-caller
// update_dependencies handling, failed-transplant demotion with findings and
// preserved commits, superseded base_generation approval refusal, additive
// go.mod requirement preservation, executable/symlink mode preservation in g0,
// and lock-safe TestWriterOnly auto-verification.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
)

// TestStudioBuildCheckToSealTOCTOUAndDirtyCallerUpdate verifies:
//  1. A commit added while check_project runs inside the container is NEVER
//     sealed with the earlier pre-check pass.
//  2. A dirty caller running update_dependencies stays on prevGen with
//     PendingBaseGen set until it commits and re-runs check_project.
func TestStudioBuildCheckToSealTOCTOUAndDirtyCallerUpdate(t *testing.T) {
	installFakeDocker(t)
	var (
		mu             sync.Mutex
		pauseCheckOnce bool
		checkPaused    = make(chan struct{})
		releaseCheck   = make(chan struct{})
		mutateGoMod    func(srcDir string)
	)
	daemon := newFakeDockerDaemon(t)
	daemon.onStart = func(c *recordedContainer) (string, string, int) {
		mu.Lock()
		pause := pauseCheckOnce && len(c.Args) >= 1 && c.Args[0] == "test"
		if pause {
			pauseCheckOnce = false
		}
		mut := mutateGoMod
		mu.Unlock()
		if pause {
			close(checkPaused)
			<-releaseCheck
		}
		if len(c.Args) >= 2 && c.Args[0] == "list" && c.Args[1] == "-mod=mod" && mut != nil {
			for _, m := range c.Mounts {
				if !m.ReadOnly && m.Target != containerModCache {
					mut(m.Source)
				}
			}
		}
		return "", "", 0
	}
	t.Setenv("DOCKER_HOST", daemon.hostURI)

	repo, _, cp := newStudioBuildHarness(t)
	head := productionBuildGit(t, repo, "rev-parse", "HEAD")
	twoFiles, twoEval, twoDeps, goMod := studioTwoServiceDesign(t)
	card := confirmStudioChange(t, cp, "chg-toctou", head, twoFiles, goMod, twoDeps, twoEval)

	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	builderCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})

	_, err := cp.StartBuild(userCtx, &genhighbay.StartBuildPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)

	assign, err := cp.GetBuilderAssignment(builderCtx, &genhighbay.GetBuilderAssignmentPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	require.Equal(t, "alpha", *assign.ServiceKey)

	// 1. Check-to-seal TOCTOU: commit impl_before.go, start CheckProject, pause
	// inside container, commit impl_after.go mid-check -> must NOT seal!
	commitSliceWork(t, assign.WorkingFolder, "alpha", "before")
	mu.Lock()
	pauseCheckOnce = true
	mu.Unlock()

	type checkOut struct {
		res *genhighbay.CheckProjectResult
		err error
	}
	done := make(chan checkOut, 1)
	go func() {
		res, cErr := cp.CheckProject(builderCtx)
		done <- checkOut{res: res, err: cErr}
	}()

	<-checkPaused
	commitSliceWork(t, assign.WorkingFolder, "alpha", "after")
	afterCommit := strings.TrimSpace(productionBuildGit(t, assign.WorkingFolder, "rev-parse", "HEAD"))
	close(releaseCheck)

	out := <-done
	require.NoError(t, out.err)
	assert.Contains(t, out.res.Message, "changed while check_project ran")

	midBuild, err := cp.GetBuild(userCtx, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	midStarted, ok := midBuild.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, "active", midStarted.Slices[0].State, "mid-check commit must NOT be sealed with earlier pass")
	assert.Nil(t, midStarted.Slices[0].SliceCommit)

	// 2. Dirty-caller UpdateDependencies: add uncommitted file in alpha, advance
	// g0 -> g1 via UpdateDependencies -> alpha must remain on base_generation 0
	// with PendingBaseGen so committing and running CheckProject rebases onto g1!
	wipPath := filepath.Join(assign.WorkingFolder, "services", "alpha", "wip.go")
	require.NoError(t, os.WriteFile(wipPath, []byte("package alpha\nconst WIP = true\n"), 0o600))
	mu.Lock()
	mutateGoMod = func(srcDir string) {
		modPath := filepath.Join(srcDir, "go.mod")
		raw, rErr := os.ReadFile(modPath)
		if rErr == nil {
			require.NoError(t, os.WriteFile(modPath, append(raw, []byte("\n// dirty caller g1\n")...), 0o600))
		}
	}
	mu.Unlock()

	t.Run("canceled dependency validation preserves live manifests", func(t *testing.T) {
		before := make(map[string][]byte)
		for _, name := range []string{"go.mod", "go.sum"} {
			raw, err := os.ReadFile(filepath.Join(assign.WorkingFolder, name))
			require.NoError(t, err)
			before[name] = raw
		}
		t.Cleanup(func() {
			for name, raw := range before {
				assert.NoError(t, os.WriteFile(filepath.Join(assign.WorkingFolder, name), raw, 0o600))
			}
		})
		realGit, err := exec.LookPath("git")
		require.NoError(t, err)
		shimDir := t.TempDir()
		marker := filepath.Join(shimDir, "validating")
		require.NoError(t, os.WriteFile(filepath.Join(shimDir, "git"), []byte(`#!/bin/sh
case "$GIT_INDEX_FILE" in
    */studio-closure-*/closure.index)
        touch "$HIGHBAY_TEST_STUDIO_GIT_MARKER"
        exec sleep 5
        ;;
esac
exec "$HIGHBAY_TEST_STUDIO_REAL_GIT" "$@"
`), 0o700))
		t.Setenv("HIGHBAY_TEST_STUDIO_REAL_GIT", realGit)
		t.Setenv("HIGHBAY_TEST_STUDIO_GIT_MARKER", marker)
		t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		// Stop Git as validation exports the previous base, after the helper
		// resolved the update and before a new base can be committed.
		ctx, cancel := context.WithTimeout(builderCtx, 40*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := cp.UpdateDependencies(ctx)
			done <- err
		}()
		require.NoError(t, waitForStudioGitMarker(ctx, marker))
		for name, expected := range before {
			raw, err := os.ReadFile(filepath.Join(assign.WorkingFolder, name))
			require.NoError(t, err)
			assert.Equal(t, expected, raw, "%s during validation", name)
		}
		editedGoMod := []byte(string(before["go.mod"]) + "// saved while Highbay validated dependencies\n")
		require.NoError(t, os.WriteFile(filepath.Join(assign.WorkingFolder, "go.mod"), editedGoMod, 0o600))
		cancel()
		require.Error(t, <-done)
		for name, expected := range before {
			if name == "go.mod" {
				expected = editedGoMod
			}
			raw, err := os.ReadFile(filepath.Join(assign.WorkingFolder, name))
			if assert.NoError(t, err, name) {
				assert.Equal(t, expected, raw, "%s after cancellation", name)
			}
		}
	})

	updRes, err := cp.UpdateDependencies(builderCtx)
	mu.Lock()
	mutateGoMod = nil
	mu.Unlock()
	require.NoError(t, err)
	assert.Contains(t, updRes.Message, "could not rebase automatically")
	assert.Empty(t, updRes.FilesWritten, "dirty working copy has not received the new base")

	afterUpdBuild, err := cp.GetBuild(userCtx, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	afterUpdStarted, ok := afterUpdBuild.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, 1, *afterUpdStarted.BaseGeneration)
	assert.Equal(t, 0, afterUpdStarted.Slices[0].BaseGeneration, "dirty caller slice must stay on g0 until rebased")

	// Commit wip.go, then CheckProject auto-rebases alpha onto g1 and seals!
	productionBuildGit(t, assign.WorkingFolder, "add", "services/alpha/wip.go")
	productionBuildGit(t, assign.WorkingFolder, "commit", "-m", "Commit wip")
	chkAfterCommit, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	assert.True(t, chkAfterCommit.Passed)

	sealedBuild, err := cp.GetBuild(userCtx, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	sealedStarted, ok := sealedBuild.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, "checked", sealedStarted.Slices[0].State)
	assert.Equal(t, 1, sealedStarted.Slices[0].BaseGeneration)
	require.NotNil(t, sealedStarted.Slices[0].SliceCommit)
	assert.NotEqual(t, afterCommit, *sealedStarted.Slices[0].SliceCommit, "sealed commit must be rebased onto g1")
}

// TestStudioBaseReplayAfterCanceledRefWrite exercises startup after Git
// commits a base ref but cancellation prevents the command from confirming it.
func TestStudioBaseReplayAfterCanceledRefWrite(t *testing.T) {
	repo := t.TempDir()
	saved := codecOpenBuild()
	productionBuildGit(t, repo, "init")
	productionBuildGit(t, repo, "config", "user.name", "Base Replay Test")
	productionBuildGit(t, repo, "config", "user.email", "base-replay-test@example.test")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte(saved.GoMod), 0o600))
	productionBuildGit(t, repo, "add", "go.mod")
	productionBuildGit(t, repo, "commit", "-m", "Record initial manifests")
	saved.Base = strings.TrimSpace(productionBuildGit(t, repo, "rev-parse", "HEAD"))
	saved.StudioBuild = true
	saved.AttemptID = "replay"
	saved.BaseCommits = map[int]string{0: saved.Base}
	saved.Slices = []sliceAssignment{{ServiceKey: "one", State: "active", WorkerSlot: 0}}
	saved.WorkerSlots = []savedBuilderWorkerSlot{{Slot: 0, Handle: "builder"}}
	saved.PendingBaseGen = &pendingBaseGeneration{
		Generation: 1,
		GoMod:      saved.GoMod + "// Resolved dependencies\n",
	}
	cards, err := openCardStore(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cards.close()) })
	require.NoError(t, cards.saveOpenBuild(saved))
	cp := &ControlPlane{cards: cards, activeWorkspaceDir: repo}

	ref := "refs/heads/" + testwriter.BaseBranch(saved.Number, 1)
	hooks := t.TempDir()
	marker := filepath.Join(hooks, "ref-committed")
	t.Setenv("HIGHBAY_TEST_STUDIO_GIT_MARKER", marker)
	t.Setenv("HIGHBAY_TEST_STUDIO_BASE_REF", ref)
	require.NoError(t, os.WriteFile(filepath.Join(hooks, "reference-transaction"), []byte(`#!/bin/sh
if [ "$1" = committed ]; then
    while read -r old_oid new_oid ref; do
        if [ "$ref" = "$HIGHBAY_TEST_STUDIO_BASE_REF" ]; then
            touch "$HIGHBAY_TEST_STUDIO_GIT_MARKER"
            exec sleep 2 </dev/null >/dev/null 2>&1
        fi
    done
fi
`), 0o700))
	productionBuildGit(t, repo, "config", "core.hooksPath", hooks)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- cp.reconcilePendingBaseGeneration(ctx) }()
	require.NoError(t, waitForStudioGitMarker(ctx, marker), "Git committed the ref")
	cancel()
	require.Error(t, <-done, "the Git command did not confirm the write")
	committed := strings.TrimSpace(productionBuildGit(t, repo, "rev-parse", "--verify", ref))
	require.NotEqual(t, saved.Base, committed)

	require.NoError(t, cp.reconcilePendingBaseGeneration(t.Context()))
	recovered, found, err := cards.loadOpenBuild()
	require.NoError(t, err)
	require.True(t, found)
	assert.Nil(t, recovered.PendingBaseGen)
	assert.Equal(t, 1, recovered.BaseGeneration)
	assert.Equal(t, committed, recovered.BaseCommits[1])
}

// waitForStudioGitMarker waits for a Git test fixture to reach its interruption
// point. The caller's phase deadline bounds the wait.
func waitForStudioGitMarker(ctx context.Context, marker string) error {
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// TestStudioBuildFailedTransplantFindingsSupersededAndModes verifies:
//  1. commitStagedModuleTree preserves 100755 executable bits and 120000 symlinks.
//  2. verifyPreservedGoModRequirements rejects removing or downgrading existing
//     requirements and rejects adding, removing, or altering replace directives.
//  3. Failed transplant recheck demotes the checked slice with BuilderAssignment.Findings
//     populated, preserves its prior commits on the slice branch, and invalidates
//     superseded g0 verification plans in verificationInputsCurrent.
func TestStudioBuildFailedTransplantFindingsSupersededAndModes(t *testing.T) {
	installFakeDocker(t)
	var (
		mu          sync.Mutex
		failS1Test  bool
		mutateGoMod func(srcDir string)
	)
	daemon := newFakeDockerDaemon(t)
	daemon.onStart = func(c *recordedContainer) (string, string, int) {
		mu.Lock()
		failS1 := failS1Test
		mut := mutateGoMod
		mu.Unlock()
		if len(c.Args) >= 2 && c.Args[0] == "list" && c.Args[1] == "-mod=mod" && mut != nil {
			for _, m := range c.Mounts {
				if !m.ReadOnly && m.Target != containerModCache {
					mut(m.Source)
				}
			}
		}
		if failS1 && len(c.Args) >= 2 && c.Args[0] == "test" {
			for _, arg := range c.Args[1:] {
				if strings.Contains(arg, "services/s1/") {
					return "", "FAIL example.com/studiobuild/services/s1: broken under g1\n", 1
				}
			}
		}
		return "", "", 0
	}
	t.Setenv("DOCKER_HOST", daemon.hostURI)

	repo, _, cp := newStudioBuildHarness(t)

	// 1. Add an executable script (100755) to repo HEAD before StartBuild, and
	// verify commitStagedModuleTree preserves both 100755 executable bits and
	// 120000 symlinks.
	scriptPath := filepath.Join(repo, "scripts", "check.sh")
	require.NoError(t, os.MkdirAll(filepath.Dir(scriptPath), 0o700))
	require.NoError(t, os.WriteFile(scriptPath, []byte("#!/bin/sh\nexit 0\n"), 0o755))
	productionBuildGit(t, repo, "add", "scripts/check.sh")
	productionBuildGit(t, repo, "commit", "-m", "Add executable script")

	head := productionBuildGit(t, repo, "rev-parse", "HEAD")

	// Direct unit proof that commitStagedModuleTree preserves 100755 + 120000 symlinks.
	modeStageDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(modeStageDir, "scripts"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(modeStageDir, "scripts", "check.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
	require.NoError(t, os.Symlink("scripts/check.sh", filepath.Join(modeStageDir, "check-link.sh")))
	modeCommit, err := commitStagedModuleTree(t.Context(), repo, "", head, modeStageDir, filepath.Join(t.TempDir(), "idx"), "Preserve modes and symlinks")
	require.NoError(t, err)
	modeTree := productionBuildGit(t, repo, "ls-tree", modeCommit, "scripts/check.sh", "check-link.sh")
	assert.Contains(t, modeTree, "100755 blob", "commitStagedModuleTree must preserve executable mode")
	assert.Contains(t, modeTree, "120000 blob", "commitStagedModuleTree must preserve symlinks")

	fiveFiles, fiveEval, fiveDeps, goMod := studioFiveServiceDesign(t)
	card := confirmStudioChange(t, cp, "chg-reopen", head, fiveFiles, goMod, fiveDeps, fiveEval)

	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	bCtx := func(slot int) context.Context {
		return WithPrincipal(t.Context(), Principal{
			ID:       studioOwner,
			CallerID: fmt.Sprintf("builder-%d", slot),
			Kind:     CallerBuilder,
		})
	}

	_, err = cp.StartBuild(userCtx, &genhighbay.StartBuildPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)

	// Verify g0 preserved 100755 executable mode on scripts/check.sh.
	g0 := strings.TrimSpace(productionBuildGit(t, repo, "rev-parse", "refs/heads/"+testwriter.BaseBranch(1, 0)))
	treeInfo := productionBuildGit(t, repo, "ls-tree", g0, "scripts/check.sh")
	assert.Contains(t, treeInfo, "100755 blob", "g0 must preserve executable file mode")

	// 2. Unit proof of verifyPreservedGoModRequirements rejecting sibling removal/downgrade
	// and rejecting altered or deleted replace directives.
	prevMod := []byte("module example.com/x\n\ngo 1.24\n\nrequire example.com/lib1 v1.2.0\n\nreplace example.com/lib1 => example.com/lib1-fork v1.2.0\n")
	require.Error(t, verifyPreservedGoModRequirements(prevMod, "module example.com/x\n\ngo 1.24\n"))
	require.Error(t, verifyPreservedGoModRequirements(prevMod, "module example.com/x\n\ngo 1.24\n\nrequire example.com/lib1 v1.1.0\n\nreplace example.com/lib1 => example.com/lib1-fork v1.2.0\n"))
	require.Error(t, verifyPreservedGoModRequirements(prevMod, "module example.com/x\n\ngo 1.24\n\nrequire example.com/lib1 v1.2.0\n"), "removing a replace directive must be refused")
	require.Error(t, verifyPreservedGoModRequirements(prevMod, "module example.com/x\n\ngo 1.24\n\nrequire example.com/lib1 v1.2.0\n\nreplace example.com/lib1 => example.com/other v1.2.0\n"), "altering a replace directive must be refused")
	require.Error(t, verifyPreservedGoModRequirements(prevMod, "module example.com/x\n\ngo 1.24\n\nrequire example.com/lib1 v1.2.0\n\nreplace (\n\texample.com/lib1 => example.com/lib1-fork v1.2.0\n\texample.com/lib2 => example.com/hijack v0.1.0\n)\n"), "adding a new replace directive must be refused")
	require.Error(t, verifyPreservedGoModRequirements(prevMod, "module example.com/x\n\ngo 1.24\n\nrequire example.com/lib1 v1.2.0\n\nreplace (\n\texample.com/lib1 => example.com/evil v1.2.0\n\texample.com/lib1 => example.com/lib1-fork v1.2.0\n)\n"), "duplicate replace directive must be refused")
	require.Error(t, verifyPreservedGoModRequirements(prevMod, "module example.com/x\n\ngo 1.24\n\nrequire example.com/lib1 v1.2.0\n\nreplace example.com/lib1 => example.com/lib1-fork v1.2.0\n\nexclude example.com/sibling v1.0.0\n"), "adding exclude directive must be refused")
	require.Error(t, verifyPreservedGoModRequirements(prevMod, "module example.com/x\n\ngo 1.24\n\nrequire example.com/lib1 v1.2.0\n\nreplace example.com/lib1 => example.com/lib1-fork v1.2.0\n\ngodebug default=go1.21\n"), "adding godebug directive must be refused")
	require.Error(t, verifyPreservedGoModRequirements(prevMod, "module example.com/x\n\ngo 1.24\n\nrequire example.com/lib1 v1.2.0\n\nreplace example.com/lib1 => example.com/lib1-fork v1.2.0\n\nignore ./services/sibling\n"), "adding ignore directive must be refused")
	require.Error(t, verifyPreservedGoModRequirements(prevMod, "module example.com/x\n\ngo 1.23\n\nrequire example.com/lib1 v1.2.0\n\nreplace example.com/lib1 => example.com/lib1-fork v1.2.0\n"), "downgrading go version must be refused")
	require.NoError(t, verifyPreservedGoModRequirements(prevMod, "module example.com/x\n\ngo 1.24\n\nrequire (\n\texample.com/lib1 v1.2.0\n\texample.com/lib2 v0.1.0\n)\n\nreplace example.com/lib1 => example.com/lib1-fork v1.2.0\n"))

	// 3. Join slots 1..4, check s1..s5 cleanly on g0 so AssembledCommit is set at g0.
	assigns := make([]*genhighbay.BuilderAssignment, 5)
	for slot := 1; slot <= 4; slot++ {
		a, aErr := cp.GetBuilderAssignment(bCtx(slot), &genhighbay.GetBuilderAssignmentPayload{ChangeID: card.ChangeID})
		require.NoError(t, aErr)
		assigns[slot] = a
	}
	commitSliceWork(t, assigns[1].WorkingFolder, "s1", "important_work")
	chk1, err := cp.CheckProject(bCtx(1))
	require.NoError(t, err)
	require.True(t, chk1.Passed)

	// Verify verificationInputsCurrent requires exact AssembledCommit on Studio builds.
	cp.mu.RLock()
	savedAtG0, found, loadErr := cp.cards.loadOpenBuild()
	rec, _, recErr := cp.cards.load(card.ChangeID)
	cp.mu.RUnlock()
	require.NoError(t, loadErr)
	require.NoError(t, recErr)
	require.True(t, found)
	assert.False(t, cp.verificationInputsCurrent(rec, savedAtG0, true, verify.Plan{
		RequestRevision: card.RequestRevision,
		CandidateCommit: g0,
		Tests:           verify.TestsWritten,
	}), "unassembled Studio build must not mark verification inputs current")

	// Trigger g0 -> g1 via slot 3 while s1's containerized recheck FAILS!
	mu.Lock()
	failS1Test = true
	mutateGoMod = func(srcDir string) {
		modPath := filepath.Join(srcDir, "go.mod")
		raw, rErr := os.ReadFile(modPath)
		if rErr == nil {
			require.NoError(t, os.WriteFile(modPath, append(raw, []byte("\n// g1 breaking s1\n")...), 0o600))
		}
	}
	mu.Unlock()
	_, err = cp.UpdateDependencies(bCtx(3))
	mu.Lock()
	mutateGoMod = nil
	failS1Test = false
	mu.Unlock()
	require.NoError(t, err)

	// s1 must be demoted from checked with FindingCount == 1; after slot 1 finishes s5
	// and claims reopened s1, GetBuilderAssignment carries Findings AND s1's prior
	// commit ("important-work") is still present on highbay/build-1-s1!
	assignS5, err := cp.GetBuilderAssignment(bCtx(1), &genhighbay.GetBuilderAssignmentPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	require.Equal(t, "s5", *assignS5.ServiceKey)
	commitSliceWork(t, assignS5.WorkingFolder, "s5", "v1")
	chkS5, err := cp.CheckProject(bCtx(1))
	require.NoError(t, err)
	require.True(t, chkS5.Passed)
	assert.Contains(t, chkS5.Message, `Assigned next queued slice "s1"`)

	reopenedS1, err := cp.GetBuilderAssignment(bCtx(1), &genhighbay.GetBuilderAssignmentPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, "s1", *reopenedS1.ServiceKey)
	require.NotEmpty(t, reopenedS1.Findings, "reopened slice assignment must expose transplant failure findings")
	assert.Contains(t, reopenedS1.Findings[0], "broken under g1")

	priorCode, err := os.ReadFile(filepath.Join(reopenedS1.WorkingFolder, "services", "s1", "impl_important_work.go"))
	require.NoError(t, err, "reopened slice branch must preserve prior commits rather than resetting to empty base")
	assert.Contains(t, string(priorCode), "package s1")
}

// TestStudioBuildTestWriterOnlyTriggerVerification verifies that accepting
// tests on a |S| == 0 TestWriterOnly build releases reportMu/workingCopyTurn
// and triggers VerifyChange cleanly without deadlocking.
func TestStudioBuildTestWriterOnlyTriggerVerification(t *testing.T) {
	t.Parallel()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })

	cp, revision := newReportFixture(t, Options{
		TracerProvider:  provider,
		RunsDir:         t.TempDir(),
		WrittenTestRuns: &WrittenTestRuns{Timeout: time.Minute},
	}, &standInCopy{check: accepting})
	cp.mu.Lock()
	saved, found, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.True(t, found)
	saved.StudioBuild = true
	saved.TestWriterOnly = true
	saved.AttemptID = "attempt-tw-only"
	saved.BaseCommits = map[int]string{0: saved.Base}
	saved.AssembledCommit = saved.Base
	saved.Roles = buildRolesTestWriterOnly
	require.NoError(t, cp.cards.saveOpenBuild(saved))
	cp.mu.Unlock()

	_, err = cp.GetTestWriterAssignment(asCaller("alice@example.com", CallerTestWriter), &genhighbay.GetTestWriterAssignmentPayload{ChangeID: "chg"})
	require.NoError(t, err)
	reportTests(t, cp, revision)
	waitForTests(t, cp, genhighbay.TestsKindAccepted)
	span := waitForSpan(t, exporter, "highbay.controlplane.trigger_test_writer_only_verification")
	assert.Equal(t, "highbay.controlplane.trigger_test_writer_only_verification", span.Name)
}

// TestStudioSliceGenerateCodeRefreshesExternalMocksOnly verifies end-to-end
// that calling MCP generate_code on a Studio slice copy:
//   - succeeds cleanly without altering gen/, gen/highbay_manifest.json, or
//     services/<svc>/cmd/<svc>/main.go;
//   - reads immutable gen/highbay_imports.json from the build base commit and
//     regenerates only the assigned service's external client mocks after the
//     Builder updates services/<svc>/clients/<ext>/client.go; and
//   - passes check_project after committing the updated client and mock.
func TestStudioSliceGenerateCodeRefreshesExternalMocksOnly(t *testing.T) {
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)

	repo, _, cp := newStudioBuildHarness(t)
	head := productionBuildGit(t, repo, "rev-parse", "HEAD")

	twoFiles, _, _, goMod := studioTwoServiceDesign(t)
	twoFiles["diagram/model/model.go"] = `package model

import (
	alphadesign "example.com/studiobuild/services/alpha/design"
	betadesign "example.com/studiobuild/services/beta/design"
	. "goa.design/model/dsl"
)

var _ = Design("Studio Build System", "Minimal 2-service Studio build design with external client.", func() {
	ledger := SoftwareSystem("Ledger", "External settlement ledger.", func() {
		Key("ledger")
		External()
	})
	SoftwareSystem("Studio Build System", "Multi-service system.", func() {
		_ = Container(alphadesign.ServiceDef, "Service alpha", func() {
			Key("alpha")
			Uses(ledger, "Reads settlement status")
		})
		_ = Container(betadesign.ServiceDef, "Service beta", func() {
			Key("beta")
		})
	})
	Person("Operator", "Triggers flows.", func() {
		Uses("Studio Build System/Service alpha", "Sends ping", "HTTPS", func() {
			Calls("ping")
		})
	})
})
`
	goSum, err := os.ReadFile(filepath.Join(repo, "go.sum"))
	require.NoError(t, err)
	sysEval, err := cp.evaluator.EvaluateSystem(t.Context(), twoFiles, map[string]string{
		"go.mod": goMod,
		"go.sum": string(goSum),
	})
	require.NoError(t, err)
	card := confirmStudioChange(t, cp, "chg-ext-mocks", head, twoFiles, goMod, sysEval.DesignDeps, sysEval)

	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	builderCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})

	_, err = cp.StartBuild(userCtx, &genhighbay.StartBuildPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)

	assign, err := cp.GetBuilderAssignment(builderCtx, &genhighbay.GetBuilderAssignmentPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, assign.ServiceKey)
	require.Equal(t, "alpha", *assign.ServiceKey)

	manifestPath := filepath.Join(assign.WorkingFolder, "gen", "highbay_manifest.json")
	mainPath := filepath.Join(assign.WorkingFolder, "services", "alpha", "cmd", "alpha", "main.go")
	clientPath := filepath.Join(assign.WorkingFolder, "services", "alpha", "clients", "ledger", "client.go")
	mockPath := filepath.Join(assign.WorkingFolder, "services", "alpha", "clients", "ledger", "mocks", "mock_gen.go")

	manifestBefore, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	mainBefore, err := os.ReadFile(mainPath)
	require.NoError(t, err)

	// 1. Clean slice generate_code must succeed and touch only the slice's external mock.
	cleanRes, err := cp.GenerateCode(builderCtx, &genhighbay.GenerateCodePayload{})
	require.NoError(t, err)
	assert.Equal(t, []string{"services/alpha/clients/ledger/mocks/mock_gen.go"}, cleanRes.FilesWritten)

	// 2. Modify services/alpha/clients/ledger/client.go signature, run generate_code,
	// verify updated mock + untouched gen/highbay_manifest.json and main.go.
	updatedClient := `package ledger

import "context"

// Client talks to the external Ledger system.
type Client interface {
	Fetch(ctx context.Context, id string) (string, error)
}
`
	require.NoError(t, os.WriteFile(clientPath, []byte(updatedClient), 0o600))
	genRes, err := cp.GenerateCode(builderCtx, &genhighbay.GenerateCodePayload{})
	require.NoError(t, err)
	assert.Equal(t, []string{"services/alpha/clients/ledger/mocks/mock_gen.go"}, genRes.FilesWritten)

	mockAfter, err := os.ReadFile(mockPath)
	require.NoError(t, err)
	assert.Contains(t, string(mockAfter), "FetchFunc func(arg0 context.Context, arg1 string) (string, error)")

	manifestAfter, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	assert.Equal(t, manifestBefore, manifestAfter, "gen/highbay_manifest.json must remain untouched")
	mainAfter, err := os.ReadFile(mainPath)
	require.NoError(t, err)
	assert.Equal(t, mainBefore, mainAfter, "services/alpha/cmd/alpha/main.go must remain untouched")

	// 3. Symlink inside external client package is refused before mock generation.
	outsideFile := filepath.Join(t.TempDir(), "host_secret.go")
	require.NoError(t, os.WriteFile(outsideFile, []byte("package ledger\n// secret token\n"), 0o600))
	symlinkPath := filepath.Join(assign.WorkingFolder, "services", "alpha", "clients", "ledger", "leak.go")
	require.NoError(t, os.Symlink(outsideFile, symlinkPath))
	_, symErr := cp.GenerateCode(builderCtx, &genhighbay.GenerateCodePayload{})
	require.Error(t, symErr)
	assert.Equal(t, "unprocessable", goaErrorName(symErr))
	require.NoError(t, os.Remove(symlinkPath))

	// 4. Handwritten mock_gen.go without provenance header and directory
	// obstruction at mock_gen.go are refused as unprocessable (422, not 500).
	savedMock := mockAfter
	require.NoError(t, os.WriteFile(mockPath, []byte("package mocks\n// handwritten\n"), 0o600))
	_, hwErr := cp.GenerateCode(builderCtx, &genhighbay.GenerateCodePayload{})
	require.Error(t, hwErr)
	assert.Equal(t, "unprocessable", goaErrorName(hwErr))
	require.NoError(t, os.Remove(mockPath))
	require.NoError(t, os.Mkdir(mockPath, 0o700))
	_, dirErr := cp.GenerateCode(builderCtx, &genhighbay.GenerateCodePayload{})
	require.Error(t, dirErr)
	assert.Equal(t, "unprocessable", goaErrorName(dirErr))
	require.NoError(t, os.Remove(mockPath))
	require.NoError(t, os.WriteFile(mockPath, savedMock, 0o600))

	// 4b. Invalid external Client interface returns unprocessable with scrubbed paths,
	// and an unapproved local replace in working-copy go.mod is ignored via base pinning.
	require.NoError(t, os.WriteFile(clientPath, []byte("package ledger\ntype Client struct{}\n"), 0o600))
	_, badClientErr := cp.GenerateCode(builderCtx, &genhighbay.GenerateCodePayload{})
	require.Error(t, badClientErr)
	assert.Equal(t, "unprocessable", goaErrorName(badClientErr))
	assert.NotContains(t, badClientErr.Error(), "highbay-extmocks-")
	require.NoError(t, os.WriteFile(clientPath, []byte(updatedClient), 0o600))

	sliceGoModPath := filepath.Join(assign.WorkingFolder, "go.mod")
	sliceGoModBefore, err := os.ReadFile(sliceGoModPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(sliceGoModPath, append(sliceGoModBefore, []byte("\nreplace example.com/probe => /etc\n")...), 0o600))
	pinnedRes, err := cp.GenerateCode(builderCtx, &genhighbay.GenerateCodePayload{})
	require.NoError(t, err, "baseCommit go.mod pinning must ignore unapproved local replace in working copy")
	assert.Equal(t, []string{"services/alpha/clients/ledger/mocks/mock_gen.go"}, pinnedRes.FilesWritten)
	require.NoError(t, os.WriteFile(sliceGoModPath, sliceGoModBefore, 0o600))

	// 5. Commit updated client + mock and verify check_project passes and seals,
	// then claim beta (zero ExternalClients) and verify generate_code succeeds
	// with empty FilesWritten.
	productionBuildGit(t, assign.WorkingFolder, "add",
		"services/alpha/clients/ledger/client.go",
		"services/alpha/clients/ledger/mocks/mock_gen.go",
	)
	productionBuildGit(t, assign.WorkingFolder, "commit", "-m", "Update ledger external client and mock")
	chkRes, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	assert.True(t, chkRes.Passed, "check_project must pass after external mock regeneration: %s", chkRes.Message)

	betaAssign, err := cp.GetBuilderAssignment(builderCtx, &genhighbay.GetBuilderAssignmentPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, betaAssign.ServiceKey)
	require.Equal(t, "beta", *betaAssign.ServiceKey)
	betaGen, err := cp.GenerateCode(builderCtx, &genhighbay.GenerateCodePayload{})
	require.NoError(t, err)
	assert.Empty(t, betaGen.FilesWritten, "service without external clients writes zero mock files")
}
