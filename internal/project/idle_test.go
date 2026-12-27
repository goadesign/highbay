// These tests exercise idle admission through the project HTTP handler and
// the terminal subscription's observations.
package project

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayserver "github.com/goadesign/highbay/gen/http/highbay/server"
	genprojectserver "github.com/goadesign/highbay/gen/http/project/server"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stopDecision stands in for the control plane's work in tests of the stop
// decisions: StopWhileIdle runs the case's decision, and a replacement finds
// no work to interrupt.
type stopDecision func(context.Context, func(controlplane.WorkGeneration) bool) (bool, controlplane.ProjectWork, error)

// TestIdleStopWaitsForAuthenticatedRequests admits an actual HTTP request
// during the first idle check and keeps the server until the handler has
// returned and the project has been quiet for the whole window.
func TestIdleStopWaitsForAuthenticatedRequests(t *testing.T) {
	state := testState(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		const window = time.Minute
		team := fixtureTeamDependencies(state)
		team.IdleWindow = window
		server, err := NewServer(state, stop, team)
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
		server.BindShutdownWork(stopDecision(func(ctx context.Context, decide func(controlplane.WorkGeneration) bool) (bool, controlplane.ProjectWork, error) {
			select {
			case <-probing:
			default:
				close(probing)
				select {
				case <-releaseProbe:
				case <-ctx.Done():
					return false, controlplane.NoProjectWork, ctx.Err()
				}
			}
			return decide(0), controlplane.NoProjectWork, nil
		}))
		go server.followAssignments(ctx, emptyIdleAssignments, nil)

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

// TestVisibleWorkspaceWaitDefersIdleStop keeps a real authenticated workspace
// wait open across the quiet window. An explicit stop can still end the wait.
func TestVisibleWorkspaceWaitDefersIdleStop(t *testing.T) {
	state := testState(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		const window = time.Minute
		team := fixtureTeamDependencies(state)
		team.IdleWindow = window
		server, err := NewServer(state, stop, team)
		require.NoError(t, err)
		server.team.observed.applyTerminals(hc.Snapshot{}, state.Record.ID)
		server.sessions["workspace-session"] = "user-test"
		server.BindShutdownWork(stopDecision(func(_ context.Context, decide func(controlplane.WorkGeneration) bool) (bool, controlplane.ProjectWork, error) {
			return decide(0), controlplane.NoProjectWork, nil
		}))
		go server.followAssignments(ctx, emptyIdleAssignments, nil)

		following, finished := make(chan struct{}), make(chan struct{})
		waitResponse := httptest.NewRecorder()
		handler := server.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, err := server.Authenticate(r); err != nil {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			close(following)
			<-ctx.Done()
			w.WriteHeader(http.StatusOK)
		}))
		waitRequest := httptest.NewRequest(http.MethodGet, state.Origin()+genhighbayserver.WaitForChangesHighbayPath()+"?since=current", nil)
		waitRequest.Header.Set("Authorization", "Bearer workspace-session")
		waitRequest.Header.Set("Sec-Fetch-Site", "same-origin")
		go func() {
			defer close(finished)
			handler.ServeHTTP(waitResponse, waitRequest)
		}()
		select {
		case <-following:
		case <-finished:
			t.Fatalf("workspace wait did not reach the authenticated handler (HTTP %d)", waitResponse.Code)
		}
		time.Sleep(window + idleWorkRecheck)
		synctest.Wait()
		require.NoError(t, ctx.Err(), "the visible workspace keeps Highbay open")

		stopRequest := httptest.NewRequest(http.MethodPost, state.Origin()+genprojectserver.StopProjectPath(), nil)
		stopRequest.Header.Set("Authorization", "Bearer "+server.management)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, stopRequest)
		require.Equal(t, http.StatusAccepted, response.Code, "%s", response.Body.String())
		<-finished
		assert.Equal(t, http.StatusOK, waitResponse.Code)
		assert.ErrorIs(t, ctx.Err(), context.Canceled)
	})
}

// TestIdleStopWaitsForManagedTerminals protects unknown observations and
// running managed agents while allowing idle shells and attached sessions.
func TestIdleStopWaitsForManagedTerminals(t *testing.T) {
	state := testState(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		const window = time.Minute
		team := fixtureTeamDependencies(state)
		team.IdleWindow = window
		server, err := NewServer(state, stop, team)
		require.NoError(t, err)
		server.BindShutdownWork(stopDecision(func(_ context.Context, decide func(controlplane.WorkGeneration) bool) (bool, controlplane.ProjectWork, error) {
			return decide(0), controlplane.NoProjectWork, nil
		}))
		go server.followAssignments(ctx, emptyIdleAssignments, nil)
		time.Sleep(window + idleWorkRecheck)
		synctest.Wait()
		require.NoError(t, ctx.Err(), "a disconnected terminal subscription keeps the server alive")

		managed := hc.Terminal{Address: "managed", State: hc.StateLive, Labels: map[string]string{labelManaged: "true"}}
		attached := hc.Terminal{Address: "attached", State: hc.StateLive}
		server.team.observed.applyTerminals(hc.Snapshot{Terminals: []hc.Terminal{managed, attached}}, state.Record.ID)
		time.Sleep(idleWorkRecheck)
		synctest.Wait()
		require.NoError(t, ctx.Err(), "a live managed terminal without a known foreground may be running an agent")

		server.team.observed.applyTerminals(hc.Event{
			Terminal: managed.Address, Change: hc.Lost{End: hc.CloseReason{Reason: "holder_lost"}},
		}, state.Record.ID)
		time.Sleep(idleWorkRecheck)
		synctest.Wait()
		require.NoError(t, ctx.Err(), "Core may still resume the managed program")

		managed.PID = 42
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

// TestIdleStopRequiresCurrentAssignmentPass proves that a busy or unreadable
// owner keeps the project running. Work that starts between the probe and
// commit requires another pass, even if it ends before the final check.
func TestIdleStopRequiresCurrentAssignmentPass(t *testing.T) {
	for _, tc := range []struct {
		name       string
		unbound    bool
		busy       bool
		readErr    error
		request    bool
		newWork    bool
		cancelRead bool
		wantRead   bool
		wantStop   bool
	}{
		{name: "shutdown owner not yet bound", unbound: true},
		{name: "verification still owns run", busy: true},
		{name: "assignments unavailable", readErr: errors.New("assignment read failed"), wantRead: true},
		{name: "request at probe time", request: true, wantRead: true},
		{name: "automatic verification starts and finishes during the pass", newWork: true, wantRead: true},
		{name: "shutdown during assignment read", cancelRead: true, wantRead: true},
		{name: "nothing owed", wantRead: true, wantStop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, _ := teamServer(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stopCalled := false
			server.stop = func() { stopCalled = true }
			const window = time.Minute
			now := time.Now()
			server.now = func() time.Time { return now }
			server.idle.lastRequest = now.Add(-window)
			server.team.observed.applyTerminals(hc.Snapshot{}, server.state.Record.ID)
			probed := false
			var generation controlplane.WorkGeneration
			if !tc.unbound {
				server.BindShutdownWork(stopDecision(func(_ context.Context, decide func(controlplane.WorkGeneration) bool) (bool, controlplane.ProjectWork, error) {
					if tc.busy {
						return false, controlplane.RunningVerification, nil
					}
					stopped := decide(generation)
					probed = true
					return stopped, controlplane.NoProjectWork, nil
				}))
			}
			read := false
			stopped, _ := server.stopIfIdle(ctx, func(context.Context) (controlplane.TeamAssignments, error) {
				read = true
				assert.True(t, probed, "probe verification work before reading assignments")
				if tc.request {
					activity := &requestActivity{}
					request := context.WithValue(t.Context(), requestActivityKey{}, activity)
					server.mu.Lock()
					admitted := server.admitRequestLocked(request)
					server.mu.Unlock()
					require.True(t, admitted)
					server.finishRequest(activity)
					now = now.Add(window)
				}
				if tc.cancelRead {
					cancel()
				}
				if tc.newWork {
					// The report checker admits work after the probe and its
					// automatic verification releases the run lock before commit.
					generation++
				}
				return controlplane.TeamAssignments{}, tc.readErr
			}, window)
			assert.Equal(t, tc.wantRead, read)
			assert.Equal(t, tc.wantStop, stopped)
			assert.Equal(t, tc.wantStop, stopCalled)
			if tc.newWork {
				stopped, _ = server.stopIfIdle(ctx, emptyIdleAssignments, window)
				assert.True(t, stopped, "a fresh pass after the completed work allows idle stop")
				assert.True(t, stopCalled)
			}
		})
	}
}

// TestIdleStopWaitsForAnOwedRepairStart checks that a run that finishes after
// the assignment read forces another pass. That pass can start the Builder,
// and shutdown waits for the terminal stream to show the new session.
func TestIdleStopWaitsForAnOwedRepairStart(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	require.NoError(t, server.RegisterBuildRoles(t.Context(), controlplane.SliceBuilders{
		Builders:         []controlplane.BuilderWorkerSlot{{Slot: 1, Folder: t.TempDir(), ServiceKey: "catalog"}},
		TestWriterFolder: t.TempDir(),
	}))
	handle := teamName("builder-1", record.ID)
	fakes.core.add(hc.Terminal{
		Address: "ended-builder", State: hc.StateFinished,
		Labels: map[string]string{labelProject: record.ID, labelRole: "builder", "chorus.handle": handle, labelManaged: "true"},
	})
	observeCore(t, server, fakes)
	const window = time.Minute
	server.idle.lastRequest = server.now().Add(-window)
	stopCalled := false
	server.stop = func() { stopCalled = true }
	verificationDone := false
	var generation controlplane.WorkGeneration
	server.BindShutdownWork(stopDecision(func(_ context.Context, decide func(controlplane.WorkGeneration) bool) (bool, controlplane.ProjectWork, error) {
		return decide(generation), controlplane.NoProjectWork, nil
	}))
	reads := 0
	read := func(context.Context) (controlplane.TeamAssignments, error) {
		if !verificationDone {
			// The first read saw no run. A saved report then started
			// verification, which failed before the idle decision.
			verificationDone = true
			generation++
			return controlplane.TeamAssignments{}, nil
		}
		reads++
		if reads == 2 {
			return controlplane.TeamAssignments{}, errors.New("assignment recheck failed")
		}
		return controlplane.TeamAssignments{
			Target: &genhighbay.BuildTarget{ID: "target"}, TargetReady: true,
			WorkerHasWork: map[string]bool{handle: true},
			Unread: []controlplane.AssignmentGeneration{{
				Role: "builder", Handle: handle, Generation: "repair", Delivery: controlplane.AssignmentUnreadWork,
				NoticeKind: controlplane.NoticeVerificationRepair,
			}},
		}, nil
	}
	stopped, _ := server.stopIfIdle(t.Context(), read, window)
	assert.False(t, stopped, "work admitted after the read requires another pass")
	assert.Empty(t, fakes.core.runs)

	stopped, _ = server.stopIfIdle(t.Context(), read, window)
	assert.False(t, stopped, "a failed recheck leaves the repair start owed")
	assert.Empty(t, fakes.core.runs)

	fakes.core.callErr = errors.New("Core list failed")
	stopped, _ = server.stopIfIdle(t.Context(), read, window)
	assert.False(t, stopped, "a failed terminal lookup leaves the repair start owed")
	assert.Empty(t, fakes.core.runs)
	fakes.core.callErr = nil

	stopped, _ = server.stopIfIdle(t.Context(), read, window)
	assert.False(t, stopped, "an unlisted managed terminal keeps the server running")
	assert.False(t, stopCalled)
	require.Len(t, fakes.core.runs, 1, "the fresh assignment starts the repair before the idle decision")
	assert.Equal(t, handle, fakes.core.runs[0].Labels["chorus.handle"])

	started, found := fakes.core.record(fakes.core.runs[0].address)
	require.True(t, found)
	observeCore(t, server, fakes)
	stopped, _ = server.stopIfIdle(t.Context(), read, window)
	assert.False(t, stopped, "the listed worker is still running")

	started.State = hc.StateFinished
	fakes.core.add(started)
	observeCore(t, server, fakes)
	stopped, _ = server.stopIfIdle(t.Context(), emptyIdleAssignments, window)
	assert.True(t, stopped, "a finished worker and no work allow normal idle shutdown")
	assert.True(t, stopCalled)
}

// TestNewServerRequiresAnIdleWindow rejects an invalid timer configuration.
func TestNewServerRequiresAnIdleWindow(t *testing.T) {
	state := testState(t)
	team := fixtureTeamDependencies(state)
	team.IdleWindow = 0
	_, err := NewServer(state, func() {}, team)
	assert.ErrorContains(t, err, "positive idle window")
}

// emptyIdleAssignments reports that no worker needs a start during the test.
func emptyIdleAssignments(context.Context) (controlplane.TeamAssignments, error) {
	return controlplane.TeamAssignments{}, nil
}

// StopWhileIdle runs the case's decision.
func (decide stopDecision) StopWhileIdle(
	ctx context.Context, stop func(controlplane.WorkGeneration) bool,
) (bool, controlplane.ProjectWork, error) {
	return decide(ctx, stop)
}

// InterruptedWork reports no work.
func (stopDecision) InterruptedWork() controlplane.ProjectWork {
	return controlplane.NoProjectWork
}

// ReplaceWhileIdle lets the host decide.
func (stopDecision) ReplaceWhileIdle(replace func(controlplane.ModelState) bool) (bool, controlplane.ProjectWork) {
	return replace(controlplane.ModelState{}), controlplane.NoProjectWork
}
