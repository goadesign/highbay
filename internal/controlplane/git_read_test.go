// This file verifies that read-only Git queries preserve context cancellation
// and deadline errors when a running git process is terminated by context expiry.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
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
		": > \"$HIGHBAY_TEST_GIT_READY\"\n" +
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
