// This file verifies that batched Git blob reads in repoclass surface context
// cancellation errors instead of raw EOF or process-termination errors.
package repoclass

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReadGitBlobsPreservesContextError verifies that canceling the caller
// context while git cat-file --batch is running returns context.Canceled in
// the error chain.
func TestReadGitBlobsPreservesContextError(t *testing.T) {
	stubDir := t.TempDir()
	readyFile := filepath.Join(t.TempDir(), "git-ready")
	stubPath := filepath.Join(stubDir, "git")
	script := "#!/bin/sh\n" +
		": > \"$HIGHBAY_TEST_GIT_READY\"\n" +
		"exec sleep 30\n"
	require.NoError(t, os.WriteFile(stubPath, []byte(script), 0o700))
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HIGHBAY_TEST_GIT_READY", readyFile)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, _, err := readGitBlobs(
			ctx, t.TempDir(), 5*time.Second,
			[]string{"1111111111111111111111111111111111111111"}, 1024, nil, 0,
		)
		done <- err
	}()
	require.Eventually(t, func() bool {
		_, err := os.Stat(readyFile)
		return err == nil
	}, 5*time.Second, 5*time.Millisecond, "stub git cat-file must start before cancellation")
	cancel()

	err := <-done
	assert.ErrorIs(t, err, context.Canceled)
}
