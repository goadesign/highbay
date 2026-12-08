package project

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRepairWorkerBindsAndRevokesOneCredential proves that a launched client's
// working folder discovers its project and that finishing revokes only its role.
func TestRepairWorkerBindsAndRevokesOneCredential(t *testing.T) {
	server, fakes := teamServer(t)
	state := server.state
	stateDir, err := filepath.EvalSymlinks(state.Dir)
	require.NoError(t, err)
	folder := filepath.Join(stateDir, "cards", ".highbay-test-repair-0123456789abcdef0123456789abcdef", "service")
	require.NoError(t, os.MkdirAll(folder, 0o700))
	const handle = "repair-0123456789abcdef01234567"
	role := string(controlplane.CallerTestRepair)
	fakes.core.add(hc.Terminal{Address: "other-repair", State: hc.StateLive, Labels: map[string]string{
		labelProject: state.Record.ID, labelRole: role, labelManaged: "true", "chorus.handle": "repair-other",
	}, Foreground: &hc.Foreground{Argv: []string{"/bin/codex"}}})

	require.NoError(t, server.StartTestRepairWorker(t.Context(), handle, folder))
	require.Len(t, fakes.core.runs, 1)
	run := fakes.core.runs[0]
	assert.Equal(t, role, run.Labels[labelRole])
	assert.Equal(t, handle, run.Labels["chorus.handle"])
	assert.Equal(t, "codex", run.Labels[labelLaunchClient])
	assert.Equal(t, folder, run.Cwd)
	loaded, err := Discover(filepath.Dir(stateDir), folder)
	require.NoError(t, err)
	assert.Equal(t, stateDir, loaded.Dir)
	assert.Equal(t, agentRecord{Role: role, Folder: folder}, loaded.Record.Agents[handle])
	token, err := readCredential(state.AgentFile(handle))
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodGet, state.Origin()+"/mcp", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	principal, err := server.Authenticate(request)
	require.NoError(t, err)
	assert.Equal(t, handle, principal.CallerID)
	assert.Equal(t, controlplane.CallerTestRepair, principal.Kind)

	require.NoError(t, server.StopTestRepairWorker(t.Context(), handle))
	assert.NotContains(t, fakes.core.removes, "other-repair")
	assert.Len(t, fakes.core.removes, 1)
	_, err = server.Authenticate(request)
	assert.ErrorContains(t, err, "credential is no longer valid")
	loaded, err = Open(stateDir)
	require.NoError(t, err)
	assert.NotContains(t, loaded.Record.Agents, handle)
}
