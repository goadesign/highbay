// This file tests the cleanup of an applied candidate's private working copy
// and branch after the merge, against real Git.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestCleanUpMergedCheckoutKeepsReplacement verifies that copying the Git
// link and all files into another folder does not authorize removal.
func TestCleanUpMergedCheckoutKeepsReplacement(t *testing.T) {
	checkout, _, commit := mergedTestCheckout(t)
	cp := newControlPlane(t, Options{})
	copy, err := checkout.captureDiscardedCopy(t.Context())
	require.NoError(t, err)
	require.NotNil(t, copy)
	repair := testRepairRecord{ID: genhighbay.TestRepairID(newOperationID())}
	require.NoError(t, cp.cards.saveDiscardedRepair(discardedRepair{
		Phase: reopenedDiscard, RetentionID: newOperationID(), Repair: &repair, Checkout: checkout, Copy: copy,
	}))
	original := checkout.Directory + "-original"
	require.NoError(t, os.Rename(checkout.Directory, original))
	require.NoError(t, os.CopyFS(checkout.Directory, os.DirFS(original)))
	require.NoError(t, checkout.inspect(t.Context()))

	notice := cp.cleanUpMergedCheckout(t.Context(), string(repair.ID), checkout, commit)
	assert.Contains(t, notice, "kept this working copy and branch")
	assert.DirExists(t, original)
	assert.FileExists(t, filepath.Join(checkout.Directory, ".git"))
	assert.Equal(t, string(commit), adoptionTestGit(t, checkout.Repo, "rev-parse", "refs/heads/"+checkout.Branch))
	assert.NoError(t, copy.Registration.verify())
}

// TestCleanUpMergedCheckoutKeepsWhatRemovalWouldLose checks that the cleanup
// after a merge removes the copy and branch only when that loses nothing,
// reports what it kept, and records a path-free failed step on its span.
func TestCleanUpMergedCheckoutKeepsWhatRemovalWouldLose(t *testing.T) {
	t.Parallel()
	const (
		checkBeforeRemoving = " Check both for work you want to keep before you remove them."
		// hiddenEdit is a change to the copy's tracked fix.go that Git is
		// then set not to check.
		hiddenEdit = "package fix\n\n// Work Git does not report.\n"
	)
	beside := func(checkout isolatedWorktree, name string) string {
		return filepath.Join(filepath.Dir(checkout.Directory), name)
	}
	hideDraft := func(t *testing.T, checkout isolatedWorktree) {
		t.Helper()
		dir := filepath.Join(checkout.Directory, "private-drafts")
		draft := filepath.Join(dir, "debug.log")
		require.NoError(t, os.Mkdir(dir, 0o700))
		require.NoError(t, os.WriteFile(draft, []byte("kept draft"), 0o600))
		require.NoError(t, os.Chmod(dir, 0))
		t.Cleanup(func() {
			require.NoError(t, os.Chmod(dir, 0o700))
			data, err := os.ReadFile(draft)
			require.NoError(t, err)
			assert.Equal(t, "kept draft", string(data))
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			listed, err := inPlaceTestGit(ctx, checkout.Repo, "worktree", "list", "--porcelain", "-z").Output()
			require.NoError(t, err)
			assert.Contains(t, string(listed), "worktree "+checkout.Directory+"\x00")
		})
		if _, err := os.ReadDir(dir); err == nil {
			t.Skip("the test process can read directories with mode 000")
		} else {
			require.ErrorIs(t, err, os.ErrPermission)
		}
	}
	// stopsAt runs a Git command in dir that is expected to stop part way,
	// as a rebase does at a failing --exec step.
	stopsAt := func(t *testing.T, dir string, args ...string) {
		t.Helper()
		out, err := inPlaceTestGit(t.Context(), dir, args...).CombinedOutput()
		require.Error(t, err, "%s", out)
	}
	// forcedCopy checks the private branch out a second time beside the
	// copy, which Git allows only with --force.
	forcedCopy := func(t *testing.T, checkout isolatedWorktree) string {
		t.Helper()
		other := beside(checkout, "other")
		adoptionTestGit(t, checkout.Repo, "worktree", "add", "--quiet", "--force", "--", other, checkout.Branch)
		return other
	}
	// detachedCopy adds a working copy beside the copy with a detached HEAD
	// at commit.
	detachedCopy := func(t *testing.T, checkout isolatedWorktree, name, commit string) string {
		t.Helper()
		dir := beside(checkout, name)
		adoptionTestGit(t, checkout.Repo, "worktree", "add", "--quiet", "--detach", "--", dir, commit)
		return dir
	}
	for _, tc := range []struct {
		name string
		// arrange changes the merged checkout before the cleanup runs.
		arrange func(t *testing.T, checkout isolatedWorktree, base string)
		outcome string
		// keepsFolder and keepsBranch say what the cleanup leaves.
		keepsFolder, keepsBranch bool
		// notice is the exact notice when the folder is gone, or the reason
		// the notice gives for a kept folder; "" when nothing is kept.
		notice string
		// failed is the span's recorded error, "" when nothing failed.
		failed string
		// named is the folder beside the copy that the notice names on its
		// last line, "" when the notice names no folder.
		named string
		// elsewhere names the folder beside the copy where arrange checks
		// out the branch; after resume runs there, it has the branch
		// checked out at the landed commit.
		elsewhere string
		resume    []string
	}{
		{name: "a clean copy is removed with its branch", outcome: "removed"},
		{
			name: "files Git ignores keep the copy",
			arrange: func(t *testing.T, checkout isolatedWorktree, _ string) {
				require.NoError(t, os.WriteFile(filepath.Join(checkout.Directory, "debug.log"), []byte("kept"), 0o600))
			},
			outcome: "kept_ignored_files", keepsFolder: true, keepsBranch: true,
			notice: "because removing the copy would delete files Git ignores in it." + checkBeforeRemoving,
		},
		{
			name: "an untracked file keeps the copy",
			arrange: func(t *testing.T, checkout isolatedWorktree, _ string) {
				require.NoError(t, os.WriteFile(filepath.Join(checkout.Directory, "notes.txt"), []byte("kept"), 0o600))
			},
			outcome: "kept_changed_files", keepsFolder: true, keepsBranch: true,
			notice: "because the copy has uncommitted or untracked files." + checkBeforeRemoving,
		},
		{
			name: "an unreadable directory leaves the removal unconfirmed",
			arrange: func(t *testing.T, checkout isolatedWorktree, _ string) {
				hideDraft(t, checkout)
			},
			outcome: "kept_unconfirmed", keepsFolder: true, keepsBranch: true,
			notice: "because it could not confirm that removing them would lose nothing." + checkBeforeRemoving,
			failed: "check the working copy before removing it failed",
		},
		{
			name: "a reported file still explains why the copy is kept when Git warns",
			arrange: func(t *testing.T, checkout isolatedWorktree, _ string) {
				hideDraft(t, checkout)
				require.NoError(t, os.WriteFile(filepath.Join(checkout.Directory, "notes.txt"), []byte("kept"), 0o600))
			},
			outcome: "kept_changed_files", keepsFolder: true, keepsBranch: true,
			notice: "because the copy has uncommitted or untracked files." + checkBeforeRemoving,
		},
		{
			name: "a locked copy is kept",
			arrange: func(t *testing.T, checkout isolatedWorktree, _ string) {
				adoptionTestGit(t, checkout.Repo, "worktree", "lock", "--", checkout.Directory)
			},
			outcome: "kept_locked", keepsFolder: true, keepsBranch: true,
			notice: "because Git has locked the copy." + checkBeforeRemoving,
		},
		{
			name: "an edit Git assumes unchanged keeps the copy",
			arrange: func(t *testing.T, checkout isolatedWorktree, _ string) {
				require.NoError(t, os.WriteFile(filepath.Join(checkout.Directory, "fix.go"), []byte(hiddenEdit), 0o600))
				adoptionTestGit(t, checkout.Directory, "update-index", "--assume-unchanged", "fix.go")
			},
			outcome: "kept_unchecked_files", keepsFolder: true, keepsBranch: true,
			notice: "because it could not check every tracked file in the copy for changes." + checkBeforeRemoving,
		},
		{
			name: "an edit Git skips, as outside a sparse checkout, keeps the copy",
			arrange: func(t *testing.T, checkout isolatedWorktree, _ string) {
				require.NoError(t, os.WriteFile(filepath.Join(checkout.Directory, "fix.go"), []byte(hiddenEdit), 0o600))
				adoptionTestGit(t, checkout.Directory, "update-index", "--skip-worktree", "fix.go")
			},
			outcome: "kept_unchecked_files", keepsFolder: true, keepsBranch: true,
			notice: "because it could not check every tracked file in the copy for changes." + checkBeforeRemoving,
		},
		{
			name: "a branch another working copy has checked out is kept",
			arrange: func(t *testing.T, checkout isolatedWorktree, _ string) {
				adoptionTestGit(t, checkout.Repo, "worktree", "add", "--quiet", "--force", "--", beside(checkout, "other"), checkout.Branch)
			},
			outcome: "kept_branch_in_use", keepsBranch: true, named: "other", elsewhere: "other",
			notice: "Highbay kept branch highbay/fix-x because a working copy Git lists has it checked out. " +
				"Check that copy for work you want to keep.",
		},
		{
			name: "a branch another working copy is rebasing is kept",
			arrange: func(t *testing.T, checkout isolatedWorktree, base string) {
				stopsAt(t, forcedCopy(t, checkout), "rebase", "--exec", "false", base)
			},
			outcome: "kept_branch_in_use", keepsBranch: true, named: "other",
			elsewhere: "other", resume: []string{"rebase", "--continue"},
			notice: "Highbay kept branch highbay/fix-x because a working copy Git lists is in the middle of a " +
				"rebase or bisect of it. Check that copy for work you want to keep.",
		},
		{
			name: "a branch another working copy is bisecting is kept",
			arrange: func(t *testing.T, checkout isolatedWorktree, base string) {
				other := forcedCopy(t, checkout)
				adoptionTestGit(t, other, "bisect", "start")
				adoptionTestGit(t, other, "checkout", "--quiet", "--detach", base)
			},
			outcome: "kept_branch_in_use", keepsBranch: true, named: "other",
			elsewhere: "other", resume: []string{"bisect", "reset"},
			notice: "Highbay kept branch highbay/fix-x because a working copy Git lists is in the middle of a " +
				"rebase or bisect of it. Check that copy for work you want to keep.",
		},
		{
			name: "ordinary detached working copies do not keep the branch",
			arrange: func(t *testing.T, checkout isolatedWorktree, base string) {
				// Sorting branches by signature would run this program.
				signer := filepath.Join(filepath.Dir(checkout.Repo), "signer")
				script := "#!/bin/sh\ntouch '" + signer + ".ran'\nexit 1\n"
				require.NoError(t, os.WriteFile(signer, []byte(script), 0o700))
				adoptionTestGit(t, checkout.Repo, "config", "gpg.program", signer)
				adoptionTestGit(t, checkout.Repo, "config", "branch.sort", "signature")
				t.Cleanup(func() { assert.NoFileExists(t, signer+".ran", "the check runs no configured program") })
				// Git describes these as (no branch), (HEAD detached at
				// highbay/fix-x) and (HEAD detached from main).
				detachedCopy(t, checkout, "added", base)
				adoptionTestGit(t, detachedCopy(t, checkout, "at", base), "checkout", "--quiet", "--detach", checkout.Branch)
				from := detachedCopy(t, checkout, "from", base)
				adoptionTestGit(t, from, "checkout", "--quiet", "--detach", "main")
				// A signature header makes sorting by signature verify it.
				signed := filepath.Join(filepath.Dir(checkout.Repo), "signed-commit")
				require.NoError(t, os.WriteFile(signed, []byte("tree "+adoptionTestGit(t, from, "rev-parse", "HEAD^{tree}")+
					"\nparent "+adoptionTestGit(t, from, "rev-parse", "HEAD")+
					"\nauthor Highbay Test <author@example.com> 1700000000 +0000"+
					"\ncommitter Highbay Test <author@example.com> 1700000000 +0000"+
					"\ngpgsig -----BEGIN PGP SIGNATURE-----\n \n Zm9v\n -----END PGP SIGNATURE-----\n\nTry something\n"), 0o600))
				adoptionTestGit(t, from, "reset", "--quiet", "--hard", adoptionTestGit(t, from, "hash-object", "-t", "commit", "-w", signed))
			},
			outcome: "removed",
		},
		{
			name: "a detached working copy rebasing its own commits keeps the branch unconfirmed",
			arrange: func(t *testing.T, checkout isolatedWorktree, base string) {
				stopsAt(t, detachedCopy(t, checkout, "other", "main"), "rebase", "--exec", "false", base)
			},
			outcome: "kept_branch_unconfirmed", keepsBranch: true, named: "other",
			notice: "Highbay kept branch highbay/fix-x because a working copy Git lists has no branch checked out, " +
				"and Highbay could not confirm that a rebase or bisect there does not need the branch. " +
				"Check that copy for work you want to keep.",
		},
		{
			name: "a detached working copy whose folder is gone keeps the branch unconfirmed",
			arrange: func(t *testing.T, checkout isolatedWorktree, base string) {
				require.NoError(t, os.RemoveAll(detachedCopy(t, checkout, "other", base)))
			},
			outcome: "kept_branch_unconfirmed", keepsBranch: true, named: "other",
			notice: "Highbay kept branch highbay/fix-x because a working copy Git lists has no branch checked out, " +
				"and Highbay could not confirm that a rebase or bisect there does not need the branch. " +
				"Check that copy for work you want to keep.",
		},
		{
			name: "a listed detached folder another repository now uses keeps the branch unconfirmed",
			arrange: func(t *testing.T, checkout isolatedWorktree, base string) {
				other := detachedCopy(t, checkout, "other", base)
				require.NoError(t, os.RemoveAll(other))
				require.NoError(t, os.Mkdir(other, 0o700))
				adoptionTestGit(t, other, "init", "--quiet")
				adoptionTestGit(t, other, "commit", "--quiet", "--allow-empty", "-m", "Unrelated")
				adoptionTestGit(t, other, "checkout", "--quiet", "--detach")
			},
			outcome: "kept_branch_unconfirmed", keepsBranch: true, named: "other",
			notice: "Highbay kept branch highbay/fix-x because a working copy Git lists has no branch checked out, " +
				"and Highbay could not confirm that a rebase or bisect there does not need the branch. " +
				"Check that copy for work you want to keep.",
		},
		{
			name: "a branch that moved keeps the copy and the branch",
			arrange: func(t *testing.T, checkout isolatedWorktree, _ string) {
				require.NoError(t, os.WriteFile(filepath.Join(checkout.Directory, "later.go"), []byte("package fix\n"), 0o600))
				adoptionTestGit(t, checkout.Directory, "add", "later.go")
				adoptionTestGit(t, checkout.Directory, "commit", "-m", "Later work")
			},
			outcome: "kept_branch_moved", keepsFolder: true, keepsBranch: true,
			notice: "because the branch changed after the approval. Check both for work you want to keep.\n",
		},
		{
			name: "a branch whose copy moved to another folder is kept",
			arrange: func(t *testing.T, checkout isolatedWorktree, _ string) {
				adoptionTestGit(t, checkout.Repo, "worktree", "move", checkout.Directory, beside(checkout, "moved"))
			},
			outcome: "kept_branch_without_copy", keepsBranch: true, elsewhere: "moved",
			notice: "Highbay kept branch highbay/fix-x because its working copy was already gone, so it could not " +
				"confirm that no other working copy uses the branch. Check it for work you want to keep.",
		},
		{
			name: "a moved branch without its copy is kept",
			arrange: func(t *testing.T, checkout isolatedWorktree, base string) {
				adoptionTestGit(t, checkout.Repo, "worktree", "remove", "--", checkout.Directory)
				adoptionTestGit(t, checkout.Repo, "update-ref", "refs/heads/"+checkout.Branch, base)
			},
			outcome: "kept_branch_moved", keepsBranch: true,
			notice: "Highbay kept branch highbay/fix-x because it changed after the approval. " +
				"Check it for work you want to keep.",
		},
		{
			name: "a copy Highbay cannot verify is kept",
			arrange: func(t *testing.T, checkout isolatedWorktree, _ string) {
				adoptionTestGit(t, checkout.Directory, "switch", "--quiet", "-c", "other")
			},
			outcome: "kept_unconfirmed", keepsFolder: true, keepsBranch: true,
			notice: "because it could not confirm that removing them would lose nothing." + checkBeforeRemoving,
			failed: "verify the working copy's Git link failed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkout, base, commit := mergedTestCheckout(t)
			if tc.arrange != nil {
				tc.arrange(t, checkout, base)
			}
			branchBefore := adoptionTestGit(t, checkout.Repo, "for-each-ref", "--format=%(objectname)", "refs/heads/"+checkout.Branch)
			recorder := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
			cp := newControlPlane(t, Options{TracerProvider: provider})

			notice := cp.cleanUpMergedCheckout(t.Context(), newOperationID(), checkout, commit)

			switch {
			case tc.notice == "":
				assert.Empty(t, notice)
			case tc.keepsFolder:
				assert.True(t, strings.HasPrefix(notice, "Highbay kept this working copy and branch highbay/fix-x "), notice)
				assert.Contains(t, notice, tc.notice)
				assert.True(t, strings.HasSuffix(notice, "\n"+checkout.Directory), notice)
			case tc.named != "":
				assert.Equal(t, tc.notice+"\n"+beside(checkout, tc.named), notice)
			default:
				assert.Equal(t, tc.notice, notice)
			}
			assert.NotContains(t, notice, "debug.log", "the notice never names an ignored file")
			assert.NotContains(t, notice, "notes.txt")
			if strings.HasPrefix(tc.outcome, "kept_branch_") {
				assert.NotContains(t, notice, "delete", "a kept branch may hold new work or be in use")
			}
			if tc.keepsFolder {
				assert.DirExists(t, checkout.Directory)
			} else {
				assert.NoDirExists(t, checkout.Directory)
			}
			branchAfter := adoptionTestGit(t, checkout.Repo, "for-each-ref", "--format=%(objectname)", "refs/heads/"+checkout.Branch)
			if tc.keepsBranch {
				assert.Equal(t, branchBefore, branchAfter)
			} else {
				assert.Empty(t, branchAfter)
			}
			if tc.outcome == "kept_ignored_files" {
				data, err := os.ReadFile(filepath.Join(checkout.Directory, "debug.log"))
				require.NoError(t, err)
				assert.Equal(t, "kept", string(data))
			}
			if tc.outcome == "kept_unchecked_files" {
				data, err := os.ReadFile(filepath.Join(checkout.Directory, "fix.go"))
				require.NoError(t, err)
				assert.Equal(t, hiddenEdit, string(data), "the edit Git does not report survives")
			}
			if tc.elsewhere != "" {
				other := beside(checkout, tc.elsewhere)
				if len(tc.resume) > 0 {
					adoptionTestGit(t, other, tc.resume...)
				}
				assert.Equal(t, "refs/heads/"+checkout.Branch, adoptionTestGit(t, other, "symbolic-ref", "HEAD"))
				assert.Equal(t, string(commit), adoptionTestGit(t, other, "rev-parse", "HEAD"),
					"the other checkout still has the landed commit")
			}

			spans := recorder.Ended()
			require.Len(t, spans, 1)
			span := spans[0]
			assert.Equal(t, "highbay.controlplane.clean_up_merged_checkout", span.Name())
			assert.Contains(t, span.Attributes(), attribute.String("highbay.merged_checkout.outcome", tc.outcome))
			if tc.failed == "" {
				assert.Equal(t, codes.Unset, span.Status().Code, "a kept copy is an expected outcome")
				assert.Empty(t, span.Events())
				return
			}
			assert.Equal(t, codes.Error, span.Status().Code)
			require.Len(t, span.Events(), 1)
			assert.Contains(t, span.Events()[0].Attributes, attribute.String("exception.message", tc.failed))
			for _, attr := range span.Events()[0].Attributes {
				assert.NotContains(t, attr.Value.Emit(), checkout.Directory, "telemetry never holds a path")
			}
		})
	}
}

// mergedTestCheckout returns a repair's linked working copy whose one commit
// already landed on the project branch, as the cleanup after an approval finds
// it, with the starting commit and the landed commit. The project ignores
// *.log files.
func mergedTestCheckout(t *testing.T) (isolatedWorktree, string, genhighbay.RepositoryCommit) {
	t.Helper()
	parent := realTempDir(t)
	repo, cards := filepath.Join(parent, "project"), filepath.Join(parent, "cards")
	require.NoError(t, os.Mkdir(repo, 0o700))
	require.NoError(t, os.Mkdir(cards, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/fix\n\ngo 1.27\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("*.log\n"), 0o600))
	adoptionTestGit(t, repo, "init", "--quiet", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", ".gitignore")
	adoptionTestGit(t, repo, "commit", "--quiet", "-m", "Start")
	base := adoptionTestGit(t, repo, "rev-parse", "HEAD")
	checkout := isolatedWorktree{
		Directory: filepath.Join(cards, testRepairFolderPrefix+"x"), Repo: repo, Branch: "highbay/fix-x",
	}
	adoptionTestGit(t, repo, "worktree", "add", "--quiet", "-b", checkout.Branch, "--", checkout.Directory, base)
	require.NoError(t, os.WriteFile(filepath.Join(checkout.Directory, "fix.go"), []byte("package fix\n"), 0o600))
	adoptionTestGit(t, checkout.Directory, "add", "fix.go")
	adoptionTestGit(t, checkout.Directory, "commit", "--quiet", "-m", "Fix")
	commit := adoptionTestGit(t, checkout.Directory, "rev-parse", "HEAD")
	adoptionTestGit(t, repo, "merge", "--quiet", "--ff-only", commit)
	return checkout, base, genhighbay.RepositoryCommit(commit)
}
