// This file passes a project server's memory-only state, and its hold on the
// card store's lock and, for a build replacement, the project's start lock,
// to the process that replaces it. The state travels through an anonymous
// pipe the next process inherits, so no session credential or provider
// setting is ever written to a file, an argument or the environment.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/modelsettings"
	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/selfexe"
	"github.com/goadesign/highbay/internal/selfupdate"
)

type (
	// serverHandoff is what a project server holds in memory only and the
	// server replacing it needs so that open pages and model use continue:
	// the browser sessions and the control plane's model state. Everything
	// else the next server reads from the project's state folder or derives
	// from the environment it starts with, as on any start.
	serverHandoff struct {
		// Sessions maps each open browser session's credential to its
		// session id.
		Sessions map[string]string `json:"sessions"`
		// ModelSettings maps each provider whose request settings are held
		// to those settings, by variable name.
		ModelSettings map[string]map[string]string `json:"model_settings"`
		// ModelConnection is the model choice; nil when none was chosen.
		ModelConnection *genhighbay.ModelEndpoint `json:"model_connection,omitempty"`
	}

	// installedRelease is a build bound as exact bytes (selfexe.Bind) while
	// the server still serves: the release an update installed, as the
	// installer checked it, or the file the installed path holds when a
	// highbay command asks the server to become it. Its setup and the
	// server it becomes run those bytes, whatever the installed path holds
	// by then. It implements project.InstalledRelease.
	installedRelease struct {
		// next is the bound executable.
		next *selfexe.Image
		// release gives up the installer's lock on the installed path's
		// folder, and does nothing for a build no installer installed.
		release func() error
		// replace hands the release to the serving server, which becomes it
		// once it has shut down.
		replace func(*serverReplacement)
	}

	// serverReplacement is an accepted update or build replacement: the
	// bound executable the server becomes once it has shut down.
	serverReplacement struct {
		// next is the bound executable to run.
		next *selfexe.Image
		// release gives up the installer's lock on the installed path's
		// folder. Replacing the process releases it too, so it is called
		// only when that fails.
		release func() error
		// start is the project's start lock when a build replacement
		// committed, and nil for an update. The next server inherits it and
		// closes it once it answers, which the highbay command that asked
		// for the replacement waits for.
		start *project.Lock
		// cards is the card store's lock, kept held when the control plane
		// shut down (ControlPlane.HandOverCardsLock). The next server opens
		// its card store with it, so no highbay command starts a second
		// server while this one is replaced. It is nil until the shutdown
		// finished, and stays nil when the shutdown failed.
		cards *controlplane.CardsLock
		// env is the environment the next server starts with.
		env []string
		// handoff is the old server's memory-only state, collected after
		// its last request finished.
		handoff serverHandoff
	}
)

const (
	// handoffVariable names, in the next server's environment, the number
	// of the inherited descriptor that holds the handoff.
	handoffVariable = "HIGHBAY_HANDOFF_FD"
	// startLockVariable names, in the next server's environment, the number
	// of the inherited descriptor that holds the project's start lock.
	startLockVariable = "HIGHBAY_START_LOCK_FD"
	// cardsLockVariable names, in the next server's environment, the number
	// of the inherited descriptor that holds the card store's lock. A later
	// build that stops passing the lock on still takes it over for one
	// release, since only the build it replaces knows whether it did.
	cardsLockVariable = "HIGHBAY_CARDS_LOCK_FD"
	// handoffLimit bounds what the next server reads. A handoff is a few
	// kilobytes; anything near this size is not one.
	handoffLimit = 1 << 20
	// handoffWriteWait bounds the one write of the handoff. The pipe has no
	// reader until the next process starts, so a handoff larger than the
	// pipe holds can never be written; it fails after this wait instead of
	// blocking the restart.
	handoffWriteWait = 2 * time.Second
	// nextSetupWait bounds each setup command of a newly installed build.
	// Installing a missing companion program downloads it.
	nextSetupWait = 5 * time.Minute
)

// newServerHandoff collects what the next server needs from this one.
func newServerHandoff(sessions map[string]string, model controlplane.ModelState) serverHandoff {
	handoff := serverHandoff{Sessions: sessions, ModelSettings: map[string]map[string]string{}}
	if handoff.Sessions == nil {
		handoff.Sessions = map[string]string{}
	}
	for _, settings := range model.Settings {
		values := map[string]string{}
		for _, entry := range settings.Environ() {
			name, value, _ := strings.Cut(entry, "=")
			values[name] = value
		}
		handoff.ModelSettings[settings.Provider()] = values
	}
	if kind := model.Connection.Kind(); kind != "" && kind != genhighbay.ModelEndpointKindNone {
		handoff.ModelConnection = &model.Connection
	}
	return handoff
}

// takeServerHandoff reads the handoff a replaced server left for this
// process, and removes its name from the environment so that no program this
// server starts sees it. It returns the zero handoff, and found false, when
// the process was started in the ordinary way. The descriptor is read to its
// end and closed exactly once.
func takeServerHandoff() (handoff serverHandoff, found bool, err error) {
	fd, declared, err := takeInheritedDescriptor(handoffVariable)
	if err != nil || !declared {
		return serverHandoff{}, false, err
	}
	file := os.NewFile(fd, "server handoff")
	if file == nil {
		return serverHandoff{}, false, fmt.Errorf("%s does not name an open descriptor", handoffVariable)
	}
	raw, readErr := io.ReadAll(io.LimitReader(file, handoffLimit+1))
	if err := errors.Join(readErr, file.Close()); err != nil {
		return serverHandoff{}, false, fmt.Errorf("read the server handoff: %w", err)
	}
	if len(raw) > handoffLimit {
		return serverHandoff{}, false, errors.New("the server handoff is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&handoff); err != nil {
		// A decoding error may quote a credential.
		return serverHandoff{}, false, errors.New("the server handoff is not valid")
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return serverHandoff{}, false, errors.New("the server handoff has trailing data")
	}
	return handoff, true, nil
}

// takeStartLock takes over the project start lock the server this one
// replaced held across exec for a build replacement, and removes its name
// from the environment so that no program this server starts sees it. It
// returns nil on an ordinary start, where the highbay command that started
// this server holds the lock until the server answers, and after an update,
// which passes no start lock on.
func takeStartLock(state *project.State) (*project.Lock, error) {
	fd, declared, err := takeInheritedDescriptor(startLockVariable)
	if err != nil || !declared {
		return nil, err
	}
	return state.InheritStartLock(fd)
}

// takeCardsLock takes over the card store's lock the server this one
// replaced held across exec, and removes its name from the environment so
// that no program this server starts sees it. The control plane confirms
// that it is the project's current lock when it opens the card store. It
// returns nil on an ordinary start, and after an update from a build that
// did not pass the lock on.
func takeCardsLock() (*controlplane.CardsLock, error) {
	fd, declared, err := takeInheritedDescriptor(cardsLockVariable)
	if err != nil || !declared {
		return nil, err
	}
	return controlplane.InheritCardsLock(fd)
}

// takeInheritedDescriptor reads and removes variable, which the server this
// process replaced through exec set to the number of a descriptor it passed
// on. It reports false when the process was started without it.
func takeInheritedDescriptor(variable string) (fd uintptr, declared bool, err error) {
	value, declared := os.LookupEnv(variable)
	if !declared {
		return 0, false, nil
	}
	if err := os.Unsetenv(variable); err != nil {
		return 0, false, fmt.Errorf("remove %s from the environment: %w", variable, err)
	}
	number, err := strconv.ParseUint(value, 10, 31)
	if err != nil || number < 3 {
		return 0, false, fmt.Errorf("%s does not name an inherited descriptor", variable)
	}
	return uintptr(number), true, nil
}

// releaseUpdates binds the server's version and the published releases of
// github.com/goadesign/highbay for exe, the path the server's build was
// installed at (selfexe.Installed). An update replaces that file, never the
// private copy a macOS server runs, and binds what it installed in copies,
// the project's executable copies folder. replace receives an accepted
// update's replacement.
func releaseUpdates(exe, copies string, replace func(*serverReplacement)) (project.UpdateDependencies, error) {
	version := buildVersion()
	source := selfupdate.DefaultReleaseSource()
	return project.UpdateDependencies{
		Version: version,
		Latest:  source.Latest,
		CanAutoUpdate: func() (bool, string) {
			return selfupdate.CanAutoUpdate(exe, version, os.Getenv)
		},
		Install: func(ctx context.Context, target string) (project.InstalledRelease, error) {
			next, executable, release, err := selfupdate.Install(ctx, source, target, exe, io.Discard)
			if err != nil {
				return nil, err
			}
			installed, err := bindRelease(ctx, copies, target, next, executable, release)
			if err != nil {
				return nil, err
			}
			installed.replace = replace
			return installed, nil
		},
		BindInstalled: func() (project.ReplacementBuild, string, error) {
			return bindInstalled(copies, exe, replace)
		},
	}, nil
}

// bindInstalled binds the file exe holds now in copies and returns it with
// the digest of the bytes it bound, which is what the server becomes if it
// accepts. No installer ran, so the build holds no installer's lock and
// runs no setup.
func bindInstalled(copies, exe string, replace func(*serverReplacement)) (*installedRelease, string, error) {
	file, err := os.Open(exe)
	if err != nil {
		return nil, "", fmt.Errorf("open the installed highbay: %w", err)
	}
	image, err := selfexe.Bind(copies, exe, file)
	if err != nil {
		return nil, "", err
	}
	digest, err := image.Digest()
	if err != nil {
		return nil, "", errors.Join(err, image.Close())
	}
	noInstallerLock := func() error { return nil }
	return &installedRelease{next: image, release: noInstallerLock, replace: replace}, digest, nil
}

// bindRelease binds executable, which the installer left installed at next,
// in copies (selfexe.Bind) and checks that the bound executable reports
// target, so a file another install put at next between the installer's
// checks and its open is refused. release gives up the installer's lock.
// Every failure gives the executable and the lock up.
func bindRelease(
	ctx context.Context, copies, target, next string, executable *os.File, release func() error,
) (*installedRelease, error) {
	image, err := selfexe.Bind(copies, next, executable)
	if err != nil {
		return nil, errors.Join(err, release())
	}
	reported, err := selfupdate.CommandVersion(ctx, next, func(ctx context.Context) *exec.Cmd {
		return image.Command(ctx, os.Environ(), "version")
	})
	if err == nil && reported != target {
		err = fmt.Errorf("the installed Highbay reports v%s, not v%s", reported, target)
	}
	if err != nil {
		return nil, errors.Join(err, image.Close(), release())
	}
	return &installedRelease{next: image, release: release}, nil
}

// Prepare runs the bound executable's own setup, which registers the
// installed path, never the executable it runs.
func (r *installedRelease) Prepare(ctx context.Context) error {
	// Setup output can name private paths. Keep it out of the server output.
	return setupUpdatedHighbay(ctx, r.next.Command, nextSetupWait, nil)
}

// Replace hands the release, and for a build replacement the project's
// start lock, to the serving server, which becomes the release once it has
// shut down.
func (r *installedRelease) Replace(start *project.Lock) {
	r.replace(&serverReplacement{next: r.next, release: r.release, start: start})
}

// Close gives the bound executable and the installer's lock up.
func (r *installedRelease) Close() error {
	return errors.Join(r.next.Close(), r.release())
}

// modelState returns the model state the handoff carries, checking each
// provider's settings as a hand-over from the highbay command is checked.
func (h serverHandoff) modelState() (controlplane.ModelState, error) {
	var state controlplane.ModelState
	for _, provider := range modelsettings.Providers() {
		values, held := h.ModelSettings[provider.Name]
		if !held {
			continue
		}
		settings, err := modelsettings.New(provider.Name, values)
		if err != nil {
			// The error may quote a value.
			return controlplane.ModelState{}, fmt.Errorf("the handed-over %s settings are not valid", provider.Name)
		}
		state.Settings = append(state.Settings, settings)
	}
	if len(state.Settings) != len(h.ModelSettings) {
		return controlplane.ModelState{}, errors.New("the handoff holds settings of an unknown model provider")
	}
	if h.ModelConnection != nil {
		state.Connection = *h.ModelConnection
	}
	return state, nil
}

// offer writes the handoff into a new pipe and returns the pipe's read end,
// which the next process inherits, and the environment entry that names it.
// The write end is closed before it returns, so the reader sees the end of
// the handoff. The caller keeps the returned file open until it replaces
// this process, and closes it if it does not.
func (h serverHandoff) offer() (*os.File, string, error) {
	raw, err := json.Marshal(h)
	if err != nil {
		return nil, "", errors.New("encode the server handoff")
	}
	read, write, err := os.Pipe()
	if err != nil {
		return nil, "", fmt.Errorf("open the server handoff pipe: %w", err)
	}
	fail := func(err error) (*os.File, string, error) {
		return nil, "", errors.Join(err, write.Close(), read.Close())
	}
	if err := write.SetWriteDeadline(time.Now().Add(handoffWriteWait)); err != nil {
		return fail(fmt.Errorf("bound the server handoff write: %w", err))
	}
	if _, err := write.Write(raw); err != nil {
		return fail(fmt.Errorf("the server handoff (%d bytes) does not fit in a pipe: %w", len(raw), err))
	}
	if err := write.Close(); err != nil {
		return nil, "", errors.Join(fmt.Errorf("close the server handoff pipe: %w", err), read.Close())
	}
	// Fd puts the descriptor in blocking mode, as the next process expects of
	// one it inherits; clearing close-on-exec is what makes it inherited.
	fd := read.Fd()
	if _, err := unix.FcntlInt(fd, unix.F_SETFD, 0); err != nil {
		return nil, "", errors.Join(fmt.Errorf("pass the server handoff pipe on: %w", err), read.Close())
	}
	return read, handoffVariable + "=" + strconv.FormatUint(uint64(fd), 10), nil
}

// become replaces this process with the bound executable serving stateDir,
// through replace, and passes the handoff, the card store's lock and any
// start lock on. The executable runs as bound, with no second exec and no
// open of the installed path. It is called only after the control plane shut
// down and handed its card store's lock over.
//
// When the operating system refuses to run it, no code of the new build ran
// and nothing in the project changed since this server shut down: the
// executable and the installer's lock are given up, and this server's own
// build is started again with the same handoff and locks (selfexe.Restart),
// so it serves the project as before. become returns only when that failed
// too; it then releases the locks, the process ends as a stopped server
// would, and the next highbay starts the installed build.
func (r *serverReplacement) become(stateDir string, replace func(program string, argv, env []string) error) error {
	read, entry, err := r.handoff.offer()
	if err != nil {
		return errors.Join(err, r.giveUp())
	}
	env, err := r.passLocks(entry)
	if err != nil {
		return errors.Join(err, read.Close(), r.giveUp())
	}
	args := []string{"serve", "-state", stateDir}
	err = r.next.Become(args, env, replace)
	// Reached only when the process was not replaced. Until then the pipe,
	// the locks and the installer's lock must stay open.
	runtime.KeepAlive(r.release)
	refused := fmt.Errorf("replace the project server: %w", err)
	if err := errors.Join(r.next.Close(), r.release()); err != nil {
		return errors.Join(refused, err, read.Close(), r.releaseLocks())
	}
	err = selfexe.Restart(args, env, replace)
	runtime.KeepAlive(read)
	return errors.Join(refused, err, read.Close(), r.releaseLocks())
}

// passLocks lets the next process inherit the card store's lock and any
// start lock, and returns the environment it starts with: entry, which
// names the handoff, the variables that name the locks, and r.env without
// any earlier value of those variables.
func (r *serverReplacement) passLocks(entry string) ([]string, error) {
	cards, err := r.cards.Inherit()
	if err != nil {
		return nil, err
	}
	env := []string{entry, cardsLockVariable + "=" + strconv.FormatUint(uint64(cards), 10)}
	if r.start != nil {
		start, err := r.start.Inherit()
		if err != nil {
			return nil, err
		}
		env = append(env, startLockVariable+"="+strconv.FormatUint(uint64(start), 10))
	}
	for _, kv := range r.env {
		switch name, _, _ := strings.Cut(kv, "="); name {
		case handoffVariable, cardsLockVariable, startLockVariable:
		default:
			env = append(env, kv)
		}
	}
	return env, nil
}

// giveUp gives the bound executable, the installer's lock and the locks up,
// when the server does not become the release.
func (r *serverReplacement) giveUp() error {
	return errors.Join(r.next.Close(), r.release(), r.releaseLocks())
}

// releaseLocks releases the card store's lock, when the shutdown handed it
// over, and any start lock, so the next highbay command may open the
// project.
func (r *serverReplacement) releaseLocks() error {
	var cardsErr, startErr error
	if r.cards != nil {
		cardsErr = r.cards.Release()
	}
	if r.start != nil {
		startErr = r.start.Close()
	}
	return errors.Join(cardsErr, startErr)
}
