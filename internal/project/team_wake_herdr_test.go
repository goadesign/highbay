//go:build herdr

// This test exercises Highbay's managed terminal startup against an isolated
// real Herdr core and a real Chorus daemon. The managed Architect runs its
// own Chorus watcher in its terminal: each posted mention makes the watcher
// exit with a signal. The test reads that message before allowing the script
// to rearm the watcher. No prompt is typed into the terminal.
package project

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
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
// the test reads each message before the next watch begins.
func TestHCWake(t *testing.T) {
	if testing.Short() {
		t.Skip("real isolated Herdr wake")
	}
	program := wakeExecutable(t, "hc")
	chorusBin := wakeExecutable(t, "chorus")
	redisBin := wakeExecutable(t, "redis-server")
	root := t.TempDir()
	t.Setenv("HC_SOCKET", filepath.Join(root, "s"))
	t.Setenv("HC_SESSION", fmt.Sprintf("wake-%d", time.Now().UnixNano()))
	t.Setenv("HC_TERMINAL_ID", "")
	t.Setenv("HC_SETTLE_MS", "0")
	t.Setenv("HC_QUIET_MS", "100")
	for _, key := range []string{"XDG_RUNTIME_DIR", "XDG_STATE_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(key, root)
	}
	// Stop Chorus before Redis during cleanup. One deadline bounds both.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 120*time.Second)
	t.Cleanup(cancel)
	out, err := exec.CommandContext(ctx, program, "server", "start").CombinedOutput()
	require.NoError(t, err, "%s", out)
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		out, err := exec.CommandContext(cleanup, program, "server", "stop").CombinedOutput()
		assert.NoError(t, err, "%s", out)
		assert.Eventually(t, func() bool {
			_, err := os.Stat(filepath.Join(root, "s"))
			return errors.Is(err, os.ErrNotExist)
		}, 5*time.Second, 25*time.Millisecond, "wait for the isolated Herdr socket to be removed")
	})
	client, err := hc.Dial(ctx, hc.ExecConnector(program, nil))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, client.Close()) })

	server, _ := teamServer(t)
	record, roles := server.currentTeam()
	role := server.guide(record, roles)

	// The private socket disables Chorus's loopback Redis auto-start and lets
	// the fixture keep the developer's HOME. Redis persists no swarm data.
	redisSocket := filepath.Join(root, "r")
	startWakeProcess(t, ctx, redisBin, "--port", "0", "--unixsocket", redisSocket,
		"--unixsocketperm", "700", "--save", "", "--appendonly", "no", "--dir", root)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		conn, err := net.DialTimeout("unix", redisSocket, 100*time.Millisecond)
		if assert.NoError(c, err) {
			assert.NoError(c, conn.Close())
		}
	}, 5*time.Second, 25*time.Millisecond, "wait for the private Redis socket")

	// The Chorus daemon leaves with this test, along with its backing Redis.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	daemonAddr := listener.Addr().String()
	require.NoError(t, listener.Close())
	startWakeProcess(t, ctx, chorusBin, "serve", "-addr", daemonAddr,
		"-redis-addr", redisSocket, "-redis-password=")
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		probe, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		out, err := exec.CommandContext(probe, chorusBin, "status", "-addr", daemonAddr, "-json").CombinedOutput()
		assert.NoError(c, err, "%s", out)
	}, 10*time.Second, 250*time.Millisecond, "wait for the isolated Chorus daemon")

	// Join and send exist only as MCP tools (the generated HTTP client has
	// no join, and its post refuses an agent-kind sender), so the fixture
	// speaks MCP directly.
	mcpCall := func(name string, arguments map[string]any) string {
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
			Result struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		require.NoError(t, json.NewDecoder(response.Body).Decode(&rpc))
		require.Nil(t, rpc.Error, "%s failed: %+v", name, rpc.Error)
		require.Len(t, rpc.Result.Content, 1, "%s result", name)
		message := rpc.Result.Content[0].Text
		require.False(t, rpc.Result.IsError, "%s failed: %s", name, message)
		return message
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
	// The pipe releases the next watch only after this test reads the message.
	// A fresh watch can signal an addressed message again while it is unread.
	rearmPath := filepath.Join(root, "rearm")
	require.NoError(t, syscall.Mkfifo(rearmPath, 0o600))
	rearm, err := os.OpenFile(rearmPath, os.O_RDWR, 0)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, rearm.Close()) })
	const watchLoop = `set -e
stty -echo
while true; do
	out=$("$1" watch "$3" -addr "$2" 2>&1) || { printf '%s\n' "$out" >> "$4"; exit 1; }
	printf '%s\n' "$out" >> "$4"
	case "$out" in
	*"Call read."*) IFS= read -r acknowledgment < "$5" ;;
	*) exit 1 ;;
	esac
done`
	server.team.dependencies.AgentCommand = func(*genhighbay.RoleAgentChoice, []string, string) ([]string, error) {
		return []string{
			"/bin/sh", "-c", watchLoop, "wake-fixture", chorusBin, daemonAddr, role.Handle, signals, rearmPath,
		}, nil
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
	readAfterWake := func(count int, message string) {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			output, err := os.ReadFile(signals)
			if assert.NoError(c, err) {
				assert.Equal(c, count, strings.Count(string(output), "Call read."), "%s", output)
			}
		}, 40*time.Second, 25*time.Millisecond, "wait for the signal for %q", message)
		unread := mcpCall("read", map[string]any{"agent": role.Handle, "from": "#" + record.Team})
		require.Contains(t, unread, "@"+role.Handle+" "+message)
		t.Logf("received the watcher signal and read %q", message)
		_, err := fmt.Fprintln(rearm, "read")
		require.NoError(t, err)
	}

	post("first addressed message")
	readAfterWake(1, "first addressed message")
	post("second addressed message")
	readAfterWake(2, "second addressed message")

	result, err := client.Get(ctx, terminal.Address)
	require.NoError(t, err)
	assert.Equal(t, terminal.Address, result.Address)
	assert.Equal(t, hc.StateLive, result.State, "the managed Architect stays live on watcher wake-ups alone")
}

// wakeExecutable finds a local prerequisite. The hosted job checks the tools
// before running and requires an explicit pass for TestHCWake.
func wakeExecutable(t *testing.T, name string) string {
	t.Helper()
	program, err := exec.LookPath(name)
	if err == nil {
		return program
	}
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	program, err = exec.LookPath(filepath.Join(home, ".local", "bin", name))
	if err != nil {
		t.Skipf("%s executable unavailable", name)
	}
	return program
}

// startWakeProcess starts a foreground service and reaps it during test cleanup.
// An unexpected exit is a test failure, with diagnostics from the child.
func startWakeProcess(t *testing.T, ctx context.Context, name string, args ...string) {
	t.Helper()
	ctx, stop := context.WithCancel(ctx)
	process := exec.CommandContext(ctx, name, args...)
	process.Stdout, process.Stderr = os.Stderr, os.Stderr
	process.Cancel = func() error { return process.Process.Signal(syscall.SIGTERM) }
	process.WaitDelay = 5 * time.Second
	t.Cleanup(func() {
		stop()
		if process.Process != nil {
			err := process.Wait()
			if !errors.Is(err, context.Canceled) {
				assert.NoError(t, err, "%s", name)
			}
		}
	})
	require.NoError(t, process.Start())
}
