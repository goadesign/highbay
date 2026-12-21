// These tests drive the interactive launcher's switch of a project server
// another build runs: a stand-in server answers replace_build and, once it
// accepts, ends the replacement in each way the launcher must tell apart,
// and a server whose build lacks replace_build is restarted only with the
// person's consent.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	genprojectserver "github.com/goadesign/highbay/gen/http/project/server"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/project"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// replacementEnd is how the stand-in server's process ends a replacement it
// accepted.
type replacementEnd int

const (
	// replacedInPlace: this build answers from the same process.
	replacedInPlace replacementEnd = iota
	// revertedInPlace: the same process answers on its previous build.
	revertedInPlace
	// takenOver: another process answers for the project.
	takenOver
	// stoppedOutright: nothing holds the project.
	stoppedOutright
	// neverFinished: the replacement keeps the start lock.
	neverFinished
)

// TestReplaceRunningBuild proves the launcher gives up the start lock to ask,
// waits for the server's lock instead of starting a server, and names each
// way an accepted replacement can end; a refusal or an answer that is not a
// missing route changes nothing and stops nothing.
func TestReplaceRunningBuild(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refusal string
		status  int
		end     replacementEnd
		wantErr string
	}{
		{name: "this build answers in the same process", end: replacedInPlace},
		{name: "the installed path holds another build", refusal: "installed_differs",
			wantErr: "This build wasn't started: it doesn't match the copy at the project server's original location. " +
				"The project is still running. " + switchBuildStep},
		{name: "work is running", refusal: "check",
			wantErr: "Highbay cannot restart while a check or repair is running. Run this same command again when it finishes"},
		{name: "the server cannot prepare its handoff", refusal: "handoff_failed",
			wantErr: "This build wasn't started: the project server could not pass its open pages' sign-ins and model settings to it. " +
				"The project is still running. To switch, run highbay stop, then run this same command again"},
		{name: "this system does not allow the server to run the build", refusal: "execute_denied",
			wantErr: "This build wasn't started: this system did not allow the project server to run it. " +
				"The project is still running. To switch, run highbay stop, then run this same command again"},
		{name: "the server cannot check that the build may run", refusal: "execute_check_unavailable",
			wantErr: "This build wasn't started: the project server could not check that this system allows it to run it. " +
				"The project is still running. To switch, run highbay stop, then run this same command again"},
		{name: "another replacement is under way", refusal: "in_progress",
			wantErr: "Highbay is already updating the project server or switching its build. Run this same command again when it finishes"},
		{name: "the same process answers on its previous build", end: revertedInPlace, wantErr: errReplacementReverted.Error()},
		{name: "another process answers", end: takenOver, wantErr: errReplacementTakenOver.Error()},
		{name: "nothing answers", end: stoppedOutright, wantErr: errReplacementStopped.Error()},
		{name: "no outcome in time", end: neverFinished, wantErr: errReplacementUnconfirmed.Error()},
		{name: "a JSON not-found answer is not a missing route", status: http.StatusNotFound,
			wantErr: "Highbay could not confirm that the running project server took this build"},
		{name: "a refused credential is not a missing route", status: http.StatusUnauthorized,
			wantErr: "project server response could not be used (HTTP 401)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateServeWorkspace(t)
			state, err := fixtureProjectState("")
			require.NoError(t, err)
			serveReplacementFixture(t, state, tc.refusal, tc.status, tc.end)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			if tc.end == neverFinished {
				ctx, cancel = context.WithTimeout(t.Context(), 2*time.Second)
			}
			defer cancel()
			var output bytes.Buffer
			client, err := testProjectRuntime().replaceRunningBuild(ctx, state, &output)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.Nil(t, client)
				assert.Empty(t, output.String())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "Restarted Highbay with the current build.\n", output.String())
			identity, err := confirmProject(t.Context(), state, client)
			require.NoError(t, err)
			assert.NoError(t, confirmBuild(identity))
		})
	}
}

// TestEarlierServerRestartAsksFirst checks that the restart of a server whose
// build cannot switch asks before anything stops, without holding the start
// lock while it waits, and that a decline or a server that restarted while
// the person answered stops nothing. The question reads no agent terminal:
// agents keep theirs.
func TestEarlierServerRestartAsksFirst(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answer  string
		restart bool
		wantErr string
	}{
		{name: "declined", answer: "n\n", wantErr: errEarlierServerKept.Error()},
		{name: "the server restarts while the person answers", answer: "y\n", restart: true,
			wantErr: errServerChanged.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateServeWorkspace(t)
			state, err := fixtureProjectState("")
			require.NoError(t, err)
			stopped, attempts := serveUpgradeFixture(t, state, strings.Repeat("0", 64), strings.Repeat("a", 64))
			runtime := testProjectRuntime()
			runtime.preflight = func(bool) error { return nil }
			runtime.consoleInput = func() (io.Reader, bool) {
				return &consoleLines{t: t, state: state, lines: []string{tc.answer}, beforeLine: func(int) {
					if tc.restart {
						require.NoError(t, state.SaveRunning(project.Running{PID: 99, ManagementCredential: strings.Repeat("a", 64)}))
					}
				}}, true
			}
			runtime.stopHerdr = func(context.Context) (herdrDownClient, error) {
				t.Error("the question reads no agent terminal")
				return nil, nil
			}

			var output bytes.Buffer
			err = runWithRuntime(nil, &output, runtime)
			require.EqualError(t, err, tc.wantErr)
			assert.Contains(t, output.String(), "Your saved project is kept, and Highbay closes no agent's terminal without asking. Restart now? [y/N] ")
			assert.Zero(t, attempts.Load(), "the launcher asked the server to stop")
			select {
			case <-stopped:
				t.Error("the running project server stopped")
			default:
			}
		})
	}
}

// consoleLines answers the launcher's questions as a person at a terminal
// does: each read returns one line, as a terminal in line mode returns it.
// Before each line it checks that the project's start lock is free, since
// the person may take any time to answer, then runs beforeLine, when set,
// with the line's index: after the launcher printed the question.
type consoleLines struct {
	t          *testing.T
	state      *project.State
	lines      []string
	beforeLine func(int)
	read       int
}

// Read returns the next line, or io.EOF once every line was read.
func (c *consoleLines) Read(p []byte) (int, error) {
	if c.read == len(c.lines) {
		return 0, io.EOF
	}
	free, err := c.state.TryStartLock()
	if assert.NoError(c.t, err) && assert.NotNil(c.t, free, "a question waits for its answer holding the start lock") {
		assert.NoError(c.t, free.Close())
	}
	if c.beforeLine != nil {
		c.beforeLine(c.read)
	}
	n := copy(p, c.lines[c.read])
	c.read++
	return n, nil
}

// serveReplacementFixture serves the project as a server of another build
// that answers replace_build with status, refuses it with refusal, or accepts
// it and then ends the replacement as end says.
func serveReplacementFixture(t *testing.T, state *project.State, refusal string, status int, end replacementEnd) {
	t.Helper()
	cp, err := openFixtureProjectCards(state)
	require.NoError(t, err)
	var closeOnce sync.Once
	closeStore := func() { closeOnce.Do(func() { assert.NoError(t, cp.Close()) }) }
	t.Cleanup(closeStore)
	previous, own := strings.Repeat("0", 64), testBuild(t)
	var build atomic.Pointer[string]
	build.Store(&previous)
	var held atomic.Pointer[project.Lock]
	release := func() {
		if lock := held.Swap(nil); lock != nil {
			assert.NoError(t, lock.Close())
		}
	}
	t.Cleanup(release)
	finish := func() {
		switch end {
		case replacedInPlace:
			build.Store(&own)
			assert.NoError(t, state.SaveRunning(project.Running{PID: 4242, ManagementCredential: strings.Repeat("c", 64)}))
		case revertedInPlace:
			assert.NoError(t, state.SaveRunning(project.Running{PID: 4242, ManagementCredential: strings.Repeat("c", 64)}))
		case takenOver:
			build.Store(&own)
			assert.NoError(t, state.SaveRunning(project.Running{PID: 4343, ManagementCredential: strings.Repeat("d", 64)}))
		case stoppedOutright:
			assert.NoError(t, state.RemoveRunning())
			closeStore()
		case neverFinished:
			return
		}
		release()
	}
	api := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case genprojectserver.IdentityProjectPath():
			assert.NoError(t, json.NewEncoder(w).Encode(genprojectserver.NewIdentityResponseBody(&genproject.ProjectIdentity{
				ProjectID: state.Record.ID, Directory: state.Record.Directory, Owner: state.Record.Owner,
				Build: *build.Load(), Version: "(devel)",
			})))
		case genprojectserver.ReplaceBuildProjectPath():
			var body genprojectserver.ReplaceBuildRequestBody
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			assert.Equal(t, &previous, body.Running)
			assert.Equal(t, &own, body.Next)
			switch {
			case status != 0:
				w.WriteHeader(status)
				_, err := io.WriteString(w, `{"name":"not_found"}`)
				assert.NoError(t, err)
				return
			case refusal != "":
				w.WriteHeader(http.StatusConflict)
				assert.NoError(t, json.NewEncoder(w).Encode(genprojectserver.NewReplaceBuildReplacementRefusedResponseBody(
					&genproject.BuildReplacementRefusal{Name: "replacement_refused", Cause: refusal})))
				return
			}
			// The server takes the start lock before it accepts, so the
			// launcher must have given it up to ask.
			lock, err := state.TryStartLock()
			if !assert.NoError(t, err) || !assert.NotNil(t, lock, "the launcher still holds the start lock") {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			held.Store(lock)
			w.WriteHeader(http.StatusAccepted)
			go func() {
				time.Sleep(50 * time.Millisecond)
				finish()
			}()
		default:
			t.Errorf("unexpected request to the running server %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	require.NoError(t, api.Listener.Close())
	api.Listener, err = net.Listen("tcp", state.Address())
	require.NoError(t, err)
	api.Start()
	t.Cleanup(api.Close)
	require.NoError(t, state.SaveRunning(project.Running{PID: 4242, ManagementCredential: strings.Repeat("a", 64)}))
}
