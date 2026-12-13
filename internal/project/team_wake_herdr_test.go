//go:build herdr

// This test exercises Highbay's managed terminal startup against an isolated
// real Herdr core and a real Chorus daemon. The managed Architect runs its
// own Chorus watcher in its terminal: each posted mention makes the watcher
// exit with a signal, and the agent script rearms it at once. No prompt is
// typed into the terminal; the watcher is the wake path.
package project

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wakeCore adapts the project's real core client to TeamTerminals: the
// core's attach stream already satisfies TerminalStream, so only the
// Attach return type needs widening to the interface.
type wakeCore struct {
	*hc.Client
}

// Attach returns the core's stream through the project interface.
func (c wakeCore) Attach(ctx context.Context, request hc.AttachRequest) (TerminalStream, error) {
	return c.Client.Attach(ctx, request)
}

// TestHCWake runs two addressed messages through the same idle managed
// Architect by watcher alone: the terminal's watcher signals each one and
// the agent script rearms it immediately, in the order every agent follows
// (signal, read, restart the watch at once, then act).
func TestHCWake(t *testing.T) {
	if testing.Short() {
		t.Skip("real isolated Herdr wake")
	}
	program, err := exec.LookPath("hc")
	if err != nil {
		home, homeErr := os.UserHomeDir()
		require.NoError(t, homeErr)
		program = filepath.Join(home, ".local", "bin", "hc")
		if _, err := os.Stat(program); err != nil {
			t.Skip("Herdr hc executable unavailable")
		}
	}
	chorusBin, err := exec.LookPath("chorus")
	if err != nil {
		home, homeErr := os.UserHomeDir()
		require.NoError(t, homeErr)
		chorusBin = filepath.Join(home, ".local", "bin", "chorus")
		if _, err := os.Stat(chorusBin); err != nil {
			t.Skip("Chorus executable unavailable")
		}
	}
	root := t.TempDir()
	t.Setenv("HC_SOCKET", filepath.Join(root, "s"))
	t.Setenv("HC_SESSION", fmt.Sprintf("wake-%d", time.Now().UnixNano()))
	t.Setenv("HC_TERMINAL_ID", "")
	t.Setenv("HC_SETTLE_MS", "0")
	t.Setenv("HC_QUIET_MS", "100")
	for _, key := range []string{"XDG_RUNTIME_DIR", "XDG_STATE_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(key, root)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, program, "server", "start").CombinedOutput()
	require.NoError(t, err, "%s", out)
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		out, err := exec.CommandContext(cleanup, program, "server", "stop").CombinedOutput()
		assert.NoError(t, err, "%s", out)
	})
	client, err := hc.Dial(ctx, hc.ExecConnector(program, nil))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, client.Close()) })

	server, _ := teamServer(t)
	record, roles := server.currentTeam()
	role := server.guide(record, roles)

	// An isolated Chorus daemon on a free loopback port and a scratch Redis
	// database, so the run never touches the developer's swarm state.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	daemonAddr := listener.Addr().String()
	require.NoError(t, listener.Close())
	daemonCtx, stopDaemon := context.WithCancel(ctx)
	daemon := exec.CommandContext(daemonCtx, chorusBin, "serve",
		"-addr", daemonAddr, "-redis-db", fmt.Sprint(1+time.Now().UnixNano()%14))
	daemon.Env = append(os.Environ(), "HOME="+root)
	daemon.Stdout = os.Stderr
	daemon.Stderr = os.Stderr
	require.NoError(t, daemon.Start())
	t.Cleanup(func() {
		stopDaemon()
		_ = daemon.Wait()
	})
	ready := false
	for range 40 {
		if exec.CommandContext(ctx, chorusBin, "status", "-addr", daemonAddr, "-json").
			Run() == nil {
			ready = true
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !ready {
		t.Skip("isolated Chorus daemon unavailable")
	}

	// Join and send exist only as MCP tools (the generated HTTP client has
	// no join, and its post refuses an agent-kind sender), so the fixture
	// speaks MCP directly.
	mcpCall := func(name string, arguments map[string]any) {
		body, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{
				"name":      name,
				"arguments": arguments,
				"_meta": map[string]any{
					"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
					"io.modelcontextprotocol/clientCapabilities": map[string]any{},
				},
			},
		})
		require.NoError(t, err)
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+daemonAddr+"/mcp", bytes.NewReader(body))
		require.NoError(t, err)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Accept", "application/json, text/event-stream")
		request.Header.Set("Mcp-Protocol-Version", "2026-07-28")
		request.Header.Set("Mcp-Method", "tools/call")
		request.Header.Set("Mcp-Name", name)
		response, err := http.DefaultClient.Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		require.Equal(t, http.StatusOK, response.StatusCode)
		var rpc struct {
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		require.NoError(t, json.NewDecoder(response.Body).Decode(&rpc))
		require.Nil(t, rpc.Error, "%s failed: %+v", name, rpc.Error)
	}
	join := func(agent, title string) {
		mcpCall("join", map[string]any{
			"agent": agent, "swarm": record.Team, "channels": []string{"#" + record.Team},
			"model": "herdr-wake-test", "role": title,
		})
	}
	join(role.Handle, "Architect")
	poster := teamName("poster", record.ID)
	join(poster, "Tester")

	signals := filepath.Join(root, "signals.log")
	// The stand-in agent keeps exactly one watcher running. Each signal is
	// recorded, then the watch restarts at once before anything else runs.
	const watchLoop = `stty -echo
while true; do
	out=$("$1" watch -agent "$3" -addr "$2" -wait 24h 2>&1)
	printf '%s\n' "$out" >> "$4"
	case "$out" in
	*"Call read"*) echo rearmed >> "$4" ;;
	esac
done`
	server.team.dependencies.AgentCommand = func(*genhighbay.RoleAgentChoice, []string, string) ([]string, error) {
		return []string{"/bin/sh", "-c", watchLoop, "wake-fixture", chorusBin, daemonAddr, role.Handle, signals}, nil
	}
	server.team.dependencies.DialTerminals = func(context.Context) (TeamTerminals, error) {
		return wakeCore{client}, nil
	}
	t.Cleanup(func() { assert.NoError(t, server.Close()) })
	require.NoError(t, server.StartRole(userContext(server.state), &genhighbay.StartTeamRolePayload{Role: "guide"}))
	terminals, err := client.List(ctx, hc.ListRequest{Labels: map[string]string{"chorus.swarm": record.Team, "chorus.handle": role.Handle}})
	require.NoError(t, err)
	require.Len(t, terminals, 1)
	terminal := terminals[0]
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		got, err := client.Get(cleanup, terminal.Address)
		if assert.NoError(t, err) && got.State == hc.StateLive {
			_, err = client.Kill(cleanup, terminal.Address)
			assert.NoError(t, err)
		}
		assert.NoError(t, client.Remove(cleanup, terminal.Address))
	})
	assert.Equal(t, uint16(100), terminal.Cols)
	assert.Equal(t, uint16(32), terminal.Rows)

	post := func(text string) {
		mcpCall("send", map[string]any{
			"agent": poster, "to": "#" + record.Team, "text": "@" + role.Handle + " " + text,
		})
	}
	awaitRearmed := func(count int) {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			output, err := os.ReadFile(signals)
			if assert.NoError(c, err) {
				assert.Contains(c, string(output), "Call read")
				assert.GreaterOrEqual(c, strings.Count(string(output), "rearmed"), count)
			}
		}, 40*time.Second, 25*time.Millisecond)
	}

	post("first")
	awaitRearmed(1)
	post("second")
	awaitRearmed(2)

	result, err := client.Get(ctx, terminal.Address)
	require.NoError(t, err)
	assert.Equal(t, terminal.Address, result.Address)
	assert.Equal(t, hc.StateLive, result.State, "the managed Architect stays live on watcher wake-ups alone")
}
