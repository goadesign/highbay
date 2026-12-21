// This file composes the per-project server and its management client.
package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	genhighbayclient "github.com/goadesign/highbay/gen/http/highbay/client"
	genprojectclient "github.com/goadesign/highbay/gen/http/project/client"
	genprojectserver "github.com/goadesign/highbay/gen/http/project/server"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/modelsettings"
	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/selfexe"
	"go.opentelemetry.io/otel"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
)

// projectRuntime binds project state and process effects at the CLI composition root.
// Tests provide an owned state root and stand-ins without starting terminals or browsers.
type projectRuntime struct {
	// configRoot is supplied by the process composition root, never a package global.
	configRoot     func() (string, error)
	preflight      func(openBrowser bool) error
	startTerminal  func(context.Context, *project.State) (string, error)
	startDaemon    func(*project.State) (*projectDaemon, error)
	openViews      func(context.Context, string) error
	waitTerminal   func(context.Context, string) (bool, error)
	readTerminal   func(context.Context, string) (string, error) // an ended terminal's text, before removal
	removeTerminal func(context.Context, string) error
	// stopHerdr opens the local Core connection used for explicit project shutdown.
	stopHerdr func(context.Context) (herdrDownClient, error)
	// consoleInput supplies the console and whether it accepts an interactive answer.
	consoleInput func() (io.Reader, bool)
	// listen binds only the saved project address; tests observe the actual close boundary.
	listen func(string, string) (net.Listener, error)
	// idleWindow overrides the project's quiet period in tests.
	idleWindow time.Duration
	// teamDependencies binds the server login environment and accepted-work lifetime; its
	// []string holds the login environment for herdr-core and the agents it runs.
	teamDependencies func(context.Context, []string) (project.TeamDependencies, error)
	// updates binds how the server reports its version and installs a newer
	// release over installed, the path its build was installed at, binding
	// what it installed in copies, the project's executable copies folder;
	// replace receives an accepted update's replacement. Nil serves a
	// development build that installs nothing.
	updates func(installed, copies string, replace func(*serverReplacement)) (project.UpdateDependencies, error)
	// replaceProcess replaces this process with the program at its first
	// argument, as syscall.Exec does. It returns only when that failed.
	replaceProcess func(program string, argv, env []string) error
	// pinExecutable runs the server from a private copy of its executable in
	// dir as selfexe.Pin does, and returns nil when it serves as it is or
	// already runs a private copy.
	pinExecutable func(dir string, args, env []string) error
	// evalBuildCacheDir optionally overrides the operator-private Go build cache
	// for local evaluator commands and project servers in test runtimes.
	// Empty selects the operator's shared private compiler cache.
	evalBuildCacheDir string
}

// ownedProjectListener ends management authority before every underlying listener close,
// including the close deferred inside http.Server.Serve on an accept failure.
type ownedProjectListener struct {
	net.Listener
	management *project.Server
	// start is the project start lock this server inherited from the server
	// it replaced, released once this server publishes its record; nil on
	// an ordinary start.
	start *project.Lock
	// once prevents an old owner's repeated Close from removing its successor's record.
	once sync.Once
	// err preserves the first revocation and underlying-close result for every caller.
	err error
}

// replaceProjectServer stops the running build, if it can safely be replaced,
// while the caller holds the project's start lock.
type replaceProjectServer func(
	context.Context, *project.State, *genproject.Client, *genproject.ProjectIdentity,
) error

// buildCheck decides whether a caller may use the project server whose
// identity it confirmed: confirmBuild accepts only the caller's own build,
// and anyBuild every build, for a coding session reconnecting to the project
// it attached to, whose server an update may have replaced since.
type buildCheck func(*genproject.ProjectIdentity) error

// openProject takes a project's start lock and loads its saved record under
// that lock, before attachOrStartProject checks or starts the project's
// server. created reports a record it wrote. createOrLoadProject and
// reopenProject are the two ways to open a project.
type openProject func(context.Context, *project.State) (lock *project.Lock, created bool, err error)

const (
	// projectIdleWindow is the quiet period before a project can stop on its own.
	projectIdleWindow = 30 * time.Minute
	// projectDrainWait is how long requests in progress get to finish once
	// the server is asked to stop.
	projectDrainWait = 5 * time.Second
	// startOutputLines bounds how many of an ended server's last lines a start error shows:
	// its final error, including a few joined lines, and what led to it, in one screen.
	startOutputLines = 20
	// startOutputBytes bounds the same lines in bytes so one runaway line cannot flood the
	// user's terminal, while a long final error still fits whole.
	startOutputBytes = 4096
)

// productionProjectRuntime is selected only by the executable's composition root.
func productionProjectRuntime() projectRuntime {
	return projectRuntime{
		configRoot:       os.UserConfigDir,
		preflight:        preflightProjectStart,
		teamDependencies: projectTeamDependencies,
		stopHerdr:        dialHerdrForProjectStop,
		consoleInput:     terminalConsoleInput,
		startTerminal: func(ctx context.Context, state *project.State) (string, error) {
			return startProjectTerminal(ctx, state, projectHerdrProgram)
		},
		startDaemon: func(state *project.State) (*projectDaemon, error) {
			self, err := os.Executable()
			if err != nil {
				return nil, err
			}
			return startProjectDaemon(state, self)
		},
		readTerminal: func(ctx context.Context, terminal string) (string, error) {
			return readProjectTerminal(ctx, terminal, projectHerdrProgram)
		},
		openViews:      openProjectViews,
		waitTerminal:   waitProjectTerminal,
		removeTerminal: removeProjectTerminal,
		listen:         net.Listen,
		updates:        releaseUpdates,
		replaceProcess: syscall.Exec,
		pinExecutable: func(dir string, args, env []string) error {
			return selfexe.Pin(dir, args, env, syscall.Exec)
		},
	}
}

// start serializes discovery and starts at most one server, then opens a one-use views link.
func (runtime projectRuntime) start(stdout io.Writer) error {
	return runtime.startProject(stdout, stdout, true)
}

// printLink delivers one fresh browser link as JSON, leaving all startup notices
// on the diagnostic writer so an automation client can consume stdout directly.
func (runtime projectRuntime) printLink(stdout, diagnostics io.Writer) error {
	return runtime.startProject(stdout, diagnostics, false)
}

// startProject shares server startup between the two link delivery routes.
// Only the final delivery, its opener prerequisite, and the switch of a
// server another build runs differ: a caller asking for a link has not asked
// to change which build serves the project, so only highbay switches it.
func (runtime projectRuntime) startProject(stdout, diagnostics io.Writer, openBrowser bool) error {
	if err := runtime.preflight(openBrowser); err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	state, err := runtime.admitAndDiscover(context.Background(), cwd)
	if err != nil {
		return err
	}
	client, created, err := runtime.attachProject(context.Background(), state, createOrLoadProject, confirmBuild, nil)
	if openBrowser && errors.Is(err, errOtherBuild) {
		client, err = runtime.replaceRunningBuild(context.Background(), state, diagnostics)
	}
	if created {
		err = errors.Join(err, writeProjectCreatedNotice(diagnostics))
	}
	if err != nil {
		return err
	}

	// The server answered for this project, so this shell's model provider
	// settings go to it before anything else; a refusal stops the start.
	settingsCtx, stopSettings := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopSettings()
	if err := handOverModelSettings(settingsCtx, state, modelsettings.Select(os.Environ()), diagnostics); err != nil {
		return err
	}

	linkCtx, stopLink := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopLink()
	link, err := client.BrowserLink(linkCtx)
	if err != nil {
		return err
	}
	if err := validateProjectViewsLink(state, link.URL); err != nil {
		return err
	}
	if openBrowser {
		if err := runtime.openViews(linkCtx, link.URL); err != nil {
			return fmt.Errorf("open project views: %w", err)
		}
	} else if err := json.NewEncoder(stdout).Encode(genprojectserver.NewBrowserLinkResponseBody(link)); err != nil {
		return fmt.Errorf("write project views link: %w", err)
	}
	_, err = fmt.Fprintf(diagnostics, "Highbay is running for %s at %s\n", state.Record.Directory, state.Origin())
	return err
}

// attachProject opens the project with open and waits for its authenticated
// owner. It observes only the server this command launches and leaves a
// working server under its own lifetime.
func (runtime projectRuntime) attachProject(
	parent context.Context, state *project.State, open openProject, check buildCheck, replace replaceProjectServer,
) (client *genproject.Client, created bool, err error) {
	ctx, cancel := context.WithTimeout(parent, 45*time.Second)
	defer cancel()
	type launchOutcome struct {
		ended bool
		err   error
	}
	var finished chan launchOutcome
	watch := func(wait func(context.Context) (bool, error)) {
		finished = make(chan launchOutcome, 1)
		go func() {
			ended, err := wait(ctx)
			finished <- launchOutcome{ended: ended, err: err}
			if ended || err != nil {
				cancel()
			}
		}()
	}

	var terminal string
	var daemon *projectDaemon
	client, created, err = attachOrStartProject(ctx, state, open, check, func(ctx context.Context, state *project.State) (string, error) {
		var err error
		terminal, err = runtime.startTerminal(ctx, state)
		if errors.Is(err, errProjectHerdrMissing) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			daemon, err = runtime.startDaemon(state)
			if err != nil {
				return "", err
			}
			watch(daemon.wait)
			return fmt.Sprintf("the background project server (PID %d)", daemon.process.Pid), nil
		}
		if err != nil {
			return "", err
		}
		watch(func(ctx context.Context) (bool, error) { return runtime.waitTerminal(ctx, terminal) })
		return "the project server in Herdr terminal " + terminal, nil
	}, replace)
	if finished == nil {
		return client, created, err
	}
	// Reap the launch observer on readiness, failure, or deadline.
	cancel()
	outcome := <-finished
	if daemon != nil {
		defer func() { err = errors.Join(err, daemon.log.Close()) }()
	}
	if err == nil {
		return client, created, nil
	}
	err = errors.Join(err, outcome.err)
	if !outcome.ended {
		return nil, created, err
	}
	if daemon != nil {
		output, readErr := daemon.startupOutput()
		return nil, created, endedStartError(err, "startup log", output, readErr)
	}

	// The read and removal each get their own deadline so a hung read cannot
	// leave the removal with a deadline that has already passed.
	readCtx, stopRead := context.WithTimeout(context.Background(), 5*time.Second)
	output, readErr := runtime.readTerminal(readCtx, terminal)
	stopRead()
	err = endedStartError(err, "terminal output", output, readErr)
	removeCtx, stopRemove := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopRemove()
	return nil, created, errors.Join(err, runtime.removeTerminal(removeCtx, terminal))
}

// validateProjectViewsLink confines the browser opener to the project's exact views
// address and opaque link format, without returning an untrusted URL in an error.
func validateProjectViewsLink(state *project.State, address string) error {
	token, ok := strings.CutPrefix(address, state.Origin()+"/views#link=")
	if !ok || len(token) != 64 {
		return errors.New("project server returned an invalid views link; run highbay again")
	}
	if _, err := hex.DecodeString(token); err != nil {
		return errors.New("project server returned an invalid views link; run highbay again")
	}
	return nil
}

// writeProjectCreatedNotice explains the folder-identity rule whenever the CLI creates a project.
func writeProjectCreatedNotice(stdout io.Writer) error {
	_, err := fmt.Fprintln(stdout, "Started a Highbay project for this folder. Moving or renaming this folder starts a new project.")
	return err
}

// attachOrStartProject opens the project with open, which takes its start
// lock, and holds that lock until one authenticated server answers. check
// decides whether the caller may use the build that answers; replace, when
// set, stops a running server of another build so this one starts instead.
func attachOrStartProject(
	ctx context.Context,
	state *project.State,
	open openProject,
	check buildCheck,
	launch func(context.Context, *project.State) (string, error),
	replace replaceProjectServer,
) (client *genproject.Client, created bool, err error) {
	lock, created, err := open(ctx, state)
	if err != nil {
		return nil, created, err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	inUse, err := controlplane.CardStoreInUse(state.CardsDir())
	if err != nil {
		return nil, created, err
	}
	client = projectClient(state)
	if inUse {
		identity, err := confirmProject(ctx, state, client)
		if err != nil {
			return nil, created, fmt.Errorf("%s; no second server was started: %w", projectHolder(state), err)
		}
		if err := check(identity); err == nil {
			return client, created, nil
		} else if !errors.Is(err, errOtherBuild) || replace == nil {
			return nil, created, err
		}
		if err := replace(ctx, state, client, identity); err != nil {
			return nil, created, err
		}
	}
	if err := state.RemoveRunning(); err != nil {
		return nil, created, err
	}
	listener, err := net.Listen("tcp", state.Address())
	if err != nil {
		return nil, created, takenPortError(state, err)
	}
	if err := listener.Close(); err != nil {
		return nil, created, err
	}
	description, err := launch(ctx, state)
	if err != nil {
		return nil, created, err
	}
	identity, err := confirmProject(ctx, state, client)
	if err != nil {
		return nil, created, fmt.Errorf("%s did not start answering: %w", description, err)
	}
	if err := check(identity); err != nil {
		return nil, created, err
	}
	return client, created, nil
}

// createOrLoadProject opens a project as highbay and a coding session's first
// connection do: it creates the state folder and the record when none exist,
// and otherwise loads the saved record.
func createOrLoadProject(ctx context.Context, state *project.State) (*project.Lock, bool, error) {
	lock, err := state.StartLock(ctx)
	if err != nil {
		return nil, false, err
	}
	created, err := state.Initialize(fmt.Sprintf("uid:%d", os.Geteuid()))
	if err != nil {
		return nil, created, errors.Join(err, lock.Close())
	}
	return lock, created, nil
}

// reopenProject opens only the project with ID id, as a reconnecting coding
// session does: it creates nothing, and refuses with
// project.ErrProjectReplaced a state folder that was removed, or that holds
// another project, since the session read it.
func reopenProject(id string) openProject {
	return func(ctx context.Context, state *project.State) (*project.Lock, bool, error) {
		lock, err := state.Reopen(ctx, id)
		return lock, false, err
	}
}

// takenPortError reports a listener failure without changing the project's saved address.
func takenPortError(state *project.State, listenErr error) error {
	port := state.Record.Port
	if !errors.Is(listenErr, syscall.EADDRINUSE) {
		return fmt.Errorf("project port %d could not be used; no server was started: %w", port, listenErr)
	}
	return fmt.Errorf("another program is listening on %s, the address saved for this project; no server was started; stop that program, then run highbay (lsof -nP -iTCP:%d -sTCP:LISTEN names it)", state.Address(), port)
}

// endedStartError explains a launch that ended before the server answered.
// The server's own last lines replace the attach failure, which then only reports the end's
// consequence; without readable lines, the attach failure stays and says why none are shown.
func endedStartError(attachErr error, source, output string, readErr error) error {
	if readErr != nil {
		return errors.Join(attachErr, fmt.Errorf("the project server's %s could not be read: %w", source, readErr))
	}
	lines := lastServerLines(output)
	if lines == "" {
		return errors.Join(attachErr, fmt.Errorf("the project server's %s could not be read: it showed no printable text", source))
	}
	return fmt.Errorf("the project server stopped while starting, and its last lines were:\n%s", lines)
}

// lastServerLines keeps the end of a server terminal's text within startOutputLines and
// startOutputBytes, as printable text indented under the CLI's sentence. Blank rows around
// the text are dropped; a cut long line starts with an ellipsis. Empty means nothing to show.
func lastServerLines(output string) string {
	lines := strings.Split(hc.PrintableText(output), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " ")
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	lines = lines[len(lines)-min(len(lines), startOutputLines):]
	text := strings.TrimLeft(strings.Join(lines, "\n"), "\n")
	if len(text) > startOutputBytes {
		text = text[len(text)-startOutputBytes:]
		if newline := strings.IndexByte(text, '\n'); newline >= 0 {
			text = strings.TrimLeft(text[newline+1:], "\n")
		} else {
			for len(text) > 0 && !utf8.RuneStart(text[0]) {
				text = text[1:]
			}
			text = "…" + text
		}
	}
	if text == "" {
		return ""
	}
	lines = strings.Split(text, "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = "  " + line
		}
	}
	return strings.Join(lines, "\n")
}

// projectHolder describes a held lock without claiming the listener is ready.
// Terminal metadata is optional; unavailable metadata does not change the lock's fact.
func projectHolder(state *project.State) string {
	if running, err := state.ReadRunning(); err == nil && running.Terminal != "" {
		return fmt.Sprintf("a server in Herdr terminal %s holds this project and may still be starting or stopping", running.Terminal)
	}
	return "a server holds this project and may still be starting or stopping"
}

// serve is the child server entry. stateDir is the private state folder the
// launching `highbay` found and passed with -state; project identity and address
// come from the record there, and serve never derives a folder from its own
// environment or working directory.
//
// It first pins the build it serves (pinBuild), so an install never changes it.
//
// A server asked to install a newer release shuts down exactly as on stop
// and then replaces its own process with the new executable, which serves
// the same state folder on the same address. The memory-only state of the
// old process reaches the new one through the handoff it takes first.
func (runtime projectRuntime) serve(stateDir string) (err error) {
	state, err := project.Open(stateDir)
	if err != nil {
		return err
	}
	installed, err := runtime.pinBuild(state)
	if err != nil {
		return err
	}
	handoff, _, err := takeServerHandoff()
	if err != nil {
		return err
	}
	// A failed start ends the process, which releases the lock.
	start, err := takeStartLock(state)
	if err != nil {
		return err
	}
	replacement, err := runtime.serveUntilStopped(state, installed, handoff, start)
	if replacement == nil {
		return err
	}
	if err != nil {
		// The shutdown failed: end as a stopped server, on the old build.
		return errors.Join(err, replacement.giveUp())
	}
	return replacement.become(stateDir, runtime.replaceProcess)
}

// serveUntilStopped serves the project until it is asked to stop and shuts
// down in order. installed is the path the server's build was installed at,
// which an update replaces. handoff is what the server this one replaced held
// in memory; it is empty on an ordinary start. The result names the
// executable to become when the stop was an accepted update, and nil
// otherwise. start is the start lock the replaced server passed on, released
// once this server answers; nil on an ordinary start.
func (runtime projectRuntime) serveUntilStopped(
	state *project.State, installed string, handoff serverHandoff, start *project.Lock,
) (replacement *serverReplacement, err error) {
	// Provider settings reach the server only through hand_over_model_settings: none that
	// Herdr's core environment holds may supply a live target, a verification or a check.
	herdrEnv, err := takeProviderFamilies()
	if err != nil {
		return nil, err
	}
	provider, err := newTraceProvider(context.Background(), os.Stderr, os.Getenv)
	if err != nil {
		return nil, err
	}
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = errors.Join(err, provider.Shutdown(ctx))
		otel.SetTracerProvider(previous)
	}()
	opts, err := projectServeOptions(state, os.Environ())
	if err != nil {
		return nil, err
	}
	if runtime.evalBuildCacheDir != "" {
		opts.BuildCacheDir = runtime.evalBuildCacheDir
	}
	opts.TracerProvider = provider
	if opts.Model, err = handoff.modelState(); err != nil {
		return nil, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	team, err := runtime.teamDependencies(ctx, herdrEnv)
	if err != nil {
		return nil, err
	}
	management, err := project.NewServer(state, stop, team)
	if err != nil {
		return nil, err
	}
	if err := management.RestoreBrowserSessions(handoff.Sessions); err != nil {
		return nil, err
	}
	// pending is set once, by an accepted update, before it starts the stop.
	var pending atomic.Pointer[serverReplacement]
	if runtime.updates != nil {
		updates, err := runtime.updates(installed, state.ExecutablesDir(), func(next *serverReplacement) {
			// The next server starts with the environment this one started
			// with, so it finds the same programs and settings.
			next.env = herdrEnv
			pending.Store(next)
			stop()
		})
		if err != nil {
			return nil, err
		}
		management.BindUpdates(updates)
	}
	var cp *controlplane.ControlPlane
	defer func() {
		stop()
		if cp != nil {
			// The control plane now owns the team and drains it before
			// releasing the writer lock.
			err = errors.Join(err, cp.Close())
			if replacement != nil {
				// The HTTP server and the control plane have both stopped,
				// so no request can change a session or a setting any more.
				replacement.handoff = newServerHandoff(management.BrowserSessions(), cp.ModelState())
			}
			return
		}
		err = errors.Join(err, management.Close())
	}()
	management.BindViewsOpener(runtime.openViews)
	opts.OpenViews = management.OpenViews
	opts.Team = &controlplane.TeamBinding{Owner: state.Record.Owner, Service: management}
	opts.OperationObserver = management.BeginOperation
	// A worker's open waiting read must end when the stop begins, not when
	// the HTTP server gives up waiting for it.
	opts.Stopping = ctx
	cp, err = controlplane.New(opts)
	if err != nil {
		if errors.Is(err, controlplane.ErrWorkspaceReplaced) {
			return nil, fmt.Errorf(
				"%w; restore the original folder, or move %q out of %q and run highbay in %s again to start a fresh project",
				err,
				state.Dir,
				filepath.Dir(state.Dir),
				state.Record.Directory,
			)
		}
		return nil, err
	}
	management.BindStatusReader(cp.ProjectStatus)
	management.BindArchitectTaskReader(cp.NextArchitectTask)
	management.BindShutdownWork(cp)

	listener, err := runtime.listen("tcp", state.Address())
	if err != nil {
		return nil, fmt.Errorf("project port %d is occupied: %w; stop the program listening on it, then run highbay", state.Record.Port, err)
	}
	application := http.NewServeMux()
	application.Handle("GET /views", controlplane.ViewsPage())
	application.Handle("/", controlplane.NewHTTPHandler(cp, management.Authenticate))
	server := &http.Server{Handler: management.Handler(application), ReadHeaderTimeout: 10 * time.Second}
	idleWindow := runtime.idleWindow
	if idleWindow <= 0 {
		idleWindow = projectIdleWindow
	}
	idleCtx, cancelIdle := context.WithCancel(ctx)
	idleDone := make(chan struct{})
	go func() {
		defer close(idleDone)
		management.StopWhenIdle(idleCtx, idleWindow)
	}()
	defer func() {
		cancelIdle()
		<-idleDone
	}()
	writeServeStatus(os.Stderr, listener.Addr().(*net.TCPAddr), opts)
	err = serveProjectHTTP(ctx, server, &ownedProjectListener{Listener: listener, management: management, start: start})
	return pending.Load(), err
}

// Close irreversibly revokes management access and withdraws its record before
// closing the real listener, including on a failed withdrawal. The result is stable.
func (l *ownedProjectListener) Close() error {
	l.once.Do(func() {
		revokeErr := l.management.RevokeManagement()
		l.err = errors.Join(revokeErr, l.Listener.Close())
	})
	return l.err
}

// serveProjectHTTP publishes management access only for an owned listener and drains
// accepted requests during ordered shutdown so the authorized Stop response can finish.
func serveProjectHTTP(
	ctx context.Context,
	server *http.Server,
	listener *ownedProjectListener,
) error {
	return serveProjectHTTPWithin(ctx, server, listener, projectDrainWait)
}

// serveProjectHTTPWithin is serveProjectHTTP with the time accepted requests
// get to finish once the stop begins. A request still open after drain is cut
// off by closing its connection: the stop, or the replacement of the server
// by a newer build, was already answered and must not fail because another
// request is slow.
func serveProjectHTTPWithin(
	ctx context.Context,
	server *http.Server,
	listener *ownedProjectListener,
	drain time.Duration,
) (err error) {
	defer func() { err = errors.Join(err, listener.Close()) }()
	if err := listener.management.PublishRunning(os.Getpid(), os.Getenv("HC_TERMINAL_ID")); err != nil {
		return err
	}
	// A highbay command waiting for the lock now finds this server answering.
	if listener.start != nil {
		if err := listener.start.Close(); err != nil {
			return fmt.Errorf("release the project start lock: %w", err)
		}
	}
	result := make(chan error, 1)
	go func() { result <- server.Serve(listener) }()
	var serveErr error
	select {
	case err := <-result:
		if !errors.Is(err, http.ErrServerClosed) {
			serveErr = err
		}
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), drain)
	defer cancel()
	shutdownErr := server.Shutdown(shutdownCtx)
	if shutdownErr != nil && shutdownCtx.Err() != nil {
		shutdownErr = server.Close()
	}
	return errors.Join(serveErr, shutdownErr)
}

// parseServeArgs returns the state folder named by serve's one required flag,
// -state, which the project launcher supplies; serve is an internal
// entrypoint and accepts no other option or argument.
func parseServeArgs(args []string) (string, error) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	stateDir := fs.String("state", "", "private project state folder, passed by highbay when it starts the server")
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if fs.NArg() != 0 {
		return "", fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	if *stateDir == "" {
		return "", errors.New("serve requires -state; start the project with highbay")
	}
	return *stateDir, nil
}

// discover uses physical folders and nearest records, independent of the working tree root.
func (runtime projectRuntime) discover() (*project.State, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	root, err := runtime.operatorRoot(cwd)
	if err != nil {
		return nil, err
	}
	return project.Discover(root, cwd)
}

// projectClient uses the literal project address with a private, proxy-free transport.
// Each generated management request obtains the currently published credential.
func projectClient(state *project.State) *genproject.Client {
	client := projectHTTPClient()
	teamClient := teamHTTPClient()
	return genproject.NewClient(
		managementEndpoint(state, client, (*genprojectclient.Client).Identity),
		managementEndpoint(state, client, (*genprojectclient.Client).EnsureTeam),
		managementEndpoint(state, teamClient, (*genprojectclient.Client).AttachGuide),
		managementEndpoint(state, client, (*genprojectclient.Client).Status),
		managementEndpoint(state, client, (*genprojectclient.Client).Stop),
		managementEndpoint(state, client, (*genprojectclient.Client).StopForUpgrade),
		managementEndpoint(state, updateHTTPClient(), (*genprojectclient.Client).ReplaceBuild),
		managementEndpoint(state, client, (*genprojectclient.Client).BrowserLink),
		managementEndpoint(state, client, (*genprojectclient.Client).ExchangeBrowserLink),
		managementEndpoint(state, client, (*genprojectclient.Client).GetBrowserSession),
		managementEndpoint(state, teamClient, (*genprojectclient.Client).GetUpdateStatus),
		managementEndpoint(state, updateHTTPClient(), (*genprojectclient.Client).ApplyUpdate),
	)
}

// managementEndpoint preserves generated transport behavior without printing peer-authored
// error text for one project service operation (see managementCall).
func managementEndpoint(
	state *project.State,
	client *http.Client,
	endpoint func(*genprojectclient.Client) goa.Endpoint,
) goa.Endpoint {
	return managementCall(state, client, func(doer goahttp.Doer) goa.Endpoint {
		return endpoint(genprojectclient.NewClient("http", state.Address(), doer, goahttp.RequestEncoder, goahttp.ResponseDecoder, false))
	})
}

// modelSettingsEndpoint is the management call of the highbay service's
// hand_over_model_settings, with the same credential, retry and wording as
// the project service's management calls.
func modelSettingsEndpoint(state *project.State) goa.Endpoint {
	return managementCall(state, projectHTTPClient(), func(doer goahttp.Doer) goa.Endpoint {
		return genhighbayclient.NewClient("http", state.Address(), doer, goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil).HandOverModelSettings()
	})
}

// managementCall preserves generated transport behavior without printing peer-authored
// error text. endpoint builds the generated operation on a fresh Doer for each invocation.
// Only declared error names select fixed wording; other replies name status. The CLI
// and highbay stdio's guide attachment share these errors, so a retry is worded "try
// again", which is running highbay again for one and calling the tool again for the other.
// Response status belongs to this invocation's Doer, including a changed-key retry.
// A call whose request was sent but whose answer did not arrive, or a success
// answer that could not be read, fails with an *unansweredCall: the server may
// have applied it.
func managementCall(
	state *project.State,
	client *http.Client,
	endpoint func(goahttp.Doer) goa.Endpoint,
) goa.Endpoint {
	return func(ctx context.Context, payload any) (result any, err error) {
		doer := &managementDoer{state: state, client: client}
		defer func() {
			if err != nil && doer.sent && (doer.lastStatus == 0 || doer.lastStatus/100 == 2) {
				err = &unansweredCall{err: err}
			}
		}()
		result, err = endpoint(doer)(ctx, payload)
		if err == nil {
			return result, nil
		}
		if doer.localErr != nil {
			return nil, doer.localErr
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, managementConnectionError(ctx, err)
		}
		if doer.lastStatus == 0 {
			return nil, err
		}
		if doer.missingRoute {
			return nil, errRouteMissing
		}
		var responseErr *goahttp.ClientError
		if errors.As(err, &responseErr) && responseErr.Name == "invalid_response" {
			if responseErr.Method == "hand_over_model_settings" && doer.lastStatus == http.StatusBadRequest {
				return nil, fmt.Errorf("the project server refused the model settings from this shell (HTTP %d); "+
					"each ANTHROPIC_ and OPENAI_ request setting must be at most %d characters", doer.lastStatus, modelsettings.MaxValueLength)
			}
			return nil, goahttp.ErrInvalidResponse(responseErr.Service, responseErr.Method, doer.lastStatus, "")
		}
		var unavailable *genproject.TeamUnavailable
		if errors.As(err, &unavailable) {
			return nil, fmt.Errorf("%s (HTTP %d)", teamUnavailableStep(state, unavailable.Cause), doer.lastStatus)
		}
		var upgradeBlocked *genproject.UpgradeStopRefusal
		if errors.As(err, &upgradeBlocked) {
			return nil, upgradeBlocked
		}
		var replacementRefused *genproject.BuildReplacementRefusal
		if errors.As(err, &replacementRefused) {
			return nil, replacementRefused
		}
		var serviceErr *goa.ServiceError
		if errors.As(err, &serviceErr) {
			switch serviceErr.Name {
			case "forbidden":
				return nil, fmt.Errorf("project management operation is not permitted (HTTP %d); try again", doer.lastStatus)
			case "unprocessable":
				return nil, fmt.Errorf("project management request could not be applied (HTTP %d)", doer.lastStatus)
			case "architect_active":
				return nil, errors.New("The Architect is already running in Highbay. Continue with it in Project channel.")
			case "conflict":
				return nil, fmt.Errorf("the project server did not install the update (HTTP %d): another update is in progress, "+
					"this installation cannot update itself, or a newer version is already installed; "+
					"stop the server with highbay stop, then run highbay update again", doer.lastStatus)
			case "release_unavailable":
				return nil, fmt.Errorf("the project server could not download or verify that Highbay release (HTTP %d); "+
					"check the network connection and try again", doer.lastStatus)
			}
		}
		return nil, fmt.Errorf("project server response could not be used (HTTP %d); try again", doer.lastStatus)
	}
}

// teamUnavailableStep is the fixed text for one team failure cause of attach_guide,
// the only management operation that returns one. highbay stdio calls it when a
// guide's first Highbay tool call attaches the agent, so the text names what could
// not be used, its repair, and the retry: calling the Highbay tool again.
func teamUnavailableStep(state *project.State, cause string) string {
	const retry = "then call the Highbay tool again"
	switch cause {
	case "stopping":
		return "the project server is stopping; call the Highbay tool again to start it"
	case "chorus":
		return "Highbay could not connect to Chorus. Run highbay up, " + retry
	case "hc":
		return "herdr-core (hc), which runs each agent's terminal, did not complete a terminal command; run hc server status to see the error (highbay up installs and starts it), " + retry
	case "project_state":
		return fmt.Sprintf("a file in this project's private state %s could not be used: its record (project.json), its agents folder or the guide's credential in that folder. If that file lost its permissions or owner, make it this account's and usable only by it (chmod 600 on that file, or chmod 700 on the agents folder); if it is missing or damaged, restore it from a backup; %s", state.Dir, retry)
	case "role_folder":
		return fmt.Sprintf("a team role's working folder could not be read; make sure this account can open the project folder %s and its build working folders, %s", state.Record.Directory, retry)
	}
	return "project team could not be prepared; call the Highbay tool again"
}

// projectHTTPClient keeps management requests off proxies and refuses redirects,
// including any proxy defaults inherited from the process environment.
func projectHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableKeepAlives = true
	transport.ForceAttemptHTTP2 = false
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	return &http.Client{
		Transport:     transport,
		Timeout:       time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// teamHTTPClient gives bounded team operations enough time for herdr-core and Chorus calls.
func teamHTTPClient() *http.Client {
	client := projectHTTPClient()
	client.Timeout = 50 * time.Second
	return client
}

// updateHTTPClient has no time limit of its own: apply_update answers only
// after the server downloaded, verified and installed a release and ran the
// new build's setup, and replace_build after it copied the installed build
// into its private folder. The caller's context bounds both.
func updateHTTPClient() *http.Client {
	client := projectHTTPClient()
	client.Timeout = 0
	return client
}

// managementDoer reads current authority per request and allows only one retry after
// an explicit refusal and a changed credential. It never retries an unchanged credential.
type managementDoer struct {
	state  *project.State
	client *http.Client
	// lastStatus is private to one generated endpoint invocation, never shared across calls.
	lastStatus int
	// localErr retains a private-file failure without a peer-authored error wrapper.
	localErr error
	// sent reports that a request went to the transport, so the server may
	// have received it.
	sent bool
	// missingRoute reports net/http's own not-found answer to an
	// authenticated request: the server has no route for it.
	missingRoute bool
}

// unansweredCall is a management call that may have reached the project
// server without its answer reaching this process: the connection failed or
// timed out after the request was sent, or a success answer could not be
// read. The server may have applied the call, or may still apply it.
type unansweredCall struct {
	err error
}

// Do reads authority before opening a fresh connection for this invocation.
func (d *managementDoer) Do(r *http.Request) (*http.Response, error) {
	running, err := waitForRunning(r.Context(), d.state)
	if err != nil {
		d.localErr = err
		return nil, err
	}
	r.Header.Set("Authorization", "Bearer "+running.ManagementCredential)
	d.lastStatus = 0
	d.sent = true
	response, err := d.client.Do(r)
	if response != nil {
		d.lastStatus = response.StatusCode
	}
	if err != nil {
		return nil, managementConnectionError(r.Context(), err)
	}
	if response.StatusCode != http.StatusUnauthorized {
		return d.answered(r.Context(), response)
	}
	current, readErr := d.state.ReadRunning()
	if readErr != nil || current.ManagementCredential == running.ManagementCredential {
		if readErr != nil {
			d.localErr = fmt.Errorf("project management access was refused; try again: %w", readErr)
		}
		return nil, errors.Join(errors.New("project management access was refused; try again"), d.localErr, managementConnectionError(r.Context(), response.Body.Close()))
	}
	if err := response.Body.Close(); err != nil {
		return nil, managementConnectionError(r.Context(), err)
	}
	retry := r.Clone(r.Context())
	if r.Body != nil && r.Body != http.NoBody {
		if r.GetBody == nil {
			return nil, errors.New("cannot retry management request body")
		}
		retry.Body, err = r.GetBody()
		if err != nil {
			return nil, err
		}
	}
	retry.Header.Set("Authorization", "Bearer "+current.ManagementCredential)
	d.lastStatus = 0
	response, err = d.client.Do(retry)
	if response != nil {
		d.lastStatus = response.StatusCode
	}
	if err != nil {
		return nil, managementConnectionError(r.Context(), err)
	}
	return d.answered(r.Context(), response)
}

// answered records whether an authenticated request got net/http's own
// not-found answer. The project server authenticates every /project/ request
// before routing it, so that answer means its build has no such route. The
// body stays readable for the generated decoder.
func (d *managementDoer) answered(ctx context.Context, response *http.Response) (*http.Response, error) {
	const notFound = "404 page not found\n"
	if response.StatusCode != http.StatusNotFound {
		return response, nil
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, int64(len(notFound))+1))
	if err != nil {
		return nil, managementConnectionError(ctx, errors.Join(err, response.Body.Close()))
	}
	d.missingRoute = string(body) == notFound
	response.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(body), response.Body), response.Body}
	return response, nil
}

// Error returns the call's error text.
func (e *unansweredCall) Error() string {
	return e.err.Error()
}

// Unwrap returns the call's error.
func (e *unansweredCall) Unwrap() error {
	return e.err
}

// managementConnectionError keeps malformed HTTP and transport diagnostics out of
// CLI output while retaining cancellation/deadline identity without the raw peer error.
func managementConnectionError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("project server request did not finish: %w", ctx.Err())
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("project server request did not finish: %w", context.DeadlineExceeded)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("project server request did not finish: %w", context.Canceled)
	}
	return errors.New("project server connection failed; try again")
}

// waitForRunning waits without network traffic while startup has not published access.
// Corrupt records fail immediately; absence ends at the caller's existing deadline.
func waitForRunning(ctx context.Context, state *project.State) (project.Running, error) {
	for {
		running, err := state.ReadRunning()
		if err == nil {
			return running, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return project.Running{}, err
		}
		select {
		case <-ctx.Done():
			return project.Running{}, fmt.Errorf("project server has not published management access; try again: %w", ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// errWrongProject ends attachment before any further management operation is sent.
var errWrongProject = errors.New("the saved port answered for another project")

// errRouteMissing reports that the authenticated project server has no route
// for a management request: its build does not offer that operation.
var errRouteMissing = errors.New("the running project server does not offer this request (HTTP 404)")

// errOtherBuild refuses to attach to a server another highbay build started, such as the
// one still running after an upgrade: it would serve its own tools and page, and start
// the new executable for its child processes. highbay stop accepts any build.
var errOtherBuild = errors.New("this project's server was started by another build of highbay; run highbay stop, then run this same command again")

// confirmProject verifies the typed identity before trusting a saved port's answering process.
// It accepts a server of any build, so highbay stop reaches one an earlier build started.
func confirmProject(ctx context.Context, state *project.State, client *genproject.Client) (*genproject.ProjectIdentity, error) {
	identity, err := client.Identity(ctx)
	if err != nil {
		return nil, err
	}
	if identity.ProjectID != state.Record.ID || identity.Directory != state.Record.Directory || identity.Owner != state.Record.Owner {
		return nil, errWrongProject
	}
	return identity, nil
}

// anyBuild allows attaching to a server of the caller's project whatever
// build serves it: a coding session's relay forwards its calls unchanged.
func anyBuild(*genproject.ProjectIdentity) error {
	return nil
}

// confirmBuild allows attaching only to a server started by this build.
func confirmBuild(identity *genproject.ProjectIdentity) error {
	build, err := project.BuildIdentity()
	if err != nil {
		return err
	}
	if identity.Build != build {
		return errOtherBuild
	}
	return nil
}

// startProjectTerminal delegates process lifetime to a parentless Herdr terminal.
// The server gets the state folder this command found as -state, because a Herdr terminal runs with the
// environment of Herdr's core, not this shell's, and could otherwise resolve another configuration folder.
func startProjectTerminal(
	ctx context.Context,
	state *project.State,
	findHerdr func() (string, error),
) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	hc, err := findHerdr()
	if err != nil {
		return "", err
	}
	argv := []string{"run", "--json", "--no-parent", "--bg", "--label", "highbay_project=" + state.Record.ID, "--cwd", state.Record.Directory, "--", self, "serve", "-state", state.Dir}
	command := exec.CommandContext(ctx, hc, argv...)
	command.Stdin = nil
	var stderr strings.Builder
	command.Stderr = &stderr
	raw, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("start Herdr server terminal: %w: %s; ensure Herdr is installed and hc is available", err, strings.TrimSpace(stderr.String()))
	}
	var reply struct {
		Address string `json:"address"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return "", fmt.Errorf("decode Herdr server terminal response: %w", err)
	}
	if reply.Address == "" {
		return "", errors.New("Herdr returned no server terminal address")
	}
	return reply.Address, nil
}

// errProjectHerdrMissing selects a detached launch when hc is unavailable.
var errProjectHerdrMissing = errors.New("Herdr hc is unavailable")

// projectHerdrProgram resolves the optional terminal executable without starting it.
func projectHerdrProgram() (string, error) {
	hc, err := resolveServerCompanion("hc")
	if err != nil {
		return "", errProjectHerdrMissing
	}
	return hc, nil
}

// resolveServerCompanion locates a companion executable on PATH or in the default
// standalone directory (~/.local/bin) when a desktop client starts the project
// server with a stripped GUI PATH.
func resolveServerCompanion(name string) (string, error) {
	resolved, err := exec.LookPath(name)
	if err == nil {
		return resolved, nil
	}
	if !strings.ContainsRune(name, filepath.Separator) {
		if home, homeErr := os.UserHomeDir(); homeErr == nil {
			if local, localErr := exec.LookPath(filepath.Join(home, ".local", "bin", name)); localErr == nil {
				return local, nil
			}
		}
	}
	return "", err
}

// preflightProjectStart refuses unavailable launch effects before creating project state.
func preflightProjectStart(openBrowser bool) error {
	if openBrowser {
		if _, err := projectBrowserProgram(); err != nil {
			return err
		}
	}
	return preflightProjectGit()
}

// projectBrowserProgram resolves the required platform opener without exposing a link.
func projectBrowserProgram() (string, error) {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	program, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s is required to open Highbay views; install it and make it available: %w", name, err)
	}
	return program, nil
}

// openProjectViews is the only launch whose argument is allowed to contain a one-use browser credential.
// The opener never receives the shell's model provider settings.
func openProjectViews(ctx context.Context, url string) error {
	program, err := projectBrowserProgram()
	if err != nil {
		return err
	}
	command := exec.CommandContext(ctx, program, url)
	command.Env = withoutProviderFamilies(os.Environ())
	return command.Run()
}

// waitProjectTerminal observes the owned launch while startup waits for authenticated readiness.
// Canceling its context reaps the hc observer without terminating the server.
func waitProjectTerminal(ctx context.Context, terminal string) (bool, error) {
	hc, err := projectHerdrProgram()
	if err != nil {
		return false, err
	}
	command := exec.CommandContext(ctx, hc, "wait", "--json", "--timeout", "40", terminal)
	command.Stdin = nil
	var stderr strings.Builder
	command.Stderr = &stderr
	raw, err := command.Output()
	if ctx.Err() != nil {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("observe Herdr terminal %s: %w: %s", terminal, err, strings.TrimSpace(stderr.String()))
	}
	var result struct {
		Ended bool `json:"ended"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return false, fmt.Errorf("decode Herdr terminal %s status: %w", terminal, err)
	}
	return result.Ended, nil
}

// readProjectTerminal returns the text an ended startup terminal printed, standard output and
// error in order, asking Herdr for the screen plus the history lines a start error can show.
// The terminal must still exist, so start reads it before removing it.
func readProjectTerminal(
	ctx context.Context,
	terminal string,
	findHerdr func() (string, error),
) (string, error) {
	hc, err := findHerdr()
	if err != nil {
		return "", err
	}
	command := exec.CommandContext(ctx, hc, "read", "--json", "--lines", strconv.Itoa(startOutputLines), terminal)
	command.Stdin = nil
	var stderr strings.Builder
	command.Stderr = &stderr
	raw, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("read Herdr terminal %s: %w: %s", terminal, err, strings.TrimSpace(stderr.String()))
	}
	var reply struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return "", fmt.Errorf("decode Herdr terminal %s output: %w", terminal, err)
	}
	return reply.Text, nil
}

// removeProjectTerminal removes only a startup terminal whose end the observer confirmed.
func removeProjectTerminal(ctx context.Context, terminal string) error {
	hc, err := projectHerdrProgram()
	if err != nil {
		return err
	}
	command := exec.CommandContext(ctx, hc, "rm", "--json", terminal)
	command.Stdin = nil
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("remove failed Herdr terminal %s: %w: %s", terminal, err, strings.TrimSpace(string(output)))
	}
	return nil
}
