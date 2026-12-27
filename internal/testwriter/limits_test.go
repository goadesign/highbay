package testwriter

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/shquote"
)

// TestWithinLimitIsInclusiveAtTheDeadline places a step's return just below,
// exactly at and just above a limit with an explicit clock: only below is the
// limit not reached. With the real clock, a step past the limit is stopped
// and has reached it, and a caller's context that ended first is never the
// limit.
func TestWithinLimitIsInclusiveAtTheDeadline(t *testing.T) {
	t.Parallel()
	const limit = 300 * time.Millisecond
	// waitForEnd stands in for a step that only ends when its context does.
	waitForEnd := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	for _, tc := range []struct {
		name     string
		returned time.Duration
		want     bool
	}{
		{name: "just below", returned: limit - time.Nanosecond, want: false},
		{name: "at", returned: limit, want: true},
		{name: "just above", returned: limit + time.Nanosecond, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			// The first reading starts the limit; the second is when the step returned.
			readings := []time.Time{start, start.Add(tc.returned)}
			now := func() time.Time {
				reading := readings[0]
				readings = readings[1:]
				return reading
			}
			reached, err := withinLimit(t.Context(), now, limit, func(ctx context.Context) error {
				deadline, ok := ctx.Deadline()
				assert.True(t, ok && deadline.Equal(start.Add(limit)), "the step does not run under the limit's deadline")
				return nil
			})
			assert.NoError(t, err)
			assert.Equal(t, tc.want, reached)
		})
	}
	t.Run("a step past the limit is stopped", func(t *testing.T) {
		t.Parallel()
		reached, err := withinLimit(t.Context(), time.Now, limit, waitForEnd)
		assert.True(t, reached)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})
	t.Run("the caller's context ends first", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), limit/3)
		defer cancel()
		reached, err := withinLimit(ctx, time.Now, limit, waitForEnd)
		assert.False(t, reached)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})
	assert.Equal(t, "10 minutes", limitText(buildProgramLimit))
	assert.Equal(t, "60 seconds", limitText(listTestsLimit))
}

// TestWithoutAbsolutePathsKeepsURLsImportsAndRelativePaths replaces absolute
// file paths wherever a word starts and leaves URLs, import paths and
// relative paths untouched.
func TestWithoutAbsolutePathsKeepsURLsImportsAndRelativePaths(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in, want string
	}{
		{in: "see https://example.com/a/b and http://127.0.0.1:8080/x", want: "see https://example.com/a/b and http://127.0.0.1:8080/x"},
		{in: "import github.com/goadesign/highbay/verify/suite", want: "import github.com/goadesign/highbay/verify/suite"},
		{in: "build ./gen/cmd/shop-evals and gen/evals/x/suite.go", want: "build ./gen/cmd/shop-evals and gen/evals/x/suite.go"},
		{in: "open /Users/someone/project/x.h: operation not permitted", want: "open <absolute path>: operation not permitted"},
		{in: "/private/var/folders/x/main.go:12:3: undefined: Missing", want: "<absolute path>:12:3: undefined: Missing"},
		{in: `read "/tmp/a b"`, want: `read "<absolute path> b"`},
		{in: "(at /opt/go/src/x.go)", want: "(at <absolute path>)"},
		{in: "line one\n/abs/second/line", want: "line one\n<absolute path>"},
	} {
		t.Run(tc.in, func(t *testing.T) {
			assert.Equal(t, tc.want, WithoutAbsolutePaths(tc.in))
		})
	}
}

// TestCheckNamesFilesChangedOutsideTheTestModule changes files outside the
// copy's test module, uncommitted and committed on the tests branch as its
// author could: Check names each one before generating anything, while a
// change inside the module is not named, and past the bound counts the rest.
func TestCheckNamesFilesChangedOutsideTheTestModule(t *testing.T) {
	t.Parallel()
	suite := Suite{Module: "eval", Command: "./gen/cmd/shop-evals"}
	branch := TestsRole.Branch(1)
	t.Run("each change outside", func(t *testing.T) {
		t.Parallel()
		repo, _ := newProject(t, map[string]string{
			"README.md": "shop\n", "docs/a.md": "a\n", "docs/b.md": "b\n", "eval/go.mod": "module example.com/shop/eval\n",
		})
		base := runGit(t, repo, "rev-parse", "HEAD")
		wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
		require.NoError(t, err)
		writeFiles(t, wc.Dir(), map[string]string{"docs/b.md": "committed by the author\n"})
		runGit(t, wc.Dir(), "commit", "--quiet", "-am", "The author's own commit")
		writeFiles(t, wc.Dir(), map[string]string{
			"README.md": "edited\n", "notes.txt": "added\n", "eval/hooks.go": "package eval\n",
		})
		require.NoError(t, os.Remove(filepath.Join(wc.Dir(), "docs", "a.md")))

		v, err := testChecker.Check(t.Context(), wc, suite, branch, base, nil)
		require.NoError(t, err)
		var named []string
		for _, f := range v.Findings {
			assert.Equal(t, FindingOutsideModule, f.Kind)
			named = append(named, f.Message)
		}
		require.Len(t, named, 4, "%v", named)
		for _, p := range []string{"README.md", "docs/a.md", "docs/b.md", "notes.txt"} {
			assert.Contains(t, fmt.Sprint(named), p+" is changed outside the test module eval")
		}
		assert.NotContains(t, fmt.Sprint(named), "eval/hooks.go")
		assert.Contains(t, named[0], "make it match its version in commit "+base,
			"the goal still applies to a file the test writer never touched")
		assert.NotContains(t, fmt.Sprint(named), "delete the project's")
		assertNoAbsolutePath(t, v.Findings)
	})
	t.Run("a replace ref", func(t *testing.T) {
		t.Parallel()
		repo, _ := newProject(t, map[string]string{"README.md": "shop\n", "go.mod": "module example.com/shop\n", "eval/go.mod": "module example.com/shop/eval\n"})
		base := runGit(t, repo, "rev-parse", "HEAD")
		wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
		require.NoError(t, err)
		writeFiles(t, wc.Dir(), map[string]string{"README.md": "committed by the author\n"})
		runGit(t, wc.Dir(), "commit", "--quiet", "-am", "The author's own commit")
		// The author makes the base commit stand for one that already holds
		// its change, so a git that honours replace refs sees no change.
		fake := runGit(t, wc.Dir(), "commit-tree", "--no-gpg-sign", "HEAD^{tree}", "-m", "Start the project")
		runGit(t, wc.Dir(), "replace", base, fake)

		v, err := testChecker.Check(t.Context(), wc, suite, branch, base, nil)
		require.NoError(t, err)
		require.Len(t, v.Findings, 1, "%+v", v.Findings)
		assert.Equal(t, FindingOutsideModule, v.Findings[0].Kind)
		assert.Contains(t, v.Findings[0].Message, "README.md is changed outside the test module eval")
	})
	t.Run("more than the bound", func(t *testing.T) {
		t.Parallel()
		repo, _ := newProject(t, map[string]string{"README.md": "shop\n", "go.mod": "module example.com/shop\n", "eval/go.mod": "module example.com/shop/eval\n"})
		base := runGit(t, repo, "rev-parse", "HEAD")
		wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
		require.NoError(t, err)
		added := map[string]string{}
		for i := range maxOutsideFindings + 5 {
			added[fmt.Sprintf("extra/%02d.txt", i)] = "added\n"
		}
		writeFiles(t, wc.Dir(), added)
		v, err := testChecker.Check(t.Context(), wc, suite, branch, base, nil)
		require.NoError(t, err)
		require.Len(t, v.Findings, maxOutsideFindings+1)
		assert.Contains(t, v.Findings[maxOutsideFindings].Message, "5 more files outside the test module eval")
	})
}

// TestTheOutsideModuleFindingNamesTheCommitToRestoreTo changes files outside
// the test module in each way the test writer can, some of them committed in
// the copy, where restoring a file from the copy's own HEAD brings back the
// committed change. Each finding names the copy's base commit and the step
// that undoes its change as a goal, without a Git command or deletion recipe.
// Satisfying each goal from the project's folder inside the copy leaves no
// change outside the module.
func TestTheOutsideModuleFindingNamesTheCommitToRestoreTo(t *testing.T) {
	t.Parallel()
	suite := Suite{Module: "eval", Command: "./gen/cmd/shop-evals"}
	branch := TestsRole.Branch(1)
	repo, _ := newProject(t, map[string]string{
		"README.md": "shop\n", "services/shop/docs/a.md": "a\n", "services/shop/docs/b [c]*.md": "b\n",
		"services/shop/go.mod":      "module example.com/shop\n",
		"services/shop/eval/go.mod": "module example.com/shop/eval\n",
	})
	base := runGit(t, repo, "rev-parse", "HEAD")
	wc, err := MakeCopy(t.Context(), filepath.Join(repo, "services", "shop"), TestsRole, branch, "HEAD")
	require.NoError(t, err)
	writeFiles(t, wc.Dir(), map[string]string{
		"services/shop/docs/b [c]*.md": "committed by the author\n", "go.work": "go 1.24\n",
	})
	runGit(t, wc.Dir(), "add", "--all")
	runGit(t, wc.Dir(), "commit", "--quiet", "-m", "The author's own commit")
	writeFiles(t, wc.Dir(), map[string]string{"README.md": "edited\n", "notes.txt": "added\n"})
	require.NoError(t, os.Remove(filepath.Join(wc.Dir(), "services", "shop", "docs", "a.md")))

	v, err := testChecker.Check(t.Context(), wc, suite, branch, base, nil)
	require.NoError(t, err)
	// restored maps each changed file to whether the base has it.
	restored := map[string]bool{
		"README.md": true, "services/shop/docs/a.md": true, "services/shop/docs/b [c]*.md": true,
		"go.work": false, "notes.txt": false,
	}
	require.Len(t, v.Findings, len(restored), "%+v", v.Findings)
	assertNoAbsolutePath(t, v.Findings)
	for _, f := range v.Findings {
		assert.Equal(t, FindingOutsideModule, f.Kind)
		assert.Contains(t, f.Message, "commit "+base, "the finding names the base commit")
		name, _, found := strings.Cut(f.Message, " is changed outside the test module services/shop/eval")
		require.True(t, found, f.Message)
		inBase, known := restored[name]
		require.True(t, known, f.Message)
		if !inBase {
			assert.Contains(t, f.Message, "has no such file: make your working copy match that absence")
			require.NoError(t, os.Remove(filepath.Join(wc.Dir(), filepath.FromSlash(name))))
			continue
		}
		command := "git restore --source=" + base + " --staged --worktree -- " + shquote.Quote(":(top,literal)"+name)
		assert.Contains(t, f.Message, "make it match its version in commit "+base)
		assert.NotContains(t, f.Message, "git restore", "the agent chooses how to satisfy the goal")
		step := exec.CommandContext(t.Context(), "sh", "-c", command)
		step.Dir = wc.Project()
		out, err := step.CombinedOutput()
		require.NoError(t, err, "%s: %s", command, out)
	}

	again, err := testChecker.Check(t.Context(), wc, suite, branch, base, nil)
	require.NoError(t, err)
	for _, f := range again.Findings {
		assert.NotEqual(t, FindingOutsideModule, f.Kind, "following the steps left a change outside: %s", f.Message)
	}
}

// TestCheckStopsWhenTheHistoryIsReplaced replaces the project's history with
// an unrelated one after the build's base B: Check measures against B rather
// than the project's current HEAD, so it finds no change outside the test
// module without treating unrelated project history as a failure. It also
// verifies FindingWorkingCopy when
// the copy is off its build branch or has a Git operation in progress.
func TestCheckStopsWhenTheHistoryIsReplaced(t *testing.T) {
	t.Parallel()
	branch := TestsRole.Branch(1)
	repo, _ := newProject(t, map[string]string{"README.md": "shop\n", "go.mod": "module example.com/shop\n", "eval/go.mod": "module example.com/shop/eval\n"})
	base := runGit(t, repo, "rev-parse", "HEAD")
	wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
	require.NoError(t, err)
	runGit(t, repo, "switch", "--quiet", "--orphan", "rewritten")
	writeFiles(t, repo, map[string]string{"README.md": "rewritten on project\n", "eval/go.mod": "module example.com/shop/eval\n"})
	runGit(t, repo, "add", "README.md", "eval/go.mod")
	runGit(t, repo, "commit", "--quiet", "-m", "A new history")

	v, err := testChecker.Check(t.Context(), wc, Suite{Module: "eval", Command: "./gen/cmd/shop-evals"}, branch, base, nil)
	require.NoError(t, err)
	for _, f := range v.Findings {
		assert.NotEqual(t, FindingOutsideModule, f.Kind, "measured from B, not the rewritten HEAD: %s", f.Message)
		assert.NotEqual(t, FindingWorkingCopy, f.Kind)
	}

	t.Run("copy switched off its build branch", func(t *testing.T) {
		runGit(t, wc.Dir(), "switch", "--quiet", "-c", "side-work")
		t.Cleanup(func() { runGit(t, wc.Dir(), "switch", "--quiet", branch) })
		v, err := testChecker.Check(t.Context(), wc, Suite{Module: "eval", Command: "./gen/cmd/shop-evals"}, branch, base, nil)
		require.NoError(t, err)
		require.Len(t, v.Findings, 1)
		assert.Equal(t, FindingWorkingCopy, v.Findings[0].Kind)
		assert.Contains(t, v.Findings[0].Message, "Your working copy (.highbay-tests) is on branch 'side-work'.")
		assert.Contains(t, v.Findings[0].Message, "Put your test files on highbay/tests-1, uncommitted (Highbay commits what it accepts), and report again.")
	})

	t.Run("copy has a merge in progress", func(t *testing.T) {
		mergeHead := filepath.Join(wc.gitDir, "MERGE_HEAD")
		require.NoError(t, os.WriteFile(mergeHead, []byte(base+"\n"), 0o600))
		t.Cleanup(func() { require.NoError(t, os.Remove(mergeHead)) })
		v, err := testChecker.Check(t.Context(), wc, Suite{Module: "eval", Command: "./gen/cmd/shop-evals"}, branch, base, nil)
		require.NoError(t, err)
		require.Len(t, v.Findings, 1)
		assert.Equal(t, FindingWorkingCopy, v.Findings[0].Kind)
		assert.Contains(t, v.Findings[0].Message, "Your working copy (.highbay-tests) is on branch highbay/tests-1 with a git merge in progress.")
		assert.Contains(t, v.Findings[0].Message, "A merge is in progress in your working copy: abort it, then put your test files on highbay/tests-1, uncommitted (Highbay commits what it accepts), and report again.")
		assert.NotContains(t, v.Findings[0].Message, "Finish")
	})
}

// TestWorkingCopyFindingText checks the finding's prose against 9.9(4) and
// rule 13(b): paths plain, the lock step when index.lock is present, and abort
// for the test writer when an operation is in progress. On the build's
// branch, index.lock is no finding: the check fails with *IndexLockError.
func TestWorkingCopyFindingText(t *testing.T) {
	t.Parallel()
	repo, _ := newProject(t, map[string]string{"README.md": "shop\n", "go.mod": "module example.com/shop\n", "eval/go.mod": "module example.com/shop/eval\n"})
	base := runGit(t, repo, "rev-parse", "HEAD")
	branch := TestsRole.Branch(1)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, base)
	require.NoError(t, err)
	runGit(t, wc.Dir(), "switch", "--quiet", "-c", "side-work")
	writeFiles(t, wc.Dir(), map[string]string{"eval/refund_test.go": "package eval\n"})
	writeFiles(t, wc.gitDir, map[string]string{"index.lock": ""})
	t.Cleanup(func() { _ = os.Remove(filepath.Join(wc.gitDir, "index.lock")) })
	v, err := testChecker.Check(t.Context(), wc, Suite{Module: "eval", Command: "./gen/cmd/shop-evals"}, branch, base, nil)
	require.NoError(t, err)
	require.Len(t, v.Findings, 1)
	msg := v.Findings[0].Message
	assert.Contains(t, msg, "eval/refund_test.go", "path shown")
	assert.NotContains(t, msg, "'eval/refund_test.go'", "9.9(4): prose shows paths plain")
	assert.Contains(t, msg, "index.lock", "9.9(4): prose carries the lock step when a lock exists")

	require.NoError(t, os.Remove(filepath.Join(wc.gitDir, "index.lock")))
	runGit(t, wc.Dir(), "switch", "--quiet", branch)
	writeFiles(t, wc.gitDir, map[string]string{"index.lock": ""})
	v, err = testChecker.Check(t.Context(), wc, Suite{Module: "eval", Command: "./gen/cmd/shop-evals"}, branch, base, nil)
	var busy *IndexLockError
	require.ErrorAs(t, err, &busy, "index.lock on the build's branch is no finding: the check cannot read the files")
	assert.Equal(t, filepath.Join(wc.gitDir, "index.lock"), busy.Path)
	assert.Empty(t, v.Findings)
	require.NoError(t, os.Remove(filepath.Join(wc.gitDir, "index.lock")))

	writeFiles(t, wc.gitDir, map[string]string{"MERGE_HEAD": base + "\n"})
	v, err = testChecker.Check(t.Context(), wc, Suite{Module: "eval", Command: "./gen/cmd/shop-evals"}, branch, base, nil)
	require.NoError(t, err)
	require.Len(t, v.Findings, 1)
	assert.NotContains(t, v.Findings[0].Message, "Finish", "rule 13(b): the test writer aborts, since finishing commits")
}
