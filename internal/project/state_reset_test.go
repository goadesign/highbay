// This file checks what resetting a project removes from its private state
// and what it keeps: the project's files, its Git refs and other projects.
package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResetRemovesOnlyThisProjectsState resets a project whose state holds
// cards, a verification run, settings, an attachment, a finished check whose
// temporary files Highbay could not confirm were removed, and checkouts from
// the project's repository and from a repository nested in it, beside .git
// files and a link that are not checkouts. The confirmed scope names the
// check, and the reset leaves its files. The project's
// files, its Builder copy, every branch and another project stay, and the
// next build of the new project is numbered after the old build's branches.
func TestResetRemovesOnlyThisProjectsState(t *testing.T) {
	root := physicalTempDir(t)
	require.NoError(t, os.Chmod(root, 0o700))
	workspace := resetTestRepository(t, filepath.Join(physicalTempDir(t), "workspace"))
	nested := resetTestRepository(t, filepath.Join(workspace, "nested"))
	state := initializedState(t, root, workspace)
	other := initializedState(t, root, t.TempDir())

	// Seed what earlier work leaves: a Builder copy and the build's base in
	// the project's repository, checkouts in the private state, and files.
	resetTestGit(t, workspace, "worktree", "add", "--quiet", "-b", "highbay/build-1", ".highbay-build", "HEAD")
	resetTestGit(t, workspace, "branch", "highbay/base-1-g0", "HEAD")
	resetTestGit(t, workspace, "branch", "feature", "HEAD")
	require.NoError(t, os.MkdirAll(state.CardsDir(), 0o700), "the control plane creates its private store first")
	repair := filepath.Join(state.CardsDir(), ".highbay-test-repair-"+strings.Repeat("a", 32))
	resetTestGit(t, workspace, "worktree", "add", "--quiet", "-b", "highbay/fix-a", repair, "HEAD")
	resetTestCommit(t, repair, "fixed.txt")
	cleanup := filepath.Join(state.CardsDir(), ".highbay-cleanup-"+strings.Repeat("b", 32))
	resetTestGit(t, nested, "worktree", "add", "--quiet", "--detach", cleanup, "HEAD")
	// Only the checkout folders are read: a .git file elsewhere and a link
	// with a checkout's name are removed with the state, never followed.
	external := physicalTempDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(external, ".git"), []byte("gitdir: /missing\n"), 0o600))
	require.NoError(t, os.Symlink(external, filepath.Join(state.CardsDir(), ".highbay-test-repair-"+strings.Repeat("c", 32))))
	for _, dir := range []string{
		filepath.Join(state.CardsDir(), "other"),
		filepath.Join(state.Dir, "runs", strings.Repeat("d", 32), "candidate"),
		state.SkepticDir(),
	} {
		require.NoError(t, os.MkdirAll(dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /missing\n"), 0o600))
	}
	require.NoError(t, state.SaveSettings("promotion", []byte(`{}`)))
	require.NoError(t, os.MkdirAll(state.AttachmentsDir(), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(state.AttachmentsDir(), "pasted.png"), []byte("img"), 0o600))
	unconfirmed := heldCheckOperation(t, state, "e")
	refs := resetTestGit(t, workspace, "for-each-ref", "--format=%(objectname) %(refname)")

	plan, err := state.InspectReset(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, plan.Close()) })
	assert.Equal(t, ResetScope{
		Checkouts: []string{cleanup, repair}, Attachments: 1, Settings: []string{"promotion"},
		UnconfirmedCheckFiles: []string{unconfirmed},
	}, plan.Scope)
	lock, err := state.Reopen(t.Context(), state.Record.ID)
	require.NoError(t, err)
	require.NoError(t, state.Reset(t.Context(), lock, plan))
	require.NoError(t, lock.Close())
	require.NoError(t, plan.Close())
	require.NoError(t, plan.Close(), "Close is idempotent")

	assert.NoDirExists(t, state.Dir)
	assert.NoDirExists(t, state.AttachmentsDir())
	assert.NoDirExists(t, filepath.Dir(state.SkepticDir()))
	assert.FileExists(t, filepath.Join(external, ".git"), "the reset never follows a link")
	assert.NoDirExists(t, filepath.Join(root, retiredProjectPrefix+state.Record.ID))
	assert.Equal(t, refs, resetTestGit(t, workspace, "for-each-ref", "--format=%(objectname) %(refname)"),
		"every branch, including the repair's commit, stays")
	assert.NotContains(t, resetTestGit(t, workspace, "worktree", "list"), repair)
	assert.NotContains(t, resetTestGit(t, nested, "worktree", "list"), cleanup)
	assert.FileExists(t, filepath.Join(workspace, ".highbay-build", "service.txt"), "the Builder copy stays")
	assert.FileExists(t, filepath.Join(workspace, "service.txt"))
	assert.DirExists(t, other.Dir)

	fresh := initializedState(t, root, workspace)
	assert.NotEqual(t, state.Record.ID, fresh.Record.ID)
	assert.NotEqual(t, state.TeamName(), fresh.TeamName())
	next, err := testwriter.NextNumber(t.Context(), workspace, 0)
	require.NoError(t, err)
	assert.Equal(t, 2, next, "the new project's first build cannot reuse the old build's branches")
}

// TestResetPreservesLinkedProjectRootsMonoreposAndSpacedPaths checks that
// pinning live directory identity and removing checkouts via explicit
// --git-dir preserves valid projects whose repository's main working tree
// lives outside the project directory (linked Git worktree root, bare
// repository, separate-git-dir repository, or monorepo subdirectory), even
// under safe.bareRepository=explicit and with spaces in paths or unrelated
// nested repositories in the repository folder, while refusing nil,
// zero-value, and closed ResetPlans.
func TestResetPreservesLinkedProjectRootsMonoreposAndSpacedPaths(t *testing.T) {
	xdg := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(xdg, "git"), 0o700))
	require.NoError(t, os.WriteFile(
		filepath.Join(xdg, "git", "config"),
		[]byte("[safe]\n\tbareRepository = explicit\n"),
		0o600,
	))
	t.Setenv("XDG_CONFIG_HOME", xdg)

	cases := []struct {
		name string
		// setup creates the project workspace directory and returns both the
		// project folder and the repository where a private checkout is added.
		setup func(t *testing.T, base string) (workspace, repo string)
	}{
		{
			name: "linked Git worktree project root with spaces",
			setup: func(t *testing.T, base string) (string, string) {
				mainRepo := resetTestRepository(t, filepath.Join(base, "outside main repo"))
				linkedRoot := filepath.Join(base, "linked project root")
				resetTestGit(t, mainRepo, "worktree", "add", "--quiet", "-b", "feature/linked", linkedRoot, "HEAD")
				return linkedRoot, linkedRoot
			},
		},
		{
			name: "linked Git worktree from a bare main repository",
			setup: func(t *testing.T, base string) (string, string) {
				seed := resetTestRepository(t, filepath.Join(base, "seed repo"))
				bareRepo := filepath.Join(base, "bare main.git")
				resetTestGit(t, base, "clone", "--quiet", "--bare", seed, bareRepo)
				// An unrelated nested repo inside the bare dir must not affect --git-dir removal.
				resetTestRepository(t, filepath.Join(bareRepo, "nested-unrelated"))
				linkedRoot := filepath.Join(base, "bare linked project")
				resetTestGit(t, bareRepo, "worktree", "add", "--quiet", "-b", "feature/bare", linkedRoot, "HEAD")
				return linkedRoot, linkedRoot
			},
		},
		{
			name: "repository with separate git dir",
			setup: func(t *testing.T, base string) (string, string) {
				workTree := filepath.Join(base, "separate worktree")
				gitDir := filepath.Join(base, "separate git dir.git")
				require.NoError(t, os.MkdirAll(workTree, 0o700))
				resetTestGit(t, workTree, "init", "--quiet", "--initial-branch=main", "--separate-git-dir", gitDir)
				resetTestCommit(t, workTree, "service.txt")
				return workTree, workTree
			},
		},
		{
			name: "monorepo subdirectory project root",
			setup: func(t *testing.T, base string) (string, string) {
				mono := resetTestRepository(t, filepath.Join(base, "mono repo"))
				sub := filepath.Join(mono, "services", "billing app")
				require.NoError(t, os.MkdirAll(sub, 0o700))
				return sub, mono
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(physicalTempDir(t), "state root")
			require.NoError(t, os.MkdirAll(root, 0o700))
			workspace, repo := tc.setup(t, physicalTempDir(t))
			state := initializedState(t, root, workspace)
			require.NoError(t, os.MkdirAll(state.CardsDir(), 0o700))
			repair := filepath.Join(state.CardsDir(), ".highbay-test-repair-"+strings.Repeat("a", 32))
			resetTestGit(t, repo, "worktree", "add", "--quiet", "--detach", repair, "HEAD")

			plan, err := state.InspectReset(t.Context())
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, plan.Close()) })
			assert.Equal(t, []string{repair}, plan.Scope.Checkouts)

			lock, err := state.Reopen(t.Context(), state.Record.ID)
			require.NoError(t, err)
			require.ErrorContains(t, state.Reset(t.Context(), lock, nil), "requires an active confirmed reset plan")
			require.ErrorContains(t, state.Reset(t.Context(), lock, &ResetPlan{Scope: plan.Scope}), "requires an active confirmed reset plan")
			require.NoError(t, state.Reset(t.Context(), lock, plan))
			require.NoError(t, lock.Close())
			require.NoError(t, plan.Close())

			assert.NoDirExists(t, state.Dir)
			assert.NotContains(t, resetTestGit(t, repo, "worktree", "list"), repair)
			assert.DirExists(t, workspace, "reset never removes the project folder")
		})
	}
}

// TestResetRefusesWithoutRemovingAnything checks each case where removing
// the state could lose work or race other work: the reset leaves the record
// and the checkout in place.
func TestResetRefusesWithoutRemovingAnything(t *testing.T) {
	const unconfirmedRefusal = "could not be fully inspected by Git. " +
		"Check that the checkout, its .git link, and its Git repository are present and readable, then run highbay reset again"

	cases := []struct {
		name string
		// prepare changes the seeded checkout or state after inspection
		// when inspected is true, and before it otherwise.
		prepare   func(t *testing.T, state *State, checkout string)
		inspected bool
		refusal   string
		// kept names a file prepare writes in the checkout that the
		// refusal must leave in place.
		kept string
		// otherRepo marks cases where prepare rebinds checkout to a separate
		// repository, so checkout is listed in that repository rather than workspace.
		otherRepo bool
		// closePlan closes the ResetPlan before Reset runs.
		closePlan bool
	}{
		{name: "an untracked file in a checkout", refusal: "has uncommitted or untracked files. Commit or remove them, then run highbay reset again",
			prepare: func(t *testing.T, _ *State, checkout string) {
				require.NoError(t, os.WriteFile(filepath.Join(checkout, "notes.txt"), []byte("draft"), 0o600))
			}},
		{name: "an untracked nested repository inside a checkout", kept: filepath.Join("nested-repo", "service.txt"),
			refusal: "has uncommitted or untracked files. Commit or remove them, then run highbay reset again",
			prepare: func(t *testing.T, _ *State, checkout string) {
				resetTestRepository(t, filepath.Join(checkout, "nested-repo"))
			}},
		{name: "an ignored file added after confirmation", inspected: true, kept: ".env",
			refusal: "has files Git ignores, such as .env, that removing it would delete. " +
				"Move any you need out of the checkout and delete the others, then run highbay reset again",
			prepare: func(t *testing.T, state *State, checkout string) {
				exclude := filepath.Join(state.Record.Directory, ".git", "info", "exclude")
				require.NoError(t, os.MkdirAll(filepath.Dir(exclude), 0o700))
				require.NoError(t, os.WriteFile(exclude, []byte(".env\n"), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(checkout, ".env"), []byte("TOKEN=local"), 0o600))
			}},
		{name: "a folder becomes unreadable after confirmation", inspected: true, refusal: unconfirmedRefusal,
			prepare: func(t *testing.T, _ *State, checkout string) {
				dir := filepath.Join(checkout, "private-drafts")
				draft := filepath.Join(dir, "notes.txt")
				require.NoError(t, os.Mkdir(dir, 0o700))
				require.NoError(t, os.WriteFile(draft, []byte("kept draft"), 0o600))
				require.NoError(t, os.Chmod(dir, 0))
				t.Cleanup(func() {
					require.NoError(t, os.Chmod(dir, 0o700))
					data, err := os.ReadFile(draft)
					require.NoError(t, err)
					assert.Equal(t, "kept draft", string(data))
				})
				if _, err := os.ReadDir(dir); err == nil {
					t.Skip("the test process can read directories with mode 000")
				} else {
					require.ErrorIs(t, err, os.ErrPermission)
				}
			}},
		{name: "a locked checkout", refusal: "is locked in its repository. Once nothing uses it, unlock it with git worktree unlock, then run highbay reset again",
			prepare: func(t *testing.T, _ *State, checkout string) {
				resetTestGit(t, checkout, "worktree", "lock", checkout)
			}},
		{name: "a tracked edit Git is set to skip", kept: "service.txt",
			refusal: "has tracked files Highbay could not check for changes. " +
				"Copy out any changes in it you want to keep and remove it with git worktree remove, then run highbay reset again",
			prepare: func(t *testing.T, _ *State, checkout string) {
				require.NoError(t, os.WriteFile(filepath.Join(checkout, "service.txt"), []byte("local edit"), 0o600))
				resetTestGit(t, checkout, "update-index", "--skip-worktree", "service.txt")
			}},
		{name: "a detached commit no ref keeps", refusal: "which no branch or tag keeps. Create a branch for it, then run highbay reset again",
			prepare: func(t *testing.T, _ *State, checkout string) {
				resetTestGit(t, checkout, "switch", "--quiet", "--detach")
				resetTestCommit(t, checkout, "lost.txt")
			}},
		{name: "a checkout whose repository is gone", refusal: unconfirmedRefusal,
			prepare: func(t *testing.T, state *State, _ string) {
				kept := filepath.Join(state.CardsDir(), ".highbay-cleanup-"+strings.Repeat("e", 32))
				require.NoError(t, os.MkdirAll(kept, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(kept, ".git"), []byte("gitdir: /missing\n"), 0o600))
			}},
		{name: "a copied checkout",
			refusal: "is not listed as a linked working tree in its Git repository. " +
				"If this is a spare copy, move the whole folder outside Highbay's saved state or, " +
				"if a move is unavailable, verify a complete copy there before removing the spare folder, then run highbay reset again",
			prepare: func(t *testing.T, state *State, checkout string) {
				link, err := os.ReadFile(filepath.Join(checkout, ".git"))
				require.NoError(t, err)
				copied := filepath.Join(state.CardsDir(), ".highbay-cleanup-"+strings.Repeat("e", 32))
				require.NoError(t, os.MkdirAll(copied, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(copied, ".git"), link, 0o600))
			}},
		{name: "a checkout folder without .git", refusal: unconfirmedRefusal,
			prepare: func(t *testing.T, state *State, _ string) {
				partial := filepath.Join(state.CardsDir(), ".highbay-cleanup-"+strings.Repeat("e", 32))
				require.NoError(t, os.MkdirAll(partial, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(partial, "service.txt"), []byte("left"), 0o600))
			}},
		{name: "a verification run still running", inspected: true, refusal: "a verification run is still finishing",
			prepare: func(t *testing.T, state *State, _ string) {
				holdSweepTestLock(t, filepath.Join(state.Dir, "runs", strings.Repeat("a", 32), "lock"))
			}},
		{name: "a check helper still running", inspected: true, refusal: "a project check is still finishing",
			prepare: func(t *testing.T, state *State, _ string) {
				operation := filepath.Join(state.CardsDir(), "check-work", strings.Repeat("a", 32))
				require.NoError(t, os.MkdirAll(operation, 0o700))
				dir, err := os.Open(operation)
				require.NoError(t, err)
				t.Cleanup(func() { assert.NoError(t, dir.Close()) })
				require.NoError(t, syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
			}},
		{name: "a live target folder left behind", inspected: true, refusal: "left the live target folder",
			prepare: func(t *testing.T, state *State, _ string) {
				require.NoError(t, os.MkdirAll(filepath.Join(state.CardsDir(), "live", "live-kept"), 0o700))
			}},
		{name: "a project server holding the store", inspected: true, refusal: "started again during the reset",
			prepare: func(t *testing.T, state *State, _ string) {
				holdSweepTestLock(t, filepath.Join(state.CardsDir(), "lock"))
			}},
		{name: "an attachment added after confirmation", inspected: true, refusal: ErrResetScopeChanged.Error(),
			prepare: func(t *testing.T, state *State, _ string) {
				require.NoError(t, os.MkdirAll(state.AttachmentsDir(), 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(state.AttachmentsDir(), "late.png"), []byte("img"), 0o600))
			}},
		{name: "a draft folder Highbay did not make", refusal: "Move it out of the project folder, then run highbay reset again",
			prepare: func(t *testing.T, state *State, _ string) {
				require.NoError(t, os.Mkdir(filepath.Join(state.Record.Directory, ".highbay-draft"), 0o700))
			}},
		{name: "a draft folder made after confirmation", inspected: true, refusal: ErrResetScopeChanged.Error(),
			prepare: func(t *testing.T, state *State, _ string) {
				draft := filepath.Join(state.Record.Directory, ".highbay-draft")
				require.NoError(t, os.Mkdir(draft, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(draft, ".gitignore"), []byte("# highbay draft 1\n*\n"), 0o600))
			}},
		{name: "a check whose files remain found after confirmation", inspected: true, refusal: ErrResetScopeChanged.Error(),
			prepare: func(t *testing.T, state *State, _ string) {
				heldCheckOperation(t, state, "f")
			}},
		{name: "a checkout added after confirmation", inspected: true, refusal: ErrResetScopeChanged.Error(),
			prepare: func(t *testing.T, state *State, _ string) {
				later := filepath.Join(state.CardsDir(), ".highbay-cleanup-"+strings.Repeat("f", 32))
				resetTestGit(t, state.Record.Directory, "worktree", "add", "--quiet", "--detach", later, "HEAD")
			}},
		{name: "a checkout replaced by another checkout in the same repository after confirmation",
			inspected: true, refusal: ErrResetScopeChanged.Error(),
			prepare: func(t *testing.T, state *State, checkout string) {
				resetTestGit(t, state.Record.Directory, "worktree", "remove", "--", checkout)
				resetTestGit(t, state.Record.Directory, "worktree", "add", "--quiet", "--detach", checkout, "HEAD")
			}},
		{name: "a checkout whose repository was replaced by a new common Git dir at the same path",
			inspected: true, refusal: ErrResetScopeChanged.Error(),
			prepare: func(t *testing.T, state *State, checkout string) {
				resetTestGit(t, state.Record.Directory, "worktree", "remove", "--", checkout)
				require.NoError(t, os.RemoveAll(state.Record.Directory))
				resetTestRepository(t, state.Record.Directory)
				resetTestGit(t, state.Record.Directory, "worktree", "add", "--quiet", "--detach", checkout, "HEAD")
			}},
		{name: "a checkout replaced by a different repository after confirmation",
			inspected: true, refusal: ErrResetScopeChanged.Error(), otherRepo: true,
			prepare: func(t *testing.T, state *State, checkout string) {
				resetTestGit(t, state.Record.Directory, "worktree", "remove", "--", checkout)
				other := resetTestRepository(t, filepath.Join(physicalTempDir(t), "other-repo"))
				resetTestGit(t, other, "worktree", "add", "--quiet", "--detach", checkout, "HEAD")
			}},
		{name: "a closed reset plan",
			inspected: true, closePlan: true, refusal: "reset requires an active confirmed reset plan",
			prepare: func(*testing.T, *State, string) {}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := physicalTempDir(t)
			require.NoError(t, os.Chmod(root, 0o700))
			workspace := resetTestRepository(t, filepath.Join(physicalTempDir(t), "workspace"))
			state := initializedState(t, root, workspace)
			require.NoError(t, os.MkdirAll(state.CardsDir(), 0o700))
			checkout := filepath.Join(state.CardsDir(), ".highbay-test-repair-"+strings.Repeat("a", 32))
			resetTestGit(t, workspace, "worktree", "add", "--quiet", "-b", "highbay/fix-a", checkout, "HEAD")

			if !tc.inspected {
				tc.prepare(t, state, checkout)
				plan, err := state.InspectReset(t.Context())
				assert.Nil(t, plan)
				require.ErrorContains(t, err, tc.refusal)
			} else {
				plan, err := state.InspectReset(t.Context())
				require.NoError(t, err)
				t.Cleanup(func() { assert.NoError(t, plan.Close()) })
				if tc.closePlan {
					require.NoError(t, plan.Close())
				}
				tc.prepare(t, state, checkout)
				lock, err := state.Reopen(t.Context(), state.Record.ID)
				require.NoError(t, err)
				err = state.Reset(t.Context(), lock, plan)
				require.NoError(t, lock.Close())
				require.ErrorContains(t, err, tc.refusal)
			}
			assert.FileExists(t, filepath.Join(state.Dir, "project.json"))
			assert.DirExists(t, checkout)
			if tc.otherRepo {
				assert.Contains(t, resetTestGit(t, checkout, "worktree", "list"), checkout)
			} else {
				assert.Contains(t, resetTestGit(t, workspace, "worktree", "list"), checkout)
			}
			if tc.kept != "" {
				assert.FileExists(t, filepath.Join(checkout, tc.kept))
			}
		})
	}
}

// TestResetRefusesUncommittedRetainedRepair protects an edit in a kept repair
// even when the edit was saved after the Reset preview.
func TestResetRefusesUncommittedRetainedRepair(t *testing.T) {
	root := physicalTempDir(t)
	require.NoError(t, os.Chmod(root, 0o700))
	workspace := resetTestRepository(t, filepath.Join(physicalTempDir(t), "workspace"))
	state := initializedState(t, root, workspace)
	require.NoError(t, os.MkdirAll(state.CardsDir(), 0o700))
	checkout := filepath.Join(state.CardsDir(), ".highbay-test-repair-"+strings.Repeat("a", 32))
	resetTestGit(t, workspace, "worktree", "add", "--quiet", "-b", "highbay/fix-a", checkout, "HEAD")
	plan, err := state.InspectReset(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, plan.Close()) })
	require.Contains(t, plan.Scope.Checkouts, checkout)

	file := filepath.Join(checkout, "service.txt")
	const edit = "unfinished repair edit\n"
	require.NoError(t, os.WriteFile(file, []byte(edit), 0o600))
	lock, err := state.Reopen(t.Context(), state.Record.ID)
	require.NoError(t, err)
	err = state.Reset(t.Context(), lock, plan)
	require.NoError(t, lock.Close())
	require.ErrorContains(t, err, "the checkout "+checkout+" has uncommitted or untracked files")
	contents, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, edit, string(contents))
	assert.FileExists(t, filepath.Join(state.Dir, "project.json"))
	assert.Contains(t, resetTestGit(t, workspace, "worktree", "list"), checkout)
}

// TestResetStopsAtACheckoutThatChangesDuringRemoval runs Git behind a
// wrapper that acts while Reset removes the first of two checkouts: it saves
// an ignored file in the second, or fails a removal. Reset stops there,
// keeps the project's record, and names what it already removed.
func TestResetStopsAtACheckoutThatChangesDuringRemoval(t *testing.T) {
	cases := []struct {
		name string
		// saveAfterFirst saves .env in the second checkout once Git has
		// removed the first, replaceSameRepo replaces second with a fresh
		// worktree of workspace, replaceOtherRepo swaps second for a linked
		// worktree of another repository while workspace still lists it,
		// appearAfterSecond adds a new checkout folder after both confirmed
		// checkouts are removed, and fail makes Git fail on the checkout at
		// that index.
		saveAfterFirst    bool
		replaceSameRepo   bool
		replaceOtherRepo  bool
		appearAfterSecond bool
		markerFailure     bool
		fail              int
		refusal           string
		// removed is how many checkouts Reset removed before it stopped.
		removed int
	}{
		{name: "an ignored file saved in a later checkout", saveAfterFirst: true, fail: -1, removed: 1,
			refusal: "the checkout {second} has files Git ignores, such as .env, that removing it would delete; " +
				"reset removed the checkout {first} before it and kept this one, the project's record and the rest of " +
				"its saved state. Move any you need out of the checkout and delete the others, then run highbay reset again"},
		{name: "a later checkout replaced in the same repository during removal", replaceSameRepo: true, fail: -1, removed: 1,
			refusal: "the checkout {second} was replaced after you confirmed the reset; " +
				"reset removed the checkout {first} before it and kept this one, the project's record and the rest of " +
				"its saved state. Review what is now at that path, then run highbay reset again"},
		{name: "a later checkout replaced by another repository during removal", replaceOtherRepo: true, fail: -1, removed: 1,
			refusal: "the checkout {second} was replaced after you confirmed the reset; " +
				"reset removed the checkout {first} before it and kept this one, the project's record and the rest of " +
				"its saved state. Review what is now at that path, then run highbay reset again"},
		{name: "a new checkout appearing before state retirement", appearAfterSecond: true, fail: -1, removed: 2,
			refusal: "the checkout {late} appeared after you confirmed the reset; " +
				"reset removed the checkouts {first}, {second} before it and kept this one, the project's record and the rest of " +
				"its saved state. Review what is now at that path, then run highbay reset again"},
		{name: "writing the marker fails after both checkouts are removed", markerFailure: true, fail: -1, removed: 2,
			refusal: "Reset removed the checkouts {first}, {second}. Reset kept the saved project. To try the reset again, run highbay reset and review what remains."},
		{name: "Git failing on a later checkout", fail: 1, removed: 1,
			refusal: "reset removed the checkout {first}, then stopped at the checkout {second}: remove the Git working tree " +
				"{second}: exit status 1: fatal: test failure. Git may have removed part of that checkout; the project's " +
				"record and the rest of its saved state are kept. Run highbay reset again to review what is left"},
		{name: "Git failing on the first checkout", fail: 0,
			refusal: "reset stopped at the checkout {first}: remove the Git working tree {first}: exit status 1: " +
				"fatal: test failure. Git may have removed part of that checkout; the project's record and the rest of " +
				"its saved state are kept. Run highbay reset again to review what is left"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := physicalTempDir(t)
			require.NoError(t, os.Chmod(root, 0o700))
			workspace := resetTestRepository(t, filepath.Join(physicalTempDir(t), "workspace"))
			require.NoError(t, os.WriteFile(filepath.Join(workspace, ".git", "info", "exclude"), []byte(".env\n"), 0o600))
			state := initializedState(t, root, workspace)
			require.NoError(t, os.MkdirAll(state.CardsDir(), 0o700))
			for _, name := range []string{".highbay-cleanup-" + strings.Repeat("b", 32), ".highbay-test-repair-" + strings.Repeat("a", 32)} {
				resetTestGit(t, workspace, "worktree", "add", "--quiet", "--detach", filepath.Join(state.CardsDir(), name), "HEAD")
			}
			plan, err := state.InspectReset(t.Context())
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, plan.Close()) })
			require.Len(t, plan.Scope.Checkouts, 2)
			first, second := plan.Scope.Checkouts[0], plan.Scope.Checkouts[1]

			gitPath, err := exec.LookPath("git")
			require.NoError(t, err)
			script := "#!/bin/sh\n"
			if tc.fail >= 0 {
				script += fmt.Sprintf("case \"$*\" in *\"worktree remove -- %s\") echo 'fatal: test failure' >&2; exit 1;; esac\n",
					plan.Scope.Checkouts[tc.fail])
			}
			script += fmt.Sprintf("%q \"$@\"\ncode=$?\n", gitPath)
			if tc.saveAfterFirst {
				script += fmt.Sprintf("case \"$*\" in *\"worktree remove -- %s\") printf late > %q;; esac\n",
					first, filepath.Join(second, ".env"))
			}
			var otherRepo string
			if tc.replaceSameRepo {
				script += fmt.Sprintf("case \"$*\" in *\"worktree remove -- %s\") %q -C %q worktree remove -- %q && %q -C %q worktree add --quiet --detach %q HEAD;; esac\n",
					first, gitPath, workspace, second, gitPath, workspace, second)
			}
			if tc.replaceOtherRepo {
				otherRepo = resetTestRepository(t, filepath.Join(physicalTempDir(t), "other-repo"))
				moved := filepath.Join(physicalTempDir(t), "moved-second")
				script += fmt.Sprintf("case \"$*\" in *\"worktree remove -- %s\") mv %q %q && %q -C %q worktree add --quiet --detach %q HEAD;; esac\n",
					first, second, moved, gitPath, otherRepo, second)
			}
			late := filepath.Join(state.CardsDir(), ".highbay-cleanup-"+strings.Repeat("f", 32))
			if tc.appearAfterSecond {
				script += fmt.Sprintf("case \"$*\" in *\"worktree remove -- %s\") %q -C %q worktree add --quiet --detach %q HEAD;; esac\n",
					second, gitPath, workspace, late)
			}
			if tc.markerFailure {
				script += fmt.Sprintf("case \"$*\" in *\"worktree remove -- %s\") mkdir %q;; esac\n",
					second, filepath.Join(state.Dir, missingSinceFile))
			}
			bin := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script+"exit $code\n"), 0o700))
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

			lock, err := state.Reopen(t.Context(), state.Record.ID)
			require.NoError(t, err)
			err = state.Reset(t.Context(), lock, plan)
			require.NoError(t, lock.Close())
			want := strings.NewReplacer("{first}", first, "{second}", second, "{late}", late).Replace(tc.refusal)
			if tc.markerFailure {
				require.ErrorContains(t, err, "write reset marker")
				assert.ErrorContains(t, err, want)
				assert.NotContains(t, err.Error(), "highbay down")
			} else {
				require.EqualError(t, err, want)
			}
			var refusal *ResetRefusal
			assert.NotErrorAs(t, err, &refusal, "once Git attempts removal, the caller must keep the partial outcome")

			assert.FileExists(t, filepath.Join(state.Dir, "project.json"), "the project's record stays for a retry")
			listed := resetTestGit(t, workspace, "worktree", "list")
			for i, checkout := range plan.Scope.Checkouts {
				if i < tc.removed {
					assert.NotContains(t, listed, checkout)
				} else {
					assert.Contains(t, listed, checkout)
				}
			}
			if tc.saveAfterFirst {
				assert.FileExists(t, filepath.Join(second, ".env"))
			}
			if tc.replaceSameRepo || tc.replaceOtherRepo {
				assert.DirExists(t, second, "the replacement checkout must stay intact")
			}
			if tc.replaceOtherRepo {
				assert.Contains(t, resetTestGit(t, otherRepo, "worktree", "list"), second)
			}
			if tc.appearAfterSecond {
				assert.DirExists(t, late, "a late checkout must stay intact when retirement stops")
				assert.Contains(t, listed, late)
			}
		})
	}
}

// TestResetReportsUnconfirmedMoveAndCompletedCleanup covers the final
// reporting boundary for owner outcomes without a portable OS fault fixture.
func TestResetReportsUnconfirmedMoveAndCompletedCleanup(t *testing.T) {
	errMove := errors.New("move confirmation failed")
	errClose := errors.New("closing the project state root failed")
	for _, tc := range []struct {
		name    string
		outcome projectRetirement
		cause   error
		message string
		down    bool
		zero    bool
	}{
		{name: "reading remaining checkouts fails", outcome: savedProjectKept, cause: errors.New("list the project's checkouts"),
			message: "Reset kept the saved project. To try the reset again, run highbay reset and review what remains."},
		{name: "marker fails with no checkout removals", outcome: savedProjectKept, cause: errors.New("write reset marker"), zero: true,
			message: "Reset kept the saved project."},
		{name: "unconfirmed move", outcome: savedProjectMoveUnconfirmed, cause: errMove,
			message: "could not confirm whether the saved project was moved. " +
				"Run highbay reset from the original project folder to see the preview. " +
				"Check whether it names that exact folder and press Ctrl+C at the prompt without entering the folder name. " +
				"If the preview does not name the original folder, cleanup is still unconfirmed."},
		{name: "cleanup still in progress", outcome: savedProjectRetired,
			message: "The project is reset. When you are ready to stop all local Highbay projects " +
				"and possibly shared Chorus and Herdr Core services, run highbay down to finish removing its saved files.", down: true},
		{name: "close failure after successful cleanup", outcome: savedProjectRemoved, cause: errClose,
			message: "The project is reset and its saved files were removed."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkout := filepath.Join(physicalTempDir(t), "checkout")
			var removed []stateCheckout
			if !tc.zero {
				removed = []stateCheckout{{path: checkout}}
			}
			err := resetRetirementFailure(removed, "", tc.outcome, tc.cause)
			require.ErrorContains(t, err, tc.message)
			assert.Equal(t, !tc.zero, strings.Contains(err.Error(), "Reset removed the checkout "+checkout+"."))
			if tc.cause != nil {
				assert.ErrorIs(t, err, tc.cause)
			}
			assert.Equal(t, tc.down, strings.Contains(err.Error(), "highbay down"))
			assert.NotContains(t, err.Error(), "start a new project")
			assert.NotContains(t, err.Error(), "reopen")
		})
	}
}

// TestResetWorkingCopyReviewsScopeAndCorruptRecovery checks that reset catches
// swapped working-copy review identities (even with identical counts),
// preparation folders disappearing after confirmation, and build.json becoming
// unreadable, while leaving confirmed Git registrations and private preparation
// folders untouched and keeping corrupt build.json recoverable.
func TestResetWorkingCopyReviewsScopeAndCorruptRecovery(t *testing.T) {
	ctx := t.Context()

	t.Run("swapped working-copy review with same count refuses without removing", func(t *testing.T) {
		root := physicalTempDir(t)
		require.NoError(t, os.Chmod(root, 0o700))
		workspace := resetTestRepository(t, filepath.Join(physicalTempDir(t), "workspace"))
		state := initializedState(t, root, workspace)
		writeResetWorkingCopyBuildFile(t, state, strings.Repeat("1", 32), nil, "")

		plan, err := state.InspectReset(ctx)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, plan.Close()) })
		require.Len(t, plan.Scope.WorkingCopyReviews.Reviews, 1)

		// Replace the single review with a different identity (same count 1 -> 1).
		writeResetWorkingCopyBuildFile(t, state, strings.Repeat("2", 32), nil, "")
		lock, err := state.Reopen(ctx, state.Record.ID)
		require.NoError(t, err)
		err = state.Reset(ctx, lock, plan)
		require.NoError(t, lock.Close())
		require.ErrorIs(t, err, ErrResetScopeChanged)
		assert.FileExists(t, filepath.Join(state.Dir, "project.json"))
	})

	t.Run("preparation folder disappearing after confirmation refuses without removing", func(t *testing.T) {
		root := physicalTempDir(t)
		require.NoError(t, os.Chmod(root, 0o700))
		workspace := resetTestRepository(t, filepath.Join(physicalTempDir(t), "workspace"))
		state := initializedState(t, root, workspace)
		prep, prepFolder := seedDeletedTestsPreparation(t, workspace)
		reviewID := strings.Repeat("3", 32)
		preserveID := strings.Repeat("4", 32)
		writeResetWorkingCopyBuildFile(t, state, reviewID, &prep, preserveID)

		plan, err := state.InspectReset(ctx)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, plan.Close()) })
		require.Len(t, plan.Scope.WorkingCopyReviews.Reviews, 1)
		assert.Equal(t, prepFolder, plan.Scope.WorkingCopyReviews.Reviews[0].PreparationFolder)
		assert.False(t, plan.Scope.WorkingCopyReviews.Reviews[0].PreparationUnlocated)

		// Removing the private preparation folder flips it from located to unlocated.
		require.NoError(t, os.RemoveAll(prepFolder))
		lock, err := state.Reopen(ctx, state.Record.ID)
		require.NoError(t, err)
		err = state.Reset(ctx, lock, plan)
		require.NoError(t, lock.Close())
		require.ErrorIs(t, err, ErrResetScopeChanged)
		assert.FileExists(t, filepath.Join(state.Dir, "project.json"))
	})

	t.Run("build.json becoming unreadable after confirmation refuses without removing", func(t *testing.T) {
		root := physicalTempDir(t)
		require.NoError(t, os.Chmod(root, 0o700))
		workspace := resetTestRepository(t, filepath.Join(physicalTempDir(t), "workspace"))
		state := initializedState(t, root, workspace)
		writeResetWorkingCopyBuildFile(t, state, strings.Repeat("5", 32), nil, "")

		plan, err := state.InspectReset(ctx)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, plan.Close()) })
		require.False(t, plan.Scope.WorkingCopyReviews.Unreadable)

		require.NoError(t, os.WriteFile(filepath.Join(state.CardsDir(), "build.json"), []byte("{broken"), 0o600))
		lock, err := state.Reopen(ctx, state.Record.ID)
		require.NoError(t, err)
		err = state.Reset(ctx, lock, plan)
		require.NoError(t, lock.Close())
		require.ErrorIs(t, err, ErrResetScopeChanged)
		assert.FileExists(t, filepath.Join(state.Dir, "project.json"))
	})

	t.Run("confirmed review resets state while leaving Git registration and preparation folder intact", func(t *testing.T) {
		root := physicalTempDir(t)
		require.NoError(t, os.Chmod(root, 0o700))
		workspace := resetTestRepository(t, filepath.Join(physicalTempDir(t), "workspace"))
		state := initializedState(t, root, workspace)
		prep, prepFolder := seedDeletedTestsPreparation(t, workspace)
		reviewID := strings.Repeat("6", 32)
		preserveID := strings.Repeat("7", 32)
		marker := filepath.Join(prepFolder, "kept-note.txt")
		require.NoError(t, os.WriteFile(marker, []byte("keep me\n"), 0o600))
		writeResetWorkingCopyBuildFile(t, state, reviewID, &prep, preserveID)
		beforeWorktrees := resetTestGit(t, workspace, "worktree", "list")

		plan, err := state.InspectReset(ctx)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, plan.Close()) })
		assert.Equal(t, controlplane.WorkingCopyResetSummary{
			Reviews: []controlplane.WorkingCopyResetReview{{
				ID:                reviewID,
				Kind:              "setup_hold",
				Folder:            testwriter.TestsRole.Folder,
				PreparationID:     preserveID,
				PreparationStage:  prep.Stage,
				PreparationFolder: prepFolder,
			}},
		}, plan.Scope.WorkingCopyReviews)

		lock, err := state.Reopen(ctx, state.Record.ID)
		require.NoError(t, err)
		require.NoError(t, state.Reset(ctx, lock, plan))
		require.NoError(t, lock.Close())

		assert.NoDirExists(t, state.Dir)
		assert.FileExists(t, marker, "private preparation folder must remain untouched after reset")
		assert.Equal(t, beforeWorktrees, resetTestGit(t, workspace, "worktree", "list"),
			"reset must not alter existing Git worktree registrations")
	})

	t.Run("confirmed unreadable build.json stays resettable for corrupt-state recovery", func(t *testing.T) {
		root := physicalTempDir(t)
		require.NoError(t, os.Chmod(root, 0o700))
		workspace := resetTestRepository(t, filepath.Join(physicalTempDir(t), "workspace"))
		state := initializedState(t, root, workspace)
		require.NoError(t, os.MkdirAll(state.CardsDir(), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(state.CardsDir(), "build.json"), []byte("{not-json"), 0o600))

		plan, err := state.InspectReset(ctx)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, plan.Close()) })
		assert.Equal(t, controlplane.WorkingCopyResetSummary{Unreadable: true}, plan.Scope.WorkingCopyReviews)

		lock, err := state.Reopen(ctx, state.Record.ID)
		require.NoError(t, err)
		require.NoError(t, state.Reset(ctx, lock, plan))
		require.NoError(t, lock.Close())

		assert.NoDirExists(t, state.Dir)
		assert.FileExists(t, filepath.Join(workspace, "service.txt"))
	})
}

// resetTestRepository creates a repository at dir with one committed file.
func resetTestRepository(t *testing.T, dir string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	resetTestGit(t, dir, "init", "--quiet", "--initial-branch=main")
	resetTestCommit(t, dir, "service.txt")
	return dir
}

// resetTestCommit commits a new file named name in the working tree dir.
func resetTestCommit(t *testing.T, dir, name string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600))
	resetTestGit(t, dir, "add", "--", name)
	resetTestGit(t, dir, "commit", "--quiet", "-m", "Add "+name)
}

// resetTestGit runs Git in dir with a fixed identity and no user or system
// configuration, and returns its output.
func resetTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git",
		append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

// heldCheckOperation saves a finished check operation, named by repeating
// digit, whose receipt still holds the cleanup of a temporary folder that the
// receipt can no longer identify, as one recorded on another volume. It
// returns the operation's ID.
func heldCheckOperation(t *testing.T, state *State, digit string) string {
	t.Helper()
	id := strings.Repeat(digit, 32)
	operation := filepath.Join(state.CardsDir(), "check-work", id)
	require.NoError(t, os.MkdirAll(operation, 0o700))
	receipt := []byte(`{"device":1,"parent_inode":1,"inode":1}`)
	require.NoError(t, os.WriteFile(filepath.Join(operation, "execution-held.json"), receipt, 0o600))
	return id
}

// seedDeletedTestsPreparation creates a Tester worktree with a staged edit,
// deletes its working folder, claims a private highbay-preparation-* folder,
// and returns the recorded preparation and its absolute path inside .git.
func seedDeletedTestsPreparation(t *testing.T, workspace string) (testwriter.CopyPreparation, string) {
	t.Helper()
	ctx := t.Context()
	head := resetTestGit(t, workspace, "rev-parse", "HEAD")
	role := testwriter.TestsRole
	wc, err := testwriter.MakeCopy(ctx, workspace, role, role.Branch(1), head)
	require.NoError(t, err)
	staged := filepath.Join(wc.Dir(), "draft_test.go")
	require.NoError(t, os.WriteFile(staged, []byte("package draft\n"), 0o600))
	resetTestGit(t, wc.Dir(), "add", "--", "draft_test.go")
	require.NoError(t, os.RemoveAll(wc.Dir()))
	missing, err := testwriter.InspectMissingCopy(ctx, workspace, role)
	require.NoError(t, err)
	restoration, err := testwriter.ClaimCopyRestoration(ctx, workspace, role, missing)
	require.NoError(t, err)
	prep := restoration.Record()
	require.NoError(t, restoration.Close())
	commonDir := resetTestGit(t, workspace, "rev-parse", "--path-format=absolute", "--git-common-dir")
	prepFolder := filepath.Join(commonDir, prep.Stage)
	require.DirExists(t, prepFolder)
	return prep, prepFolder
}

// writeResetWorkingCopyBuildFile writes a valid build.json containing one open
// Tester setup hold with an optional claimed preparation record.
func writeResetWorkingCopyBuildFile(
	t *testing.T, state *State, reviewID string, prep *testwriter.CopyPreparation, preserveID string,
) {
	t.Helper()
	require.NoError(t, os.MkdirAll(state.CardsDir(), 0o700))
	hold := map[string]any{
		"id":           reviewID,
		"build_number": 1,
		"attempt_id":   "attempt-1",
		"target_id":    strings.Repeat("a", 32),
		"slot":         -1,
		"setup_recovery": map[string]any{
			"registration": map[string]any{"device": 1, "inode": 1},
		},
	}
	if prep != nil {
		hold["preparation"] = prep
	}
	if preserveID != "" {
		hold["preparation_to_preserve"] = preserveID
	}
	data, err := json.Marshal(map[string]any{"copy_updates": []any{hold}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(state.CardsDir(), "build.json"), data, 0o600))
}
