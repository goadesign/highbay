// These tests prove the terminal read follows the agent currently in Herdr.
package project

import (
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReadAgentTerminalOutput follows a real project team through one live
// read and a stopped terminal. The stopped terminal retains a screen in the fake.
func TestReadAgentTerminalOutput(t *testing.T) {
	server, fakes := teamServer(t)
	buildTeam(t, server)
	ctx := userContext(server.state)
	_, err := server.StartAgents(ctx, nil)
	require.NoError(t, err)
	handle := terminalTestPayload(server.state, "builder").AgentHandle
	var address string
	fakes.core.mu.Lock()
	for _, terminal := range fakes.core.terminals {
		if terminal.Labels["chorus.handle"] == handle {
			address = terminal.Address
			break
		}
	}
	fakes.core.screens = map[string]string{
		address: "older\n\x1b[32mChecked @" + handle + "\x1b[0m\n⠋ ⠼\n/\n",
	}
	fakes.core.mu.Unlock()
	require.NotEmpty(t, address, "the selected builder has a managed terminal")

	reading, err := server.ReadAgentTerminalOutput(ctx, handle)
	require.NoError(t, err)
	line, ok := reading.AsOutput()
	require.True(t, ok)
	assert.Equal(t, "Checked Builder", line.Line)
	assert.Equal(t, []string{address}, fakes.core.screenReads)
	assert.Empty(t, fakes.core.attaches)

	fakes.core.mu.Lock()
	fakes.core.restartOnScreenRead = address
	fakes.core.mu.Unlock()
	reading, err = server.ReadAgentTerminalOutput(ctx, handle)
	require.NoError(t, err)
	reason, ok := reading.AsNoOutput()
	assert.True(t, ok)
	assert.Equal(t, genhighbay.AgentTerminalAbsence("assignment_changed"), reason)

	fakes.core.mu.Lock()
	fakes.core.screens[address] = "⠋\n"
	fakes.core.mu.Unlock()
	reading, err = server.ReadAgentTerminalOutput(ctx, handle)
	require.NoError(t, err)
	reason, ok = reading.AsNoOutput()
	require.True(t, ok)
	assert.Equal(t, genhighbay.AgentTerminalAbsence("no_printable_output"), reason)

	_, err = fakes.core.Kill(ctx, address)
	require.NoError(t, err)
	reading, err = server.ReadAgentTerminalOutput(ctx, handle)
	require.NoError(t, err)
	reason, ok = reading.AsNoOutput()
	require.True(t, ok)
	assert.Equal(t, genhighbay.AgentTerminalAbsence("stopped"), reason)
	assert.Equal(t, []string{address, address, address}, fakes.core.screenReads, "no retained screen was read")

	require.NoError(t, fakes.core.Remove(ctx, address))
	reading, err = server.ReadAgentTerminalOutput(ctx, handle)
	require.NoError(t, err)
	reason, ok = reading.AsNoOutput()
	require.True(t, ok)
	assert.Equal(t, genhighbay.AgentTerminalAbsence("no_terminal"), reason)

	fakes.core.mu.Lock()
	fakes.core.callErr = errTeamClosed
	fakes.core.mu.Unlock()
	_, err = server.ReadAgentTerminalOutput(ctx, handle)
	assert.Equal(t, "team_unavailable", errorName(err))
	assert.Equal(t, []string{address, address, address}, fakes.core.screenReads)
}

// TestReadAgentTerminalOutputFromAttachedArchitect keeps the attached
// terminal's project binding even when it has its own Chorus identity.
func TestReadAgentTerminalOutputFromAttachedArchitect(t *testing.T) {
	server, fakes := teamServer(t)
	ctx := userContext(server.state)
	handle, err := server.registerAgent("guide-123", agentRecord{
		Role: "guide", Folder: server.state.Record.Directory,
	})
	require.NoError(t, err)
	client, err := server.team.terminals.client(ctx, server.team.dependencies.DialTerminals)
	require.NoError(t, err)
	terminal, err := client.Run(ctx, hc.RunRequest{Labels: map[string]string{
		labelProject: server.state.Record.ID, labelRole: "guide", "chorus.handle": "independent-guide",
	}})
	require.NoError(t, err)
	fakes.core.mu.Lock()
	fakes.core.screens = map[string]string{terminal.Address: "Reply to @independent-guide"}
	fakes.core.mu.Unlock()

	reading, err := server.ReadAgentTerminalOutput(ctx, handle)
	require.NoError(t, err)
	line, ok := reading.AsOutput()
	require.True(t, ok)
	assert.Equal(t, "Reply to Architect", line.Line)
	assert.Equal(t, []string{terminal.Address}, fakes.core.screenReads)

	_, err = client.Run(ctx, hc.RunRequest{Labels: map[string]string{
		labelProject: server.state.Record.ID, labelRole: "guide", labelManaged: "true", "chorus.handle": handle,
	}})
	require.NoError(t, err)
	reading, err = server.ReadAgentTerminalOutput(ctx, handle)
	require.NoError(t, err)
	reason, ok := reading.AsNoOutput()
	require.True(t, ok)
	assert.Equal(t, genhighbay.AgentTerminalAbsence("several_terminals"), reason)
	assert.Equal(t, []string{terminal.Address}, fakes.core.screenReads, "neither competing terminal was read")
}

// TestVisibleTerminalLine keeps whole terminal text tokens and limits the
// selected line after rendering registered handles.
func TestVisibleTerminalLine(t *testing.T) {
	roles := []teamRole{{Role: "guide", Handle: "guide-123"}}
	for _, test := range []struct {
		name, screen, want string
	}{
		{
			name:   "whole handles",
			screen: "old\n\x1b]8;;https://example.test\x07guide-123 and guide-123-extra\x1b]8;;\x07\n\n\x1b[3m◐\x1b[0m",
			want:   "Architect and guide-123-extra",
		},
		{
			name:   "only known mentions lose their at-sign",
			screen: "Read (@guide-123), @guide-123-extra and @",
			want:   "Read (Architect), @guide-123-extra and @",
		},
		{
			name:   "width is counted in characters",
			screen: strings.Repeat("界", observedActivityLimit+10),
			want:   strings.Repeat("界", observedActivityLimit-1) + "…",
		},
		{
			name:   "nothing to display",
			screen: "\x1b[0m\n \t \n⣷\n|\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, visibleTerminalLine(test.screen, roles))
		})
	}
}
