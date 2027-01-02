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
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// TestCommitStagedModuleTreePreservesGitDirectory writes only the bound
// module, including when a slash and a literal backslash name different trees.
func TestCommitStagedModuleTreePreservesGitDirectory(t *testing.T) {
	const selected = "svc\\v2"
	const sibling = "svc/v2"
	const rawName = "\"raw, name\twith\ncontrols\r.bin"
	const rawBody = "raw\r\n\x00bytes\n"
	const linkTarget = "missing target\n"
	repo := t.TempDir()
	writeWorkspaceFiles(t, repo, map[string]string{
		".gitattributes":              "*.bin filter=fixture\n",
		selected + "/go.mod":          "module example.com/selected\n",
		selected + "/stale.txt":       "remove from selected module\n",
		selected + "/as-dir":          "replaced by a directory\n",
		selected + "/as-file/old.txt": "replaced by a file\n",
		sibling + "/go.mod":           "module example.com/sibling\n",
		sibling + "/keep.txt":         "keep in sibling module\n",
	})
	require.NoError(t, initCommittedFixtureGit(repo))
	base := productionBuildGit(t, repo, "rev-parse", "HEAD")
	productionBuildGit(t, repo, "config", "filter.fixture.clean", "false")
	productionBuildGit(t, repo, "config", "filter.fixture.required", "true")
	root, prefix, err := resolveStarterRepo(t.Context(), filepath.Join(repo, selected))
	require.NoError(t, err)
	require.Equal(t, selected+"/", prefix)
	realIndex := filepath.Join(root, ".git", "index")
	indexBefore, err := os.ReadFile(realIndex)
	require.NoError(t, err)

	scratch := t.TempDir()
	stage := filepath.Join(scratch, "staged module")
	writeWorkspaceFiles(t, stage, map[string]string{
		"go.mod":         "module example.com/selected\n",
		"as-dir/new.txt": "new directory contents\n",
		"as-file":        "new file contents\n",
		rawName:          rawBody,
	})
	require.NoError(t, os.Chmod(filepath.Join(stage, rawName), 0o641))
	require.NoError(t, os.Symlink(linkTarget, filepath.Join(stage, "dangling link")))
	generated, err := commitStagedModuleTree(t.Context(), root, prefix, base, stage,
		filepath.Join(scratch, "index"), "Generate the selected module")
	require.NoError(t, err)
	indexAfter, err := os.ReadFile(realIndex)
	require.NoError(t, err)
	assert.Equal(t, indexBefore, indexAfter)

	assert.Equal(t, base, productionBuildGit(t, repo, "rev-parse", generated+"^"))
	assert.Equal(t, base, productionBuildGit(t, repo, "rev-parse", "HEAD"))
	assert.Empty(t, productionBuildGit(t, repo, "status", "--porcelain"))

	entries, err := lsCommittedTreeEntries(t.Context(), root, generated, prefix)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"go.mod", "as-dir/new.txt", "as-file", rawName, "dangling link"},
		slices.Collect(maps.Keys(entries)))
	assert.Equal(t, "100755", entries[rawName].mode)
	assert.Equal(t, "120000", entries["dangling link"].mode)
	for name, content := range map[string]string{rawName: rawBody, "dangling link": linkTarget} {
		blob, err := runGitRead(t.Context(), root, "cat-file", "blob", generated+":"+prefix+name)
		require.NoError(t, err)
		assert.Equal(t, content, string(blob))
	}
	assert.Equal(t, productionBuildGit(t, repo, "rev-parse", base+":"+sibling),
		productionBuildGit(t, repo, "rev-parse", generated+":"+sibling))
}

// TestBuildTreeGitReportsFailure keeps the failure reason and useful relative
// filename, without reporting the absolute build paths a person cannot open.
func TestBuildTreeGitReportsFailure(t *testing.T) {
	scratch := filepath.Join(t.TempDir(), "private staging folder")
	stage := buildTreePaths{
		repo:   t.TempDir(),
		module: filepath.Join(scratch, "tree"),
		index:  filepath.Join(scratch, "base.index"),
	}
	bin := t.TempDir()
	command := "#!/bin/sh\n" +
		"printf 'ignored stdout\\n'\n" +
		"printf \"fatal: unable to create '%s.lock': No space left on device\\n\" \"$GIT_INDEX_FILE\" >&2\n" +
		"printf \"could not stage '%s'\\n\" \"$FIXTURE_STAGED_FILE\" >&2\n" +
		"exit 128\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(command), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	filename := filepath.Join(stage.module, "source with spaces.go")
	t.Setenv("FIXTURE_STAGED_FILE", filename)

	out, err := stage.git(t.Context(), strings.NewReader(""), "update-index", "-z", "--index-info")
	require.Error(t, err)
	assert.Empty(t, out)
	reason := testwriter.WithoutAbsolutePaths(err.Error())
	assert.Contains(t, reason, "Git update-index failed")
	assert.Contains(t, reason, "unable to create '<build index>.lock': No space left on device")
	assert.Contains(t, reason, "could not stage './source with spaces.go'")
	assert.NotContains(t, reason, "private staging folder")
	assert.NotContains(t, reason, "ignored stdout")

	_, err = os.ReadFile(filename)
	reported := stage.pathError(err)
	require.ErrorIs(t, reported, os.ErrNotExist)
	assert.ErrorContains(t, reported, "open ./source with spaces.go")
	assert.NotContains(t, reported.Error(), "private staging folder")
}

// TestStudioBuildCheckToSealTOCTOUAndDirtyCallerUpdate verifies:
//  1. A commit added while check_project runs against the private source is NEVER
//     sealed with the earlier pre-check pass.
//  2. A dirty caller running update_dependencies stays on prevGen with
//     PendingBaseGen set until it commits and re-runs check_project.
func TestStudioBuildCheckToSealTOCTOUAndDirtyCallerUpdate(t *testing.T) {

	var (
		mu             sync.Mutex
		pauseCheckOnce bool
		checkPaused    = make(chan struct{})
		releaseCheck   = make(chan struct{})
		mutateGoMod    func(srcDir string)
	)
	daemon := newFakeCheckGo(t)
	daemon.onRun = func(c *checkGoCommand) (string, string, int) {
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
			mut(c.Dir)
		}
		return "", "", 0
	}

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.CheckHelper = daemon.checkHelper(t)
		opts.TracerProvider = provider
	})
	head := productionBuildGit(t, repo, "rev-parse", "HEAD")
	twoFiles, twoEval, twoDeps, goMod := studioTwoServiceDesign(t)
	card := confirmStudioChange(t, cp, "chg-toctou", head, twoFiles, goMod, twoDeps, twoEval)

	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	builderCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})

	_, err := addSingleAgreement(cp, userCtx, &genhighbay.BuildAgreement{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)

	assign, err := getBuilderMaterial(cp, builderCtx)
	require.NoError(t, err)
	require.Equal(t, "alpha", *assign.ServiceKey)

	// 1. Check-to-seal TOCTOU: commit impl_before.go, start CheckProject, pause
	// in the private source, commit impl_after.go mid-check -> must NOT seal!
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
	assert.Contains(t, requireCheckCompleted(t, out.res).Message, "changed while check_project ran")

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
case " $* " in
    *" cat-file --batch "*)
        for stage in "$HIGHBAY_TEST_STUDIO_CARDS"/studio-closure-*; do
            if [ -d "$stage/tree" ]; then
                touch "$HIGHBAY_TEST_STUDIO_GIT_MARKER"
                exec sleep 5
            fi
        done
        ;;
esac
exec "$HIGHBAY_TEST_STUDIO_REAL_GIT" "$@"
`), 0o700))
		t.Setenv("HIGHBAY_TEST_STUDIO_REAL_GIT", realGit)
		t.Setenv("HIGHBAY_TEST_STUDIO_GIT_MARKER", marker)
		t.Setenv("HIGHBAY_TEST_STUDIO_CARDS", cp.cards.dir)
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

	beforeUpdate := len(recorder.Ended())
	updRes, err := cp.UpdateDependencies(builderCtx)
	mu.Lock()
	mutateGoMod = nil
	mu.Unlock()
	require.NoError(t, err)
	assert.Contains(t, updRes.Message, "Changes on "+testwriter.SliceBranch(1, "alpha")+" prevent moving")
	assert.Contains(t, updRes.Message, "then call get_builder_assignment")
	assert.NotContains(t, updRes.Message, "call update_dependencies")
	assert.Empty(t, updRes.FilesWritten, "dirty working copy has not received the new base")
	assert.Equal(t, afterCommit, productionBuildGit(t, assign.WorkingFolder, "rev-parse", "HEAD"))
	assertFileContent(t, wipPath, "package alpha\nconst WIP = true\n")
	spans := slices.DeleteFunc(recorder.Ended()[beforeUpdate:], func(span sdktrace.ReadOnlySpan) bool {
		return span.Name() != "highbay.controlplane.update_dependencies"
	})
	require.Len(t, spans, 1)
	assert.Equal(t, codes.Unset, spans[0].Status().Code)
	for _, event := range spans[0].Events() {
		assert.NotEqual(t, "exception", event.Name)
	}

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
	assert.True(t, requireCheckCompleted(t, chkAfterCommit).Passed)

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
	manifest := "module example.com/shop\n\ngo 1.27.3\n"
	productionBuildGit(t, repo, "init")
	productionBuildGit(t, repo, "config", "user.name", "Base Replay Test")
	productionBuildGit(t, repo, "config", "user.email", "base-replay-test@example.test")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte(manifest), 0o600))
	productionBuildGit(t, repo, "add", "go.mod")
	productionBuildGit(t, repo, "commit", "-m", "Record initial manifests")
	saved.Base = strings.TrimSpace(productionBuildGit(t, repo, "rev-parse", "HEAD"))
	saved.Answers = []*genhighbay.ConfirmedAnswer{}
	saved.Examples = []*genhighbay.AcceptanceExample{}
	saved.PreservedBehaviors = []string{}
	saved.AttemptID = "replay"
	saved.BaseCommits = map[int]string{0: saved.Base}
	saved.Slices = []sliceAssignment{{ServiceKey: "one", State: "active", WorkerSlot: 0}}
	saved.WorkerSlots = []savedBuilderWorkerSlot{{Slot: 0, Handle: "builder"}}
	saved.PendingBaseGen = &pendingBaseGeneration{
		Generation: 1,
		GoMod:      manifest + "// Resolved dependencies\n",
	}
	cards, err := openCardStore(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cards.files.Close()) })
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

// TestPreservedGoModKeepsOwnerSettings refuses a Builder's change to what the
// project owner wrote, and names it. It accepts only a toolchain line the go
// command deletes because the go line already selects the same toolchain.
func TestPreservedGoModKeepsOwnerSettings(t *testing.T) {
	t.Parallel()
	const base = "// Deprecated: Use the new store.\nmodule example.com/shop\n\ngo 1.27.0\n\ntoolchain go1.27.2\n\n" +
		"exclude example.com/lib v1.0.0\n\nretract v1.5.0 // Wrong totals.\n"
	custom := strings.Replace(base, "go1.27.2", "go1.27.2-corp", 1)
	unusedCustom := strings.Replace(base, "go1.27.2", "go1.26.0-corp", 1)
	for name, test := range map[string]struct{ base, old, new, refusal string }{
		"notice removed": {base, "// Deprecated: Use the new store.\n", "", `change or remove module notice "Deprecated: Use the new store."`},
		"reason changed": {base, "Wrong totals.", "Withdrawn.", `retract v1.5.0 with reason "Wrong totals."`},
		"exclusion repeated": {
			base, "exclude example.com/lib v1.0.0\n", "exclude example.com/lib v1.0.0\nexclude example.com/lib v1.0.0\n",
			"cannot add exclude example.com/lib v1.0.0",
		},
		"effective toolchain removed":          {base, "toolchain go1.27.2\n", "", `from "go1.27.2" to ""`},
		"toolchain replaced":                   {base, "toolchain go1.27.2", "toolchain go1.27.3", `from "go1.27.2" to "go1.27.3"`},
		"default toolchain removed":            {strings.Replace(base, "go1.27.2", "default", 1), "toolchain default\n", "", `from "default" to ""`},
		"toolchain covered by a newer version": {base, "go 1.27.0\n\ntoolchain go1.27.2\n", "go 1.27.3\n", ""},
		"language toolchain removed": {
			strings.Replace(base, "go 1.27.0\n\ntoolchain go1.27.2", "go 1.27\n\ntoolchain go1.27", 1),
			"toolchain go1.27\n", "", `from "go1.27" to ""`,
		},
		"custom toolchain overridden and removed": {
			custom, "go 1.27.0\n\ntoolchain go1.27.2-corp\n", "go 1.27.3\n", "stop using the project's custom toolchain go1.27.2-corp",
		},
		"custom toolchain overridden and kept": {
			custom, "go 1.27.0", "go 1.27.3", "stop using the project's custom toolchain go1.27.2-corp",
		},
		"custom toolchain still used":       {custom, "go 1.27.0", "go 1.27.2", ""},
		"unused custom toolchain removed":   {unusedCustom, "toolchain go1.26.0-corp\n", "", `from "go1.26.0-corp" to ""`},
		"unused custom toolchain unchanged": {unusedCustom, "go 1.27.0", "go 1.27.3", ""},
	} {
		t.Run(name, func(t *testing.T) {
			require.Contains(t, test.base, test.old)
			err := verifyPreservedGoModRequirements([]byte(test.base), strings.Replace(test.base, test.old, test.new, 1))
			if test.refusal == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, test.refusal)
		})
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

	const platform = "example.com/studiobuild/platform"
	const platformDir = "services/s1/platform"
	var (
		mu          sync.Mutex
		failS1Test  bool
		mutateGoMod func(srcDir string)
	)
	daemon := newFakeCheckGo(t)
	daemon.onRun = func(c *checkGoCommand) (string, string, int) {
		mu.Lock()
		failS1 := failS1Test
		mut := mutateGoMod
		mu.Unlock()
		if len(c.Args) >= 2 && c.Args[0] == "list" && c.Args[1] == "-mod=mod" && mut != nil {
			mut(c.Dir)
		}
		if failS1 && len(c.Args) >= 2 && c.Args[0] == "test" && slices.Contains(c.Args[1:], platform) {
			return "", "FAIL " + platform + ": broken under g1\n", 1
		}
		return "", "", 0
	}

	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) { opts.CheckHelper = daemon.checkHelper(t) })

	// 1. Add an executable script (100755) to repo HEAD before StartBuild, and
	// verify commitStagedModuleTree preserves both 100755 executable bits and
	// 120000 symlinks.
	scriptPath := filepath.Join(repo, "scripts", "check.sh")
	require.NoError(t, os.MkdirAll(filepath.Dir(scriptPath), 0o700))
	require.NoError(t, os.WriteFile(scriptPath, []byte("#!/bin/sh\nexit 0\n"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, platformDir), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, platformDir, "go.mod"),
		[]byte("module "+platform+"\n\ngo 1.24\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, platformDir, "platform.go"), []byte("package platform\n"), 0o600))
	goModPath := filepath.Join(repo, "go.mod")
	rawMod, err := os.ReadFile(goModPath)
	require.NoError(t, err)
	replacement := "\nrequire " + platform + " v0.0.0\nreplace " + platform + " => ./" + platformDir + "\n"
	require.NoError(t, os.WriteFile(goModPath, append(rawMod, replacement...), 0o600))
	productionBuildGit(t, repo, "add", "scripts/check.sh", "go.mod", platformDir+"/go.mod", platformDir+"/platform.go")
	productionBuildGit(t, repo, "commit", "-m", "Add executable script and local platform")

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
	goMod += replacement
	card := confirmStudioChange(t, cp, "chg-reopen", head, fiveFiles, goMod, fiveDeps, fiveEval)

	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	bCtx := func(slot int) context.Context {
		return WithPrincipal(t.Context(), Principal{
			ID:       studioOwner,
			CallerID: fmt.Sprintf("builder-%d", slot),
			Kind:     CallerBuilder,
		})
	}

	_, err = addSingleAgreement(cp, userCtx, &genhighbay.BuildAgreement{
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

	// Repeated godebug keys use last-value-wins semantics in Go: reversing order
	// changes the effective runtime setting and must be refused, while equivalent
	// effective values (e.g. collapsed duplicate key or reordered distinct keys)
	// must be accepted.
	prevDebugMod := []byte("module example.com/x\n\ngo 1.24\n\ngodebug (\n\tpanicnil=0\n\tpanicnil=1\n\tx509sha1=1\n)\n")
	require.Error(t, verifyPreservedGoModRequirements(prevDebugMod, "module example.com/x\n\ngo 1.24\n\ngodebug (\n\tpanicnil=1\n\tpanicnil=0\n\tx509sha1=1\n)\n"), "reversing repeated godebug keys changes effective value and must be refused")
	require.NoError(t, verifyPreservedGoModRequirements(prevDebugMod, "module example.com/x\n\ngo 1.24\n\ngodebug (\n\tx509sha1=1\n\tpanicnil=1\n)\n"), "preserving effective godebug values across keys must be accepted")

	// 3. Join slots 1..4, check s1..s5 cleanly on g0 so AssembledCommit is set at g0.
	assigns := make([]*genhighbay.BuilderAssignment, 5)
	for slot := 1; slot <= 4; slot++ {
		a, aErr := getBuilderMaterial(cp, bCtx(slot))
		require.NoError(t, aErr)
		assigns[slot] = a
	}
	commitSliceWork(t, assigns[1].WorkingFolder, "s1", "important_work")
	const addedTest = platformDir + "/platform_test.go"
	require.NoError(t, os.WriteFile(filepath.Join(assigns[1].WorkingFolder, addedTest),
		[]byte("package platform\n"), 0o600))
	productionBuildGit(t, assigns[1].WorkingFolder, "add", addedTest)
	productionBuildGit(t, assigns[1].WorkingFolder, "commit", "-m", "Check the local platform")
	chk1, err := cp.CheckProject(bCtx(1))
	require.NoError(t, err)
	require.True(t, requireCheckCompleted(t, chk1).Passed)

	// Verify verificationInputsCurrent requires exact AssembledCommit on Studio builds.
	cp.mu.RLock()
	savedAtG0, found, loadErr := cp.cards.loadOpenBuild()
	rec, _, recErr := cp.cards.load(card.ChangeID)
	cp.mu.RUnlock()
	require.NoError(t, loadErr)
	require.NoError(t, recErr)
	require.True(t, found)
	assert.False(t, cp.verificationInputsCurrent(rec, savedAtG0, true, verifyrun.Request{
		Plan: verify.Plan{
			RequestRevision: card.RequestRevision,
			CandidateCommit: g0,
			Tests:           verify.TestsWritten,
		},
	}), "unassembled Studio build must not mark verification inputs current")

	// Trigger g0 -> g1 via slot 3 while s1's Go recheck FAILS!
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
	assignS5, err := getBuilderMaterial(cp, bCtx(1))
	require.NoError(t, err)
	require.Equal(t, "s5", *assignS5.ServiceKey)
	commitSliceWork(t, assignS5.WorkingFolder, "s5", "v1")
	chkS5, err := cp.CheckProject(bCtx(1))
	require.NoError(t, err)
	chkS5Done := requireCheckCompleted(t, chkS5)
	require.True(t, chkS5Done.Passed)
	assert.Contains(t, chkS5Done.Message, `Assigned next queued slice "s1"`)

	reopenedS1, err := getBuilderMaterial(cp, bCtx(1))
	require.NoError(t, err)
	assert.Equal(t, "s1", *reopenedS1.ServiceKey)
	require.NotEmpty(t, reopenedS1.Findings, "reopened slice assignment must expose transplant failure findings")
	assert.Contains(t, reopenedS1.Findings[0], "broken under g1")

	priorCode, err := os.ReadFile(filepath.Join(reopenedS1.WorkingFolder, "services", "s1", "impl_important_work.go"))
	require.NoError(t, err, "reopened slice branch must preserve prior commits rather than resetting to empty base")
	assert.Contains(t, string(priorCode), "package s1")
}

// TestStudioBuildReadyTriggerVerification verifies that accepting tests on both
// a |S| == 0 TestWriterOnly build and an assembled multi-service Studio build
// releases reportMu/workingCopyTurn and reconciles automatic verification
// without needing a Builder polling loop.
func TestStudioBuildReadyTriggerVerification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		testWriterOnly bool
	}{
		{name: "test_writer_only", testWriterOnly: true},
		{name: "assembled_builder_and_tester", testWriterOnly: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			previousTestsBase := saved.testsBaseCommit()
			if err == nil && found {
				saved.TestWriterOnly = tc.testWriterOnly
				saved.AttemptID = "attempt-" + tc.name
				inventory := strings.ReplaceAll(shopInventoryFixture, "shop", "svc")
				base := writeAssignmentInventoryFixture(t, cp, saved.Base, inventory)
				saved.BaseCommits = map[int]string{0: base}
				saved.AssembledCommit = base
				saved.Targets[0].BaseCommit = base
				if tc.testWriterOnly {
					saved.Roles = buildRolesTestWriterOnly
					saved.Slices, saved.WorkerSlots = nil, nil
				} else {
					saved.Roles = buildRolesBuilderAndTestWriter
					saved.WorkerSlots = []savedBuilderWorkerSlot{{Slot: 0, Handle: "builder-1"}}
					saved.Slices = []sliceAssignment{{
						ServiceKey:  "svc",
						State:       "checked",
						WorkerSlot:  0,
						SliceCommit: base,
						TreeDigest:  saved.Base,
						ProofDigest: "proof-v1",
					}}
				}
				err = cp.cards.saveOpenBuild(saved)
			}
			cp.mu.Unlock()
			require.NoError(t, err)
			require.True(t, found)
			tests, found, err := testwriter.OpenCopy(t.Context(), cp.currentWorkspaceDir(), testwriter.TestsRole)
			require.NoError(t, err)
			require.True(t, found)
			outcome, _, _, err := tests.RebaseSliceOntoBase(t.Context(), testwriter.TestsRole,
				testwriter.TestsRole.Branch(saved.Number), saved.testsBaseCommit(), "", []string{previousTestsBase},
				cp.copyJournal(saved, testerCopySlot))
			require.NoError(t, err)
			require.Equal(t, testwriter.SliceRebased, outcome, "Tester should start from the same committed base as the target")

			if !tc.testWriterOnly {
				// Assembled Studio build waiting on Tester owes Builder zero polling work.
				builderCtx := WithPrincipal(t.Context(), Principal{
					ID: "alice@example.com", CallerID: saved.WorkerSlots[0].Handle, Kind: CallerBuilder,
				})
				work, err := builderStateForTest(cp, builderCtx)
				require.NoError(t, err)
				assert.Equal(t, genhighbay.BuilderWorkKindWaiting, work.kind)
				assert.Equal(t, "accepted_tests", work.reason)
			}

			_, err = getTestWriterOutcome(cp, asCaller("alice@example.com", CallerTestWriter))
			require.NoError(t, err)
			reportTests(t, cp, revision)
			waitForTests(t, cp, genhighbay.WrittenTestProgressKindAccepted)
			span := waitForSpan(t, exporter, "highbay.controlplane.reconcile_auto_verification")
			assert.Equal(t, "highbay.controlplane.reconcile_auto_verification", span.Name)
		})
	}
}

// TestStudioSliceGenerateCodeRefreshesExternalMocksOnly verifies end-to-end
// through ControlPlane.GenerateCode and ControlPlane.CheckProject on a Studio
// slice copy that:
//   - generate_code succeeds cleanly without altering gen/,
//     gen/highbay_manifest.json, or services/<svc>/cmd/<svc>/main.go;
//   - generate_code reads immutable gen/highbay_imports.json from the build
//     base commit and regenerates only the assigned service's external client
//     mocks after the Builder updates services/<svc>/clients/<ext>/client.go;
//   - check_project rejects a compiling but stale external mock (and forbidden
//     cross-service imports) in both working-tree and clean-commit modes
//     without modifying the stale mock or sealing the slice;
//   - regenerating via generate_code causes check_project to pass and seal; and
//   - a repair of this build still regenerates its mock after the user agrees
//     to a newer version of the request.
func TestStudioSliceGenerateCodeRefreshesExternalMocksOnly(t *testing.T) {

	daemon := newFakeCheckGo(t)
	runsDir, reportDir := realTempDir(t), realTempDir(t)

	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.CheckHelper = daemon.checkHelper(t)
		opts.RunsDir = runsDir
		opts.WrittenTestRuns = &WrittenTestRuns{
			ReportDir: reportDir, Command: []string{"/bin/sh", "-c", "exit 0", "sh"}, Timeout: time.Hour,
		}
	})
	const platform = "example.com/studiobuild/platform"
	const platformDir = "services/alpha/platform"
	const independentDir = "services/alpha/proof"
	replacement := "\nrequire " + platform + " v0.0.0\nreplace " + platform + " => ./" + platformDir + "\n"
	for name, content := range map[string]string{
		platformDir + "/go.mod":           "module " + platform + "\n\ngo 1.24\n",
		platformDir + "/platform.go":      "package platform\n",
		platformDir + "/ledgerapi/api.go": "package ledgerapi\n",
		independentDir + "/go.mod":        "module example.com/studio-proof\n\ngo 1.24\n",
		independentDir + "/proof.go":      "package proof\n",
		"services/alpha/platform_use.go":  "package alpha\nimport _ \"" + platform + "\"\n",
	} {
		filename := filepath.Join(repo, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(filename), 0o700))
		require.NoError(t, os.WriteFile(filename, []byte(content), 0o600))
	}
	rootMod := filepath.Join(repo, "go.mod")
	originalGoMod, err := os.ReadFile(rootMod)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(rootMod, append(originalGoMod, replacement...), 0o600))
	productionBuildGit(t, repo, "add", "go.mod", platformDir+"/go.mod", platformDir+"/platform.go",
		platformDir+"/ledgerapi/api.go", independentDir+"/go.mod", independentDir+"/proof.go", "services/alpha/platform_use.go")
	productionBuildGit(t, repo, "commit", "-m", "Add the existing platform module and independent proof")
	head := productionBuildGit(t, repo, "rev-parse", "HEAD")

	twoFiles := studioTwoServiceFiles()
	goMod := string(originalGoMod) + replacement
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
	root, err := os.OpenRoot(repo)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	sysEval, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{Authored: twoFiles, Manifests: map[string]string{
		"go.mod": goMod,
		"go.sum": string(goSum),
	}, Source: designeval.SourceFromRoot(root)})
	require.NoError(t, err)
	card := confirmStudioChange(t, cp, "chg-ext-mocks", head, twoFiles, goMod, sysEval.DesignDeps, sysEval)

	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	builderCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})

	_, err = addSingleAgreement(cp, userCtx, &genhighbay.BuildAgreement{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)

	assign, err := getBuilderMaterial(cp, builderCtx)
	require.NoError(t, err)
	require.NotNil(t, assign.ServiceKey)
	require.Equal(t, "alpha", *assign.ServiceKey)

	// A dirty edit in an independent module is refused before any build.
	independentEdit := filepath.Join(assign.WorkingFolder, independentDir, "new.go")
	require.NoError(t, os.WriteFile(independentEdit, []byte("package proof\n"), 0o600))
	independentCheck, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	independentResult := requireCheckCompleted(t, independentCheck)
	assert.False(t, independentResult.Passed)
	assert.Contains(t, independentResult.Message, "independent Go module "+independentDir)
	require.NoError(t, os.Remove(independentEdit))

	// A forbidden dependency hidden in a replaced package is still an import
	// violation, even though root go test ./... would skip that nested module.
	ilegalImport := filepath.Join(assign.WorkingFolder, platformDir, "leak.go")
	require.NoError(t, os.WriteFile(ilegalImport,
		[]byte("package platform\nimport _ \"example.com/studiobuild/services/beta\"\n"), 0o600))
	importCheck, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	importResult := requireCheckCompleted(t, importCheck)
	assert.False(t, importResult.Passed)
	assert.Contains(t, importResult.Message, "from another service")
	require.NoError(t, os.Remove(ilegalImport))

	// The fixture forwards this one selected package test to the real
	// Go command in the exact copied source tree. Its failure reaches the slice.
	brokenTest := filepath.Join(assign.WorkingFolder, platformDir, "platform_test.go")
	require.NoError(t, os.WriteFile(brokenTest, []byte("package platform\nimport \"testing\"\nfunc TestPlatform(t *testing.T) { t.Fatal(\"changed platform test failed\") }\n"), 0o600))
	daemon.setOnRun(func(container *checkGoCommand) (string, string, int) {
		if len(container.Args) == 0 || container.Args[0] != "test" || !slices.Contains(container.Args, platform) {
			return "", "", 0
		}
		cmd := exec.CommandContext(t.Context(), "go", "test", "-count=1", platform)
		cmd.Dir = container.Dir
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=readonly", "GOPROXY=off")
		output, err := cmd.CombinedOutput()
		if err != nil {
			return "", string(output), 1
		}
		return string(output), "", 0
	})
	testCheck, err := cp.CheckProject(builderCtx)
	daemon.setOnRun(nil)
	require.NoError(t, err)
	testResult := requireCheckCompleted(t, testCheck)
	assert.False(t, testResult.Passed)
	assert.Contains(t, testResult.Message, "changed platform test failed")
	assert.Contains(t, daemon.lastTestArgs(), platform)
	require.NoError(t, os.Remove(brokenTest))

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

import (
	"context"
	_ "example.com/studiobuild/platform/ledgerapi"
)

// Client talks to the external Ledger system.
type Client interface {
	Fetch(ctx context.Context, id string) (string, error)
}

`
	require.NoError(t, os.WriteFile(clientPath, []byte(updatedClient), 0o600))
	localSDK := filepath.Join(assign.WorkingFolder, platformDir, "ledgerapi", "api.go")
	require.NoError(t, os.WriteFile(localSDK, []byte("this working-tree copy must not be evaluated"), 0o600))
	genRes, err := cp.GenerateCode(builderCtx, &genhighbay.GenerateCodePayload{})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(localSDK, []byte("package ledgerapi\n"), 0o600))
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

	// 5. Stale compiling external mock (fixed return values instead of forwarding)
	// must be rejected by check_project in BOTH working-tree mode AND clean-commit
	// mode while preserving the stale mock bytes untouched and refusing to seal.
	staleCompilingMock := `// Code generated by highbay; DO NOT EDIT.

package mocks

import (
	"context"
	owner "example.com/studiobuild/services/alpha/clients/ledger"
)

// Client implements the authored external client interface.
type Client struct {
	FetchFunc func(arg0 context.Context, arg1 string) (string, error)
}

var _ owner.Client = (*Client)(nil)

// Fetch returns fixed values instead of forwarding to FetchFunc.
func (c *Client) Fetch(arg0 context.Context, arg1 string) (string, error) {
	return "fixed", nil
}
`
	require.NoError(t, os.WriteFile(mockPath, []byte(staleCompilingMock), 0o600))
	wtStaleChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	wtStaleDone := requireCheckCompleted(t, wtStaleChk)
	assert.False(t, wtStaleDone.Passed, "working-tree check_project must reject stale compiling mock")
	assert.Contains(t, wtStaleDone.Message, "external client mock is outdated")
	preservedStale, err := os.ReadFile(mockPath)
	require.NoError(t, err)
	assert.Equal(t, staleCompilingMock, string(preservedStale), "failed check_project must preserve stale mock bytes")

	// Commit the stale compiling mock cleanly and confirm clean-commit mode also
	// rejects it and refuses to seal alpha.
	productionBuildGit(t, assign.WorkingFolder, "add",
		"services/alpha/clients/ledger/client.go",
		"services/alpha/clients/ledger/mocks/mock_gen.go",
	)
	productionBuildGit(t, assign.WorkingFolder, "commit", "-m", "Commit stale ledger mock")
	cleanStaleChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	cleanStaleDone := requireCheckCompleted(t, cleanStaleChk)
	assert.False(t, cleanStaleDone.Passed, "clean-commit check_project must reject stale compiling mock")
	assert.Contains(t, cleanStaleDone.Message, "external client mock is outdated")
	stillAlpha, err := getBuilderMaterial(cp, builderCtx)
	require.NoError(t, err)
	require.NotNil(t, stillAlpha.ServiceKey)
	assert.Equal(t, "alpha", *stillAlpha.ServiceKey, "rejected stale mock must not seal alpha")

	// 5b. Forbidden cross-service import in services/alpha/ is rejected by check_project
	// in both working-tree mode and clean-commit mode without sealing alpha.
	leakPath := filepath.Join(assign.WorkingFolder, "services", "alpha", "cross_service_leak.go")
	require.NoError(t, os.WriteFile(leakPath, []byte("package alpha\n\nimport _ \"example.com/studiobuild/services/beta\"\n"), 0o600))
	leakChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	leakDone := requireCheckCompleted(t, leakChk)
	assert.False(t, leakDone.Passed, "working-tree check_project must reject forbidden cross-service import")
	assert.Contains(t, leakDone.Message, "from another service")

	// Also commit the cross-service import on a clean tree and confirm clean-commit
	// mode rejects it without sealing alpha.
	productionBuildGit(t, assign.WorkingFolder, "add", "services/alpha/cross_service_leak.go")
	productionBuildGit(t, assign.WorkingFolder, "commit", "-m", "Commit cross-service import leak")
	cleanLeakChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	cleanLeakDone := requireCheckCompleted(t, cleanLeakChk)
	assert.False(t, cleanLeakDone.Passed, "clean-commit check_project must reject forbidden cross-service import")
	assert.Contains(t, cleanLeakDone.Message, "from another service")
	stillAlphaLeak, err := getBuilderMaterial(cp, builderCtx)
	require.NoError(t, err)
	require.NotNil(t, stillAlphaLeak.ServiceKey)
	assert.Equal(t, "alpha", *stillAlphaLeak.ServiceKey, "rejected cross-service import must not seal alpha")
	productionBuildGit(t, assign.WorkingFolder, "rm", "services/alpha/cross_service_leak.go")
	productionBuildGit(t, assign.WorkingFolder, "commit", "-m", "Remove cross-service import leak")

	// 5c. Working-tree security preflight runs BEFORE any Go command:
	// tampered go.mod, deleted go.mod (even while eval/go.mod exists), and
	// symlinks outside services/ are all refused before starting Go and
	// zero host file content leakage.
	commandCount := func() int {
		daemon.mu.Lock()
		defer daemon.mu.Unlock()
		return len(daemon.commands)
	}
	beforePreflight := commandCount()
	require.NoError(t, os.WriteFile(sliceGoModPath, append(sliceGoModBefore, []byte("\nreplace example.com/probe => /etc\n")...), 0o600))
	tamperedModChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	assert.False(t, requireCheckCompleted(t, tamperedModChk).Passed)
	assert.Equal(t, beforePreflight, commandCount(), "tampered working-tree go.mod must fail preflight before starting Go")
	assert.Empty(t, mustOpenBuildFile(t, cp).CopyReviews, "an out-of-scope path on the assigned branch remains a failed check")
	require.NoError(t, os.WriteFile(sliceGoModPath, sliceGoModBefore, 0o600))

	require.NoError(t, os.Remove(sliceGoModPath))
	deletedModChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	assert.False(t, requireCheckCompleted(t, deletedModChk).Passed)
	assert.Equal(t, beforePreflight, commandCount(), "deleted working-tree go.mod must fail preflight without running Go in eval/")
	require.NoError(t, os.WriteFile(sliceGoModPath, sliceGoModBefore, 0o600))

	outsideSecret := filepath.Join(t.TempDir(), "host_secret.txt")
	require.NoError(t, os.WriteFile(outsideSecret, []byte("UNIQUE_HOST_SECRET_DO_NOT_LEAK\n"), 0o600))
	docsLeakDir := filepath.Join(assign.WorkingFolder, "docs", "leak")
	require.NoError(t, os.MkdirAll(docsLeakDir, 0o700))
	require.NoError(t, os.Symlink(outsideSecret, filepath.Join(docsLeakDir, "secret.go")))
	symlinkChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	symlinkDone := requireCheckCompleted(t, symlinkChk)
	assert.False(t, symlinkDone.Passed)
	assert.Equal(t, beforePreflight, commandCount(), "symlink outside services/ must fail preflight before running any Go command or package loader")
	assert.NotContains(t, symlinkDone.Message, "UNIQUE_HOST_SECRET_DO_NOT_LEAK")
	require.NoError(t, os.RemoveAll(docsLeakDir))

	// Nested go.mod under services/alpha/sub/ and uncommitted go.work must both
	// fail preflight before starting Go; tampered eval/go.mod must never
	// run Go in eval/ and must still fail slice ownership.
	nestedDir := filepath.Join(assign.WorkingFolder, "services", "alpha", "sub")
	require.NoError(t, os.MkdirAll(nestedDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(nestedDir, "go.mod"), []byte("module example.com/rogue\n\ngo 1.24\n"), 0o600))
	nestedModChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	nestedModDone := requireCheckCompleted(t, nestedModChk)
	assert.False(t, nestedModDone.Passed)
	assert.Contains(t, nestedModDone.Message, "services/alpha/sub/go.mod")
	nestedOut, err := cp.ReadCheckOutput(builderCtx, &genhighbay.ReadCheckOutputPayload{OpID: new(nestedModChk.OpID)})
	require.NoError(t, err)
	assert.Contains(t, nestedOut.Text, "nested Go modules are not allowed")
	assert.Equal(t, beforePreflight, commandCount(), "nested go.mod under services/ must fail preflight before starting Go")
	assert.False(t, testwriter.IsSliceWritablePath(importguard.HighbayServiceLocation("alpha"), "services/alpha/sub/go.mod", nil))
	assert.False(t, testwriter.IsSliceWritablePath(importguard.HighbayServiceLocation("alpha"), "services/alpha/go.work", nil))
	require.NoError(t, os.RemoveAll(nestedDir))

	goWorkPath := filepath.Join(assign.WorkingFolder, "go.work")
	require.NoError(t, os.WriteFile(goWorkPath, []byte("go 1.24\n\nuse .\n"), 0o600))
	_, err = getBuilderMaterial(cp, builderCtx)
	require.NoError(t, err)
	goWorkChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	goWorkDone := requireCheckCompleted(t, goWorkChk)
	assert.False(t, goWorkDone.Passed)
	assert.Contains(t, goWorkDone.Message, "go.work")
	goWorkOut, err := cp.ReadCheckOutput(builderCtx, &genhighbay.ReadCheckOutputPayload{OpID: new(goWorkChk.OpID)})
	require.NoError(t, err)
	assert.Contains(t, goWorkOut.Text, "Go workspace files are not allowed")
	assert.Equal(t, beforePreflight, commandCount(), "working-tree go.work must fail preflight before starting Go")
	require.NoError(t, os.Remove(goWorkPath))

	evalGoModPath := filepath.Join(assign.WorkingFolder, "eval", "go.mod")
	evalGoModBefore, err := os.ReadFile(evalGoModPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(evalGoModPath, []byte("module example.com/tampered-eval\n\ngo 1.24\n"), 0o600))
	beforeEvalTamper := commandCount()
	tamperedEvalChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	assert.False(t, requireCheckCompleted(t, tamperedEvalChk).Passed)
	daemon.mu.Lock()
	for _, c := range daemon.commands[beforeEvalTamper:] {
		assert.NotContains(t, c.Dir, "/eval", "Studio slice check must never execute Go commands inside eval/")
		assert.Contains(t, c.Env, "GOWORK=off", "Studio slice commands must enforce GOWORK=off")
	}
	daemon.mu.Unlock()
	require.NoError(t, os.WriteFile(evalGoModPath, evalGoModBefore, 0o600))

	// Diagnostics use source-relative names even when the scratch path is a link.
	t.Run("relative_import_diagnostics", func(t *testing.T) {
		realScratch := realTempDir(t)
		linkScratch := filepath.Join(t.TempDir(), "link-mod")
		require.NoError(t, os.Symlink(realScratch, linkScratch))
		scrubbed := scrubCheckGuardText("error in "+filepath.Join(realScratch, "services/alpha/a.go"), linkScratch, t.TempDir())
		assert.Equal(t, "error in services/alpha/a.go", scrubbed)
	})

	// 6. Regenerate external mock via generate_code, confirm working-tree
	// check_project now passes, then commit and confirm clean-commit check_project
	// passes and seals alpha; finally claim beta (zero ExternalClients) and verify
	// generate_code succeeds with empty FilesWritten.
	regenRes, err := cp.GenerateCode(builderCtx, &genhighbay.GenerateCodePayload{})
	require.NoError(t, err)
	assert.Equal(t, []string{"services/alpha/clients/ledger/mocks/mock_gen.go"}, regenRes.FilesWritten)

	wtRegenChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	wtRegenDone := requireCheckCompleted(t, wtRegenChk)
	assert.True(t, wtRegenDone.Passed, "working-tree check_project must pass after mock regeneration: %s", wtRegenDone.Message)
	assert.Contains(t, wtRegenDone.Message, "uncommitted files were present when check_project started")

	productionBuildGit(t, assign.WorkingFolder, "add",
		"services/alpha/clients/ledger/mocks/mock_gen.go",
	)
	productionBuildGit(t, assign.WorkingFolder, "commit", "-m", "Regenerate ledger external mock")
	chkRes, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	chkResDone := requireCheckCompleted(t, chkRes)
	assert.True(t, chkResDone.Passed, "clean-commit check_project must pass and seal after external mock regeneration: %s", chkResDone.Message)

	betaAssign, err := getBuilderMaterial(cp, builderCtx)
	require.NoError(t, err)
	require.NotNil(t, betaAssign.ServiceKey)
	require.Equal(t, "beta", *betaAssign.ServiceKey)
	betaGen, err := cp.GenerateCode(builderCtx, &genhighbay.GenerateCodePayload{})
	require.NoError(t, err)
	assert.Empty(t, betaGen.FilesWritten, "service without external clients writes zero mock files")

	// 7. The user agrees to a newer version while this build is open, and then
	// its verification fails. The build keeps its own version, so its Builder
	// can change the external client and refresh the mock to repair it.
	betaCheck, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	betaDone := requireCheckCompleted(t, betaCheck)
	require.True(t, betaDone.Passed, betaDone.Message)
	newer := agreeNewerFixture(t, cp, buildAgreement{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision})
	saveFailedRunFixture(t, cp, runsDir, reportDir)
	// Both services reopen. The one in the working copy comes first and needs
	// no change; the other follows.
	first, err := getBuilderMaterial(cp, builderCtx)
	require.NoError(t, err)
	require.NotNil(t, first.ServiceKey)
	require.Equal(t, "beta", *first.ServiceKey)
	firstCheck, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	firstDone := requireCheckCompleted(t, firstCheck)
	require.True(t, firstDone.Passed, firstDone.Message)
	repair, err := getBuilderMaterial(cp, builderCtx)
	require.NoError(t, err)
	require.NotNil(t, repair.ServiceKey)
	require.Equal(t, "alpha", *repair.ServiceKey)
	require.Equal(t, card.RequestRevision, repair.RequestRevision, "the repair is for the build's version")
	require.NotEqual(t, newer.RequestRevision, repair.RequestRevision)
	require.False(t, repair.InForce, "a newer version is agreed")

	repairedClient := strings.Replace(updatedClient, "id string)", "id string, retry bool)", 1)
	repairedPath := filepath.Join(repair.WorkingFolder, "services", "alpha", "clients", "ledger", "client.go")
	require.NoError(t, os.WriteFile(repairedPath, []byte(repairedClient), 0o600))
	staleRepair, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	staleRepairDone := requireCheckCompleted(t, staleRepair)
	require.False(t, staleRepairDone.Passed)
	require.Contains(t, staleRepairDone.Message, "Run generate_code before checking again")
	repairGen, err := cp.GenerateCode(builderCtx, &genhighbay.GenerateCodePayload{})
	require.NoError(t, err, "the call the check names works for the build's version")
	assert.Equal(t, []string{"services/alpha/clients/ledger/mocks/mock_gen.go"}, repairGen.FilesWritten)
	repairCheck, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	repairDone := requireCheckCompleted(t, repairCheck)
	assert.True(t, repairDone.Passed, repairDone.Message)
}

// saveFailedRunFixture accepts the open build's tests and saves a completed
// verification run of its assembled commit that failed, so the Builder's next
// assignment read reopens the build's services for repair.
func saveFailedRunFixture(t *testing.T, cp *ControlPlane, runsDir, reportDir string) {
	t.Helper()
	build := mustOpenBuildFile(t, cp)
	require.NotEmpty(t, build.AssembledCommit, "every service passed its check")
	checkedAt := time.Now().UTC()
	build.ReportNumber = 1
	build.TestWriter = testWriterAssignment{
		State: testsAccepted, Commit: strings.Repeat("b", 40), CheckedAt: checkedAt, Read: true,
	}
	report := failingReport(t, build.RequestRevision, build.AssembledCommit, reportSpec{
		SuiteID: "repair_suite", SuiteCommit: build.TestWriter.Commit, Environment: "sim",
		Artifacts: map[string]string{"alpha": strings.Repeat("a", 64)},
	})
	// The run is on disk before the tests count as accepted, so Highbay finds
	// its result instead of starting a run of its own.
	writeStudioRunOnDisk(t, runsDir, reportDir, verifyrun.Run{
		Request: verifyrun.Request{
			RunID: verifyrun.NewRunID(), Owner: studioOwner, ChangeID: build.ChangeID,
			AcceptedAt: checkedAt, Timeout: time.Minute,
			Plan: verify.Plan{
				Tests: verify.TestsWritten, BaseCommit: build.testsBaseCommit(), CandidateCommit: build.AssembledCommit,
				RequestRevision: build.RequestRevision, SuiteCommit: build.TestWriter.Commit, ReportDir: reportDir,
			},
			StoryContext: verifyrun.StoryContext{
				State: verifyrun.StoryRecorded, BuildNumber: build.Number, BuildStartedAt: build.StartedAt,
				TargetID: build.newestAcceptedTarget().ID, BaseGeneration: &build.BaseGeneration,
			},
		},
		State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: report},
	})
	cp.mu.Lock()
	err := cp.cards.saveOpenBuild(build)
	cp.mu.Unlock()
	require.NoError(t, err)
}

// TestStudioBuildAutoVerifyRestartDedupeAndFailure proves the level-triggered
// automatic verification invariants:
//   - saving a ready Studio build and restarting ControlPlane reconciles and
//     starts exactly one verification run via resumeSavedBuildSetup;
//   - concurrent reconcileAutoVerification calls atomically dedupe under
//     studioRunMu and start exactly one run;
//   - an automatic start failure is persisted on the open build (reason +
//     failed_at), surfaced on BuildTargetProgress.AutoVerifyFailure without
//     waking Builder polling, preserved across restart, and cleared by the next
//     successful verification start.
func TestStudioBuildAutoVerifyRestartDedupeAndFailure(t *testing.T) {
	manifests := studioVerificationManifests(t)
	twoFiles := studioTwoServiceFiles()

	// Seed the Studio repository and open build once so all three subtests
	// exercise the real contract gate and verification runner with fresh runsDirs.
	buildCacheDir := testmodule.CompilerCache(t)
	reportDir := realTempDir(t)
	seedRunsDir := realTempDir(t)
	repo, _, seedCP := newStudioBuildHarness(t, func(opts *Options) {
		opts.RunsDir = seedRunsDir
		opts.BuildCacheDir = buildCacheDir
		opts.WrittenTestRuns = &WrittenTestRuns{
			ReportDir: reportDir,
			Command:   []string{"/bin/sh", "-c", "sleep 0.3", "sh"},
			Timeout:   time.Hour,
		}
	})
	writeWorkspaceFiles(t, repo, manifests)
	productionBuildGit(t, repo, "add", "go.mod", "go.sum")
	productionBuildGit(t, repo, "commit", "-q", "-m", "Include highbay runtime module")
	head := strings.TrimSpace(productionBuildGit(t, repo, "rev-parse", "HEAD"))

	sysEval, err := seedCP.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{Authored: twoFiles, Manifests: manifests})
	require.NoError(t, err)

	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	card := confirmStudioChange(t, seedCP, "chg-auto-verify", head, twoFiles, manifests["go.mod"], sysEval.DesignDeps, sysEval)
	_, err = addSingleAgreement(seedCP, userCtx, &genhighbay.BuildAgreement{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)

	saved := mustOpenBuildFile(t, seedCP)
	g0 := saved.BaseCommits[0]
	targetID := saved.newestAcceptedTarget().ID

	// Commit a clean candidate descending from g0 without altering immutable design/gen files.
	productionBuildGit(t, repo, "checkout", "-q", "-B", testwriter.BuilderRole.Branch(saved.Number), g0)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "services", "alpha", "impl.go"), []byte("package alpha\n\nconst Ready = true\n"), 0o600))
	productionBuildGit(t, repo, "add", "services/alpha/impl.go")
	productionBuildGit(t, repo, "commit", "-q", "-m", "Implement alpha")
	candidate := productionBuildGit(t, repo, "rev-parse", "HEAD")
	productionBuildGit(t, repo, "checkout", "-q", "main")

	// Commit an accepted tests tree inside the existing .highbay-tests worktree.
	testsWorktree := filepath.Join(repo, testwriter.Folder)
	require.NoError(t, os.MkdirAll(filepath.Join(testsWorktree, "eval", "gen", "cmd", "studiobuild-evals"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(testsWorktree, "eval", "go.mod"), []byte("module example.com/studiobuild/eval\n\ngo 1.27.3\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(testsWorktree, "eval", "gen", "cmd", "studiobuild-evals", "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o600))
	productionBuildGit(t, testsWorktree, "add", "eval/go.mod", "eval/gen/cmd/studiobuild-evals/main.go")
	productionBuildGit(t, testsWorktree, "commit", "-q", "-m", "Accept tests")
	testsCommit := productionBuildGit(t, testsWorktree, "rev-parse", "HEAD")

	checkedAt := time.Now().UTC()
	saved.AssembledCommit = candidate
	for i := range saved.Slices {
		sl := &saved.Slices[i]
		sl.State = "checked"
		sl.SliceCommit = candidate
		sl.TreeDigest = productionBuildGit(t, repo, "rev-parse", candidate+":services/"+sl.ServiceKey)
		sl.ProofDigest = computeSliceProofDigest(saved.AttemptID, saved.BaseGeneration, sl.ServiceKey, sl.SliceCommit, sl.TreeDigest, "auto-verify-fixture")
		sl.LastCheckAt = &checkedAt
	}
	saved.ReportNumber = 1
	saved.TestWriter = testWriterAssignment{
		State:     testsAccepted,
		Commit:    testsCommit,
		CheckedAt: checkedAt,
	}
	seedCP.mu.Lock()
	saveErr := seedCP.cards.saveOpenBuild(saved)
	seedCP.mu.Unlock()
	require.NoError(t, saveErr)
	cardsDir := seedCP.cards.dir
	workspace := seedCP.activeWorkspaceDir

	// Before any verification run exists on disk (the window while automatic
	// verification prepares and checks candidate contracts), an assembled Studio
	// build with accepted tests must owe Builder zero polling work or wakeups.
	preStartBuilder := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})
	preStartList, preListErr := builderStateForTest(seedCP, preStartBuilder)
	require.NoError(t, preListErr)
	assert.Equal(t, "verification", preStartList.reason)
	preStartAssign, preAssignErr := seedCP.assignmentGenerations(t.Context())
	require.NoError(t, preAssignErr)
	assert.False(t, preStartAssign.BuilderHasWork)

	// Close seedCP while zero runs exist so each subtest reopens cardsDir with a fresh runsDir.
	require.NoError(t, seedCP.Close())

	openServer := func(t *testing.T, runsDir string, cmd []string) *ControlPlane {
		t.Helper()
		cp, openErr := newControlPlaneFixture(Options{
			CardsDir:      cardsDir,
			WorkspaceDir:  workspace,
			RunsDir:       runsDir,
			BuildCacheDir: buildCacheDir,
			WrittenTestRuns: &WrittenTestRuns{
				ReportDir: reportDir,
				Command:   cmd,
				Timeout:   time.Hour,
			},
			Team: &TeamBinding{Owner: studioOwner, Service: testTeamBinding().Service},
		})
		require.NoError(t, openErr)
		return cp
	}

	t.Run("restart_reconciles_ready_build_to_exactly_one_run", func(t *testing.T) {
		runsDir := realTempDir(t)
		cp := openServer(t, runsDir, []string{"/bin/sh", "-c", "sleep 0.4", "sh"})
		defer func() { assert.NoError(t, cp.Close()) }()

		var runs []verifyrun.Run
		require.Eventually(t, func() bool {
			var listErr error
			runs, _, listErr = verifyrun.List(runsDir, studioOwner, card.ChangeID)
			return listErr == nil && len(runs) == 1
		}, 60*time.Second, 25*time.Millisecond, "restarted server must reconcile and start exactly one verification run")

		// While the run is in flight, the Builder has no action.
		builderCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})
		listed, listErr := builderStateForTest(cp, builderCtx)
		require.NoError(t, listErr)
		assert.True(t, listed.waiting())

		// A second reconcile call must dedupe cleanly and keep exactly one run.
		cp.reconcileAutoVerification(t.Context())
		after, _, listErr := verifyrun.List(runsDir, studioOwner, card.ChangeID)
		require.NoError(t, listErr)
		assert.Len(t, after, 1)
	})

	t.Run("concurrent_reconcile_dedupes_atomically", func(t *testing.T) {
		runsDir := realTempDir(t)
		// Open with a fresh runsDir so startup reconciliation races alongside
		// four explicit concurrent reconcileAutoVerification callers.
		cp := openServer(t, runsDir, []string{"/bin/sh", "-c", "sleep 0.4", "sh"})
		defer func() { assert.NoError(t, cp.Close()) }()

		const workers = 4
		start := make(chan struct{})
		done := make(chan struct{}, workers)
		for range workers {
			go func() {
				<-start
				cp.reconcileAutoVerification(t.Context())
				done <- struct{}{}
			}()
		}
		close(start)
		for range workers {
			<-done
		}
		runs, _, listErr := verifyrun.List(runsDir, studioOwner, card.ChangeID)
		require.NoError(t, listErr)
		if len(runs) != 1 {
			cur := mustOpenBuildFile(t, cp)
			t.Fatalf("expected 1 run, got %d; auto_verify_failure=%+v", len(runs), cur.AutoVerifyFailure)
		}
	})

	t.Run("failed_auto_start_persists_and_clears_on_next_start", func(t *testing.T) {
		runsDir := realTempDir(t)
		cp := openServer(t, runsDir, []string{"/nonexistent-highbay-verifier-binary"})

		// Startup reconcile fails on the nonexistent verifier and persists AutoVerifyFailure.
		var started *genhighbay.StartedBuild
		require.Eventually(t, func() bool {
			build, getErr := cp.GetBuild(userCtx, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
			if getErr != nil {
				return false
			}
			s, ok := build.Build.AsStarted()
			if !ok || s.TargetProgress == nil || s.TargetProgress.AutoVerifyFailure == nil {
				return false
			}
			started = s
			return true
		}, 60*time.Second, 25*time.Millisecond, "failed automatic start must persist and surface on BuildTargetProgress")
		assert.NotEmpty(t, started.TargetProgress.AutoVerifyFailure.Reason)
		_, parseErr := time.Parse(time.RFC3339Nano, started.TargetProgress.AutoVerifyFailure.FailedAt)
		assert.NoError(t, parseErr)

		// Saved AutoVerifyFailure must not hand recovery to a Builder poll.
		builderCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})
		listed, listErr := builderStateForTest(cp, builderCtx)
		require.NoError(t, listErr)
		assert.True(t, listed.waiting())

		// Restarting with the persisted failure preserves it until the owner starts
		// verification, and an explicit reconcile pass starts zero runs while
		// AutoVerifyFailure still matches AssembledCommit.
		require.NoError(t, cp.Close())
		cp2 := openServer(t, runsDir, []string{"/bin/sh", "-c", "exit 0", "sh"})
		defer func() { assert.NoError(t, cp2.Close()) }()

		cp2.reconcileAutoVerification(t.Context())
		runsWhileFailed, _, listErr := verifyrun.List(runsDir, studioOwner, card.ChangeID)
		require.NoError(t, listErr)
		assert.Empty(t, runsWhileFailed, "reconcile must not auto-retry while AutoVerifyFailure matches AssembledCommit")

		buildAfterRestart, getErr := cp2.GetBuild(userCtx, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
		require.NoError(t, getErr)
		startedAfterRestart, ok := buildAfterRestart.Build.AsStarted()
		require.True(t, ok)
		require.NotNil(t, startedAfterRestart.TargetProgress.AutoVerifyFailure)

		// Manual owner verification ("Run verification now") starts a run and clears AutoVerifyFailure.
		runRes, verErr := cp2.VerifyBuildTarget(userCtx, &genhighbay.VerifyBuildTargetPayload{TargetID: genhighbay.BuildTargetID(targetID)})
		require.NoError(t, verErr)
		assert.NotEmpty(t, runRes.RunID)

		buildCleared, getErr := cp2.GetBuild(userCtx, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
		require.NoError(t, getErr)
		startedCleared, ok := buildCleared.Build.AsStarted()
		require.True(t, ok)
		assert.Nil(t, startedCleared.TargetProgress.AutoVerifyFailure, "successful verification start must clear saved AutoVerifyFailure")
	})
}

// TestCarryTesterWorkUncommittedEvalOnTargetAdvance verifies that the
// assignment read carries uncommitted authored eval/ tests across a target
// advance, that a report check refuses a tests branch without the build's
// current base instead of moving it onto that base, and that refusals never
// instruct the Tester to "Save" tests.
func TestCarryTesterWorkUncommittedEvalOnTargetAdvance(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	productionBuildGit(t, repo, "init", "-b", "main")
	productionBuildGit(t, repo, "config", "user.name", "Test")
	productionBuildGit(t, repo, "config", "user.email", "test@example.com")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "eval", "design"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "services", "orders"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/carrycp\n\ngo 1.24.0\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "eval", "go.mod"), []byte("module example.com/carrycp/eval\n\ngo 1.24.0\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "eval", "flow_test.go"), []byte("package eval\nconst Base = 1\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "services", "orders", "service.go"), []byte("package orders\nconst V = 1\n"), 0o600))
	productionBuildGit(t, repo, "add", ".")
	productionBuildGit(t, repo, "commit", "-m", "base0")
	base0 := productionBuildGit(t, repo, "rev-parse", "HEAD")

	productionBuildGit(t, repo, "switch", "-c", "target2", base0)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "services", "orders", "service.go"), []byte("package orders\nconst V = 2\n"), 0o600))
	productionBuildGit(t, repo, "add", "services/orders/service.go")
	productionBuildGit(t, repo, "commit", "-m", "base1")
	base1 := productionBuildGit(t, repo, "rev-parse", "HEAD")

	productionBuildGit(t, repo, "switch", "-c", "target-conflict", base0)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "eval", "flow_test.go"), []byte("package eval\nconst Base = 99\n"), 0o600))
	productionBuildGit(t, repo, "add", "eval/flow_test.go")
	productionBuildGit(t, repo, "commit", "-m", "conflict-base")
	conflictBase := productionBuildGit(t, repo, "rev-parse", "HEAD")
	productionBuildGit(t, repo, "switch", "main")

	wc, err := testwriter.MakeCopy(t.Context(), repo, testwriter.TestsRole, testwriter.TestsRole.Branch(1), base0)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(wc.Project(), "eval", "flow_test.go"), []byte("package eval\nconst Base = 42\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(wc.Project(), "eval", "added_test.go"), []byte("package eval\nconst Added = true\n"), 0o600))

	// Conflict case: refusal must never tell Tester to "Save" tests.
	conflictBuild := buildFile{
		Number: 1,
		Targets: []publishedBuildTarget{
			{BaseCommit: base0},
			{BaseCommit: conflictBase},
		},
	}
	carried, conflictErr := carryTesterWork(t.Context(), wc, repo, conflictBuild, testCopyJournal{})
	require.Error(t, conflictErr)
	assert.False(t, carried)
	var offBranch *genhighbay.CopyOffBranch
	require.ErrorAs(t, conflictErr, &offBranch)
	assert.NotContains(t, offBranch.Message, "Save")
	assert.Contains(t, offBranch.Message, "Finish or discard the conflicting test edits in eval/")

	// Clean non-conflicting target advance carries both modified and untracked eval/ files.
	nextBuild := buildFile{
		Number: 1,
		Targets: []publishedBuildTarget{
			{BaseCommit: base0},
			{BaseCommit: base1},
		},
	}
	carried, err = carryTesterWork(t.Context(), wc, repo, nextBuild, testCopyJournal{})
	require.NoError(t, err)
	assert.True(t, carried)
	assert.Equal(t, base1, productionBuildGit(t, wc.Project(), "rev-parse", "HEAD"))
	gotFlow, err := os.ReadFile(filepath.Join(wc.Project(), "eval", "flow_test.go"))
	require.NoError(t, err)
	assert.Equal(t, "package eval\nconst Base = 42\n", string(gotFlow))
	gotAdded, err := os.ReadFile(filepath.Join(wc.Project(), "eval", "added_test.go"))
	require.NoError(t, err)
	assert.Equal(t, "package eval\nconst Added = true\n", string(gotAdded))

	// A report check confirms that the tests branch holds the build's current
	// base instead of moving it onto that base: base1 is held, conflictBase is
	// not.
	checker := &reportChecker{cp: &ControlPlane{activeWorkspaceDir: repo}}
	assert.NoError(t, checker.requireReportedTestsBase(t.Context(), nextBuild))
	movedBuild := buildFile{
		Number: 1,
		Targets: []publishedBuildTarget{
			{BaseCommit: base0},
			{BaseCommit: base1},
			{BaseCommit: conflictBase},
		},
	}
	baseErr := checker.requireReportedTestsBase(t.Context(), movedBuild)
	var authorErr *testwriter.AuthorError
	require.ErrorAs(t, baseErr, &authorErr)
	assert.Equal(t, testwriter.FindingWorkingCopy, authorErr.Finding.Kind)
	assert.Contains(t, authorErr.Finding.Message, "highbay/tests-1 does not include this build's current base "+conflictBase)
	assert.NotContains(t, authorErr.Finding.Message, "Save")
	assert.Equal(t, base1, productionBuildGit(t, wc.Project(), "rev-parse", "HEAD"), "the check moved nothing")

	// Drive reports through a real tests worktree whose target base advanced
	// after test authoring. A report on the earlier base is refused and the
	// assignment read moves the copy, a branch moved back after its report is
	// a working-copy finding, and staged and untracked eval/ edits survive
	// each step until the report on the current base is accepted.
	t.Run("report_on_a_moved_target_waits_for_its_assignment_and_keeps_test_edits", func(t *testing.T) {
		rRepo, rProject, rCP := reviewProject(t, Options{})
		c1 := buildableChange(t, rCP, "chg-report-carry")
		saveStudioWorkerBuildFixture(t, rCP, c1)
		testsDir := filepath.Join(rProject, testwriter.TestsRole.Folder)
		writer := asCaller("alice@example.com", CallerTestWriter)
		payload := &genhighbay.ReportTestsFinishedPayload{ChangeID: c1.ChangeID, RequestRevision: c1.RequestRevision}

		origBranch := productionBuildGit(t, rRepo, "rev-parse", "--abbrev-ref", "HEAD")
		base0 := productionBuildGit(t, rRepo, "rev-parse", "highbay/tests-1")
		productionBuildGit(t, rRepo, "switch", "-c", "carry-target-2", base0)
		require.NoError(t, os.WriteFile(filepath.Join(rRepo, "carry_base_update.txt"), []byte("target-2\n"), 0o600))
		productionBuildGit(t, rRepo, "add", "carry_base_update.txt")
		productionBuildGit(t, rRepo, "commit", "-m", "Advance target base")
		base1 := productionBuildGit(t, rRepo, "rev-parse", "HEAD")
		productionBuildGit(t, rRepo, "switch", origBranch)
		includesBase1 := func() bool {
			included, err := buildCommitInHistory(t.Context(), rRepo, base1, "refs/heads/highbay/tests-1")
			require.NoError(t, err)
			return included
		}

		nextTargetID, idErr := newStudioAttemptID()
		require.NoError(t, idErr)

		// Seed a second accepted target on the open build, read by the Tester,
		// and write staged and untracked authored eval/ work in the Tester's
		// real working copy, whose branch is still on base0.
		rCP.mu.Lock()
		saved, found, loadErr := rCP.cards.loadOpenBuild()
		var saveErr error
		if loadErr == nil && found {
			var t0 publishedBuildTarget
			if len(saved.Targets) > 0 {
				t0 = saved.Targets[0]
			}
			t0.BaseCommit = base0
			t1 := t0
			t1.ID = nextTargetID
			t1.BaseCommit = base1
			saved.Targets = []publishedBuildTarget{t0, t1}
			saved.TestWriter.Read = true
			saveErr = rCP.cards.saveOpenBuild(saved)
		}
		rCP.mu.Unlock()
		require.NoError(t, loadErr)
		require.True(t, found)
		require.NoError(t, saveErr)

		const untrackedTest = "package eval\n\nconst AuthoredDuringAdvance = true\n"
		const stagedTest = "package eval\n\nconst StagedDuringAdvance = true\n"
		untrackedPath := filepath.Join(testsDir, "eval", "authored_during_advance_test.go")
		stagedPath := filepath.Join(testsDir, "eval", "staged_during_advance_test.go")
		require.NoError(t, os.WriteFile(untrackedPath, []byte(untrackedTest), 0o600))
		require.NoError(t, os.WriteFile(stagedPath, []byte(stagedTest), 0o600))
		productionBuildGit(t, testsDir, "add", "eval/staged_during_advance_test.go")
		editsSurvive := func(step string) {
			t.Helper()
			for path, want := range map[string]string{untrackedPath: untrackedTest, stagedPath: stagedTest} {
				got, err := os.ReadFile(path)
				require.NoError(t, err, step)
				assert.Equal(t, want, string(got), step)
			}
		}

		var checkedBase, carriedAtCheck string
		check := &standInCopy{
			check: func(context.Context, int) (testwriter.Verdict, error) {
				checkedBase = productionBuildGit(t, testsDir, "rev-parse", "HEAD")
				raw, readErr := os.ReadFile(untrackedPath)
				if readErr == nil {
					carriedAtCheck = string(raw)
				}
				return testwriter.Verdict{}, nil
			},
			record: func(_ context.Context, _ int, checkedTip string) (string, error) {
				return checkedTip, nil
			},
		}
		rCP.buildCopyFactory = func(context.Context, string) (buildCopy, error) { return check, nil }

		// A report on the branch that lacks base1 is refused: nothing is saved
		// and the working copy is left as the Tester wrote it.
		before := readBuildFile(t, rCP, c1.ChangeID)
		_, err := rCP.ReportTestsFinished(writer, payload)
		assertServiceError(t, err, "assignment_unread")
		assert.ErrorContains(t, err, "highbay/tests-1 does not include this build's current base "+base1+". "+
			"Call get_test_writer_assignment, then report again on the assignment it returns.")
		assert.Equal(t, before, readBuildFile(t, rCP, c1.ChangeID), "the refused report saved nothing")
		assert.Equal(t, base0, productionBuildGit(t, testsDir, "rev-parse", "HEAD"))
		assert.Equal(t, "eval/staged_during_advance_test.go",
			productionBuildGit(t, testsDir, "diff", "--cached", "--name-only"), "the staged edit stays staged")
		editsSurvive("after the refused report")

		// The assignment read moves the tests branch onto base1 with the edits.
		_, err = getTestWriterMaterial(rCP, writer)
		require.NoError(t, err)
		assert.True(t, includesBase1(), "the assignment read moved the tests branch onto base1")
		editsSurvive("after the assignment read")

		// A branch moved back to base0 after its report was admitted is a
		// working-copy finding naming the branch and base, and nothing runs.
		rCP.workingCopyTurn <- struct{}{}
		_, err = rCP.ReportTestsFinished(writer, payload)
		if err != nil {
			<-rCP.workingCopyTurn
			require.NoError(t, err)
		}
		productionBuildGit(t, testsDir, "reset", "--soft", base0)
		<-rCP.workingCopyTurn
		waitForNamedTests(t, rCP, c1.ChangeID, genhighbay.WrittenTestProgressKindNeedsChanges)
		rewound := mustOpenBuildFile(t, rCP)
		require.Len(t, rewound.TestWriter.Findings, 1)
		assert.Contains(t, rewound.TestWriter.Findings[0],
			"highbay/tests-1 does not include this build's current base "+base1+", so Highbay did not check your tests.")
		assert.Zero(t, check.checked(), "no check ran on the moved-back branch")
		editsSurvive("after the moved-back report")

		// Reporting again on the moved-back branch is refused and keeps the
		// saved finding.
		_, err = rCP.ReportTestsFinished(writer, payload)
		assertServiceError(t, err, "assignment_unread")
		assert.Equal(t, rewound.TestWriter, mustOpenBuildFile(t, rCP).TestWriter, "the saved verdict stays")

		// Moving the branch forward, reading and reporting again is accepted
		// and checks the authored tests on base1.
		productionBuildGit(t, testsDir, "reset", "--soft", base1)
		_, err = getTestWriterMaterial(rCP, writer)
		require.NoError(t, err)
		_, err = rCP.ReportTestsFinished(writer, payload)
		require.NoError(t, err)
		waitForNamedTests(t, rCP, c1.ChangeID, genhighbay.WrittenTestProgressKindAccepted)
		assert.Equal(t, base1, checkedBase, "the accepted report was checked on base1")
		assert.Equal(t, untrackedTest, carriedAtCheck)
		updatedBaseFile, err := os.ReadFile(filepath.Join(testsDir, "carry_base_update.txt"))
		require.NoError(t, err)
		assert.Equal(t, "target-2\n", string(updatedBaseFile))
	})
}

// TestStudioCheckKeepsIndependentModulesOutOfRootTargets checks package
// selection and the manifest-only download used by repository adoption.
func TestStudioCheckKeepsIndependentModulesOutOfRootTargets(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":                       "module example.com/shop\n\ngo 1.24\n\nrequire example.com/platform v0.0.0\nreplace example.com/platform => ./platform\n",
		"internal/helper.go":           "package internal\n",
		"platform/go.mod":              "module example.com/platform\n\ngo 1.24\n",
		"platform/platform_test.go":    "package platform\n",
		"scripts/independent/go.mod":   "module example.com/proof\n\ngo 1.24\n",
		"scripts/independent/proof.go": "package proof\n",
	} {
		file := filepath.Join(root, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
		require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	}
	inventory := importguard.Inventory{
		"orders": {ServiceLocation: importguard.HighbayServiceLocation("orders")},
	}
	assert.Equal(t, []string{"./services/orders/...", "./internal/..."}, sliceTestTargets(root, "orders", inventory))
	rawMod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	require.NoError(t, err)
	targets, refusal, err := studioNestedChanges(rawMod, []string{"platform"}, []string{
		"platform/platform_test.go", "platform/removed/only.go",
	})
	require.NoError(t, err)
	require.Empty(t, refusal)
	present, err := presentReplacementPackages(root, targets)
	require.NoError(t, err)
	require.Len(t, present, 1)
	assert.Equal(t, "example.com/platform", present[0].ImportPath)
	download := t.TempDir()
	require.NoError(t, stageModuleManifest(t.Context(), root, download))
	assert.FileExists(t, filepath.Join(download, "platform/go.mod"))
	assert.NoFileExists(t, filepath.Join(download, "platform/platform_test.go"))
	assert.NoDirExists(t, filepath.Join(download, "scripts"))
}

// TestStudioCheckSelectsAdoptedPackages checks that a slice's existing main
// and shared packages remain in scope, while sibling services stay out.
func TestStudioCheckSelectsAdoptedPackages(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{
		"apps/orders/service.go", "apps/billing/service.go", "apps/shared/helper.go",
		"cmd/orders/main.go", "cmd/billing/main.go",
	} {
		file := filepath.Join(root, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
		require.NoError(t, os.WriteFile(file, []byte("package example\n"), 0o600))
	}
	inventory := importguard.Inventory{
		"orders": {ServiceLocation: importguard.ServiceLocation{
			Composition: importguard.ProjectComposition, Implementation: "apps/orders", Command: "cmd/orders",
		}},
		"billing": {ServiceLocation: importguard.ServiceLocation{
			Composition: importguard.ProjectComposition, Implementation: "apps/billing", Command: "cmd/billing",
		}},
	}
	assert.Equal(t, []string{"./apps/orders/...", "./cmd/orders", "./apps/shared/..."},
		sliceTestTargets(root, "orders", inventory))
}
