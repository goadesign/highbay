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

// TestStdioGenerationVersion proves an unstamped binary refuses before writing
// a starter and a stamped binary pins the version in its committed test module.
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
		result := initProjectThroughStdio(t, unstamped)
		require.NotNil(t, result.IsError)
		require.True(t, *result.IsError)
		require.Len(t, result.Content, 1)
		require.NotNil(t, result.Content[0].Text)
		assert.Contains(t, *result.Content[0].Text, "-ldflags '-X ")
		assert.Contains(t, *result.Content[0].Text, "go install github.com/goadesign/highbay/cmd/highbay@<commit>")
		entries, err := os.ReadDir(workspace)
		require.NoError(t, err)
		assert.Empty(t, entries)
	})

	t.Run("with a published version stamp", func(t *testing.T) {
		workspace := isolateServeWorkspace(t)
		result := initProjectThroughStdio(t, stamped)
		require.False(t, result.IsError != nil && *result.IsError, "%+v", result.Content)
		initialized, err := genhighbay.DecodeInitProjectResult(result.StructuredContent)
		require.NoError(t, err)
		assert.Equal(t, "example.com/workspace", initialized.ModulePath)
		assert.Equal(t, initialized.Commit, strings.TrimSpace(runTestGit(t, workspace, "rev-parse", "HEAD")))
		manifest := runTestGit(t, workspace, "show", "HEAD:eval/go.mod")
		mod, err := modfile.Parse("eval/go.mod", []byte(manifest), nil)
		require.NoError(t, err)
		assert.True(t, slices.ContainsFunc(mod.Require, func(req *modfile.Require) bool {
			return req.Mod.Path == buildversion.Module && req.Mod.Version == version
		}), "the committed eval/go.mod pins %s", version)
		assert.Contains(t, runTestGit(t, workspace, "show", "HEAD:eval/go.sum"), buildversion.Module+" "+version+" ")
	})
}

// initProjectThroughStdio sends one MCP call to the chosen executable and
// stops only the server it starts under this test's private configuration.
func initProjectThroughStdio(t *testing.T, binary string) genmcpclient.ToolsCallCompleteResultResponse {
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
	_, writeErr := fmt.Fprintln(stdin, stdioCall(1, "init_project"))
	var line []byte
	var readErr error
	if writeErr == nil {
		line, readErr = bufio.NewReader(stdout).ReadBytes('\n')
	}
	closeErr := stdin.Close()
	waitErr := cmd.Wait()
	require.NoError(t, errors.Join(writeErr, readErr, closeErr, waitErr), "%s", stderr.String())

	var reply stdioReply
	require.NoError(t, json.Unmarshal(line, &reply), "%s", line)
	require.Equal(t, "1", string(reply.ID))
	require.Nil(t, reply.Error, "%s", line)
	var result genmcpclient.ToolsCallCompleteResultResponse
	require.NoError(t, json.Unmarshal(reply.Result, &result), "%s", line)
	return result
}
