//go:build e2e

// This file exercises the build-time generation version through stdio and
// the project server that stdio launches.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genmcpclient "github.com/goadesign/highbay/gen/jsonrpc/mcp_highbay/client"
	"github.com/goadesign/highbay/internal/buildversion"
	"github.com/goadesign/highbay/internal/testmodule"
)

// TestStdioGenerationVersion verifies that a default project can initialize
// without a version and that the first draft uses the server's exact version.
func TestStdioGenerationVersion(t *testing.T) {
	unstamped, err := os.Executable()
	require.NoError(t, err)
	stamped := filepath.Join(t.TempDir(), "highbay-stamped.test")
	const version = testmodule.StudioHighbayVersion
	build := exec.CommandContext(t.Context(), "go", "test", "-c", "-buildvcs=false",
		"-ldflags=-X github.com/goadesign/highbay/internal/buildversion.generationVersion="+version,
		"-o", stamped, ".")
	build.Env = append(os.Environ(), "GOWORK=off")
	output, err := build.CombinedOutput()
	require.NoError(t, err, "%s", output)

	t.Run("without a stamp", func(t *testing.T) {
		workspace := isolateServeWorkspace(t)
		initialized, draft := initAndOpenDraftThroughStdio(t, unstamped)
		require.False(t, initialized.IsError != nil && *initialized.IsError, "%+v", initialized.Content)
		assert.DirExists(t, filepath.Join(workspace, "design"))
		require.NotNil(t, draft.IsError)
		require.True(t, *draft.IsError)
		require.Len(t, draft.Content, 1)
		require.NotNil(t, draft.Content[0].Text)
		assert.Contains(t, *draft.Content[0].Text, "-ldflags '-X ")
		assert.Contains(t, *draft.Content[0].Text, "go install github.com/goadesign/highbay/cmd/highbay@<commit>")
		assert.Contains(t, *draft.Content[0].Text, "retry creating the draft")
		assert.NoDirExists(t, filepath.Join(workspace, ".highbay-draft"))
	})

	t.Run("with a published version stamp", func(t *testing.T) {
		workspace := isolateServeWorkspace(t)
		result, draft := initAndOpenDraftThroughStdio(t, stamped)
		require.False(t, result.IsError != nil && *result.IsError, "%+v", result.Content)
		initialized, err := genhighbay.DecodeInitProjectResult(result.StructuredContent)
		require.NoError(t, err)
		assert.Equal(t, "example.com/workspace", initialized.ModulePath)
		assert.Equal(t, initialized.Commit, strings.TrimSpace(runTestGit(t, workspace, "rev-parse", "HEAD")))
		assert.NoDirExists(t, filepath.Join(workspace, "eval"))
		assert.NotContains(t, runTestGit(t, workspace, "ls-tree", "-r", "--name-only", "HEAD"), "eval/")

		require.False(t, draft.IsError != nil && *draft.IsError, "%+v", draft.Content)
		updated, err := genhighbay.DecodeDraftUpdateResult(draft.StructuredContent)
		require.NoError(t, err)
		manifest, err := os.ReadFile(filepath.Join(updated.DraftFolder, "eval", "go.mod"))
		require.NoError(t, err)
		mod, err := modfile.Parse("eval/go.mod", manifest, nil)
		require.NoError(t, err)
		assert.True(t, slices.ContainsFunc(mod.Require, func(req *modfile.Require) bool {
			return req.Mod.Path == buildversion.Module && req.Mod.Version == version
		}), "the first draft's eval/go.mod pins %s", version)
		t.Logf("first draft pinned %s %s", buildversion.Module, version)
	})
}

// initAndOpenDraftThroughStdio sends setup and draft calls to one executable and
// stops only the server it starts under this test's private configuration.
func initAndOpenDraftThroughStdio(t *testing.T, binary string) (
	genmcpclient.ToolsCallCompleteResultResponse, genmcpclient.ToolsCallCompleteResultResponse,
) {
	t.Helper()
	runtime := testProjectRuntime()
	t.Cleanup(func() {
		state, err := runtime.discover()
		require.NoError(t, err)
		if state.Record.ID != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_, err := runtime.stopState(ctx, state)
			assert.NoError(t, err)
		}
	})

	cmd := exec.CommandContext(stepContext(t, starterInitWait), binary, "stdio")
	cmd.Env = append(withoutProviderFamilies(testGitEnv()), "HC_TERMINAL_ID=")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	reader := bufio.NewReader(stdout)
	var lines [][]byte
	var exchangeErr error
	for i, method := range []string{"init_project", "update_draft"} {
		if _, exchangeErr = fmt.Fprintln(stdin, stdioCall(i+1, method)); exchangeErr != nil {
			break
		}
		var line []byte
		line, exchangeErr = reader.ReadBytes('\n')
		if exchangeErr != nil {
			break
		}
		lines = append(lines, line)
	}
	closeErr := stdin.Close()
	waitErr := cmd.Wait()
	require.NoError(t, errors.Join(exchangeErr, closeErr, waitErr), "%s", stderr.String())

	var results [2]genmcpclient.ToolsCallCompleteResultResponse
	for i, line := range lines {
		var reply stdioReply
		require.NoError(t, json.Unmarshal(line, &reply), "%s", line)
		require.Equal(t, fmt.Sprint(i+1), string(reply.ID))
		require.Nil(t, reply.Error, "%s", line)
		require.NoError(t, json.Unmarshal(reply.Result, &results[i]), "%s", line)
	}
	return results[0], results[1]
}
