// These tests cover a highbay command's request that the server become the
// build its installed path holds, with the update's stand-ins for the
// binding and the replacement.
package project

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/selfexe"
)

// TestReplaceBuild checks that the server becomes the installed build only
// for the build the caller observed and the build the caller runs, with the
// update's work checks and the start lock the caller waits for, and never
// sets anything up.
func TestReplaceBuild(t *testing.T) {
	next := strings.Repeat("1", 64)
	// replace asks server, as the highbay command, to become next.
	replace := func(t *testing.T, updates *fakeUpdates, running func(*Server) string) (*Server, error) {
		t.Helper()
		server, _ := teamServer(t)
		updates.bind(server, "v0.5.0")
		if updates.teamBusy {
			server.team.Lock()
			defer server.team.Unlock()
		}
		if updates.startHeld {
			// Another highbay command is opening the project.
			opening, err := server.state.TryStartLock()
			require.NoError(t, err)
			require.NotNil(t, opening)
			defer func() { assert.NoError(t, opening.Close()) }()
		}
		t.Cleanup(func() {
			if updates.start != nil {
				assert.NoError(t, updates.start.Close())
			}
		})
		return server, server.ReplaceBuild(callerOf(server.state, controlplane.CallerManagement),
			&genproject.ReplaceBuildPayload{Running: running(server), Next: next})
	}
	observed := func(server *Server) string { return server.build }

	t.Run("binds and replaces without setup, holding the start lock", func(t *testing.T) {
		server, _ := teamServer(t)
		updates := &fakeUpdates{installed: next}
		updates.bind(server, "v0.5.0")
		management := callerOf(server.state, controlplane.CallerManagement)
		require.NoError(t, server.ReplaceBuild(management, &genproject.ReplaceBuildPayload{Running: server.build, Next: next}))
		assert.Equal(t, []string{"bind", "replace"}, updates.calls, "the installed build runs no setup")
		require.NotNil(t, updates.start, "the replacement receives the start lock")
		opening, err := server.state.TryStartLock()
		require.NoError(t, err)
		assert.Nil(t, opening, "no highbay command can start a second server while the server is replaced")
		err = server.ReplaceBuild(management, &genproject.ReplaceBuildPayload{Running: server.build, Next: next})
		assertReplacementRefused(t, err, "in_progress")
		_, err = server.ApplyUpdate(userContext(server.state), &genproject.ApplyUpdatePayload{Version: "0.5.1"})
		assert.ErrorContains(t, err, "already in progress", "no update starts in a server being replaced")
		assert.Equal(t, []string{"bind", "replace"}, updates.calls)
		require.NoError(t, updates.start.Close())
		updates.start = nil
	})

	for _, refused := range []struct {
		name    string
		updates fakeUpdates
		running func(*Server) string
		cause   string
		calls   []string
	}{
		{
			name: "the server runs another build than the caller observed", updates: fakeUpdates{installed: next},
			running: func(*Server) string { return strings.Repeat("2", 64) }, cause: "build_changed",
		},
		{
			name: "the installed path holds another build", updates: fakeUpdates{installed: strings.Repeat("3", 64)},
			cause: "installed_differs", calls: []string{"bind", "close"},
		},
		{name: "a check is running", updates: fakeUpdates{installed: next, busy: "check"}, cause: "check"},
		{name: "a team operation is running", updates: fakeUpdates{installed: next, teamBusy: true}, cause: "team_active"},
		{
			name: "a build starts preparing while the build is bound", updates: fakeUpdates{installed: next, busyAtReplace: "build_preparation"},
			cause: "build_preparation", calls: []string{"bind", "close"},
		},
		{
			name: "a team operation starts while the build is bound", updates: fakeUpdates{installed: next, teamBusyAtReplace: true},
			cause: "team_active", calls: []string{"bind", "close"},
		},
		{
			name: "another highbay command is opening the project", updates: fakeUpdates{installed: next, startHeld: true},
			cause: "project_start",
		},
		{
			name: "the handoff cannot be prepared", updates: fakeUpdates{installed: next, replaceErr: errors.New("no room")},
			cause: "handoff_failed", calls: []string{"bind", "replace", "close"},
		},
	} {
		t.Run("refused: "+refused.name, func(t *testing.T) {
			running := refused.running
			if running == nil {
				running = observed
			}
			server, err := replace(t, &refused.updates, running)
			assertReplacementRefused(t, err, refused.cause)
			assert.Equal(t, refused.calls, refused.updates.calls, "a refusal gives the build up and does not replace the server")
			free, err := server.state.TryStartLock()
			require.NoError(t, err)
			require.NotNil(t, free, "a refusal releases the start lock")
			assert.NoError(t, free.Close())
		})
	}

	t.Run("refused: a server that cannot read its work", func(t *testing.T) {
		server, _ := teamServer(t)
		updates := &fakeUpdates{installed: next}
		updates.bind(server, "v0.5.0")
		server.BindShutdownWork(nil)
		err := server.ReplaceBuild(callerOf(server.state, controlplane.CallerManagement),
			&genproject.ReplaceBuildPayload{Running: server.build, Next: next})
		assertReplacementRefused(t, err, "work_state_unknown")
		assert.Empty(t, updates.calls, "nothing is bound")
	})

	t.Run("the installed path cannot be read", func(t *testing.T) {
		updates := &fakeUpdates{bindErr: errors.New("open /private-path: permission denied")}
		server, err := replace(t, updates, observed)
		require.Error(t, err)
		assert.Empty(t, errorName(err), "a read failure is no refusal the caller can act on")
		assert.NotContains(t, err.Error(), "private-path", "the binding's own text stays out of the answer")
		assert.Equal(t, []string{"bind"}, updates.calls)
		free, err := server.state.TryStartLock()
		require.NoError(t, err)
		require.NotNil(t, free, "a failed binding releases the start lock")
		assert.NoError(t, free.Close())
	})

	for _, test := range []struct {
		name  string
		err   error
		cause string
	}{
		{name: "this system does not allow running the installed build", cause: "execute_denied",
			err: fmt.Errorf("%w for the installed highbay: /private-path: permission denied", selfexe.ErrExecuteDenied)},
		{name: "this system cannot check that the installed build may run", cause: "execute_check_unavailable",
			err: fmt.Errorf("%w: %w: /private-path: function not implemented", selfexe.ErrCopyRefused, selfexe.ErrExecuteCheckUnavailable)},
	} {
		t.Run("refused: "+test.name, func(t *testing.T) {
			updates := &fakeUpdates{bindErr: test.err}
			server, err := replace(t, updates, observed)
			assertReplacementRefused(t, err, test.cause)
			assert.Equal(t, []string{"bind"}, updates.calls)
			free, err := server.state.TryStartLock()
			require.NoError(t, err)
			require.NotNil(t, free, "a refused binding releases the start lock")
			assert.NoError(t, free.Close())
		})
	}

	for _, kind := range []controlplane.CallerKind{controlplane.CallerUser, controlplane.CallerGuide} {
		t.Run("refused for "+string(kind), func(t *testing.T) {
			server, _ := teamServer(t)
			updates := &fakeUpdates{installed: next}
			updates.bind(server, "v0.5.0")
			err := server.ReplaceBuild(callerOf(server.state, kind), &genproject.ReplaceBuildPayload{Running: server.build, Next: next})
			assert.Equal(t, "forbidden", errorName(err))
			assert.Empty(t, updates.calls)
		})
	}
}

// assertReplacementRefused checks that err is the server's typed refusal
// with cause.
func assertReplacementRefused(t *testing.T, err error, cause string) {
	t.Helper()
	var refusal *genproject.BuildReplacementRefusal
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, "replacement_refused", refusal.Name)
	assert.Equal(t, cause, refusal.Cause)
}
