// This test follows a project server through an accepted update: the real
// serve entry, with stand-ins only for the release installer and for the
// replacement of the process.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"golang.org/x/sys/unix"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/modelsettings"
	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/selfexe"
	"github.com/goadesign/highbay/internal/selfupdate"
)

// waitReadProbe tells a test when the server holds the page's waiting read,
// and whether that read was still open when the server began to stop. It
// watches the span the wait starts once its request is inside the handler.
// Go's HTTP server answers a request that got that far; one it reads after a
// stop began it closes unanswered.
type waitReadProbe struct {
	// stopping ends when the server begins to stop.
	stopping context.Context
	// held is called when a waiting read's span starts.
	held func()
	// endedAfterStop takes, when a waiting read's span ends, whether the
	// server had begun to stop. It keeps one value: the first read's.
	endedAfterStop chan<- bool
}

// waitReadSpan names the span of the page's waiting read.
const waitReadSpan = "highbay.controlplane.wait_for_changes"

// pageRequest sends one request the way the project's page does, with its
// session credential, and returns the status and body.
func pageRequest(t *testing.T, state *project.State, method, path, session, body string) (int, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, state.Origin()+path, strings.NewReader(body))
	require.NoError(t, err)
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	request.Header.Set("Origin", state.Origin())
	if session != "" {
		request.Header.Set("Authorization", "Bearer "+session)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := projectHTTPClient().Do(request)
	require.NoError(t, err)
	raw, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	return response.StatusCode, raw
}

// fixtureRelease stands in for a release the installer installed: it runs
// no setup, records each step the server takes in steps, and is bound, as a
// real release is, to the executable the server becomes.
type fixtureRelease struct {
	// next is the bound executable.
	next *selfexe.Image
	// steps records install, prepare, replace and close, in order.
	steps *[]string
	// replace is the serving server's replacement step.
	replace func(*serverReplacement)
}

// fixtureUpdates returns the update bindings of a server that runs version
// and whose Install binds program in the project's copies folder, as a real
// update binds what it installed, and returns it as a fixtureRelease
// recording into steps.
func fixtureUpdates(
	program string, steps *[]string, version string,
) func(string, string, func(*serverReplacement)) (project.UpdateDependencies, error) {
	return func(_, copies string, replace func(*serverReplacement)) (project.UpdateDependencies, error) {
		return project.UpdateDependencies{
			Version:       version,
			CanAutoUpdate: func() (bool, string) { return true, "" },
			Install: func(_ context.Context, version string) (project.InstalledRelease, error) {
				*steps = append(*steps, "install "+version)
				file, err := os.Open(program)
				if err != nil {
					return nil, err
				}
				next, err := selfexe.Bind(copies, program, file)
				if err != nil {
					return nil, err
				}
				return fixtureRelease{next: next, steps: steps, replace: replace}, nil
			},
		}, nil
	}
}

// Prepare records the setup it does not run.
func (r fixtureRelease) Prepare(context.Context) error {
	*r.steps = append(*r.steps, "prepare")
	return nil
}

// Replace holds the handoff as a release does, records the replacement and
// hands the release, the handoff and any start lock to the server.
func (r fixtureRelease) Replace(start *project.Lock, handoff project.Handoff) error {
	*r.steps = append(*r.steps, "replace")
	held, err := newServerHandoff(handoff).offer()
	if err != nil {
		return err
	}
	r.replace(&serverReplacement{next: r.next, release: func() error { return nil }, start: start, handoff: held})
	return nil
}

// Close records that the server gave the release up, and closes it.
func (r fixtureRelease) Close() error {
	*r.steps = append(*r.steps, "close")
	return r.next.Close()
}

// executableDigest returns the hex SHA-256 of the file at path.
func executableDigest(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// TestServeReplacesItselfAndKeepsSessionsAndModelSettings runs the real serve
// entry twice in this process. The first server holds a browser session and
// handed-over model settings, accepts an update from the highbay command,
// shuts down in order and asks to be replaced by the release it bound, with
// its start environment and a handoff. The second server starts from
// that handoff, as the replaced process does, and the page's stored
// credential and the model choice are still valid on it.
//
// It starts two servers on a loopback port and no other process (under a
// second).
func TestServeReplacesItselfAndKeepsSessionsAndModelSettings(t *testing.T) {
	isolateServeWorkspace(t)
	isolateProviderFamilies(t)
	t.Setenv("ANTHROPIC_API_KEY", "sentinel-core-key")
	state, err := fixtureProjectState("")
	require.NoError(t, err)

	errNotReplaced := errors.New("the test does not replace its own process")
	var (
		steps    []string
		replaced struct {
			program    string
			digest     string
			argv, env  []string
			handoff    serverHandoff
			handedOver bool
		}
	)
	runtime := testProjectRuntime()
	runtime.stopHerdr = func(context.Context) (herdrDownClient, error) {
		t.Error("in-place update tried to sweep managed agent terminals")
		return nil, nil
	}
	// held is closed once the server holds the page's waiting read;
	// endedAfterStop then says whether that read outlasted the stop's start.
	held, endedAfterStop := make(chan struct{}), make(chan bool, 1)
	markHeld := sync.OnceFunc(func() { close(held) })
	// The serve entry asks for the team once it has installed its own trace
	// provider and before it listens, with the context that ends when the
	// stop begins: the one place a test can attach a probe to that server.
	runtime.teamDependencies = func(ctx context.Context, _ []string) (project.TeamDependencies, error) {
		provider, ok := otel.GetTracerProvider().(*sdktrace.TracerProvider)
		if !ok {
			// The serve entry returns this error to no one the test reads
			// before its start deadline, so the test records it itself.
			err := errors.New("the server installed no trace provider of its own before asking for the team")
			t.Error(err)
			return project.TeamDependencies{}, err
		}
		provider.RegisterSpanProcessor(waitReadProbe{stopping: ctx, held: markHeld, endedAfterStop: endedAfterStop})
		return fixtureTeam(ctx), nil
	}
	runtime.updates = fixtureUpdates(os.Args[0], &steps, "v0.5.0")
	runtime.replaceProcess = func(program string, argv, env []string) error {
		if replaced.program != "" {
			// The server starts its own build again when it was not
			// replaced; the test records only the replacement.
			return errNotReplaced
		}
		replaced.program, replaced.argv, replaced.env = program, argv, env
		// The program is readable only until the server gives the release up.
		var err error
		if replaced.digest, err = executableDigest(program); err != nil {
			return err
		}
		// Read the handoff as the next process would, before this one
		// gives the pipe up. The reader owns the descriptor it is given,
		// so it gets a duplicate of the one this process still holds.
		for _, kv := range env {
			value, named := strings.CutPrefix(kv, handoffVariable+"=")
			if !named {
				continue
			}
			offered, err := strconv.Atoi(value)
			if err != nil {
				return err
			}
			inherited, err := unix.Dup(offered)
			if err != nil {
				return err
			}
			if err := os.Setenv(handoffVariable, strconv.Itoa(inherited)); err != nil {
				return err
			}
		}
		replaced.handoff, replaced.handedOver, err = takeServerHandoff()
		return errors.Join(errNotReplaced, err)
	}
	// serve runs the serve entry until it returns.
	serve := func() chan error {
		done := make(chan error, 1)
		go func() { done <- runWithRuntime([]string{"serve", "-state", state.Dir}, io.Discard, runtime) }()
		return done
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	first := serve()
	_, err = waitForRunning(ctx, state)
	require.NoError(t, err)
	var line bytes.Buffer
	require.NoError(t, handOverModelSettings(ctx, state, modelsettings.Select([]string{"ANTHROPIC_API_KEY=sentinel-handed-key"}), &line))
	link, err := projectClient(state).BrowserLink(ctx)
	require.NoError(t, err)
	status, raw := pageRequest(t, state, http.MethodPost, "/project/browser-session", "",
		`{"link":"`+strings.TrimPrefix(link.URL, state.Origin()+"/views#link=")+`"}`)
	require.Equal(t, http.StatusCreated, status, string(raw))
	var session struct {
		Session string `json:"session"`
		Version string `json:"version"`
	}
	require.NoError(t, json.Unmarshal(raw, &session))
	assert.Equal(t, "v0.5.0", session.Version)
	identity, err := projectClient(state).Identity(ctx)
	require.NoError(t, err)
	assert.Equal(t, "v0.5.0", identity.Version)

	// The page keeps one waiting read open, as it always does. The update
	// must answer it, not cut it off. That the answer comes as soon as the
	// stop begins is checked where the wait lives
	// (TestWaitForChangesEndsWhenTheServerStops).
	status, raw = pageRequest(t, state, http.MethodGet, "/changes", session.Session, "")
	require.Equal(t, http.StatusOK, status, string(raw))
	var list struct {
		Version string `json:"version"`
	}
	require.NoError(t, json.Unmarshal(raw, &list))
	type waited struct {
		status  int
		version string
		err     error
	}
	waiting := make(chan waited, 1)
	waitRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, state.Origin()+"/change-updates?since="+url.QueryEscape(list.Version), nil)
	require.NoError(t, err)
	waitRequest.Header.Set("Sec-Fetch-Site", "same-origin")
	waitRequest.Header.Set("Authorization", "Bearer "+session.Session)
	go func() {
		client := projectHTTPClient()
		client.Timeout = 0
		response, err := client.Do(waitRequest)
		if err != nil {
			waiting <- waited{err: err}
			return
		}
		raw, err := io.ReadAll(response.Body)
		var answered struct {
			Version string `json:"version"`
		}
		if err == nil {
			err = json.Unmarshal(raw, &answered)
		}
		waiting <- waited{
			status:  response.StatusCode,
			version: answered.Version,
			err:     errors.Join(err, response.Body.Close()),
		}
	}()
	// A page's read is open in the server before any update is asked for.
	// A read that reaches the server after the stop began is one the
	// server never held: it closes the connection, and the page asks again.
	select {
	case <-held:
	case got := <-waiting:
		t.Fatalf("the page's waiting read ended before the update was asked for: status %d, %v", got.status, got.err)
	case <-ctx.Done():
		t.Fatal("the server never held the page's waiting read")
	}

	result, err := projectClient(state).ApplyUpdate(ctx, &genproject.ApplyUpdatePayload{Version: "v0.5.1"})
	require.NoError(t, err)
	assert.Equal(t, &genproject.ApplyUpdateResult{Status: "restarting", Version: "v0.5.1"}, result)
	select {
	case err := <-first:
		require.ErrorIs(t, err, errNotReplaced, "the server ended without asking to be replaced")
	case <-ctx.Done():
		t.Fatal("the updated server did not shut down")
	}
	locked, err := controlplane.CardStoreInUse(state.CardsDir())
	require.NoError(t, err)
	assert.False(t, locked, "a server that could not be replaced kept the card store's lock")
	select {
	case got := <-waiting:
		require.NoError(t, got.err, "the page's open waiting read was cut off instead of answered")
		assert.Equal(t, http.StatusOK, got.status)
		assert.Equal(t, list.Version, got.version, "the answer names the list the page already has")
	case <-ctx.Done():
		t.Fatal("the page's open waiting read never ended")
	}
	// The read ended after the server began to stop. One that its own four
	// seconds of waiting ended first would leave the case of a read open
	// during the stop unchecked.
	select {
	case afterStop := <-endedAfterStop:
		assert.True(t, afterStop, "the waiting read ended before the server began to stop")
	default:
		t.Fatal("the server returned without ending the waiting read's span")
	}
	assert.Equal(t, []string{"install 0.5.1", "prepare", "replace"}, steps)
	release, err := executableDigest(os.Args[0])
	require.NoError(t, err)
	assert.Equal(t, release, replaced.digest, "the server would become a file other than the release it bound")
	assert.Equal(t, []string{replaced.program, "serve", "-state", state.Dir}, replaced.argv)
	assert.Contains(t, replaced.env, "ANTHROPIC_API_KEY=sentinel-core-key", "the next server starts with the environment this one started with")
	require.True(t, replaced.handedOver, "the next server was offered no handoff")
	assert.Equal(t, 1, len(replaced.handoff.Sessions))
	assert.Contains(t, replaced.handoff.Sessions, session.Session)
	assert.Equal(t, map[string]map[string]string{"anthropic": {"ANTHROPIC_API_KEY": "sentinel-handed-key"}}, replaced.handoff.ModelSettings)
	_, err = state.ReadRunning()
	assert.Error(t, err, "the replaced server withdrew its management record, as on stop")

	// The next process: the same state folder, the start environment and
	// the handoff.
	read, err := replaced.handoff.offer()
	require.NoError(t, err)
	// The next server owns the descriptor it is given, so it gets one that
	// no file of this test also owns.
	inherited, err := unix.Dup(int(read.Fd()))
	require.NoError(t, err)
	require.NoError(t, read.Close())
	t.Setenv(handoffVariable, strconv.Itoa(inherited))
	// And a start lock, which a build replacement passes on for the highbay
	// command that waits for the next server, through a descriptor of the
	// same lock that the next server owns.
	opening, err := state.TryStartLock()
	require.NoError(t, err)
	require.NotNil(t, opening)
	offered, err := opening.Inherit()
	require.NoError(t, err)
	inheritedLock, err := unix.Dup(int(offered))
	require.NoError(t, err)
	t.Setenv(startLockVariable, strconv.Itoa(inheritedLock))
	second := serve()
	_, err = waitForRunning(ctx, state)
	require.NoError(t, err)
	_, declared := os.LookupEnv(handoffVariable)
	assert.False(t, declared, "the next server left the handoff's name in its environment")
	_, declared = os.LookupEnv(startLockVariable)
	assert.False(t, declared, "the next server left the start lock's name in its environment")
	// A highbay command waiting to open the project takes the lock once the
	// next server answers.
	free, err := state.StartLock(ctx)
	require.NoError(t, err, "the next server kept the start lock after it answered")
	require.NoError(t, free.Close())
	require.NoError(t, opening.Close())

	status, raw = pageRequest(t, state, http.MethodGet, "/project/browser-session", session.Session, "")
	require.Equal(t, http.StatusOK, status, "the page's stored credential: %s", raw)
	var restored struct {
		Session string `json:"session"`
	}
	require.NoError(t, json.Unmarshal(raw, &restored))
	assert.Equal(t, session.Session, restored.Session)
	status, raw = pageRequest(t, state, http.MethodGet, "/cp1/model", session.Session, "")
	require.Equal(t, http.StatusOK, status, string(raw))
	assert.Contains(t, string(raw), `"provider":"anthropic"`, "the model choice survived: %s", raw)
	assert.NotContains(t, string(raw), "sentinel")

	require.NoError(t, projectClient(state).Stop(ctx))
	select {
	case err := <-second:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("the second server did not stop")
	}
}

// TestUpdateCommandHandsTheProjectToTheNextServer runs the steps of highbay
// update (applyCLIUpdate), which holds the project's start lock from before
// it asks until the server answers on the release, against a server in this
// process. The server accepts, shuts down in order and becomes the next
// server through a stand-in for exec: the stand-in starts the serve entry
// again with the descriptors the server passed on, and the old server's code
// runs again only once the test is done, as after an exec it never would.
// Between the two servers the card store's lock stays held, so a highbay
// command that opens the project then, once the update command is gone,
// waits for the next server and starts no second one.
//
// Each case starts two servers on a loopback port and no other process
// (about a second, half of it the opener's wait).
func TestUpdateCommandHandsTheProjectToTheNextServer(t *testing.T) {
	for _, commandGone := range []bool{false, true} {
		name := "the update command waits for the next server"
		if commandGone {
			name = "the update command is gone before the next server answers"
		}
		t.Run(name, func(t *testing.T) {
			isolateServeWorkspace(t)
			isolateProviderFamilies(t)
			state, err := fixtureProjectState("")
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()

			errNotReplaced := errors.New("the test does not replace its own process")
			// gap is what the stand-in for exec saw between the two servers.
			type gap struct {
				// storeHeld reports whether the card store was in use.
				storeHeld bool
				// startPassed reports whether the server passed a start
				// lock on.
				startPassed bool
				// opened is how a highbay command opening the project ended,
				// and launched whether it started a server.
				opened   error
				launched bool
			}
			var steps []string
			runtime := testProjectRuntime()
			runtime.teamDependencies = func(ctx context.Context, _ []string) (project.TeamDependencies, error) {
				return fixtureTeam(ctx), nil
			}
			next := runtime
			runtime.updates = fixtureUpdates(os.Args[0], &steps, "v0.5.0")
			next.updates = fixtureUpdates(os.Args[0], &steps, "v0.5.1")
			commandCtx, endCommand := context.WithCancel(ctx)
			defer endCommand()
			command := make(chan error, 1)
			seen, nextServer := make(chan gap, 1), make(chan error, 1)
			// exited is closed once the test is done with the next server.
			exited := make(chan struct{})
			runtime.replaceProcess = func(_ string, _ []string, env []string) error {
				select {
				case <-exited:
					return errNotReplaced
				default:
				}
				var observed gap
				var err error
				if observed.storeHeld, err = controlplane.CardStoreInUse(state.CardsDir()); err != nil {
					return err
				}
				for _, kv := range env {
					name, value, _ := strings.Cut(kv, "=")
					switch name {
					case startLockVariable:
						observed.startPassed = true
					case handoffVariable, cardsLockVariable:
						// The next server owns the descriptors it is given, so
						// it gets duplicates of the ones this process holds.
						offered, err := strconv.Atoi(value)
						if err != nil {
							return err
						}
						inherited, err := unix.Dup(offered)
						if err != nil {
							return err
						}
						if err := os.Setenv(name, strconv.Itoa(inherited)); err != nil {
							return err
						}
					}
				}
				if commandGone {
					// A separate command discovers its own state for the same
					// project. Once the update command releases the start lock,
					// the opener waits for the server holding the card store.
					// This stand-in starts that server after the opener gives up.
					endCommand()
					openerState, err := runtime.discover()
					if err != nil {
						return err
					}
					opening, stopOpening := context.WithTimeout(ctx, 500*time.Millisecond)
					_, _, observed.opened = attachOrStartProject(opening, openerState, createOrLoadProject, confirmBuild,
						func(context.Context, *project.State) (string, error) {
							observed.launched = true
							return "", errors.New("the test starts no server")
						}, nil)
					stopOpening()
				}
				seen <- observed
				go func() { nextServer <- runWithRuntime([]string{"serve", "-state", state.Dir}, io.Discard, next) }()
				<-exited
				return errNotReplaced
			}
			first := make(chan error, 1)
			go func() { first <- runWithRuntime([]string{"serve", "-state", state.Dir}, io.Discard, runtime) }()
			_, err = waitForRunning(ctx, state)
			require.NoError(t, err)

			var out bytes.Buffer
			go func() { command <- applyCLIUpdate(commandCtx, state, selfupdate.ReleaseSource{}, "0.5.1", "", &out) }()
			// ended is the update command's end until the test has read it.
			ended := command
			var observed gap
			for replaced := false; !replaced; {
				select {
				case observed = <-seen:
					replaced = true
				case err := <-ended:
					// Only a command the stand-in ended may end first.
					require.True(t, commandGone, "the update command ended before the server was replaced: %v", err)
					require.ErrorIs(t, err, context.Canceled)
					ended = nil
				case <-ctx.Done():
					t.Fatal("the server was never replaced")
				}
			}
			assert.True(t, observed.storeHeld, "the card store's lock was free between the two servers")
			assert.False(t, observed.startPassed, "an update passes no start lock on: the command that asked holds it")
			if commandGone {
				assert.ErrorContains(t, observed.opened, "no second server was started")
				assert.ErrorIs(t, observed.opened, context.DeadlineExceeded, "the opener waits for the server holding the card store")
				assert.False(t, observed.launched, "a highbay command started a second server")
			}
			if ended != nil {
				select {
				case err := <-ended:
					if commandGone {
						require.ErrorIs(t, err, context.Canceled)
					} else {
						require.NoError(t, err)
						assert.Contains(t, out.String(), "Highbay server is running v0.5.1")
					}
				case <-ctx.Done():
					t.Fatal("the update command never ended")
				}
			}
			_, err = waitForRunning(ctx, state)
			require.NoError(t, err)
			identity, err := projectClient(state).Identity(ctx)
			require.NoError(t, err)
			assert.Equal(t, "v0.5.1", identity.Version)
			free, err := state.TryStartLock()
			require.NoError(t, err)
			require.NotNil(t, free, "the next server holds the start lock after it answered")
			require.NoError(t, free.Close())

			require.NoError(t, projectClient(state).Stop(ctx))
			select {
			case err := <-nextServer:
				require.NoError(t, err)
			case <-ctx.Done():
				t.Fatal("the next server did not stop")
			}
			held, err := controlplane.CardStoreInUse(state.CardsDir())
			require.NoError(t, err)
			assert.False(t, held, "the next server's stop released the card store's lock")
			close(exited)
			select {
			case err := <-first:
				require.ErrorIs(t, err, errNotReplaced)
			case <-ctx.Done():
				t.Fatal("the old server never gave up")
			}
			assert.Equal(t, []string{"install 0.5.1", "prepare", "replace"}, steps)
		})
	}
}

// TestServeCutsOffARequestThatOutlivesTheDrain checks the end of the HTTP
// server: a request still open when the drain time is over has its
// connection closed, and the stop succeeds. A slow request must not fail a
// stop, or keep a server that already answered an update from being
// replaced.
func TestServeCutsOffARequestThatOutlivesTheDrain(t *testing.T) {
	isolateServeWorkspace(t)
	state, err := fixtureProjectState("")
	require.NoError(t, err)
	management, err := project.NewServer(state, func() {}, fixtureTeamDependencies(state))
	require.NoError(t, err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(entered)
		<-release
	})}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	served := make(chan error, 1)
	go func() {
		served <- serveProjectHTTPWithin(ctx, server, &ownedProjectListener{Listener: listener, management: management}, 50*time.Millisecond)
	}()
	requested := make(chan error, 1)
	go func() {
		response, err := (&http.Client{}).Get("http://" + listener.Addr().String() + "/slow")
		if err == nil {
			err = errors.Join(errors.New("the slow request was answered"), response.Body.Close())
		}
		requested <- err
	}()
	<-entered
	stop()
	select {
	case err := <-served:
		require.NoError(t, err, "a request that outlived the drain failed the stop")
	case <-time.After(5 * time.Second):
		t.Fatal("the server waited for the slow request")
	}
	select {
	case err := <-requested:
		assert.NotContains(t, err.Error(), "was answered")
	case <-time.After(5 * time.Second):
		t.Fatal("the slow request's connection was left open")
	}
}

// OnStart reports a waiting read the server now holds: its span starts
// inside the handler, on the request's own goroutine, before the wait.
func (p waitReadProbe) OnStart(_ context.Context, span sdktrace.ReadWriteSpan) {
	if span.Name() == waitReadSpan {
		p.held()
	}
}

// OnEnd records whether the server had begun to stop when a waiting read
// ended.
func (p waitReadProbe) OnEnd(span sdktrace.ReadOnlySpan) {
	if span.Name() != waitReadSpan {
		return
	}
	select {
	case p.endedAfterStop <- p.stopping.Err() != nil:
	default:
	}
}

// Shutdown has nothing to release: the probe holds no resource of its own.
func (waitReadProbe) Shutdown(context.Context) error { return nil }

// ForceFlush has nothing to send: the probe keeps no spans.
func (waitReadProbe) ForceFlush(context.Context) error { return nil }
