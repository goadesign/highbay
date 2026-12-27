package project

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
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
	record, _ := server.currentTeam()
	keptLabels := roleLabels(record, teamRole{Role: role, Handle: handle})
	keptLabels[labelManaged] = "true"
	fakes.core.add(hc.Terminal{
		Address: "kept-repair", State: hc.StateLive, PID: 42, Labels: keptLabels,
		Foreground: &hc.Foreground{Argv: []string{"-zsh"}},
	})

	require.NoError(t, server.StartTestRepairWorker(t.Context(), handle, folder, genhighbay.RepairReasonKindFailedBaseline))
	require.Len(t, fakes.core.runs, 1)
	kept, found := fakes.core.record("kept-repair")
	require.True(t, found)
	assert.Empty(t, kept.Labels, "leave the recovered shell open without repair labels")
	assert.Empty(t, fakes.core.kills)
	assert.Empty(t, fakes.core.removes)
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

	terminals, err := fakes.core.List(t.Context(), hc.ListRequest{})
	require.NoError(t, err)
	server.team.observed.replaceTerminals(terminals)
	team, err := server.ReadTeam(t.Context())
	require.NoError(t, err)
	require.Len(t, team.Roles, 1)
	assert.Equal(t, handle, team.Roles[0].Handle)
	assert.Equal(t, role, team.Roles[0].Role)
	assert.True(t, team.Roles[0].HasTerminal)
	owner := userContext(state)
	open := &genhighbay.CreateTerminalTicketPayload{Role: role, AgentHandle: handle}
	firstTicket, err := server.CreateTerminalTicket(owner, open)
	require.NoError(t, err)
	assert.False(t, server.RepositoryWorkerNeedsResume(controlplane.CallerTestRepair, handle))
	_, err = fakes.core.Kill(t.Context(), "t1")
	require.NoError(t, err)
	terminals, err = fakes.core.List(t.Context(), hc.ListRequest{})
	require.NoError(t, err)
	server.team.observed.replaceTerminals(terminals)
	assert.True(t, server.RepositoryWorkerNeedsResume(controlplane.CallerTestRepair, handle))

	require.NoError(t, server.StopTestRepairWorker(t.Context(), handle))
	assert.NotContains(t, fakes.core.removes, "other-repair")
	assert.Len(t, fakes.core.removes, 1)
	_, err = server.Authenticate(request)
	assert.ErrorContains(t, err, "credential is no longer valid")
	loaded, err = Open(stateDir)
	require.NoError(t, err)
	assert.NotContains(t, loaded.Record.Agents, handle)
	message := teamMessage("#"+loaded.Record.Team, &genchorus.Message{
		Seq: 1, Sender: handle, Text: "The repaired baseline passes.",
	}, loaded.Record, registeredTeamRoles(loaded.Record.Agents))
	assert.Equal(t, role, message.SenderRole, "revoking the worker's credential preserves its message role")

	// A click from an older Project channel view and a socket holding A's
	// ticket must both fail after a replacement repair has registered.
	const replacement = "repair-fedcba9876543210fedcba98"
	newFolder := filepath.Join(stateDir, "cards", ".highbay-test-repair-fedcba9876543210fedcba9876543210")
	require.NoError(t, os.MkdirAll(newFolder, 0o700))
	require.NoError(t, server.StartTestRepairWorker(t.Context(), replacement, newFolder, genhighbay.RepairReasonKindFailedBaseline))
	_, err = server.CreateTerminalTicket(owner, open)
	assert.Equal(t, "terminal_unavailable", errorName(err))
	attach := &genhighbay.AttachRoleTerminalPayload{Role: role, Ticket: firstTicket.Ticket, Cols: 80, Rows: 24}
	err = server.AttachTerminal(owner, attach, newFakeViewer())
	assert.Equal(t, "terminal_unavailable", errorName(err))
	assert.Empty(t, fakes.core.attaches)

	second, err := server.CreateTerminalTicket(owner, &genhighbay.CreateTerminalTicketPayload{Role: role, AgentHandle: replacement})
	require.NoError(t, err)
	attach.Ticket = second.Ticket
	fakes.core.stream.events <- hc.TerminalClosed{Reason: hc.CloseReason{Reason: "exited"}}
	require.NoError(t, server.AttachTerminal(owner, attach, newFakeViewer()))
	require.Len(t, fakes.core.attaches, 1)
	assert.NotEqual(t, "other-repair", fakes.core.attaches[0].Terminal)
}
