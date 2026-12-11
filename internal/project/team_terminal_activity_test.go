// These tests verify browser-facing terminal activity and known state times.
package project

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
)

// TestObservedStateTime checks that a new status word updates the time, a
// text-only update retains it, and a reconnect without time leaves it unknown.
func TestObservedStateTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var observed teamObservation
		guide := teamRole{Role: "guide", Handle: "guide-test"}
		began := time.Now().Add(-5 * time.Second).UTC()
		terminal := hc.Terminal{
			Address: "t1", State: hc.StateLive, PID: 10, Reported: true,
			Labels:   map[string]string{labelRole: guide.Role},
			Status:   &hc.Status{State: "working", Title: "\x1b[31mReading\torders\x1b[0m\nnow\x00"},
			StatusMS: uint64(began.UnixMilli()),
		}
		observed.applyTerminals(hc.Snapshot{Terminals: []hc.Terminal{terminal}}, "project")
		state := observed.roleState(time.Now(), guide, "")
		assert.Equal(t, new("Reading orders now"), state.ObservedActivity)
		assert.Equal(t, new(began.Format(time.RFC3339Nano)), state.StateSince)

		time.Sleep(time.Second)
		observed.applyTerminals(hc.Event{Terminal: terminal.Address, Change: hc.StatusChanged{
			Status: &hc.Status{State: "working", Title: "Drafting the proposal"}, Reported: true,
		}}, "project")
		state = observed.roleState(time.Now(), guide, "")
		assert.Equal(t, new("Drafting the proposal"), state.ObservedActivity)
		assert.Equal(t, new(began.Format(time.RFC3339Nano)), state.StateSince)

		time.Sleep(time.Second)
		received := time.Now().UTC()
		observed.applyTerminals(hc.Event{Terminal: terminal.Address, Change: hc.StatusChanged{
			Status: &hc.Status{State: "blocked", Kind: "permission", Title: "Awaiting permission"}, Reported: true,
		}}, "project")
		state = observed.roleState(time.Now(), guide, "")
		assert.Equal(t, "needs_you", state.State)
		assert.Nil(t, state.ObservedActivity)
		assert.Equal(t, new(received.Format(time.RFC3339Nano)), state.StateSince)

		terminal.StatusMS = 0
		observed.applyTerminals(hc.Missed{Terminals: []hc.Terminal{terminal}}, "project")
		assert.Nil(t, observed.roleState(time.Now(), guide, "").StateSince)
	})
}

// TestObservedTerminalActivity accepts one bounded text line from the working
// agent, or the name of a distinct foreground command from a managed launch.
func TestObservedTerminalActivity(t *testing.T) {
	for _, test := range []struct {
		name, title, message string
		foreground           string
		pid                  int32
		attached             bool
		want                 string
	}{
		{name: "long Unicode title", title: strings.Repeat("é", 300), want: strings.Repeat("é", 119) + "…"},
		{
			name:  "long sentence cuts on word boundary",
			title: "Reviewing the nine services and verifying contract compatibility across billing, orders, notifications, and reporting modules now",
			want:  "Reviewing the nine services and verifying contract compatibility across billing, orders, notifications, and reporting…",
		},
		{
			name:  "complete word ending right at limit is preserved",
			title: strings.Repeat("a", 115) + " done more",
			want:  strings.Repeat("a", 115) + "…",
		},
		{
			name:  "exact word boundary at cut rune keeps final word",
			title: strings.Repeat("a", 114) + " done more",
			want:  strings.Repeat("a", 114) + " done…",
		},
		{name: "message after empty title", title: "\x1b[31m\x1b[0m", message: "Preparing\nchecks", want: "Preparing checks"},
		{name: "running subprocess", foreground: "go", pid: 11, want: "Running go"},
		{name: "owner process", foreground: "node", pid: 10},
		{name: "coding agent", foreground: "codex", pid: 11},
		{name: "configured launcher", foreground: "my-codex", pid: 11},
		{name: "login shell", foreground: "custom-shell", pid: 11},
		{name: "known shell", foreground: "zsh", pid: 11},
		{name: "attached terminal", foreground: "go", pid: 11, attached: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			terminal := hc.Terminal{
				Argv: []string{"/bin/my-codex"}, PID: 10,
				Status: &hc.Status{Title: test.title, Msg: test.message},
				Foreground: &hc.Foreground{
					Name: test.foreground, PID: test.pid, Argv: []string{"--private-argument"}, Cwd: "/private/tmp",
				},
			}
			launched := &genhighbay.ManagedAgentLaunch{Client: "codex"}
			if test.attached {
				launched = nil
			}
			assert.Equal(t, test.want, terminalActivity(terminal, launched, "/bin/custom-shell"))
		})
	}
}
