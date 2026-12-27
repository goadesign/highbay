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

	"github.com/goadesign/chorus/chorus"
	genchorushttp "github.com/goadesign/chorus/gen/http/view/client"
	genwatchhttp "github.com/goadesign/chorus/gen/http/watch/client"
	genchorus "github.com/goadesign/chorus/gen/view"
	genwatch "github.com/goadesign/chorus/gen/watch"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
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
	mcpFrom := func(name string, arguments map[string]any, terminal, thread string, refused bool) string {
		meta := map[string]any{
			"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		}
		if thread != "" {
			meta["threadId"] = thread
		}
		body, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{
				"name":      name,
				"arguments": arguments,
				"_meta":     meta,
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
		if terminal != "" {
			request.Header.Set(chorus.TerminalHeader, terminal)
		}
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
		require.Equal(t, refused, rpc.Result.IsError, "%s: %s", name, message)
		return message
	}
	mcpCall := func(name string, arguments map[string]any) string {
		return mcpFrom(name, arguments, "", "", false)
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

	t.Run("confirmed Skeptic stop permits a new native listener", func(t *testing.T) {
		testSkepticWake(t, ctx, server, client, daemonAddr, mcpFrom)
	})
}

// wakeTerminalClient sends one Chorus request from a known fixture terminal.
// Chorus still checks the live Core process and that it owns the registration.
type wakeTerminalClient struct {
	address string
}

func (c wakeTerminalClient) Do(req *http.Request) (*http.Response, error) {
	req.Header.Set(chorus.TerminalHeader, c.address)
	return http.DefaultClient.Do(req)
}

// testSkepticWake opts the original managed Skeptic into native wake, stops
// its exact Core process, and checks that the next managed Skeptic can claim
// the next assignment and the person's reply on the same Chorus handle.
func testSkepticWake(
	t *testing.T, ctx context.Context, server *Server, client *hc.Client, daemonAddr string,
	mcpFrom func(string, map[string]any, string, string, bool) string,
) {
	t.Helper()
	record, roles := server.currentTeam()
	skeptic := server.skeptic(record, roles)
	channel := "#" + record.Team
	viewClient := genchorushttp.NewClient("http", daemonAddr, http.DefaultClient,
		goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	server.team.dependencies.ConnectChorus = func(context.Context) (TeamChorus, error) {
		return &genchorus.Client{ViewEndpoint: viewClient.View(), PostMessageEndpoint: viewClient.PostMessage()}, nil
	}
	server.team.dependencies.AgentCommand = func(*genhighbay.RoleAgentChoice, []string, string) ([]string, error) {
		return []string{"/bin/sleep", "115"}, nil
	}
	assignment := controlplane.TeamAssignments{SkepticHasWork: true}
	start := func() hc.Terminal {
		t.Helper()
		require.NoError(t, ensureSkepticForTest(server, ctx))
		terminals, err := client.List(ctx, hc.ListRequest{Labels: roleLabels(record, skeptic)})
		require.NoError(t, err)
		require.Len(t, terminals, 1)
		terminal := terminals[0]
		require.Equal(t, "true", terminal.Labels[labelAssignedChorusIdentity])
		require.Equal(t, "true", terminal.Labels[labelManaged])
		t.Cleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			saved, err := client.Get(cleanup, terminal.Address)
			if errors.Is(err, hc.ErrNotFound) {
				return
			}
			if assert.NoError(t, err) {
				assert.NoError(t, server.removeTerminal(cleanup, wakeCore{client}, saved))
			}
		})
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			live, err := client.Get(ctx, terminal.Address)
			if assert.NoError(c, err) {
				assert.Greater(c, live.PID, uint32(0))
				assert.NotNil(c, live.Foreground)
			}
		}, 8*time.Second, 100*time.Millisecond)
		return terminal
	}

	observe := func() {
		t.Helper()
		terminals, err := client.List(ctx, hc.ListRequest{Labels: map[string]string{labelProject: record.ID}})
		require.NoError(t, err)
		server.team.observed.applyTerminals(hc.Snapshot{Terminals: terminals}, record.ID)
		view, err := server.readChorus(ctx, "")
		require.NoError(t, err)
		server.team.observed.chorusRead(view, true)
	}
	joinArgs := map[string]any{
		"agent": skeptic.Handle, "swarm": record.Team, "channels": []string{channel},
		"role": "Skeptic", "model": "herdr-wake-test",
	}
	join := func(terminal hc.Terminal, thread string) {
		t.Helper()
		mcpFrom("join", joinArgs, terminal.Address, thread, false)
		observe()
		state := roleOf(t, server, "skeptic")
		require.Equal(t, genhighbay.RoleAvailability("running"), state.Availability)
		require.NotNil(t, state.ReviewDelivery)
		require.Equal(t, genhighbay.ReviewDelivery("subscribed"), *state.ReviewDelivery)
	}
	claim := func(terminal hc.Terminal, thread string) bool {
		t.Helper()
		watch := genwatchhttp.NewClient("http", daemonAddr, wakeTerminalClient{address: terminal.Address},
			goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
		result, err := watch.ClaimWake()(ctx, &genwatch.ClaimWakePayload{
			Agent: skeptic.Handle, ThreadID: thread, From: &channel, WaitSec: 2,
		})
		require.NoError(t, err)
		return result.(*genwatch.ClaimWakeResult).Granted
	}
	read := func(terminal hc.Terminal, thread string) string {
		return mcpFrom("read", map[string]any{"agent": skeptic.Handle, "from": channel}, terminal.Address, thread, false)
	}

	const earlierThread = "886c0488-882f-4563-b02e-7284be81d338"
	original := start()
	join(original, earlierThread)
	require.False(t, claim(original, earlierThread), "the earlier reviewer was idle with native wake armed")
	question, err := server.AskPersonQuestion(ctx, "skeptic", skeptic.Handle, "Which interval should the review use?", "", projectSubject())
	require.NoError(t, err)
	require.NoError(t, server.removeTerminal(ctx, wakeCore{client}, original))
	observe()
	require.Equal(t, genhighbay.RoleAvailability("stopped"), roleOf(t, server, "skeptic").Availability)

	const currentThread = "f184484d-4b1b-4ced-9c52-908fdc9e1e0c"
	replacement := start()
	require.NotEqual(t, original.Address, replacement.Address)
	join(replacement, currentThread)
	require.False(t, claim(replacement, currentThread), "the replacement was idle after joining")

	assignment.Unread = []controlplane.AssignmentGeneration{{
		Role: "skeptic", Handle: skeptic.Handle, Generation: "next-review", Delivery: controlplane.AssignmentUnreadWork,
	}}
	server.notifyAssignments(ctx, assignment, server.team.observed.skepticQueueRevision())
	require.True(t, claim(replacement, currentThread))
	require.Contains(t, read(replacement, currentThread), "Call get_skeptic_assignment")
	require.False(t, claim(replacement, currentThread), "the reviewer is idle after reading the assignment notice")

	const answer = "Use seven calendar days."
	_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To: "team", Text: answer, ReplyTo: &question.Message.Seq,
	}, nil)
	require.NoError(t, err)
	require.True(t, claim(replacement, currentThread))
	require.Contains(t, read(replacement, currentThread), answer)
	answers, err := server.TakePersonAnswers(ctx, skeptic.Handle)
	require.NoError(t, err)
	require.Len(t, answers, 1)
	require.Equal(t, question.QuestionID, answers[0].QuestionID)
	require.Equal(t, answer, answers[0].Answer)
	again, err := server.TakePersonAnswers(ctx, skeptic.Handle)
	require.NoError(t, err)
	require.Empty(t, again)

	// A different thread joins after Highbay starts the next terminal, but
	// before that terminal can join. Chorus keeps the first claimant.
	require.NoError(t, server.removeTerminal(ctx, wakeCore{client}, replacement))
	observe()
	candidate := start()
	const claimant = "0270d325-755a-44c3-89e8-92e3ffc93883"
	mcpFrom("join", joinArgs, "", claimant, false)
	require.False(t, claim(hc.Terminal{}, claimant))
	before, err := server.readChorus(ctx, "")
	require.NoError(t, err)
	firstOwner := reviewerAgent(before, skeptic.Handle)
	require.NotNil(t, firstOwner)
	require.NotNil(t, firstOwner.RegistrationID)
	const refusedThread = "d1111337-819e-47e6-85ca-f0617d1bb9ac"
	require.Contains(t, mcpFrom("join", joinArgs, candidate.Address, refusedThread, true), "different thread or terminal")
	observe()
	after, err := server.readChorus(ctx, "")
	require.NoError(t, err)
	owner := reviewerAgent(after, skeptic.Handle)
	require.NotNil(t, owner)
	require.Equal(t, firstOwner.RegistrationID, owner.RegistrationID)
	state := roleOf(t, server, "skeptic")
	require.Equal(t, genhighbay.RoleAvailability("running"), state.Availability)
	require.NotNil(t, state.ReviewDelivery)
	// The refused terminal never received chorus.process-start, so it is not
	// subscribed; while the fresh process stays in its first turn, delivery
	// remains joining until the turn finishes without a claim.
	require.Equal(t, genhighbay.ReviewDelivery("joining"), *state.ReviewDelivery)
	require.False(t, claim(hc.Terminal{}, claimant), "the original claimant can still use its registration")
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
