// This file tests Studio service-slice branch parsing, path-ownership checks,
// clean-tree slice rebases across base generations, foreign-build isolation across
// base and slice branches, and Git-tree candidate assembly.
package testwriter

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/importguard"
)

type (
	// testAdvanceJournal tracks whether a real Git update left its copy held.
	testAdvanceJournal struct {
		active *CopyAdvance
	}

	// replacingAdvanceJournal saves the update, then runs replace before
	// Highbay writes anything to the copy.
	replacingAdvanceJournal struct {
		*testAdvanceJournal
		replace func()
	}

	// refusingAdvanceJournal lets someone else move the branch, then refuses
	// the ref write before Git runs it, as the control plane refuses one for
	// an obsolete assignment.
	refusingAdvanceJournal struct {
		*testAdvanceJournal
		move func()
	}
)

// TestSliceAdvanceProtectsIgnoredDrafts exercises the Builder and both Tester
// paths. Only the exact replay can obstruct the advance, and the refusal must
// precede the Git index write and any cleanup of prepared tests.
func TestSliceAdvanceProtectsIgnoredDrafts(t *testing.T) {
	t.Parallel()
	const shipping = "services/shipping/service.go"
	const untouched = "services/orders/retired.go"
	const prepared = "eval/design/story_tests.go"
	const authored = "eval/acceptance/draft_test.go"
	const draft = "local service draft\n"
	const stub = "package shipping\n"
	const preparedDraft = "package design\n// prepared for the earlier agreement\n"
	const tests = "package acceptance\n"
	for _, tc := range []struct {
		name       string
		role       Role
		branch     string
		writesTest bool
	}{
		{name: "Builder", role: BuilderSlotRole(0), branch: SliceBranch(1, "orders")},
		{name: "Tester with prepared tests", role: TestsRole, branch: TestsRole.Branch(1)},
		{name: "Tester with authored tests", role: TestsRole, branch: TestsRole.Branch(1), writesTest: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, _ := newProject(t, map[string]string{
				"go.mod":     "module example.com/orders\n\ngo 1.27\n",
				".gitignore": "/" + shipping + "\n",
				untouched:    "package orders\n",
				prepared:     "package design\n",
			})
			base := revision(t, repo, "HEAD")
			writeFiles(t, repo, map[string]string{".gitignore": "/" + shipping + "\n/" + untouched + "\n", shipping: stub})
			runGit(t, repo, "add", "-f", "--", ".gitignore", shipping)
			runGit(t, repo, "commit", "-m", "Introduce Shipping")
			next := revision(t, repo, "HEAD")
			copy, err := MakeCopy(t.Context(), repo, tc.role, tc.branch, base)
			require.NoError(t, err)
			dir := copy.Dir()
			// The accepted base retains this file. Replaying the removal means
			// the working copy update must leave the ignored draft at its name.
			runGit(t, dir, "rm", "--", untouched)
			runGit(t, dir, "commit", "-m", "Retire the old file")
			head := revision(t, dir, "HEAD")
			ignore := runGit(t, dir, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
			require.NoError(t, os.MkdirAll(filepath.Dir(ignore), 0o755))
			require.NoError(t, os.WriteFile(ignore, []byte("/"+untouched+"\n"), 0o600))
			before := map[string]string{shipping: draft, untouched: draft}
			if tc.role == TestsRole {
				before[prepared] = preparedDraft
			}
			if tc.writesTest {
				writeFiles(t, dir, map[string]string{authored: tests})
				runGit(t, dir, "add", "--", authored)
				before[authored] = tests + "// unstaged edit\n"
			}
			writeFiles(t, dir, before)
			index := runGit(t, dir, "rev-parse", "--path-format=absolute", "--git-path", "index")
			beforeIndex, err := os.ReadFile(index)
			require.NoError(t, err)
			journal := &testAdvanceJournal{}
			_, _, _, err = copy.RebaseSliceOntoBase(t.Context(), tc.role, tc.branch, next, "services/orders", []string{base}, journal)
			var collision *IgnoredAdvanceCollision
			require.ErrorAs(t, err, &collision)
			assert.Nil(t, journal.active, "a pre-write refusal never admits the update")
			assert.Equal(t, head, collision.Head)
			assert.Equal(t, 1, collision.PathCount)
			assert.NotContains(t, err.Error(), shipping)
			assert.NotContains(t, err.Error(), draft)
			afterIndex, err := os.ReadFile(index)
			require.NoError(t, err)
			assert.Equal(t, beforeIndex, afterIndex)
			assert.Equal(t, head, revision(t, dir, "HEAD"))
			for name, want := range before {
				data, err := os.ReadFile(filepath.Join(dir, name))
				require.NoError(t, err)
				assert.Equal(t, want, string(data), name)
			}
			paths, current, err := copy.IgnoredAdvancePaths(t.Context(), head, collision.Result, collision.Folder)
			require.NoError(t, err)
			assert.True(t, current)
			assert.Equal(t, []string{shipping}, paths)

			require.NoError(t, os.Rename(filepath.Join(dir, shipping), filepath.Join(t.TempDir(), "draft.go")))
			outcome, tip, _, err := copy.RebaseSliceOntoBase(t.Context(), tc.role, tc.branch, next, "services/orders", []string{base}, &testAdvanceJournal{})
			require.NoError(t, err)
			require.Equal(t, SliceRebased, outcome)
			assert.Equal(t, next, revision(t, dir, tip+"^"))
			assert.Equal(t, "package shipping", runGit(t, dir, "show", "HEAD:"+shipping))
			data, err := os.ReadFile(filepath.Join(dir, untouched))
			require.NoError(t, err)
			assert.Equal(t, draft, string(data))
			if tc.writesTest {
				assert.Equal(t, "package acceptance", runGit(t, dir, "show", ":"+authored))
				data, err := os.ReadFile(filepath.Join(dir, authored))
				require.NoError(t, err)
				assert.Equal(t, before[authored], string(data))
			}
		})
	}
}

// TestSliceAdvanceWritesOnlyTheRecordedCopy replaces the copy's registration
// with another folder holding its files right after the update is saved,
// and leaves a tracked file's index entry stale so a refresh would write the
// index. On the Builder path and every Tester path, Highbay then writes
// nothing to the copy: the update stays held, and the files and the
// replacement's index are as they were.
func TestSliceAdvanceWritesOnlyTheRecordedCopy(t *testing.T) {
	t.Parallel()
	const prepared = "eval/design/story_tests.go"
	const authored = "eval/acceptance/draft_test.go"
	const module = "module example.com/orders\n\ngo 1.27\n"
	for _, tc := range []struct {
		name                 string
		role                 Role
		branch               string
		prepares, writesTest bool
	}{
		{name: "Builder", role: BuilderSlotRole(0), branch: SliceBranch(1, "orders")},
		{name: "Tester with prepared tests", role: TestsRole, branch: TestsRole.Branch(1), prepares: true},
		{
			name: "Tester with prepared and authored tests", role: TestsRole, branch: TestsRole.Branch(1),
			prepares: true, writesTest: true,
		},
		{name: "Tester with authored tests", role: TestsRole, branch: TestsRole.Branch(1), writesTest: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, _ := newProject(t, map[string]string{
				"go.mod":                     module,
				"services/orders/service.go": "package orders\n",
				prepared:                     "package design\n",
			})
			base := revision(t, repo, "HEAD")
			writeFiles(t, repo, map[string]string{"services/shipping/service.go": "package shipping\n"})
			runGit(t, repo, "add", "--", "services/shipping/service.go")
			runGit(t, repo, "commit", "-m", "Introduce Shipping")
			next := revision(t, repo, "HEAD")
			copy, err := MakeCopy(t.Context(), repo, tc.role, tc.branch, base)
			require.NoError(t, err)
			dir := copy.Dir()
			before := map[string]string{}
			if tc.prepares {
				before[prepared] = "package design\n// prepared for the earlier agreement\n"
			}
			if tc.writesTest {
				writeFiles(t, dir, map[string]string{authored: "package acceptance\n"})
				runGit(t, dir, "add", "--", authored)
				before[authored] = "package acceptance\n// unstaged edit\n"
			}
			writeFiles(t, dir, before)
			index := filepath.Join(copy.gitDir, "index")
			var replaced []byte
			journal := replacingAdvanceJournal{testAdvanceJournal: &testAdvanceJournal{}, replace: func() {
				aside := filepath.Join(t.TempDir(), "registration")
				require.NoError(t, os.Rename(copy.gitDir, aside))
				out, err := exec.Command("cp", "-Rp", aside, copy.gitDir).CombinedOutput()
				require.NoError(t, err, string(out))
				// An hour later, so Git sees it at whole-second precision too.
				later := time.Now().Add(time.Hour)
				require.NoError(t, os.Chtimes(filepath.Join(dir, "go.mod"), later, later))
				replaced, err = os.ReadFile(index)
				require.NoError(t, err)
			}}
			_, _, _, err = copy.RebaseSliceOntoBase(t.Context(), tc.role, tc.branch, next, "services/orders",
				[]string{base}, journal)
			require.ErrorIs(t, err, ErrCopyAdvanceInterrupted)
			assert.NotNil(t, journal.active, "the update stays held")
			after, err := os.ReadFile(index)
			require.NoError(t, err)
			assert.Equal(t, replaced, after, "the replacement's index is not written")
			assert.Equal(t, base, revision(t, dir, "HEAD"))
			for name, want := range before {
				data, err := os.ReadFile(filepath.Join(dir, name))
				require.NoError(t, err)
				assert.Equal(t, want, string(data), name)
			}
		})
	}
}

// TestSliceAdvanceRecoversOnlyItsOwnChanges exercises real Git when the ref
// command fails after the worktree update. A ref write Git completed before
// it failed without giving its result finishes the update. A late editor or
// index change, a branch someone else moved first, which Git then refuses,
// and a write the journal refused before Git ran keep the copy held.
func TestSliceAdvanceRecoversOnlyItsOwnChanges(t *testing.T) {
	const manifest = "module example.test/slices\n\ngo 1.27.3\n"
	const nextManifest = manifest + "// next base\n"
	const savedEdit = "// saved during rebase\n"
	const service = "services/s1/service.go"
	for _, tc := range []struct {
		name, edit, wantMod         string
		staged, refWritten, ignored bool
		// movedFirst lets someone else move the branch just before Git's
		// conditional write, which Git then refuses.
		movedFirst bool
		// journalRefuses moves the branch and refuses the write before Git
		// runs it.
		journalRefuses bool
	}{
		{name: "clean rollback", wantMod: manifest},
		{name: "unrelated edit survives rollback", edit: service, wantMod: manifest},
		{name: "manifest edit refuses rollback", edit: "go.mod", wantMod: nextManifest + savedEdit},
		{name: "staged edit refuses rollback", edit: "go.mod", staged: true, wantMod: nextManifest + savedEdit},
		{name: "ignored draft refuses rollback", ignored: true, wantMod: nextManifest},
		{name: "a lost ref response finishes the update", refWritten: true, wantMod: nextManifest},
		{name: "a lost ref response after a manifest edit holds the copy", edit: "go.mod", refWritten: true,
			wantMod: nextManifest + savedEdit},
		{name: "a branch someone else moved first holds the copy", movedFirst: true, wantMod: nextManifest},
		{name: "a write the journal refused holds the copy", journalRefuses: true, wantMod: nextManifest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			realGit, err := exec.LookPath("git")
			require.NoError(t, err)
			repo, _ := newProject(t, map[string]string{
				"go.mod": manifest, service: "package s1\n", "retired.txt": "old tracked file\n",
			})
			oldHead := runGit(t, repo, "rev-parse", "HEAD")
			writeFiles(t, repo, map[string]string{"go.mod": nextManifest, ".gitignore": "retired.txt\n"})
			runGit(t, repo, "rm", "--", "retired.txt")
			runGit(t, repo, "add", "go.mod", ".gitignore")
			runGit(t, repo, "commit", "-m", "Advance base")
			newTip := runGit(t, repo, "rev-parse", "HEAD")
			role := BuilderSlotRole(1)
			branch := SliceBranch(1, "s1")
			copy, err := MakeCopy(t.Context(), repo, role, branch, oldHead)
			require.NoError(t, err)

			shim := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(shim, "git"), []byte(`#!/bin/sh
for arg in "$@"; do
    if [ "$arg" = update-ref ]; then
        if [ -n "$HIGHBAY_TEST_SLICE_EDIT" ]; then
            test -f "$HIGHBAY_TEST_SLICE_EDIT" || exit 1
            printf '%s\n' '// saved during rebase' >> "$HIGHBAY_TEST_SLICE_EDIT" || exit 1
        fi
        if [ "$HIGHBAY_TEST_SLICE_STAGE" = true ]; then
            "$HIGHBAY_TEST_SLICE_GIT" -C "$HIGHBAY_TEST_SLICE_COPY" add -- go.mod || exit 1
        fi
        if [ "$HIGHBAY_TEST_SLICE_IGNORED" = true ]; then
            printf '%s\n' 'owner draft' > "$HIGHBAY_TEST_SLICE_COPY/retired.txt" || exit 1
        fi
        if [ "$HIGHBAY_TEST_SLICE_MOVED_FIRST" = true ]; then
            "$HIGHBAY_TEST_SLICE_GIT" "$@" || exit 1
            exec "$HIGHBAY_TEST_SLICE_GIT" "$@"
        fi
        if [ "$HIGHBAY_TEST_SLICE_COMMIT_REF" = true ]; then
            "$HIGHBAY_TEST_SLICE_GIT" "$@" || exit 1
        fi
        exit 71
    fi
done
exec "$HIGHBAY_TEST_SLICE_GIT" "$@"
`), 0o700))
			t.Setenv("HIGHBAY_TEST_SLICE_GIT", realGit)
			t.Setenv("HIGHBAY_TEST_SLICE_COPY", copy.Project())
			t.Setenv("HIGHBAY_TEST_SLICE_EDIT", "")
			if tc.edit != "" {
				t.Setenv("HIGHBAY_TEST_SLICE_EDIT", filepath.Join(copy.Project(), tc.edit))
			}
			t.Setenv("HIGHBAY_TEST_SLICE_STAGE", "false")
			if tc.staged {
				t.Setenv("HIGHBAY_TEST_SLICE_STAGE", "true")
			}
			t.Setenv("HIGHBAY_TEST_SLICE_COMMIT_REF", "false")
			if tc.refWritten {
				t.Setenv("HIGHBAY_TEST_SLICE_COMMIT_REF", "true")
			}
			t.Setenv("HIGHBAY_TEST_SLICE_IGNORED", "false")
			if tc.ignored {
				t.Setenv("HIGHBAY_TEST_SLICE_IGNORED", "true")
			}
			t.Setenv("HIGHBAY_TEST_SLICE_MOVED_FIRST", "false")
			if tc.movedFirst {
				t.Setenv("HIGHBAY_TEST_SLICE_MOVED_FIRST", "true")
			}
			t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))

			journal := &testAdvanceJournal{}
			var admitted CopyAdvanceJournal = journal
			if tc.journalRefuses {
				admitted = refusingAdvanceJournal{testAdvanceJournal: journal, move: func() {
					// Real Git: the shim fails every ref command.
					out, err := exec.Command(realGit, "-C", copy.Project(), "-c", "core.hooksPath=/dev/null",
						"update-ref", "refs/heads/"+branch, newTip).CombinedOutput()
					require.NoError(t, err, "%s", out)
				}}
			}
			update, err := copy.BeginCopyAdvance(t.Context(), branch, oldHead, newTip, admitted)
			require.NoError(t, err)
			advanced, _, err := copy.advanceCleanSliceToCommit(t.Context(), role, update, admitted)
			wantHead := oldHead
			if tc.refWritten || tc.movedFirst || tc.journalRefuses {
				wantHead = newTip
			}
			if tc.refWritten && tc.edit == "" {
				require.NoError(t, err)
				assert.True(t, advanced)
				assert.Nil(t, journal.active, "the copy is released")
			} else {
				require.Error(t, err)
				wantExit := 71
				switch {
				case tc.movedFirst:
					wantExit = 128
				case tc.journalRefuses:
					wantExit = -1
				}
				assert.Equal(t, wantExit, exitCode(err), "the fixture reached its simulated ref error")
				if tc.journalRefuses {
					assert.ErrorIs(t, err, ErrCopyAdvanceObsolete, "Git never ran the ref command")
				}
				assert.False(t, advanced)
				if tc.refWritten || tc.ignored || tc.edit == "go.mod" || tc.movedFirst || tc.journalRefuses {
					assert.ErrorIs(t, err, ErrCopyAdvanceInterrupted)
					assert.Equal(t, &update, journal.active)
				} else {
					assert.Nil(t, journal.active)
				}
			}
			assert.Equal(t, wantHead, runGit(t, copy.Project(), "rev-parse", "HEAD"))
			raw, err := os.ReadFile(filepath.Join(copy.Project(), "go.mod"))
			require.NoError(t, err)
			assert.Equal(t, tc.wantMod, string(raw))
			if tc.edit == service {
				raw, err := os.ReadFile(filepath.Join(copy.Project(), service))
				require.NoError(t, err)
				assert.Equal(t, "package s1\n"+savedEdit, string(raw))
			}
			if tc.staged {
				assert.Contains(t, runGit(t, copy.Project(), "show", ":go.mod"), "// saved during rebase")
			}
			if tc.ignored {
				raw, err := os.ReadFile(filepath.Join(copy.Project(), "retired.txt"))
				require.NoError(t, err)
				assert.Equal(t, "owner draft\n", string(raw))
			}
		})
	}
}

// TestBranchWriteUnknownNeedsACommandThatRan checks which failures of the
// ref command leave its result unknown: only a command that ran and ended
// without Git's fatal exit, or that a signal stopped.
func TestBranchWriteUnknownNeedsACommandThatRan(t *testing.T) {
	t.Parallel()
	run := func(script string) error {
		return fmt.Errorf("advance: %w", exec.Command("sh", "-c", script).Run())
	}
	assert.True(t, branchWriteUnknown(run("exit 71")), "another exit status")
	assert.True(t, branchWriteUnknown(run("kill -KILL $$")), "a signal")
	assert.False(t, branchWriteUnknown(run("exit 128")), "Git's fatal exit")
	unstarted := exec.Command(filepath.Join(t.TempDir(), "git")).Run()
	require.Error(t, unstarted)
	assert.False(t, branchWriteUnknown(unstarted), "a command that never started")
}

// TestCopyAdvanceWithMissingCommitRequiresACoherentCheckout checks that a
// pruned replay leaves a read-only recovery path without authorizing a ref move.
func TestCopyAdvanceWithMissingCommitRequiresACoherentCheckout(t *testing.T) {
	t.Parallel()
	repo, _ := newProject(t, map[string]string{"service.go": "package service\n"})
	head := runGit(t, repo, "rev-parse", "HEAD")
	branch := SliceBranch(1, "service")
	copy, err := MakeCopy(t.Context(), repo, BuilderSlotRole(1), branch, head)
	require.NoError(t, err)
	update, err := copy.BeginCopyAdvance(t.Context(), branch, head, strings.Repeat("f", len(head)), &testAdvanceJournal{})
	require.NoError(t, err)
	review, err := copy.InspectCopyAdvance(t.Context(), update)
	require.NoError(t, err)
	assert.Equal(t, CopyAdvanceOriginal, review.State)
	assert.Empty(t, review.Paths)

	writeFiles(t, copy.Dir(), map[string]string{"service.go": "package service\n// saved edit\n"})
	review, err = copy.InspectCopyAdvance(t.Context(), update)
	require.NoError(t, err)
	assert.Equal(t, CopyAdvanceEvidenceMissing, review.State)
	assert.Equal(t, head, runGit(t, copy.Dir(), "rev-parse", "HEAD"))
}

// TestParseBaseAndSliceBranchesAndNextNumber verifies canonical parsing of
// highbay/base-<n>-g<gen> and highbay/build-<n>-<service_key> branches and that
// NextNumber advances past existing base branches even if build branches were deleted.
func TestParseBaseAndSliceBranchesAndNextNumber(t *testing.T) {
	t.Parallel()

	n, gen, ok := ParseBaseBranch("highbay/base-4-g0")
	require.True(t, ok)
	assert.Equal(t, 4, n)
	assert.Equal(t, 0, gen)

	n, gen, ok = ParseBaseBranch("highbay/base-12-g3")
	require.True(t, ok)
	assert.Equal(t, 12, n)
	assert.Equal(t, 3, gen)

	for _, bad := range []string{
		"highbay/base-0-g0",
		"highbay/base-01-g0",
		"highbay/base-1-g-1",
		"highbay/base-1-g01",
		"highbay/base-1",
		"highbay/build-1",
	} {
		_, _, ok := ParseBaseBranch(bad)
		assert.Falsef(t, ok, "expected ParseBaseBranch(%q) == false", bad)
	}

	sn, svc, ok := ParseSliceBranch("highbay/build-3-intake")
	require.True(t, ok)
	assert.Equal(t, 3, sn)
	assert.Equal(t, "intake", svc)

	for _, bad := range []string{
		"highbay/build-3",
		"highbay/build-0-intake",
		"highbay/build-03-intake",
		"highbay/build-3-Intake",
		"highbay/build-3-my-svc",
	} {
		_, _, ok := ParseSliceBranch(bad)
		assert.Falsef(t, ok, "expected ParseSliceBranch(%q) == false", bad)
	}

	assert.Equal(t, ".highbay-build", BuilderSlotRole(0).Folder)
	assert.Equal(t, ".highbay-build-1", BuilderSlotRole(1).Folder)
	assert.Equal(t, ".highbay-build-4", BuilderSlotRole(4).Folder)
	assert.True(t, IsBuilderFolder(".highbay-build"))
	assert.True(t, IsBuilderFolder(".highbay-build-3"))
	assert.False(t, IsBuilderFolder(".highbay-build-5"))
	assert.False(t, IsBuilderFolder(".highbay-tests"))

	repo, _ := newProject(t, map[string]string{"README.md": "incidents\n"})
	runGit(t, repo, "branch", "highbay/base-7-g2", "HEAD")
	next, err := NextNumber(t.Context(), repo, 0)
	require.NoError(t, err)
	assert.Equal(t, 8, next)
}

// TestSliceOwnsItsProjectCommand checks the working tree and committed paths
// using the same published output record from the immutable base. A command
// at the module root owns only the files Go builds into its package, judged
// by name for every platform, whether the file is changed, added or deleted.
func TestSliceOwnsItsProjectCommand(t *testing.T) {
	const (
		dependencies       = "services/orders-api/dependencies_gen.go"
		wiring             = "cmd/run-orders/wire_gen.go"
		config             = "cmd/run-orders/local.yaml"
		generatedClient    = "services/orders-api/clients/payments/client_gen.go"
		highbayDeps        = "services/payments/dependencies_gen.go"
		highbayMain        = "services/payments/cmd/payments/main.go"
		generatedContract  = "gen/orders/service.go"
		generationManifest = "gen/highbay_manifest.json"
	)
	// rootSource are files Go builds into a root package on some platform,
	// including one that no build tag selects; rootOther are the other
	// files beside them, including the module file.
	rootSource := map[string]string{
		"main.go": "package main\n", "main_test.go": "package main\n",
		"main_windows.go": "package main\n", "asm_arm64.s": "TEXT ·f(SB),$0\n",
		"hash.c": "int f(void);\n", "hash.h": "int f(void);\n",
		"rsrc_windows_amd64.syso": "object\n", "tools.go": "//go:build ignore\n\npackage main\n",
	}
	rootOther := map[string]string{
		"README.md": "orders\n", "AGENTS.md": "rules\n", "LICENSE": "MIT\n", "Dockerfile": "FROM scratch\n",
		".gitignore": "bin/\n", "_draft.go": "package main\n", "go.mod": "module example.com/orders\n",
	}
	files := map[string]string{
		dependencies: "package orders\n", wiring: "package main\n", config: "port: 3000\n",
		generatedClient: "package payments\n", highbayDeps: "package payments\n",
		highbayMain: "package main\n", generatedContract: "package orders\n",
	}
	maps.Copy(files, rootSource)
	maps.Copy(files, rootOther)
	// Files the slice adds or deletes beside the root command.
	addedSource, addedOther := "routes.go", []string{"Makefile", "templates/page.html", "testdata/input.json"}
	deletedSource, deletedOther := "legacy.go", "CONTRIBUTING.md"
	baseFiles := maps.Clone(files)
	baseFiles[generationManifest] = `{"` + generatedClient + `":""}`
	baseFiles[deletedSource] = "package main\n"
	baseFiles[deletedOther] = "Send changes.\n"
	repo, _ := newProject(t, baseFiles)
	base := runGit(t, repo, "rev-parse", "HEAD")
	for name, contents := range files {
		files[name] = contents + "\n"
	}
	files[addedSource] = "package main\n"
	for _, name := range addedOther {
		files[name] = "new\n"
	}
	writeFiles(t, repo, files)
	require.NoError(t, os.Remove(filepath.Join(repo, deletedSource)))
	require.NoError(t, os.Remove(filepath.Join(repo, deletedOther)))
	changed := append(slices.Collect(maps.Keys(files)), deletedSource, deletedOther)
	root := append(slices.Collect(maps.Keys(rootSource)), slices.Collect(maps.Keys(rootOther))...)
	root = append(root, addedSource, deletedSource, deletedOther)
	root = append(root, addedOther...)
	cases := []struct {
		name       string
		location   importguard.ServiceLocation
		disallowed []string
	}{
		{
			name: "own command",
			location: importguard.ServiceLocation{
				Composition: importguard.ProjectComposition, Implementation: "services/orders-api",
				Command: "cmd/run-orders",
			},
			disallowed: append([]string{generatedClient, highbayDeps, highbayMain, generatedContract}, root...),
		},
		{
			name: "root command",
			location: importguard.ServiceLocation{
				Composition: importguard.ProjectComposition, Implementation: "services/orders-api",
				Command: ".",
			},
			disallowed: append([]string{
				generatedClient, highbayDeps, highbayMain, generatedContract, wiring, config, deletedOther,
			}, append(slices.Collect(maps.Keys(rootOther)), addedOther...)...),
		},
		{
			name: "sibling command",
			location: importguard.ServiceLocation{
				Composition: importguard.ProjectComposition, Implementation: "services/refunds",
				Command: "cmd/run-refunds",
			},
			disallowed: changed,
		},
		{
			name: "Highbay command", location: importguard.HighbayServiceLocation("payments"),
			disallowed: changed,
		},
	}
	for _, tc := range cases {
		t.Run("working tree "+tc.name, func(t *testing.T) {
			_, disallowed, err := CheckSliceWorkingTreePaths(t.Context(), repo, repo, "", base, "design", tc.location)
			require.NoError(t, err)
			assert.ElementsMatch(t, tc.disallowed, disallowed)
		})
	}
	runGit(t, repo, "add", "--all")
	runGit(t, repo, "commit", "-m", "Edit project and generated files")
	tip := runGit(t, repo, "rev-parse", "HEAD")
	for _, tc := range cases {
		t.Run("commit "+tc.name, func(t *testing.T) {
			_, disallowed, _, err := CheckSliceOwnedPaths(t.Context(), repo, "", base, tip, "design", tc.location)
			require.NoError(t, err)
			assert.ElementsMatch(t, tc.disallowed, disallowed)
		})
	}
}

// TestCheckSliceOwnedPaths verifies per-service slice write boundaries,
// including read-only commands, design, recorded client outputs, sibling
// services, and the External() client mock_gen.go allowance iff client.go exists.
func TestCheckSliceOwnedPaths(t *testing.T) {
	t.Parallel()

	const entryDir = "services/intake/api"
	const entry = entryDir + "/contract.go"
	const extraGo = entryDir + "/extra_gen.go"
	repo, _ := newProject(t, map[string]string{
		".gitmodules":                                      "[submodule \"lib\"]\n path = services/intake/lib\n ignore = all\n",
		"gen/highbay_manifest.json":                        `{"services/intake/clients/correlator/client_gen.go":""}`,
		"go.mod":                                           "module example.com/incidents\n\ngo 1.24\n",
		"services/intake/design/design.go":                 "package design\n",
		"services/intake/cmd/intake/main.go":               "package main\nfunc main() {}\n",
		"services/intake/dependencies_gen.go":              "package intake\n",
		"services/intake/clients/correlator/client_gen.go": "package correlator\n",
		"services/intake/service.go":                       "package intake\n",
		"services/correlator/service.go":                   "package correlator\n",
		entry:                                              "package api\n",
	})
	base := runGit(t, repo, "rev-parse", "HEAD")

	// Valid slice commit: edits service.go, adds handler.go + External() client.go + mock_gen.go.
	runGit(t, repo, "switch", "-c", "highbay/build-1-intake", base)
	writeFiles(t, repo, map[string]string{
		"services/intake/service.go":                          "package intake\n// implemented\n",
		"services/intake/handler.go":                          "package intake\n",
		"services/intake/clients/pagerduty/client.go":         "package pagerduty\n",
		"services/intake/clients/pagerduty/mocks/mock_gen.go": "package mocks\n",
	})
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "Implement intake slice")
	validTip := runGit(t, repo, "rev-parse", "HEAD")

	owned, disallowed, treeDigest, err := CheckSliceOwnedPaths(t.Context(), repo, ".", base, validTip, entryDir, importguard.HighbayServiceLocation("intake"))
	require.NoError(t, err)
	assert.Empty(t, disallowed)
	assert.NotEmpty(t, treeDigest)
	assert.ElementsMatch(t, []string{
		"services/intake/service.go",
		"services/intake/handler.go",
		"services/intake/clients/pagerduty/client.go",
		"services/intake/clients/pagerduty/mocks/mock_gen.go",
	}, owned)

	// Disallowed mutations: cmd/intake/main.go, design/, internal client_gen.go,
	// mock_gen.go without client.go, and sibling service.
	runGit(t, repo, "switch", "-c", "highbay/build-1-intake-bad", base)
	writeFiles(t, repo, map[string]string{
		"services/intake/cmd/intake/main.go":                  "package main\n// mutated\n",
		"services/intake/design/design.go":                    "package design\n// mutated\n",
		"services/intake/dependencies_gen.go":                 "package intake\n// mutated\n",
		"services/intake/clients/correlator/client_gen.go":    "package correlator\n// mutated\n",
		"services/intake/clients/orphanext/mocks/mock_gen.go": "package mocks\n",
		"services/correlator/service.go":                      "package correlator\n// mutated\n",
		"go.mod":                                              "module example.com/incidents\n\ngo 1.24\n// mutated\n",
		entry:                                                 "package api // mutated\n",
		extraGo:                                               "package api\n",
	})
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "Mutate disallowed paths")
	badTip := runGit(t, repo, "rev-parse", "HEAD")

	_, badDisallowed, _, err := CheckSliceOwnedPaths(t.Context(), repo, ".", base, badTip, entryDir, importguard.HighbayServiceLocation("intake"))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		"go.mod",
		"services/correlator/service.go",
		"services/intake/clients/correlator/client_gen.go",
		"services/intake/clients/orphanext/mocks/mock_gen.go",
		"services/intake/cmd/intake/main.go",
		"services/intake/dependencies_gen.go",
		"services/intake/design/design.go",
		entry,
		extraGo,
	}, badDisallowed)

	// Committed symlink (mode 120000) and internal-client decoy client.go +
	// mocks/mock_gen.go must both be rejected by CheckSliceOwnedPaths.
	runGit(t, repo, "switch", "-c", "highbay/build-1-intake-escape", base)
	require.NoError(t, os.Symlink("../../go.mod", filepath.Join(repo, "services/intake/escape_link.go")))
	writeFiles(t, repo, map[string]string{
		"services/intake/clients/correlator/client.go":         "package correlator\n// decoy\n",
		"services/intake/clients/correlator/mocks/mock_gen.go": "package mocks\n// tampered\n",
	})
	runGit(t, repo, "add", ".")
	runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000,"+base+",services/intake/lib")
	runGit(t, repo, "commit", "-m", "Attempt symlink, submodule and internal client decoy")
	escapeTip := runGit(t, repo, "rev-parse", "HEAD")

	_, escapeDisallowed, _, err := CheckSliceOwnedPaths(t.Context(), repo, ".", base, escapeTip, "design", importguard.HighbayServiceLocation("intake"))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		"services/intake/escape_link.go",
		"services/intake/lib",
		"services/intake/clients/correlator/client.go",
		"services/intake/clients/correlator/mocks/mock_gen.go",
	}, escapeDisallowed)

	// The submodule's checkout can move without changing the parent index.
	// Both the decision to check a working tree and its path check must see it.
	wc, err := MakeCopy(t.Context(), repo, BuilderSlotRole(1), SliceBranch(2, "intake"), escapeTip)
	require.NoError(t, err)
	const library = "services/intake/lib"
	runGit(t, wc.Dir(), "clone", "--quiet", "--local", "--no-checkout", repo, library)
	submodule := filepath.Join(wc.Dir(), library)
	runGit(t, submodule, "switch", "--detach", base)
	facts, err := wc.Facts(t.Context())
	require.NoError(t, err)
	assert.Zero(t, facts.UncommittedCount)
	runGit(t, submodule, "switch", "--detach", validTip)
	facts, err = wc.Facts(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{library}, facts.Uncommitted)
	assert.Equal(t, 1, facts.UncommittedCount)
	changed, disallowed, err := CheckSliceWorkingTreePaths(t.Context(), repo, wc.Dir(), ".", escapeTip, "design", importguard.HighbayServiceLocation("intake"))
	require.NoError(t, err)
	assert.Equal(t, []string{library}, changed)
	assert.Equal(t, []string{library}, disallowed)

	// Working-tree check must inspect beyond CopyFacts's 5-entry cap, reject
	// symlinks, and reject internal-client decoys before commit.
	runGit(t, repo, "switch", "-c", "highbay/build-1-intake-dirty", base)
	writeFiles(t, repo, map[string]string{
		"services/intake/a1.go":                                "package intake\n",
		"services/intake/a2.go":                                "package intake\n",
		"services/intake/a3.go":                                "package intake\n",
		"services/intake/a4.go":                                "package intake\n",
		"services/intake/a5.go":                                "package intake\n",
		"services/intake/a6.go":                                "package intake\n",
		"services/intake/clients/correlator/client.go":         "package correlator\n",
		"services/intake/clients/correlator/mocks/mock_gen.go": "package mocks\n",
		"services/correlator/z_escape.go":                      "package correlator\n",
		entry:                                                  "package api // mutated\n",
		extraGo:                                                "package api\n",
	})
	require.NoError(t, os.Symlink("../../go.mod", filepath.Join(repo, "services/intake/z_link.go")))
	_, dirtyDisallowed, err := CheckSliceWorkingTreePaths(t.Context(), repo, repo, ".", base, entryDir, importguard.HighbayServiceLocation("intake"))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		"services/correlator/z_escape.go",
		"services/intake/clients/correlator/client.go",
		"services/intake/clients/correlator/mocks/mock_gen.go",
		"services/intake/z_link.go",
		entry,
		extraGo,
	}, dirtyDisallowed)
}

// TestSliceChecksPreserveGitDirectory permits an external client mock in the
// selected module and refuses a change to the similarly named sibling.
func TestSliceChecksPreserveGitDirectory(t *testing.T) {
	t.Parallel()
	const prefix = "svc\\v2/"
	const client = "services/intake/clients/pagerduty/client.go"
	const mock = "services/intake/clients/pagerduty/mocks/mock_gen.go"
	const sibling = "svc/v2/services/intake/service.go"
	repo, _ := newProject(t, map[string]string{
		prefix + client: "package pagerduty\n",
		sibling:         "package intake\n",
	})
	base := runGit(t, repo, "rev-parse", "HEAD")
	writeFiles(t, repo, map[string]string{
		prefix + mock: "package mocks\n",
		sibling:       "package intake\n// changed outside the selected module\n",
	})
	location := importguard.HighbayServiceLocation("intake")

	changed, disallowed, err := CheckSliceWorkingTreePaths(t.Context(), repo, repo, prefix, base, "design", location)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{mock, sibling}, changed)
	assert.Equal(t, []string{sibling}, disallowed)

	runGit(t, repo, "add", "--", prefix+mock, sibling)
	runGit(t, repo, "commit", "-m", "Update a mock and the sibling module")
	tip := runGit(t, repo, "rev-parse", "HEAD")
	changed, disallowed, _, err = CheckSliceOwnedPaths(t.Context(), repo, prefix, base, tip, "design", location)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{mock, sibling}, changed)
	assert.Equal(t, []string{sibling}, disallowed)
}

// TestTransplantNonAncestorAndAdvanceCleanSliceSafety verifies TransplantOntoBase
// rejects commits that do not descend from oldBase and a clean slice advance
// leaves dirty or moved worktrees untouched.
func TestTransplantNonAncestorAndAdvanceCleanSliceSafety(t *testing.T) {
	t.Parallel()

	repo, _ := newProject(t, map[string]string{
		"go.mod":                 "module example.com/incidents\n\ngo 1.24\n",
		"services/s1/service.go": "package s1\n",
	})
	base0 := runGit(t, repo, "rev-parse", "HEAD")

	// Advance main to base1, then create an unrelated commit off base0.
	writeFiles(t, repo, map[string]string{"go.mod": "module example.com/incidents\n\ngo 1.24\n// g1\n"})
	runGit(t, repo, "add", "go.mod")
	runGit(t, repo, "commit", "-m", "g1")
	base1 := runGit(t, repo, "rev-parse", "HEAD")

	writeFiles(t, repo, map[string]string{"go.mod": "module example.com/incidents\n\ngo 1.24\n// g2\n"})
	runGit(t, repo, "add", "go.mod")
	runGit(t, repo, "commit", "-m", "g2")
	base2 := runGit(t, repo, "rev-parse", "HEAD")

	// base0 does not descend from base1: TransplantOntoBase must refuse rather than returning base2.
	_, _, err := TransplantOntoBase(t.Context(), repo, base1, base2, base0)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not descend")

	// The advance refuses if the branch moved past oldHead or has dirty files.
	role := BuilderSlotRole(1)
	branch := SliceBranch(1, "s1")
	wc, err := MakeCopy(t.Context(), repo, role, branch, base1)
	require.NoError(t, err)
	writeFiles(t, wc.Project(), map[string]string{"services/s1/service.go": "package s1\nconst V = 1\n"})
	runGit(t, wc.Project(), "add", "services/s1/service.go")
	runGit(t, wc.Project(), "commit", "-m", "s1 v1")
	oldHead := runGit(t, wc.Project(), "rev-parse", "HEAD")

	transplanted, conflict, err := TransplantOntoBase(t.Context(), repo, base1, base2, oldHead)
	require.NoError(t, err)
	require.Empty(t, conflict)

	// Dirty tree refuses without touching dirty file or moving branch.
	dirtyPath := filepath.Join(wc.Project(), "services", "s1", "wip.go")
	require.NoError(t, os.WriteFile(dirtyPath, []byte("package s1\n"), 0o600))
	journal := &testAdvanceJournal{}
	update, err := wc.BeginCopyAdvance(t.Context(), branch, oldHead, transplanted, journal)
	require.NoError(t, err)
	advanced, _, err := wc.advanceCleanSliceToCommit(t.Context(), role, update, journal)
	require.NoError(t, err)
	assert.False(t, advanced)
	assert.Equal(t, oldHead, runGit(t, repo, "rev-parse", "refs/heads/"+branch))

	// Removing dirty file allows clean advance to exact transplanted commit.
	require.NoError(t, os.Remove(dirtyPath))
	update, err = wc.BeginCopyAdvance(t.Context(), branch, oldHead, transplanted, journal)
	require.NoError(t, err)
	advanced, _, err = wc.advanceCleanSliceToCommit(t.Context(), role, update, journal)
	require.NoError(t, err)
	assert.True(t, advanced)
	assert.Equal(t, transplanted, runGit(t, repo, "rev-parse", "refs/heads/"+branch))
}

// TestSliceRebaseUsesTheCheckoutsOwnBase preserves a separate Builder commit
// based on g0 when the server already rechecked that service against g1.
func TestSliceRebaseUsesTheCheckoutsOwnBase(t *testing.T) {
	t.Parallel()
	const module = "module example.com/orders\n\ngo 1.27\n"
	const changed = "services/orders/later.go"
	const source = "package orders"
	repo, _ := newProject(t, map[string]string{"go.mod": module})
	g0 := revision(t, repo, "HEAD")
	g1 := commitAll(t, repo, "Advance to g1", map[string]string{"go.mod": module + "// g1\n"})
	g2 := commitAll(t, repo, "Advance to g2", map[string]string{"go.mod": module + "// g2\n"})
	role := BuilderSlotRole(1)
	branch := SliceBranch(1, "orders")
	copy, err := MakeCopy(t.Context(), repo, role, branch, g0)
	require.NoError(t, err)
	commitAll(t, copy.Project(), "Save separate Orders work", map[string]string{changed: source + "\n"})

	outcome, tip, _, err := copy.RebaseSliceOntoBase(t.Context(), role, branch, g2, "services/orders", []string{g1, g0}, &testAdvanceJournal{})
	require.NoError(t, err)
	require.Equal(t, SliceRebased, outcome)
	assert.Equal(t, g2, revision(t, repo, tip+"^"))
	assert.Equal(t, "Save separate Orders work", runGit(t, repo, "log", "-1", "--format=%s", tip))
	assert.Equal(t, source, runGit(t, repo, "show", tip+":"+changed))
}

// TestRebaseBuilderGeneratedConflict checks that only files owned by
// generation and reproducible at the new base can bypass a conflict.
func TestRebaseBuilderGeneratedConflict(t *testing.T) {
	t.Parallel()
	const client = "services/inventory/clients/notifier/client.go"
	const mock = "services/inventory/clients/notifier/mocks/mock_gen.go"
	const internal = "services/inventory/clients/notifier/client_gen.go"
	const header = "// Code generated by highbay; DO NOT EDIT.\npackage mocks\n"
	for _, test := range []struct {
		name, file, prefix string
		editClient         bool
		recorded           bool
		outcome            SliceRebaseOutcome
	}{
		{name: "generated mock with unchanged source", file: mock, prefix: header, outcome: SliceRebased},
		{name: "mock with edited client", file: mock, prefix: header, editClient: true, outcome: SliceRebaseConflict},
		{name: "handwritten file at generated client path", file: internal,
			prefix: "package notifier\n", outcome: SliceRebaseConflict},
		{name: "recorded generated client", file: internal, prefix: header, recorded: true, outcome: SliceRebased},
		{name: "client without recorded generation ownership", file: internal, prefix: header, outcome: SliceRebaseConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{
				"go.mod":  "module example.com/service\n\ngo 1.24\n",
				client:    "package notifier\n",
				test.file: test.prefix + "const Version = 0\n",
			}
			if test.recorded {
				files["gen/highbay_manifest.json"] = `{"` + test.file + `":""}`
			}
			repo, _ := newProject(t, files)
			oldBase := runGit(t, repo, "rev-parse", "HEAD")
			role := BuilderSlotRole(0)
			branch := SliceBranch(1, "inventory")
			copy, err := MakeCopy(t.Context(), repo, role, branch, oldBase)
			require.NoError(t, err)
			local := map[string]string{test.file: test.prefix + "const Version = 1\n"}
			paths := []string{test.file}
			if test.editClient {
				local[client] = "package notifier\nconst Timeout = 5\n"
				paths = append(paths, client)
			}
			writeFiles(t, copy.Project(), local)
			runGit(t, copy.Project(), append([]string{"add", "--"}, paths...)...)
			runGit(t, copy.Project(), "commit", "-m", "Save the Builder's work")
			oldTip := runGit(t, copy.Project(), "rev-parse", "HEAD")

			writeFiles(t, repo, map[string]string{test.file: test.prefix + "const Version = 2\n"})
			runGit(t, repo, "add", test.file)
			runGit(t, repo, "commit", "-m", "Advance the build base")
			newBase := runGit(t, repo, "rev-parse", "HEAD")
			outcome, tip, facts, err := copy.RebaseSliceOntoBase(t.Context(), role, branch, newBase, "services/inventory", []string{oldBase}, &testAdvanceJournal{})
			require.NoError(t, err)
			require.Equal(t, test.outcome, outcome)
			if outcome == SliceRebaseConflict {
				assert.Equal(t, []string{test.file}, facts.ConflictPaths)
				assert.Equal(t, oldTip, runGit(t, copy.Project(), "rev-parse", "HEAD"))
			} else {
				assert.Equal(t, runGit(t, repo, "show", newBase+":"+test.file), runGit(t, repo, "show", tip+":"+test.file))
			}
		})
	}
}

// TestRebaseTesterIgnoresPreparedOutputs leaves the mixed gen/ tree for
// assignment preparation, which knows exactly which paths it will replace.
func TestRebaseTesterIgnoresPreparedOutputs(t *testing.T) {
	t.Parallel()
	repo, _ := newProject(t, map[string]string{
		"go.mod":                        "module example.com/service\n\ngo 1.24\n",
		"eval/design/design.go":         "package design\n",
		"eval/gen/orders/assets/labels": "base\n",
		".gitignore":                    "/eval/gen/orders/ignored\n",
	})
	oldBase := runGit(t, repo, "rev-parse", "HEAD")
	writeFiles(t, repo, map[string]string{"go.mod": "module example.com/service\n\ngo 1.24\n// new base\n"})
	runGit(t, repo, "add", "go.mod")
	runGit(t, repo, "commit", "-m", "Advance base")
	newBase := runGit(t, repo, "rev-parse", "HEAD")

	branch := TestsRole.Branch(1)
	copy, err := MakeCopy(t.Context(), repo, TestsRole, branch, oldBase)
	require.NoError(t, err)
	generatedPath := "eval/gen/suite.go"
	generated := "// Code generated by Highbay. DO NOT EDIT.\npackage gen\n"
	authoredPath := "eval/acceptance/draft.go"
	authored := "package acceptance\n"
	outsidePath := "notes.txt"
	writeFiles(t, copy.Project(), map[string]string{
		generatedPath:                   generated,
		"eval/gen/orders/assets/labels": "edited\n",
		"eval/gen/orders/extra":         "untracked\n",
		"eval/gen/orders/ignored":       "ignored\n",
		authoredPath:                    authored,
		outsidePath:                     "outside eval\n",
	})

	outcome, _, _, err := copy.RebaseSliceOntoBase(t.Context(), TestsRole, branch, newBase, "", []string{oldBase}, &testAdvanceJournal{})
	require.NoError(t, err)
	require.Equal(t, SliceRebaseDirty, outcome)
	assert.Equal(t, oldBase, runGit(t, copy.Project(), "rev-parse", "HEAD"))
	assert.FileExists(t, filepath.Join(copy.Project(), generatedPath))
	assert.FileExists(t, filepath.Join(copy.Project(), authoredPath))
	require.NoError(t, os.Remove(filepath.Join(copy.Project(), outsidePath)))

	outcome, tip, _, err := copy.RebaseSliceOntoBase(t.Context(), TestsRole, branch, newBase, "", []string{oldBase}, &testAdvanceJournal{})
	require.NoError(t, err)
	assert.Equal(t, SliceRebased, outcome)
	assert.Equal(t, newBase, tip)
	for name, want := range map[string]string{
		generatedPath: generated, "eval/gen/orders/assets/labels": "edited\n",
		"eval/gen/orders/extra": "untracked\n", "eval/gen/orders/ignored": "ignored\n",
	} {
		data, err := os.ReadFile(filepath.Join(copy.Project(), name))
		require.NoError(t, err, name)
		assert.Equal(t, want, string(data), name)
	}
	kept, err := os.ReadFile(filepath.Join(copy.Project(), authoredPath))
	require.NoError(t, err)
	assert.Equal(t, authored, string(kept))
}

// TestTesterReplayKeepsProjectConflicts uses real Git merges to distinguish
// a shared package's project files from files generated on both branches.
func TestTesterReplayKeepsProjectConflicts(t *testing.T) {
	t.Parallel()
	const (
		header = "// Code generated by highbay; DO NOT EDIT.\n"
		module = "backend/eval"
		output = "gen/orders/details"
		file   = module + "/" + output
		record = module + "/" + genpublish.OutputsPath
		nested = module + "/gen/orders/go.mod"
	)
	for _, tc := range []struct {
		name, baseHeader, testerHeader string
		baseRecorded, testerRecorded   bool
		nested                         bool
		want                           SliceRebaseOutcome
	}{
		{"project conflict", "", "", false, false, false, SliceRebaseConflict},
		{"header-only conflict", header, header, false, false, false, SliceRebaseConflict},
		{"project edit against generated replacement", header, "", true, false, false, SliceRebaseConflict},
		{"both recorded", header, header, true, true, false, SliceRebased},
		{"recorded before nesting", header, header, true, true, true, SliceRebaseConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, _ := newProject(t, map[string]string{file: "original\n"})
			base := runGit(t, repo, "rev-parse", "HEAD")
			branch := TestsRole.Branch(1)
			copy, err := MakeCopy(t.Context(), filepath.Join(repo, "backend"), TestsRole, branch, base)
			require.NoError(t, err)
			writeVersion := func(dir, contents string, recorded bool) {
				t.Helper()
				if recorded {
					root, err := os.OpenRoot(filepath.Join(dir, module))
					require.NoError(t, err)
					_, publishErr := genpublish.Publish(t.Context(), root, map[string][]byte{
						output: []byte(contents),
					})
					require.NoError(t, root.Close())
					require.NoError(t, publishErr)
					runGit(t, dir, "add", "--", record)
				} else {
					writeFiles(t, dir, map[string]string{file: contents})
				}
				if tc.nested {
					writeFiles(t, dir, map[string]string{nested: "module example.com/orders\n"})
					runGit(t, dir, "add", "--", nested)
				}
			}
			writeVersion(copy.Dir(), tc.testerHeader+"mine\n", tc.testerRecorded)
			runGit(t, copy.Dir(), "commit", "-am", "Save Tester changes")
			tip := runGit(t, copy.Dir(), "rev-parse", "HEAD")
			writeVersion(repo, tc.baseHeader+"updated\n", tc.baseRecorded)
			runGit(t, repo, "commit", "-am", "Advance the base")
			next := runGit(t, repo, "rev-parse", "HEAD")
			outcome, _, facts, err := copy.RebaseSliceOntoBase(t.Context(), TestsRole, branch, next, "", []string{base}, &testAdvanceJournal{})
			require.NoError(t, err)
			require.Equal(t, tc.want, outcome)
			if outcome == SliceRebaseConflict {
				assert.Contains(t, facts.ConflictPaths, file)
				assert.Equal(t, tip, runGit(t, copy.Dir(), "rev-parse", "HEAD"))
			} else {
				assert.Equal(t, header+"updated", runGit(t, copy.Dir(), "show", "HEAD:"+file))
				assert.Equal(t, runGit(t, repo, "show", "HEAD:"+record), runGit(t, copy.Dir(), "show", "HEAD:"+record))
			}
		})
	}
}

// TestJoinSliceRebaseAndAssembleCandidate verifies sequential slice switching,
// dirty-tree and conflict guards on base_generation advance, 5-slice candidate
// assembly onto highbay/build-<n>, and foreign-build isolation across slice/base refs.
func TestJoinSliceRebaseAndAssembleCandidate(t *testing.T) {
	t.Parallel()

	repo, _ := newProject(t, map[string]string{
		"go.mod":                 "module example.com/incidents\n\ngo 1.24\n",
		"services/s1/service.go": "package s1\n",
		"services/s2/service.go": "package s2\n",
		"services/s3/service.go": "package s3\n",
		"services/s4/service.go": "package s4\n",
		"services/s5/service.go": "package s5\n",
	})
	base0 := runGit(t, repo, "rev-parse", "HEAD")
	runGit(t, repo, "branch", BaseBranch(2, 0), base0)

	// Earlier build 1 slice commit not in build 2's base must be flagged as foreign work.
	runGit(t, repo, "switch", "-c", SliceBranch(1, "s1"), base0)
	writeFiles(t, repo, map[string]string{"services/s1/foreign.go": "package s1\n"})
	runGit(t, repo, "add", "services/s1/foreign.go")
	runGit(t, repo, "commit", "-m", "Build 1 s1 work")
	foreignCommit := runGit(t, repo, "rev-parse", "HEAD")
	runGit(t, repo, "switch", "main")

	slotRole := BuilderSlotRole(1)
	wc, err := MakeCopy(t.Context(), repo, slotRole, SliceBranch(2, "s1"), base0)
	require.NoError(t, err)

	// Write and commit s1 on build 2, then create g1 advancing go.mod.
	writeFiles(t, wc.Project(), map[string]string{"services/s1/service.go": "package s1\nconst V = 1\n"})
	runGit(t, wc.Project(), "add", "services/s1/service.go")
	runGit(t, wc.Project(), "commit", "-m", "Implement s1")

	runGit(t, repo, "switch", "-c", BaseBranch(2, 1), base0)
	writeFiles(t, repo, map[string]string{"go.mod": "module example.com/incidents\n\ngo 1.24\n// g1\n"})
	runGit(t, repo, "add", "go.mod")
	runGit(t, repo, "commit", "-m", "Advance base to g1")
	base1 := runGit(t, repo, "rev-parse", "HEAD")
	runGit(t, repo, "switch", "main")

	// Dirty working tree in wc must refuse rebase and leave dirty file untouched!
	dirtyPath := filepath.Join(wc.Project(), "services", "s1", "wip.go")
	require.NoError(t, os.WriteFile(dirtyPath, []byte("package s1\n// dirty\n"), 0o600))
	rebOut, _, rebFacts, err := wc.RebaseSliceOntoBase(t.Context(), slotRole, SliceBranch(2, "s1"), base1, "services/s1", []string{base0}, &testAdvanceJournal{})
	require.NoError(t, err)
	assert.Equal(t, SliceRebaseDirty, rebOut)
	assert.Equal(t, 1, rebFacts.UncommittedCount)
	rawDirty, err := os.ReadFile(dirtyPath)
	require.NoError(t, err)
	assert.Equal(t, "package s1\n// dirty\n", string(rawDirty))

	// Once committed cleanly, RebaseSliceOntoBase replays onto base1.
	runGit(t, wc.Project(), "add", "services/s1/wip.go")
	runGit(t, wc.Project(), "commit", "-m", "Commit wip")
	rebOut, s1Tip, _, err := wc.RebaseSliceOntoBase(t.Context(), slotRole, SliceBranch(2, "s1"), base1, "services/s1", []string{base0}, &testAdvanceJournal{})
	require.NoError(t, err)
	assert.Equal(t, SliceRebased, rebOut)
	anc, err := isAncestor(t.Context(), repo, base1, s1Tip)
	require.NoError(t, err)
	assert.True(t, anc, "rebased s1 tip must descend from g1")

	// Switch the same worker copy sequentially through s2..s5 on g1 and commit each slice.
	sliceCommits := map[string]string{"s1": s1Tip}
	for _, svc := range []string{"s2", "s3", "s4", "s5"} {
		joinOut, _, jErr := wc.JoinSlice(t.Context(), slotRole, 2, svc, base1, "chg-2")
		require.NoError(t, jErr)
		assert.Equal(t, Joined, joinOut)
		rel := filepath.Join("services", svc, "service.go")
		writeFiles(t, wc.Project(), map[string]string{rel: "package " + svc + "\nconst Implemented = true\n"})
		runGit(t, wc.Project(), "add", rel)
		runGit(t, wc.Project(), "commit", "-m", "Implement "+svc)
		sliceCommits[svc] = runGit(t, wc.Project(), "rev-parse", "HEAD")
	}

	// Assemble all 5 verified slice commits onto base1 into highbay/build-2.
	assembled, err := AssembleCandidateCommit(
		t.Context(), repo, base1, sliceCommits, BuilderRole.Branch(2), "", "Assemble 5 slices",
	)
	require.NoError(t, err)
	assert.Equal(t, assembled, runGit(t, repo, "rev-parse", "refs/heads/"+BuilderRole.Branch(2)))

	// Conditional update-ref fails if expectedOldOID mismatches.
	_, err = AssembleCandidateCommit(
		t.Context(), repo, base1, sliceCommits, BuilderRole.Branch(2), base0, "Stale expected OID",
	)
	require.Error(t, err)

	// CheckBuildCommit accepts assembled commit on build 2 (own slice/base branches ignored)
	// and flags foreignCommit if merged into build 2.
	ownBranches := [2]string{BuilderRole.Branch(2), TestsRole.Branch(2)}
	checkOK, err := CheckBuildCommit(t.Context(), repo, assembled, BuilderRole.Branch(2), base0, "", ownBranches, nil)
	require.NoError(t, err)
	assert.True(t, checkOK.OnBranch)
	assert.True(t, checkOK.FromBase)
	assert.Empty(t, checkOK.Foreign)

	// Merging foreignCommit from highbay/build-1-s1 into highbay/build-2 must be caught!
	mergedForeignTree, conflict, err := mergeTreeOnto(t.Context(), repo, base0, assembled, foreignCommit)
	require.NoError(t, err)
	require.Empty(t, conflict)
	badCandidate, err := git(t.Context(), repo, nil, "commit-tree", "--no-gpg-sign", mergedForeignTree, "-p", assembled, "-p", foreignCommit, "-m", " Sneak build 1 slice")
	require.NoError(t, err)
	runGit(t, repo, "update-ref", "refs/heads/"+BuilderRole.Branch(2), badCandidate)

	checkBad, err := CheckBuildCommit(t.Context(), repo, badCandidate, BuilderRole.Branch(2), base0, "", ownBranches, nil)
	require.NoError(t, err)
	require.NotEmpty(t, checkBad.Foreign)
	assert.Equal(t, SliceBranch(1, "s1"), checkBad.Foreign[0].Branch)
}

func TestRebaseTesterCarriesAuthoredEvalFiles(t *testing.T) {
	// Uses package-level beforeTesterCarryWrite hook in subtests, so stay sequential.
	makeHarness := func(t *testing.T) (string, string, string, WorkingCopy, string) {
		t.Helper()
		repo, _ := newProject(t, map[string]string{
			"go.mod":                     "module example.com/testercarry\n\ngo 1.24.0\n",
			"eval/go.mod":                "module example.com/testercarry/eval\n\ngo 1.24.0\n",
			"eval/existing_test.go":      "package eval\n\nconst Existing = 1\n",
			"eval/gen/orders/notes":      "base\n",
			"eval/design/story_tests.go": "package design\n// base0\n",
			"services/orders/service.go": "package orders\nconst Version = 1\n",
		})
		base0 := runGit(t, repo, "rev-parse", "HEAD")

		runGit(t, repo, "switch", "-c", "base1", base0)
		writeFiles(t, repo, map[string]string{
			"services/orders/service.go": "package orders\nconst Version = 2\n",
			"services/orders/extra.go":   "package orders\nconst Extra = true\n",
		})
		runGit(t, repo, "add", "services/orders/service.go", "services/orders/extra.go")
		runGit(t, repo, "commit", "-m", "Advance base to target 2")
		base1 := runGit(t, repo, "rev-parse", "HEAD")
		runGit(t, repo, "switch", "main")

		testsBranch := TestsRole.Branch(1)
		wc, err := MakeCopy(t.Context(), repo, TestsRole, testsBranch, base0)
		require.NoError(t, err)
		return repo, base0, base1, wc, testsBranch
	}

	for _, authored := range []bool{false, true} {
		name := "generated only"
		if authored {
			name = "with authored tests"
		}
		t.Run("branch moves during generated restore "+name, func(t *testing.T) {
			repo, base, next, wc, branch := makeHarness(t)
			const story = "eval/design/story_tests.go"
			const dirty = "package design\n// regenerated\n"
			writeFiles(t, wc.Dir(), map[string]string{story: dirty})
			if authored {
				writeFiles(t, wc.Dir(), map[string]string{"eval/extra_test.go": "package eval\n"})
			}
			moved := runGit(t, repo, "commit-tree", "--no-gpg-sign", base+"^{tree}", "-p", base, "-m", "Moved")
			armGitMutation(t, "reset", repo, "refs/heads/"+branch, base, moved, "")
			outcome, tip, facts, err := wc.RebaseSliceOntoBase(t.Context(), TestsRole, branch, next, "", []string{base}, &testAdvanceJournal{})
			require.NoError(t, err)
			assert.Equal(t, SliceRebaseDirty, outcome)
			assert.Empty(t, tip)
			assert.Contains(t, facts.Step, "get_test_writer_assignment")
			assert.Contains(t, facts.Uncommitted, story)
			assert.Equal(t, moved, runGit(t, wc.Dir(), "rev-parse", "HEAD"))
			data, err := os.ReadFile(filepath.Join(wc.Dir(), story))
			require.NoError(t, err)
			assert.Equal(t, dirty, string(data))
		})
	}

	t.Run("carries_modified_untracked_nested_and_staged_only_eval_files", func(t *testing.T) {
		_, base0, base1, wc, testsBranch := makeHarness(t)
		writeFiles(t, wc.Project(), map[string]string{
			"eval/existing_test.go":              "package eval\n\nconst Existing = 42\n",
			"eval/scenarios/orders_flow_test.go": "package scenarios\n\nconst Authored = true\n",
			"eval/staged_only_test.go":           "package eval\n\nconst StagedOnly = true\n",
			"eval/design/story_tests.go":         "package design\n// generated dirty output\n",
		})
		runGit(t, wc.Project(), "add", "eval/staged_only_test.go")

		outcome, tip, _, err := wc.RebaseSliceOntoBase(t.Context(), TestsRole, testsBranch, base1, "", []string{base0}, &testAdvanceJournal{})
		require.NoError(t, err)
		assert.Equal(t, SliceRebased, outcome)
		assert.Equal(t, base1, tip)
		assert.Equal(t, base1, runGit(t, wc.Project(), "rev-parse", "HEAD"))

		extra, err := os.ReadFile(filepath.Join(wc.Project(), "services", "orders", "extra.go"))
		require.NoError(t, err)
		assert.Contains(t, string(extra), "const Extra = true")

		existing, err := os.ReadFile(filepath.Join(wc.Project(), "eval", "existing_test.go"))
		require.NoError(t, err)
		assert.Equal(t, "package eval\n\nconst Existing = 42\n", string(existing))

		nested, err := os.ReadFile(filepath.Join(wc.Project(), "eval", "scenarios", "orders_flow_test.go"))
		require.NoError(t, err)
		assert.Equal(t, "package scenarios\n\nconst Authored = true\n", string(nested))

		stagedOnly, err := os.ReadFile(filepath.Join(wc.Project(), "eval", "staged_only_test.go"))
		require.NoError(t, err)
		assert.Equal(t, "package eval\n\nconst StagedOnly = true\n", string(stagedOnly))
		assert.Equal(t, "A  eval/staged_only_test.go", runGit(t, wc.Project(), "status", "--porcelain", "--", "eval/staged_only_test.go"))
		assert.Equal(t, "package eval\n\nconst StagedOnly = true", runGit(t, wc.Project(), "show", ":eval/staged_only_test.go"))
	})

	t.Run("rejects_modified_and_untracked_files_outside_eval", func(t *testing.T) {
		_, base0, base1, wc, testsBranch := makeHarness(t)
		writeFiles(t, wc.Project(), map[string]string{
			"eval/new_test.go":           "package eval\n",
			"services/orders/service.go": "package orders\nconst Hacked = true\n",
		})
		outcome, _, _, err := wc.RebaseSliceOntoBase(t.Context(), TestsRole, testsBranch, base1, "", []string{base0}, &testAdvanceJournal{})
		require.NoError(t, err)
		assert.Equal(t, SliceRebaseDirty, outcome)
		assert.Equal(t, base0, runGit(t, wc.Project(), "rev-parse", "HEAD"))

		runGit(t, wc.Project(), "restore", "services/orders/service.go")
		writeFiles(t, wc.Project(), map[string]string{"outside_untracked.txt": "keep me\n"})
		outcome, _, _, err = wc.RebaseSliceOntoBase(t.Context(), TestsRole, testsBranch, base1, "", []string{base0}, &testAdvanceJournal{})
		require.NoError(t, err)
		assert.Equal(t, SliceRebaseDirty, outcome)
		assert.Equal(t, base0, runGit(t, wc.Project(), "rev-parse", "HEAD"))
		kept, err := os.ReadFile(filepath.Join(wc.Project(), "outside_untracked.txt"))
		require.NoError(t, err)
		assert.Equal(t, "keep me\n", string(kept))
	})

	t.Run("rejects_symlink_inside_eval", func(t *testing.T) {
		_, base0, base1, wc, testsBranch := makeHarness(t)
		secret := filepath.Join(t.TempDir(), "secret.txt")
		require.NoError(t, os.WriteFile(secret, []byte("secret"), 0o600))
		require.NoError(t, os.Symlink(secret, filepath.Join(wc.Project(), "eval", "leak_test.go")))

		outcome, _, _, err := wc.RebaseSliceOntoBase(t.Context(), TestsRole, testsBranch, base1, "", []string{base0}, &testAdvanceJournal{})
		require.NoError(t, err)
		assert.Equal(t, SliceRebaseDirty, outcome)
		assert.Equal(t, base0, runGit(t, wc.Project(), "rev-parse", "HEAD"))
	})

	t.Run("preserves_staged_and_distinct_unstaged_versions_of_same_eval_file", func(t *testing.T) {
		_, base0, base1, wc, testsBranch := makeHarness(t)
		targetPath := filepath.Join(wc.Project(), "eval", "gen", "orders", "notes")
		require.NoError(t, os.WriteFile(targetPath, []byte("package eval\n\nconst Existing = 100 // staged\n"), 0o600))
		runGit(t, wc.Project(), "add", "eval/gen/orders/notes")
		require.NoError(t, os.WriteFile(targetPath, []byte("package eval\n\nconst Existing = 200 // unstaged\n"), 0o600))
		beforeInfo, err := os.Stat(targetPath)
		require.NoError(t, err)

		outcome, tip, _, err := wc.RebaseSliceOntoBase(t.Context(), TestsRole, testsBranch, base1, "", []string{base0}, &testAdvanceJournal{})
		require.NoError(t, err)
		assert.Equal(t, SliceRebased, outcome)
		assert.Equal(t, base1, tip)
		assert.Equal(t, base1, runGit(t, wc.Project(), "rev-parse", "HEAD"))

		staged := runGit(t, wc.Project(), "show", ":eval/gen/orders/notes")
		assert.Contains(t, staged, "const Existing = 100 // staged")
		worktree, err := os.ReadFile(targetPath)
		require.NoError(t, err)
		assert.Equal(t, "package eval\n\nconst Existing = 200 // unstaged\n", string(worktree))
		afterInfo, err := os.Stat(targetPath)
		require.NoError(t, err)
		assert.True(t, os.SameFile(beforeInfo, afterInfo), "carry must never rewrite disjoint Tester-authored files")
	})

	t.Run("preserves_late_authored_edit_after_final_check", func(t *testing.T) {
		_, base0, base1, wc, testsBranch := makeHarness(t)
		targetPath := filepath.Join(wc.Project(), "eval", "existing_test.go")
		require.NoError(t, os.WriteFile(targetPath, []byte("package eval\n\nconst Existing = 10\n"), 0o600))
		beforeInfo, err := os.Stat(targetPath)
		require.NoError(t, err)

		t.Cleanup(func() { beforeTesterCarryReadTree = nil })
		beforeTesterCarryReadTree = func() {
			_ = os.WriteFile(targetPath, []byte("package eval\n\nconst Existing = 999 // newer concurrent edit\n"), 0o600)
		}

		outcome, tip, _, err := wc.RebaseSliceOntoBase(t.Context(), TestsRole, testsBranch, base1, "", []string{base0}, &testAdvanceJournal{})
		require.NoError(t, err)
		assert.Equal(t, SliceRebased, outcome)
		assert.Equal(t, base1, tip)
		assert.Equal(t, base1, runGit(t, wc.Project(), "rev-parse", "HEAD"))

		after, err := os.ReadFile(targetPath)
		require.NoError(t, err)
		assert.Equal(t, "package eval\n\nconst Existing = 999 // newer concurrent edit\n", string(after))
		afterInfo, err := os.Stat(targetPath)
		require.NoError(t, err)
		assert.True(t, os.SameFile(beforeInfo, afterInfo), "late authored save must remain untouched in place")
	})

	t.Run("preserves_late_index_stage_after_final_check", func(t *testing.T) {
		_, base0, base1, wc, testsBranch := makeHarness(t)
		targetPath := filepath.Join(wc.Project(), "eval", "existing_test.go")
		require.NoError(t, os.WriteFile(targetPath, []byte("package eval\n\nconst Existing = 10\n"), 0o600))

		t.Cleanup(func() { beforeTesterCarryReadTree = nil })
		beforeTesterCarryReadTree = func() {
			runGit(t, wc.Project(), "add", "eval/existing_test.go")
		}

		outcome, tip, _, err := wc.RebaseSliceOntoBase(t.Context(), TestsRole, testsBranch, base1, "", []string{base0}, &testAdvanceJournal{})
		require.NoError(t, err)
		assert.Equal(t, SliceRebased, outcome)
		assert.Equal(t, base1, tip)
		assert.Equal(t, base1, runGit(t, wc.Project(), "rev-parse", "HEAD"))
		staged := runGit(t, wc.Project(), "show", ":eval/existing_test.go")
		assert.Contains(t, staged, "const Existing = 10")
	})

	t.Run("aborts_untouched_when_late_write_dirties_base_updated_file", func(t *testing.T) {
		_, base0, base1, wc, testsBranch := makeHarness(t)
		authoredPath := filepath.Join(wc.Project(), "eval", "existing_test.go")
		require.NoError(t, os.WriteFile(authoredPath, []byte("package eval\n\nconst Existing = 42\n"), 0o600))
		collidingBasePath := filepath.Join(wc.Project(), "services", "orders", "extra.go")

		t.Cleanup(func() { beforeTesterCarryReadTree = nil })
		beforeTesterCarryReadTree = func() {
			_ = os.WriteFile(collidingBasePath, []byte("package orders\n\nconst LocalDraft = true\n"), 0o600)
		}

		outcome, _, _, err := wc.RebaseSliceOntoBase(t.Context(), TestsRole, testsBranch, base1, "", []string{base0}, &testAdvanceJournal{})
		require.NoError(t, err)
		assert.Equal(t, SliceRebaseDirty, outcome)
		assert.Equal(t, base0, runGit(t, wc.Project(), "rev-parse", "HEAD"))

		keptBase, err := os.ReadFile(collidingBasePath)
		require.NoError(t, err)
		assert.Equal(t, "package orders\n\nconst LocalDraft = true\n", string(keptBase))
		keptAuthored, err := os.ReadFile(authoredPath)
		require.NoError(t, err)
		assert.Equal(t, "package eval\n\nconst Existing = 42\n", string(keptAuthored))
	})

	t.Run("distinguishes_index_lock_refusal_from_an_uncertain_write", func(t *testing.T) {
		for _, failure := range []string{"index already locked", "write outcome unknown"} {
			t.Run(failure, func(t *testing.T) {
				_, base0, base1, wc, branch := makeHarness(t)
				writeFiles(t, wc.Project(), map[string]string{"eval/existing_test.go": "package eval\n// saved draft\n"})
				realGit, err := exec.LookPath("git")
				require.NoError(t, err)
				lock := filepath.Join(wc.gitDir, "index.lock")
				shim := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(shim, "git"), []byte(`#!/bin/sh
case " $* " in
    *" read-tree -m -u "*)
        printf '%s\n' 'held by another command' > "$HIGHBAY_TEST_CARRY_INDEX_LOCK" || exit 1
        if [ "$HIGHBAY_TEST_CARRY_FAILURE" = "write outcome unknown" ]; then
            printf '%s\n' 'fatal: unable to write new index file' >&2
            exit 128
        fi
        ;;
esac
exec "$HIGHBAY_TEST_CARRY_GIT" "$@"
`), 0o700))
				t.Setenv("HIGHBAY_TEST_CARRY_GIT", realGit)
				t.Setenv("HIGHBAY_TEST_CARRY_INDEX_LOCK", lock)
				t.Setenv("HIGHBAY_TEST_CARRY_FAILURE", failure)
				t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))

				journal := &testAdvanceJournal{}
				outcome, _, facts, err := wc.RebaseSliceOntoBase(t.Context(), TestsRole, branch, base1, "", []string{base0}, journal)
				if failure == "index already locked" {
					require.NoError(t, err)
					assert.Equal(t, SliceRebaseDirty, outcome)
					assert.Equal(t, lock, facts.IndexLock)
					assert.Contains(t, facts.Step, "get_test_writer_assignment")
					assert.Nil(t, journal.active)
				} else {
					require.ErrorIs(t, err, ErrCopyAdvanceInterrupted)
					require.NotNil(t, journal.active)
				}
				locked, err := os.ReadFile(lock)
				require.NoError(t, err)
				assert.Equal(t, "held by another command\n", string(locked))
				assert.Equal(t, base0, runGit(t, wc.Project(), "rev-parse", "HEAD"))
				assert.Empty(t, runGit(t, wc.Project(), "ls-files", "--", "services/orders/extra.go"))
				assert.NoFileExists(t, filepath.Join(wc.Project(), "services", "orders", "extra.go"))
				authored, err := os.ReadFile(filepath.Join(wc.Project(), "eval", "existing_test.go"))
				require.NoError(t, err)
				assert.Equal(t, "package eval\n// saved draft\n", string(authored))
			})
		}
	})

	t.Run("rolls_back_base_files_without_touching_authored_eval_when_update_ref_fails", func(t *testing.T) {
		repo, base0, base1, wc, testsBranch := makeHarness(t)
		authoredPath := filepath.Join(wc.Project(), "eval", "existing_test.go")
		require.NoError(t, os.WriteFile(authoredPath, []byte("package eval\n\nconst Existing = 100 // staged\n"), 0o600))
		runGit(t, wc.Project(), "add", "eval/existing_test.go")
		require.NoError(t, os.WriteFile(authoredPath, []byte("package eval\n\nconst Existing = 200 // unstaged\n"), 0o600))
		beforeInfo, err := os.Stat(authoredPath)
		require.NoError(t, err)

		// Lock refs/heads/<testsBranch> in the shared repository gitdir right
		// before update-ref so update-ref fails while HEAD stays at base0 and
		// recoverTesterCarryAdvance automatically rolls back only base files.
		refLock := filepath.Join(repo, ".git", "refs", "heads", filepath.FromSlash(testsBranch)+".lock")
		require.NoError(t, os.MkdirAll(filepath.Dir(refLock), 0o700))
		t.Cleanup(func() {
			beforeTesterCarryUpdateRef = nil
			_ = os.Remove(refLock)
		})
		beforeTesterCarryUpdateRef = func() {
			_ = os.WriteFile(refLock, []byte("locked"), 0o600)
		}

		_, _, _, err = wc.RebaseSliceOntoBase(t.Context(), TestsRole, testsBranch, base1, "", []string{base0}, &testAdvanceJournal{})
		require.Error(t, err)
		require.NoError(t, os.Remove(refLock))

		assert.Equal(t, base0, runGit(t, wc.Project(), "rev-parse", "HEAD"))
		_, statErr := os.Stat(filepath.Join(wc.Project(), "services", "orders", "extra.go"))
		assert.True(t, os.IsNotExist(statErr), "base-added file must be rolled back automatically when update-ref fails")
		assert.Contains(t, runGit(t, wc.Project(), "show", ":eval/existing_test.go"), "const Existing = 100 // staged")
		worktree, err := os.ReadFile(authoredPath)
		require.NoError(t, err)
		assert.Equal(t, "package eval\n\nconst Existing = 200 // unstaged\n", string(worktree))
		afterInfo, err := os.Stat(authoredPath)
		require.NoError(t, err)
		assert.True(t, os.SameFile(beforeInfo, afterInfo), "rollback must never rewrite Tester-authored files")
	})

	t.Run("returns_conflict_without_touching_working_tree_for_tracked_and_untracked_overlap", func(t *testing.T) {
		repo, base0, _, wc, testsBranch := makeHarness(t)
		runGit(t, repo, "switch", "-c", "base-conflict", base0)
		writeFiles(t, repo, map[string]string{
			"eval/existing_test.go":   "package eval\n\nconst Existing = 777 // base edit\n",
			"eval/base_added_test.go": "package eval\n\nconst BaseAdded = true\n",
		})
		runGit(t, repo, "add", "eval/existing_test.go", "eval/base_added_test.go")
		runGit(t, repo, "commit", "-m", "Conflicting eval base update")
		conflictBase := runGit(t, repo, "rev-parse", "HEAD")
		runGit(t, repo, "switch", "main")

		// 1. Tracked authored file edited by both base and Tester.
		targetPath := filepath.Join(wc.Project(), "eval", "existing_test.go")
		require.NoError(t, os.WriteFile(targetPath, []byte("package eval\n\nconst Existing = 555 // tester edit\n"), 0o600))

		outcome, _, facts, err := wc.RebaseSliceOntoBase(t.Context(), TestsRole, testsBranch, conflictBase, "", []string{base0}, &testAdvanceJournal{})
		require.NoError(t, err)
		assert.Equal(t, SliceRebaseConflict, outcome)
		assert.Contains(t, facts.ConflictPaths, "eval/existing_test.go")
		assert.Equal(t, base0, runGit(t, wc.Project(), "rev-parse", "HEAD"))
		kept, err := os.ReadFile(targetPath)
		require.NoError(t, err)
		assert.Equal(t, "package eval\n\nconst Existing = 555 // tester edit\n", string(kept))

		// 2. Untracked authored file added by both base and Tester.
		runGit(t, wc.Project(), "restore", "eval/existing_test.go")
		untrackedPath := filepath.Join(wc.Project(), "eval", "base_added_test.go")
		require.NoError(t, os.WriteFile(untrackedPath, []byte("package eval\n\nconst TesterAdded = true\n"), 0o600))

		outcome, _, facts, err = wc.RebaseSliceOntoBase(t.Context(), TestsRole, testsBranch, conflictBase, "", []string{base0}, &testAdvanceJournal{})
		require.NoError(t, err)
		assert.Equal(t, SliceRebaseConflict, outcome)
		assert.Contains(t, facts.ConflictPaths, "eval/base_added_test.go")
		assert.Equal(t, base0, runGit(t, wc.Project(), "rev-parse", "HEAD"))
		keptUntracked, err := os.ReadFile(untrackedPath)
		require.NoError(t, err)
		assert.Equal(t, "package eval\n\nconst TesterAdded = true\n", string(keptUntracked))
	})
}

// TestOverlappingPathsCollideAtSlashes checks the comparison behind a Tester
// carry's conflicts and a held update's review: a path collides with the
// same path and with paths inside it or around it. A name that only shares a
// prefix never does, whether punctuation sorts it before or after the slash.
func TestOverlappingPathsCollideAtSlashes(t *testing.T) {
	t.Parallel()
	changed := []string{
		"eval/dir-old/x_test.go", "eval/dir.bak", "eval/dir/z_test.go", "eval/dir0/y", "go.mod", "services/a",
	}
	require.True(t, slices.IsSorted(changed))
	for _, tc := range []struct {
		name     string
		authored []string
		want     []string
	}{
		{name: "same path", authored: []string{"go.mod"}, want: []string{"go.mod"}},
		{name: "inside a changed path", authored: []string{"services/a/b/c.go", "eval/dir.bak/notes"},
			want: []string{"eval/dir.bak/notes", "services/a/b/c.go"}},
		{name: "around a changed path past punctuated siblings", authored: []string{"eval/dir", "eval"},
			want: []string{"eval", "eval/dir"}},
		{name: "a shared prefix only", authored: []string{
			"eval/di", "eval/dir-", "eval/dir.b", "eval/dir1", "eval/dir-old/x", "go.mo", "go.mod.orig", "services/ab",
		}},
		{name: "each path once, sorted", authored: []string{"go.mod", "eval/dir", "go.mod"},
			want: []string{"eval/dir", "go.mod"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, overlappingPaths(tc.authored, changed))
		})
	}
}

// Save represents the test's durable record before the Git command runs.
func (j *testAdvanceJournal) Save(_ context.Context, update CopyAdvance) error {
	j.active = &update
	return nil
}

// SetBranch runs the real conditional Git ref update.
func (j *testAdvanceJournal) SetBranch(_ context.Context, set func() error) error {
	return set()
}

// Clear records that the copy can be used after the known outcome.
func (j *testAdvanceJournal) Clear(context.Context) error {
	j.active = nil
	return nil
}

// Save records the update, then replaces the copy's registration.
func (j replacingAdvanceJournal) Save(ctx context.Context, update CopyAdvance) error {
	err := j.testAdvanceJournal.Save(ctx, update)
	j.replace()
	return err
}

// SetBranch lets someone else move the branch, then refuses the write.
func (j refusingAdvanceJournal) SetBranch(context.Context, func() error) error {
	j.move()
	return ErrCopyAdvanceObsolete
}
