// This file verifies pre-record repository classification admission for both
// CLI startup (`highbay`, `highbay --print-link`) and MCP `highbay stdio`.
package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/repoclass"
)

// TestStartAndStdioRejectNotGoWithoutCreatingState verifies that CLI start,
// --print-link, and stdio guide binding all reject a non-Go root (including a
// Hugo site with a nested Go app) without creating operator storage or any
// project.json record.
func TestStartAndStdioRejectNotGoWithoutCreatingState(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/site\n\ngo 1.24\n\nrequire github.com/google/docsy v0.15.0\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.toml"), []byte("title = 'Site'\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "go-app"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go-app", "go.mod"), []byte("module example.com/site/app\n\ngo 1.24\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go-app", "main.go"), []byte("package main\nimport \"net/http\"\nfunc main() { _ = http.ListenAndServe(\":8080\", nil) }\n"), 0o600))

	cfgRoot := t.TempDir()
	t.Chdir(dir)
	runtime := testProjectRuntime()
	runtime.preflight = func(bool) error { return nil }
	runtime.configRoot = func() (string, error) { return cfgRoot, nil }

	var out bytes.Buffer
	err := runtime.start(&out)
	require.ErrorIs(t, err, repoclass.ErrUnsupportedRepository)
	assert.Contains(t, err.Error(), "hugo")
	assert.Contains(t, err.Error(), "go-app")

	err = runtime.printLink(&out, &out)
	require.ErrorIs(t, err, repoclass.ErrUnsupportedRepository)
	assert.Contains(t, err.Error(), "go-app")

	_, _, err = bindStdioGuide(t.Context(), runtime, dir, "", "", attachingProgram, &out)
	require.ErrorIs(t, err, repoclass.ErrUnsupportedRepository)
	assert.Contains(t, err.Error(), "go-app")

	// No operator storage directory or project record was created.
	_, statErr := os.Stat(filepath.Join(cfgRoot, "highbay"))
	assert.ErrorIs(t, statErr, os.ErrNotExist)
}

// TestAdmitRefusesShadowingNonGoParentForNestedGoModule verifies that opening a
// nested Go backend beneath an ancestor folder holding a legacy non-Go project
// record refuses instead of silently reattaching to the non-Go parent.
func TestAdmitRefusesShadowingNonGoParentForNestedGoModule(t *testing.T) {
	parent := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(parent, "package.json"), []byte(`{"name":"web"}`), 0o600))
	backend := filepath.Join(parent, "backend")
	require.NoError(t, os.MkdirAll(backend, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(backend, "go.mod"), []byte("module example.com/backend\n\ngo 1.24\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(backend, "main.go"), []byte("package main\nimport \"net/http\"\nfunc main() { _ = http.ListenAndServe(\":8080\", nil) }\n"), 0o600))

	cfgRoot := t.TempDir()
	runtime := testProjectRuntime()
	runtime.configRoot = func() (string, error) { return cfgRoot, nil }

	// Seed a legacy saved project record at the non-Go parent.
	opRoot, err := runtime.operatorRoot(parent)
	require.NoError(t, err)
	parentState, err := project.Discover(opRoot, parent)
	require.NoError(t, err)
	lock, err := parentState.StartLock(t.Context())
	require.NoError(t, err)
	_, err = parentState.Initialize("uid:test")
	require.NoError(t, err)
	require.NoError(t, lock.Close())

	_, err = runtime.admitAndDiscover(t.Context(), backend)
	require.ErrorIs(t, err, repoclass.ErrUnsupportedRepository)
	assert.Contains(t, err.Error(), parentState.Record.Directory)
	assert.Contains(t, err.Error(), parentState.Dir)

	// An inspection failure on the parent record is returned rather than
	// silently disabling the shadowing check.
	fakeBin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(fakeBin, "git"), []byte("#!/bin/sh\nprintf 'unknown option: --no-lazy-fetch\\n' >&2\nexit 129\n"), 0o700))
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, err = runtime.admitAndDiscover(t.Context(), backend)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--no-lazy-fetch")
}

// TestAdmitAllowsNewAndExistingGoFolders verifies that empty folders and valid
// Go modules pass pre-record admission and resolve their project state.
func TestAdmitAllowsNewAndExistingGoFolders(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{name: "empty folder"},
		{
			name: "plain go backend",
			files: map[string]string{
				"go.mod":  "module example.com/svc\n\ngo 1.24\n",
				"main.go": "package main\nimport \"net/http\"\nfunc main() { _ = http.ListenAndServe(\":8080\", nil) }\n",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for rel, body := range tc.files {
				require.NoError(t, os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o600))
			}
			cfgRoot := t.TempDir()
			runtime := testProjectRuntime()
			runtime.configRoot = func() (string, error) { return cfgRoot, nil }

			state, err := runtime.admitAndDiscover(t.Context(), dir)
			require.NoError(t, err)
			require.NotNil(t, state)
		})
	}
}
