// This file verifies that read-only Git queries preserve context cancellation
// and deadline errors when a running git process is terminated by context expiry.
package controlplane

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRunGitReadPreservesContextError verifies that canceling or expiring the
// caller context while a read-only git subprocess is running surfaces the
// context error in the returned error chain instead of only "signal: killed".
func TestRunGitReadPreservesContextError(t *testing.T) {
	stubDir := t.TempDir()
	readyFile := filepath.Join(t.TempDir(), "git-ready")
	stubPath := filepath.Join(stubDir, "git")
	script := "#!/bin/sh\n" +
		"if [ -n \"$HIGHBAY_TEST_GIT_EMIT_TREE_THEN_BLOCK\" ]; then\n" +
		"  printf '100644 blob 1111111111111111111111111111111111111111\\tmain.go\\0'\n" +
		"fi\n" +
		"if [ -z \"$HIGHBAY_TEST_GIT_BLOCK_LSTREE\" ]; then\n" +
		"  for arg in \"$@\"; do\n" +
		"    if [ \"$arg\" = \"ls-tree\" ]; then\n" +
		"      printf '100644 blob 1111111111111111111111111111111111111111\\tmain.go\\0'\n" +
		"      exit 0\n" +
		"    fi\n" +
		"  done\n" +
		"fi\n" +
		"if [ -n \"$HIGHBAY_TEST_GIT_EMIT_BLOB_THEN_BLOCK\" ]; then\n" +
		"  printf '1111111111111111111111111111111111111111 blob 13\\npackage main\\n\\n'\n" +
		"fi\n" +
		"printf '%s\\n' \"$$\" > \"$HIGHBAY_TEST_GIT_READY\"\n" +
		"exec sleep 30\n"
	require.NoError(t, os.WriteFile(stubPath, []byte(script), 0o700))
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HIGHBAY_TEST_GIT_READY", readyFile)

	repoDir := t.TempDir()

	t.Run("runGitRead canceled while running", func(t *testing.T) {
		require.NoError(t, os.RemoveAll(readyFile))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		done := make(chan error, 1)
		go func() {
			_, err := runGitRead(ctx, repoDir, "rev-parse", "--show-toplevel")
			done <- err
		}()
		require.Eventually(t, func() bool {
			_, err := os.Stat(readyFile)
			return err == nil
		}, 5*time.Second, 5*time.Millisecond, "stub git process must start before cancellation")
		cancel()

		err := <-done
		assert.ErrorIs(t, err, context.Canceled)
	})

	t.Run("runGitRead deadline exceeded while running", func(t *testing.T) {
		require.NoError(t, os.RemoveAll(readyFile))
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()

		_, err := runGitRead(ctx, repoDir, "rev-parse", "--show-toplevel")
		require.FileExists(t, readyFile, "stub git process must have started before deadline")
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("listBaselineFiles canceled while running", func(t *testing.T) {
		t.Setenv("HIGHBAY_TEST_GIT_BLOCK_LSTREE", "1")
		require.NoError(t, os.RemoveAll(readyFile))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		done := make(chan error, 1)
		go func() {
			_, err := listBaselineFiles(ctx, repoDir, "", "1111111111111111111111111111111111111111")
			done <- err
		}()
		require.Eventually(t, func() bool {
			_, err := os.Stat(readyFile)
			return err == nil
		}, 5*time.Second, 5*time.Millisecond, "stub git ls-tree must start before cancellation")
		cancel()

		err := <-done
		assert.ErrorIs(t, err, context.Canceled)
	})

	t.Run("committed tree cancellation discards entries and reaps Git", func(t *testing.T) {
		t.Setenv("HIGHBAY_TEST_GIT_BLOCK_LSTREE", "1")
		t.Setenv("HIGHBAY_TEST_GIT_EMIT_TREE_THEN_BLOCK", "1")
		require.NoError(t, os.RemoveAll(readyFile))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		done := make(chan error, 1)
		go func() {
			entries, err := lsCommittedTreeEntries(ctx, repoDir, "1111111111111111111111111111111111111111", "")
			assert.Nil(t, entries)
			done <- err
		}()
		var pid int
		require.Eventually(t, func() bool {
			ready, err := os.ReadFile(readyFile)
			if err != nil {
				return false
			}
			pid, err = strconv.Atoi(strings.TrimSpace(string(ready)))
			return err == nil
		}, 5*time.Second, 5*time.Millisecond, "Git must emit its entry before cancellation")
		cancel()

		assert.ErrorIs(t, <-done, context.Canceled)
		assert.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH)
	})

	t.Run("exportBaselineModule canceled while reading blobs", func(t *testing.T) {
		require.NoError(t, os.RemoveAll(readyFile))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		dest := t.TempDir()
		done := make(chan error, 1)
		go func() {
			done <- exportBaselineModule(ctx, repoDir, "", "1111111111111111111111111111111111111111", dest)
		}()
		require.Eventually(t, func() bool {
			_, err := os.Stat(readyFile)
			return err == nil
		}, 5*time.Second, 5*time.Millisecond, "stub git cat-file must start before cancellation")
		cancel()

		err := <-done
		assert.ErrorIs(t, err, context.Canceled)
	})

	t.Run("exportBaselineModule canceled after reading blobs", func(t *testing.T) {
		t.Setenv("HIGHBAY_TEST_GIT_EMIT_BLOB_THEN_BLOCK", "1")
		require.NoError(t, os.RemoveAll(readyFile))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		dest := t.TempDir()
		done := make(chan error, 1)
		go func() {
			done <- exportBaselineModule(ctx, repoDir, "", "1111111111111111111111111111111111111111", dest)
		}()
		require.Eventually(t, func() bool {
			data, err := os.ReadFile(filepath.Join(dest, "main.go"))
			if err != nil || string(data) != "package main\n" {
				return false
			}
			_, err = os.Stat(readyFile)
			return err == nil
		}, 5*time.Second, 5*time.Millisecond, "stub git cat-file must finish streaming blob before cancellation")
		cancel()

		err := <-done
		assert.ErrorIs(t, err, context.Canceled)
	})
}

// TestLSCommittedTreeEntriesStreamsLargeModule verifies that a real tree over
// the small-read budget still supplies the last path to the caller. The
// selected module is literal and filename whitespace is part of its identity.
func TestLSCommittedTreeEntriesStreamsLargeModule(t *testing.T) {
	t.Parallel()
	const prefix = "modules/[selected]"
	const final = "z-final\tline\nname.go"
	const count = 5000
	repo := t.TempDir()
	writeWorkspaceFiles(t, repo, map[string]string{
		prefix + "/go.mod":         "module example.com/selected\n",
		"modules/selected/go.mod":  "module example.com/other\n",
		prefix + "-sibling/go.mod": "module example.com/sibling\n",
	})
	require.NoError(t, initCommittedFixtureGit(repo))
	base := productionBuildGit(t, repo, "rev-parse", "HEAD")
	oid := productionBuildGit(t, repo, "rev-parse", base+":"+prefix+"/go.mod")
	index := filepath.Join(t.TempDir(), "index")
	_, err := runGitPlumbingWithStdin(t.Context(), repo, index, nil, "read-tree", base)
	require.NoError(t, err)

	var extra strings.Builder
	longName := strings.Repeat("x", 180)
	for i := range count {
		fmt.Fprintf(&extra, "100644 %s\t%s/a-padding/%04d-%s\x00", oid, prefix, i, longName)
	}
	require.Greater(t, extra.Len(), gitReadMaxOutput)
	fmt.Fprintf(&extra, "100755 %s\t%s/%s\x00", oid, prefix, final)
	_, err = runGitPlumbingWithStdin(t.Context(), repo, index, []byte(extra.String()),
		"update-index", "-z", "--index-info")
	require.NoError(t, err)
	tree, err := runGitPlumbingWithStdin(t.Context(), repo, index, nil, "write-tree")
	require.NoError(t, err)
	commit, err := runGitPlumbingWithStdin(t.Context(), repo, index, nil,
		"commit-tree", tree, "-p", base, "-m", "Add many committed paths")
	require.NoError(t, err)

	entries, err := lsCommittedTreeEntries(t.Context(), repo, commit, prefix+"/")
	require.NoError(t, err)
	assert.Len(t, entries, count+2)
	assert.Equal(t, committedTreeEntry{mode: "100755", oid: oid}, entries[final])
	assert.Equal(t, committedTreeEntry{mode: "100644", oid: oid}, entries["go.mod"])
}
