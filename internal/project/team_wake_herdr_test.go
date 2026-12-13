//go:build herdr

// This test exercises Highbay's managed terminal startup and the pinned
// Chorus driver's guarded wake against an isolated real Herdr core.
package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/goadesign/chorus/chorus/hcdriver"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type (
	// wakeCore adapts the project's real core client to the Chorus driver.
	wakeCore struct {
		*hc.Client
		labels map[string]string
	}
	// wakeMailbox stands in for the registered agent's unread sequences.
	// Chorus owns the storage of those sequences.
	wakeMailbox struct {
		sequence atomic.Int32
		changed  chan struct{}
	}
)

// TestHCWake takes two messages through the same idle managed Architect.
// A shell stand-in runs in a real Core terminal through Chorus's two wake
// delays. Unit tests separately check the launch prompt.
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
	root := t.TempDir()
	t.Setenv("HC_SOCKET", filepath.Join(root, "s"))
	t.Setenv("HC_SESSION", fmt.Sprintf("wake-%d", time.Now().UnixNano()))
	t.Setenv("HC_TERMINAL_ID", "")
	t.Setenv("HC_SETTLE_MS", "0")
	t.Setenv("HC_QUIET_MS", "100")
	for _, key := range []string{"XDG_RUNTIME_DIR", "XDG_STATE_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(key, root)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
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
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	// The stand-in finishes its current turn and reads the next injected
	// turn. Only the Chorus driver can supply either line.
	const receive = `stty -echo
for output do
	printf '\033]7501;state=idle\033\\'
	IFS= read -r line || exit 1
	printf '\033]7501;state=working\033\\'
	printf '%s\n' "$line" > "$output"
done`
	server.team.dependencies.AgentCommand = func(*genhighbay.RoleAgentChoice, []string, string) ([]string, error) {
		return []string{"/bin/sh", "-c", receive, "wake-fixture", first, second}, nil
	}
	labels := map[string]string{"chorus.swarm": record.Team, "chorus.handle": role.Handle}
	core := wakeCore{Client: client, labels: labels}
	server.team.dependencies.DialTerminals = func(context.Context) (TeamTerminals, error) {
		return core, nil
	}
	t.Cleanup(func() { assert.NoError(t, server.Close()) })
	require.NoError(t, server.StartRole(userContext(server.state), &genhighbay.StartTeamRolePayload{Role: "guide"}))
	terminals, err := client.List(ctx, hc.ListRequest{Labels: labels})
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

	mail := &wakeMailbox{changed: make(chan struct{}, 1)}
	mail.sequence.Store(1)
	bindings := hcdriver.NewBindings(core, "/bin/zsh", func(pid int) bool {
		err := syscall.Kill(pid, 0)
		return err == nil || errors.Is(err, syscall.EPERM)
	}, func(pid int) string {
		start, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "lstart=").Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(start))
	})
	// Bind the launched role before delivering messages so wake uses its verified process.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.NoError(c, bindings.Bind(ctx, terminal.Address, record.Team, role.Handle))
	}, 5*time.Second, 25*time.Millisecond)
	ownsTerminal, err := bindings.ManagedTerminalCheck()(ctx, record.Team, role.Handle)
	require.NoError(t, err)
	require.True(t, ownsTerminal, "the assigned Architect must have a verified live process")
	driverCtx, stopDriver := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		hcdriver.Run(driverCtx, core, mail, bindings, time.Minute)
	}()
	defer func() {
		stopDriver()
		<-done
	}()
	awaitWake(t, first, role.Handle)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		got, err := client.Get(ctx, terminal.Address)
		if assert.NoError(c, err) && assert.NotNil(c, got.Status) {
			assert.GreaterOrEqual(c, got.Turn, uint64(1))
			assert.Equal(c, "idle", got.Status.State)
		}
	}, 5*time.Second, 25*time.Millisecond)
	require.NoFileExists(t, second, "the first unread sequence must not wake another turn")
	mail.sequence.Store(2)
	mail.changed <- struct{}{}
	awaitWake(t, second, role.Handle)
	result, err := client.Get(ctx, terminal.Address)
	require.NoError(t, err)
	assert.Equal(t, terminal.Address, result.Address)
	assert.GreaterOrEqual(t, result.Turn, uint64(1))
}

// Subscribe forwards terminal facts on changes affecting a turn or its owner.
func (c wakeCore) Subscribe(ctx context.Context, emit func(hcdriver.Update)) error {
	return c.SubscribeEvents(ctx, c.labels, func(update hc.StreamUpdate) {
		switch update := update.(type) {
		case hc.Snapshot:
			c.emitSnapshot(update.Terminals, emit)
		case hc.Missed:
			c.emitSnapshot(update.Terminals, emit)
		case hc.Event:
			term, err := c.Get(ctx, update.Terminal)
			if err == nil {
				emit(hcdriver.Update{Terminals: []hcdriver.Terminal{wakeTerminal(term)}})
			}
		}
	})
}

// Send uses the core's status guard even when the observation is stale.
func (c wakeCore) Send(ctx context.Context, address, status, text string) error {
	_, err := c.Client.Send(ctx, hc.SendRequest{Terminal: address, If: status, Text: text})
	if errors.Is(err, hc.ErrStatusMismatch) {
		return hcdriver.ErrStatusChanged
	}
	return err
}

// Terminal reads the terminal and its current labels for Chorus bindings.
func (c wakeCore) Terminal(ctx context.Context, address string) (hcdriver.Terminal, bool, error) {
	term, err := c.Get(ctx, address)
	if errors.Is(err, hc.ErrNotFound) {
		return hcdriver.Terminal{}, false, nil
	}
	return wakeTerminal(term), err == nil, err
}

// Terminals lists the real core's terminals when Chorus checks binding ownership.
func (c wakeCore) Terminals(ctx context.Context, includeFinished bool) ([]hcdriver.Terminal, error) {
	terms, err := c.List(ctx, hc.ListRequest{All: includeFinished})
	if err != nil {
		return nil, err
	}
	result := make([]hcdriver.Terminal, len(terms))
	for i, term := range terms {
		result[i] = wakeTerminal(term)
	}
	return result, nil
}

// SetLabels sends binding changes to the real core.
func (c wakeCore) SetLabels(ctx context.Context, address string, labels map[string]string) error {
	_, err := c.Label(ctx, address, labels)
	return err
}

// Attach returns the core's stream through the project interface.
func (c wakeCore) Attach(ctx context.Context, request hc.AttachRequest) (TerminalStream, error) {
	stream, err := c.Client.Attach(ctx, request)
	if err != nil {
		return nil, err
	}
	return stream, nil
}

// emitSnapshot supplies a fresh view after a new subscription or missed events.
func (c wakeCore) emitSnapshot(terminals []hc.Terminal, emit func(hcdriver.Update)) {
	update := hcdriver.Update{Snapshot: true}
	for _, term := range terminals {
		update.Terminals = append(update.Terminals, wakeTerminal(term))
	}
	emit(update)
}

// TouchAgent leaves fixture registration unchanged.
func (m *wakeMailbox) TouchAgent(context.Context, string, string) error { return nil }

// AgentWakePositions reports the current mention as unread. Advancing it
// simulates the agent reading the previous mention before a new one arrives.
func (m *wakeMailbox) AgentWakePositions(
	context.Context, string, string,
) (map[string]hcdriver.WakePosition, error) {
	addressed := int(m.sequence.Load())
	return map[string]hcdriver.WakePosition{
		"#changes": {Read: addressed - 1, Addressed: addressed},
	}, nil
}

// WatchSwarm signals that the fixture's unread sequence advanced.
func (m *wakeMailbox) WatchSwarm(ctx context.Context, _ string, changed func()) error {
	for {
		select {
		case <-m.changed:
			changed()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// wakeTerminal maps the real core's state to the driver's observed facts.
func wakeTerminal(term hc.Terminal) hcdriver.Terminal {
	result := hcdriver.Terminal{
		Address: term.Address, State: term.State, Labels: term.Labels, Turn: term.Turn,
	}
	if term.PID != 0 {
		result.PID = new(int(term.PID))
	}
	if term.Foreground != nil {
		result.Foreground = &hcdriver.Foreground{Argv: term.Foreground.Argv}
	}
	if term.Status != nil {
		result.Status = &hcdriver.Status{State: term.Status.State}
	}
	return result
}

// awaitWake observes a received instruction without writing to the terminal.
func awaitWake(t *testing.T, path, handle string) {
	t.Helper()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		output, err := os.ReadFile(path)
		if assert.NoError(c, err) {
			assert.Contains(c, string(output), "for @"+handle)
			assert.Contains(c, string(output), "Call the Chorus read tool")
		}
	}, 40*time.Second, 25*time.Millisecond)
}
