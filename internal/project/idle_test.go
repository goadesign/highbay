// These tests exercise idle admission through the project HTTP handler and
// the terminal subscription's observations.
package project

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	genprojectserver "github.com/goadesign/highbay/gen/http/project/server"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestIdleStopWaitsForAuthenticatedRequests admits an actual HTTP request
// during the first idle check and keeps the server until the handler has
// returned and the project has been quiet for the whole window.
func TestIdleStopWaitsForAuthenticatedRequests(t *testing.T) {
	state := testState(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		server, err := NewServer(state, stop, fixtureTeamDependencies(state))
		require.NoError(t, err)
		server.team.observed.applyTerminals(hc.Snapshot{}, state.Record.ID)

		releaseRequest := make(chan struct{})
		handling := make(chan struct{})
		server.BindStatusReader(func(context.Context) (*genproject.ProjectStatus, error) {
			close(handling)
			select {
			case <-releaseRequest:
			case <-ctx.Done():
			}
			return nil, &genproject.TeamUnavailable{Name: "team_unavailable", Cause: "project_state"}
		})
		handler := server.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		probing, releaseProbe := make(chan struct{}), make(chan struct{})
		const window = time.Minute
		go server.StopWhenIdle(ctx, window, func(ctx context.Context, decide func() bool) (bool, error) {
			select {
			case <-probing:
			default:
				close(probing)
				select {
				case <-releaseProbe:
				case <-ctx.Done():
					return false, ctx.Err()
				}
			}
			return decide(), nil
		})

		// Admit the request while the first idle check is reading its work owners.
		time.Sleep(window)
		<-probing
		request := httptest.NewRequest(http.MethodGet, state.Origin()+genprojectserver.StatusProjectPath(), nil)
		request.Header.Set("Authorization", "Bearer "+server.management)
		response := httptest.NewRecorder()
		go handler.ServeHTTP(response, request)
		<-handling
		close(releaseProbe)
		time.Sleep(2 * window)
		require.NoError(t, ctx.Err(), "an authenticated handler in progress keeps the server alive")

		// The request's completion starts the next quiet period. Loading the
		// public shell or sending a rejected credential must not extend it.
		close(releaseRequest)
		synctest.Wait()
		time.Sleep(window - time.Second)
		require.NoError(t, ctx.Err(), "the full quiet window follows the last authenticated response")
		page := httptest.NewRequest(http.MethodGet, state.Origin()+"/views", nil)
		pageResponse := httptest.NewRecorder()
		handler.ServeHTTP(pageResponse, page)
		require.Equal(t, http.StatusOK, pageResponse.Code)
		rejected := httptest.NewRequest(http.MethodGet, request.URL.String(), nil)
		rejected.Header.Set("Authorization", "Bearer invalid")
		rejection := httptest.NewRecorder()
		handler.ServeHTTP(rejection, rejected)
		require.Equal(t, http.StatusUnauthorized, rejection.Code)
		time.Sleep(time.Second + idleWorkRecheck)
		synctest.Wait()
		assert.ErrorIs(t, ctx.Err(), context.Canceled, "unauthenticated traffic does not keep the project running")
	})
}

// TestIdleStopWaitsForManagedTerminals protects unknown observations and
// running managed agents while allowing idle shells and attached sessions.
func TestIdleStopWaitsForManagedTerminals(t *testing.T) {
	state := testState(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		server, err := NewServer(state, stop, fixtureTeamDependencies(state))
		require.NoError(t, err)
		const window = time.Minute
		go server.StopWhenIdle(ctx, window, func(_ context.Context, decide func() bool) (bool, error) {
			return decide(), nil
		})
		time.Sleep(window + idleWorkRecheck)
		synctest.Wait()
		require.NoError(t, ctx.Err(), "a disconnected terminal subscription keeps the server alive")

		managed := hc.Terminal{Address: "managed", State: hc.StateLive, Labels: map[string]string{labelManaged: "true"}}
		attached := hc.Terminal{Address: "attached", State: hc.StateLive}
		server.team.observed.applyTerminals(hc.Snapshot{Terminals: []hc.Terminal{managed, attached}}, state.Record.ID)
		time.Sleep(idleWorkRecheck)
		synctest.Wait()
		require.NoError(t, ctx.Err(), "a live managed terminal without a known foreground may be running an agent")

		managed.Foreground = &hc.Foreground{Argv: []string{"/bin/zsh"}}
		server.team.observed.applyTerminals(hc.Snapshot{Terminals: []hc.Terminal{managed, attached}}, state.Record.ID)
		server.team.Lock()
		time.Sleep(idleWorkRecheck)
		synctest.Wait()
		assert.NoError(t, ctx.Err(), "an in-progress team operation keeps the server running")
		server.team.Unlock()

		time.Sleep(idleWorkRecheck)
		synctest.Wait()
		assert.ErrorIs(t, ctx.Err(), context.Canceled, "an idle shell and a user-attached terminal allow idle stop")
	})
}
