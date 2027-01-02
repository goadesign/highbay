// This file checks the process cost and deadline error of committed design reads.
package controlplane

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCommittedDesignReadsBatch counts actual Git invocations for a nested
// project and checks the error when its blob reader exceeds the deadline.
func TestCommittedDesignReadsBatch(t *testing.T) {
	const count = 256
	const prefix = "module/"
	repo := t.TempDir()
	project := filepath.Join(repo, "module")
	want := largeDesignForBatchTest(count)
	writeWorkspaceFiles(t, project, want)
	gitForLayoutTest(t, repo, "init", "-q")
	gitForLayoutTest(t, repo, "add", "--", "module")
	gitForLayoutTest(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "Initial design")
	commit := strings.TrimSpace(gitForLayoutTest(t, repo, "rev-parse", "HEAD"))

	t.Run("one blob process", func(t *testing.T) {
		calls := traceCommittedDesignGit(t, "")
		files, _, err := committedDesignAt(t.Context(), project, repo, prefix, commit)
		require.NoError(t, err)
		assert.Equal(t, want, files)
		log, err := os.ReadFile(calls)
		require.NoError(t, err)
		t.Logf("read %d files with %d ls-tree and %d cat-file processes", count,
			strings.Count(string(log), "ls-tree\n"), strings.Count(string(log), "cat-file\n"))
		assert.Equal(t, 1, strings.Count(string(log), "ls-tree\n"), "tree listing processes")
		assert.Equal(t, 1, strings.Count(string(log), "cat-file\n"), "blob reading processes")
	})

	t.Run("read deadline", func(t *testing.T) {
		traceCommittedDesignGit(t, "exec sleep 60")
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		files, _, err := committedDesignAt(ctx, project, repo, prefix, commit)
		require.Error(t, err)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.ErrorContains(t, err, fmt.Sprintf("read %d committed design files at commit %s", count, commit))
		assert.NotContains(t, err.Error(), "partial clone")
		assert.Nil(t, files, "an interrupted read does not return a partial design")
	})
}

// TestDesignSnapshotsWriteInBatches verifies the recorded tree against an
// independent Git commit, both directly and through RefreshStory preparation.
func TestDesignSnapshotsWriteInBatches(t *testing.T) {
	project := t.TempDir()
	const asset = "design/policy.bin"
	const assetText = "\x00\xffPolicy data\n"
	files := largeDesignForBatchTest(256)
	for file, data := range validWorkspaceStub("package design\n\nimport _ \"embed\"\n\n//go:embed policy.bin\nvar policy []byte\n") {
		files[file] = data
	}
	// The original index records an ordinary file with this name. The batch
	// must preserve its tab and newline in the tree as well.
	files["docs/design/split\trow\nnotes.md"] = "# Policy notes\n"
	writeWorkspaceFiles(t, project, files)
	writeWorkspaceFiles(t, project, map[string]string{asset: assetText})
	gitForLayoutTest(t, project, "init", "-q", "--object-format=sha1")
	gitForLayoutTest(t, project, "add", "--", "design", "docs/design", "go.mod", "go.sum")
	gitForLayoutTest(t, project, "commit", "-qm", "Initial design")
	wantTree := strings.TrimSpace(gitForLayoutTest(t, project, "rev-parse", "HEAD^{tree}"))

	t.Run("prepare tree", func(t *testing.T) {
		store, err := openCardStore(t.TempDir())
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, store.files.Close()) })
		projectRoot, err := os.OpenRoot(project)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, projectRoot.Close()) })
		calls := traceCommittedDesignGit(t, "")
		prepared, err := store.prepareDesignTree(t.Context(), files, "design", embeddedDesignInputs{
			names: []string{asset}, source: designeval.SourceFromRoot(projectRoot),
		})
		require.NoError(t, err)
		assert.Equal(t, wantTree, prepared.tree)
		assertDesignWriteProcessCounts(t, calls, len(files)+1, wantTree)
	})

	t.Run("refresh story", func(t *testing.T) {
		// The synchronous RefreshStory path prepares the snapshot before the
		// compiler runs. This test bounds that path without compiling a fixture.
		installFakeGo(t, "#!/bin/sh\nexit 1\n")
		cp := newControlPlane(t, Options{WorkspaceDir: project})
		cp.storyRefreshWait = -1
		calls := traceCommittedDesignGit(t, "")
		result, err := cp.RefreshStory(asCaller("alice@example.com", CallerGuide))
		require.NoError(t, err)
		require.NotNil(t, result.OpID)
		assertDesignWriteProcessCounts(t, calls, len(files)+1, wantTree)
		privateRepo := filepath.Join(cp.cards.dir, designRepoName)
		assert.Equal(t, "tree", strings.TrimSpace(gitForLayoutTest(t, privateRepo, "cat-file", "-t", wantTree)))
	})
}

// largeDesignForBatchTest supplies distinct blobs across multiple directories.
func largeDesignForBatchTest(count int) map[string]string {
	files := make(map[string]string, count)
	for i := range count {
		name := fmt.Sprintf("design/group%02d/file%03d.go", i/16, i)
		files[name] = fmt.Sprintf("package design\n\nconst Fixture%d = %d\n", i, i)
	}
	return files
}

// assertDesignWriteProcessCounts covers one hash batch, one index batch, and
// the separate commit hash. The refresh subtest also reports its read cost.
func assertDesignWriteProcessCounts(t *testing.T, calls string, count int, tree string) {
	t.Helper()
	log, err := os.ReadFile(calls)
	require.NoError(t, err)
	commands := string(log)
	hashes, indexes := strings.Count(commands, "hash-object\n"), strings.Count(commands, "update-index\n")
	t.Logf("%d files, tree %s: %d hash-object, %d update-index, %d ls-tree, %d cat-file processes",
		count, tree, hashes, indexes, strings.Count(commands, "ls-tree\n"), strings.Count(commands, "cat-file\n"))
	assert.Equal(t, 2, hashes, "one batch for blobs and one hash for the commit")
	assert.Equal(t, 1, indexes, "one index update for the entire tree")
}

// traceCommittedDesignGit records tree, blob, and index commands and can stall
// the blob reader. It passes all other commands on to real Git.
func traceCommittedDesignGit(t *testing.T, onBlob string) string {
	t.Helper()
	git, err := exec.LookPath("git")
	require.NoError(t, err)
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	script := "#!/bin/sh\n" +
		"for arg do\ncase \"$arg\" in\n" +
		"ls-tree|cat-file|hash-object|update-index)\nprintf '%s\\n' \"$arg\" >> " + shellQuoteForTest(calls) + "\n" +
		"if [ \"$arg\" = cat-file ]; then\n:\n" + onBlob + "\nfi\nbreak;;\nesac\ndone\n" +
		"exec " + shellQuoteForTest(git) + " \"$@\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls
}
