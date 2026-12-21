// These tests drive the conditional shutdown through the project HTTP handler.
package project

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	genprojectserver "github.com/goadesign/highbay/gen/http/project/server"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSilentAgentTerminal checks when a live agent's lack of reports
// qualifies for the workspace notice and the upgrade prompt.
func TestSilentAgentTerminal(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	for _, test := range []struct {
		name   string
		age    time.Duration
		change func(*hc.Terminal)
		want   bool
	}{
		{name: "under the bound", age: teamSilentBound - time.Millisecond},
		{name: "at the bound", age: teamSilentBound, want: true},
		{name: "past the bound", age: teamSilentBound + time.Millisecond, want: true},
		{name: "reported and cleared", age: teamSilentBound, change: func(term *hc.Terminal) {
			term.Reported = true
		}},
		{name: "pending spawn", age: teamSilentBound, change: func(term *hc.Terminal) {
			term.Reason = "spawn_pending"
		}},
		{name: "foreground is a shell", age: teamSilentBound, change: func(term *hc.Terminal) {
			term.Foreground = &hc.Foreground{Argv: []string{"/bin/zsh"}}
		}},
		{name: "ended", age: teamSilentBound, change: func(term *hc.Terminal) {
			term.State = hc.StateFinished
		}},
		{name: "missing creation time", age: teamSilentBound, change: func(term *hc.Terminal) {
			term.CreatedMS = 0
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			term := hc.Terminal{
				State: hc.StateLive, CreatedMS: uint64(now.Add(-test.age).UnixMilli()),
				Foreground: &hc.Foreground{Argv: []string{"cursor-agent"}},
			}
			if test.change != nil {
				test.change(&term)
			}
			assert.Equal(t, test.want, SilentAgentTerminal(term, "/bin/zsh", now))
		})
	}
}

// TestUpgradeStopAdmission checks that ongoing work protects the answering
// server and an accepted stop closes admission even before the listener ends.
func TestUpgradeStopAdmission(t *testing.T) {
	for _, test := range []struct {
		name, cause string
		work        controlplane.ProjectWork
		status      *hc.Status
		unknown     bool
		otherBuild  bool
		concurrent  bool
	}{
		{name: "idle agent", status: &hc.Status{State: "idle"}},
		{name: "other build", otherBuild: true, cause: "build_changed"},
		{name: "owned verification", work: controlplane.RunningVerification, cause: "verification"},
		{name: "working agent", status: &hc.Status{State: "working"}, cause: "agent_active"},
		{name: "agent without status", cause: "agent_state_unknown"},
		{name: "disconnected core", unknown: true, cause: "agent_state_unknown"},
		{name: "new request during decision", concurrent: true, status: &hc.Status{State: "done"}, cause: "requests_active"},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := testState(t)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			server, err := NewServer(state, stop, fixtureTeamDependencies(state))
			require.NoError(t, err)
			if !test.unknown {
				server.team.observed.applyTerminals(hc.Snapshot{Terminals: []hc.Terminal{
					{Address: "managed", State: hc.StateLive,
						Labels:     map[string]string{labelProject: state.Record.ID, labelManaged: "true"},
						Foreground: &hc.Foreground{Argv: []string{"agent"}}, Reported: test.status != nil, Status: test.status},
					{Address: "attached", State: hc.StateLive,
						Labels: map[string]string{labelProject: state.Record.ID}},
				}}, state.Record.ID)
			}
			busy := make(chan struct{})
			release := make(chan struct{})
			ready := make(chan struct{})
			concurrentStarted := false
			server.BindStatusReader(func(context.Context) (*genproject.ProjectStatus, error) {
				close(busy)
				<-release
				return nil, &genproject.TeamUnavailable{Name: "team_unavailable", Cause: "project_state"}
			})
			handler := server.Handler(http.NotFoundHandler())
			request := func(method, path, body string) *http.Request {
				req := httptest.NewRequest(method, state.Origin()+path, strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+server.management)
				req.Header.Set("Content-Type", "application/json")
				return req
			}
			server.BindShutdownWork(stopDecision(func(_ context.Context, decide func() bool) (bool, controlplane.ProjectWork, error) {
				if test.work != controlplane.NoProjectWork {
					return false, test.work, nil
				}
				if test.concurrent {
					concurrentStarted = true
					go func() {
						defer close(ready)
						handler.ServeHTTP(httptest.NewRecorder(), request(http.MethodGet, genprojectserver.StatusProjectPath(), ""))
					}()
					select {
					case <-busy:
					case <-ready:
						t.Error("the concurrent request did not reach the authenticated handler")
					}
				}
				return decide(), controlplane.NoProjectWork, nil
			}))
			build := server.build
			if test.otherBuild {
				build = strings.Repeat("0", 64)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request(http.MethodPost, genprojectserver.StopForUpgradeProjectPath(), `{"build":"`+build+`"}`))
			if concurrentStarted {
				close(release)
				<-ready
			}
			if test.cause != "" {
				assert.Equal(t, http.StatusConflict, response.Code, "%s", response.Body.String())
				var refusal genprojectserver.StopForUpgradeUpgradeBlockedResponseBody
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &refusal))
				assert.Equal(t, test.cause, refusal.Cause)
				assert.NoError(t, ctx.Err())
				return
			}
			assert.Equal(t, http.StatusAccepted, response.Code, "%s", response.Body.String())
			assert.ErrorIs(t, ctx.Err(), context.Canceled)
			refused := httptest.NewRecorder()
			handler.ServeHTTP(refused, request(http.MethodGet, genprojectserver.IdentityProjectPath(), ""))
			assert.Equal(t, http.StatusUnauthorized, refused.Code)
		})
	}
}
