// This file passes a project server's memory-only state, and its hold on the
// card store's lock and, for a build replacement, the project's start lock,
// to the process that replaces it. The state travels in anonymous memory the
// next process inherits (holdHandoff), so no session credential or provider
// setting is ever written to a file, an argument or the environment.
package main

import (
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
	"syscall"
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
		// handoff holds the old server's memory-only state, prepared when
		// the replacement committed (holdHandoff). It stays close-on-exec
		// until the process is replaced, so no program the shutdown starts
		// inherits it.
		handoff *os.File
	}

	// closedStream reads the bytes a pipe or socket held when it was
	// handed over, and requires its writer to have closed it: a read that
	// would wait for more, or find more than the stream can hold, is
	// refused, so reading it neither blocks nor runs without end.
	closedStream struct {
		// fd is the stream's descriptor, in non-blocking mode.
		fd int
		// left is how many more bytes it can hold.
		left int
	}
)

const (
	// handoffVariable names, in the next server's environment, the number
	// of the inherited descriptor that holds the handoff. A later build
	// that moves the handoff elsewhere still reads this build's
	// (holdHandoff) for one release.
	handoffVariable = "HIGHBAY_HANDOFF_FD"
	// startLockVariable names, in the next server's environment, the number
	// of the inherited descriptor that holds the project's start lock.
	startLockVariable = "HIGHBAY_START_LOCK_FD"
	// cardsLockVariable names, in the next server's environment, the number
	// of the inherited descriptor that holds the card store's lock. A later
	// build that stops passing the lock on still takes it over for one
	// release, since only the build it replaces knows whether it did.
	cardsLockVariable = "HIGHBAY_CARDS_LOCK_FD"
	// nextSetupWait bounds each setup command of a newly installed build.
	// Installing a missing companion program downloads it.
	nextSetupWait = 5 * time.Minute
	// handoffPipeLimit is the most a pipe that v0.4.0 handed over can
	// hold: v0.4.0 read no more, and its pipe held less.
	handoffPipeLimit = 1 << 20
)

// errHandoffUnfinished refuses a handoff stream its writer had not closed:
// reading on would wait for it, or read without end.
var errHandoffUnfinished = errors.New("the server handoff's writer had not finished it")

// newServerHandoff encodes what the next server needs from this one.
func newServerHandoff(memory project.Handoff) serverHandoff {
	handoff := serverHandoff{Sessions: memory.Sessions, ModelSettings: map[string]map[string]string{}}
	if handoff.Sessions == nil {
		handoff.Sessions = map[string]string{}
	}
	model := memory.Model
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
// the process was started in the ordinary way. Before reading, it checks that
// the descriptor holds a finite handoff that its writer finished
// (handoffContent), so a descriptor of another kind is refused instead of
// read without end. The descriptor is closed exactly once.
func takeServerHandoff() (handoff serverHandoff, found bool, err error) {
	fd, declared, err := takeInheritedDescriptor(handoffVariable)
	if err != nil || !declared {
		return serverHandoff{}, false, err
	}
	file := os.NewFile(fd, "server handoff")
	if file == nil {
		return serverHandoff{}, false, fmt.Errorf("%s does not name an open descriptor", handoffVariable)
	}
	handoff, err = decodeServerHandoff(file)
	if err := errors.Join(err, file.Close()); err != nil {
		return serverHandoff{}, false, err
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

// Replace holds handoff for the next server (serverHandoff.offer), then
// hands the release, the handoff and, for a build replacement, the project's
// start lock to the serving server, which becomes the release once it has
// shut down. When the handoff cannot be held it returns the error and hands
// nothing over.
func (r *installedRelease) Replace(start *project.Lock, handoff project.Handoff) error {
	held, err := newServerHandoff(handoff).offer()
	if err != nil {
		return err
	}
	r.replace(&serverReplacement{next: r.next, release: r.release, start: start, handoff: held})
	return nil
}

// Close gives the bound executable and the installer's lock up.
func (r *installedRelease) Close() error {
	return errors.Join(r.next.Close(), r.release())
}

// Read reads what the stream holds and reports its end when the closed
// writer's last byte was read. A stream that would make it wait, or yields
// more than it can hold, has a writer still writing: it is unfinished.
func (s *closedStream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	// One byte past the limit tells a full stream from an overfull one.
	n, err := readRetrying(s.fd, p[:min(len(p), s.left+1)])
	switch {
	case errors.Is(err, unix.EAGAIN):
		return 0, errHandoffUnfinished
	case err != nil:
		return 0, err
	case n == 0:
		return 0, io.EOF
	case n > s.left:
		return 0, errHandoffUnfinished
	}
	s.left -= n
	return n, nil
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

// offer encodes the handoff and holds all of it in anonymous memory the next
// process can read (holdHandoff), without waiting for that process. The
// returned file stays close-on-exec; become passes it on. The caller closes
// it if the process is not replaced. An error leaves nothing open.
func (h serverHandoff) offer() (*os.File, error) {
	raw, err := json.Marshal(h)
	if err != nil {
		return nil, errors.New("encode the server handoff")
	}
	return holdHandoff(raw)
}

// decodeServerHandoff decodes the one handoff file holds, reading only what
// handoffContent proved its writer left there.
func decodeServerHandoff(file *os.File) (serverHandoff, error) {
	content, err := handoffContent(file)
	if err != nil {
		return serverHandoff{}, fmt.Errorf("read the server handoff: %w", err)
	}
	var handoff serverHandoff
	dec := json.NewDecoder(content)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&handoff); err != nil {
		if errors.Is(err, errHandoffUnfinished) {
			return serverHandoff{}, fmt.Errorf("read the server handoff: %w", err)
		}
		// A decoding error may quote a credential.
		return serverHandoff{}, errors.New("the server handoff is not valid")
	}
	switch err := dec.Decode(&struct{}{}); {
	case errors.Is(err, io.EOF):
		return handoff, nil
	case errors.Is(err, errHandoffUnfinished):
		return serverHandoff{}, fmt.Errorf("read the server handoff: %w", err)
	}
	return serverHandoff{}, errors.New("the server handoff has trailing data")
}

// readClosedStream returns the content of a pipe or socket whose writer
// closed it before it was handed over, and which holds at most limit bytes:
// its kernel buffer size, or handoffPipeLimit. Its reads never wait.
func readClosedStream(file *os.File, limit int) (io.Reader, error) {
	fd := int(file.Fd())
	if err := unix.SetNonblock(fd, true); err != nil {
		return nil, fmt.Errorf("read the handoff without waiting: %w", err)
	}
	return &closedStream{fd: fd, left: limit}, nil
}

// readRetrying is one read of fd, repeated when a signal interrupts it.
func readRetrying(fd int, p []byte) (int, error) {
	for {
		n, err := unix.Read(fd, p)
		if !errors.Is(err, syscall.EINTR) {
			return max(n, 0), err
		}
	}
}

// become replaces this process with the bound executable serving stateDir,
// through replace, and passes the prepared handoff, the card store's lock and
// any start lock on. The executable runs as bound, with no second exec and no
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
	env, err := r.passOn()
	if err != nil {
		return errors.Join(err, r.giveUp())
	}
	args := []string{"serve", "-state", stateDir}
	err = r.next.Become(args, env, replace)
	// Reached only when the process was not replaced. Until then the
	// handoff, the locks and the installer's lock must stay open.
	runtime.KeepAlive(r.release)
	refused := fmt.Errorf("replace the project server: %w", err)
	if err := errors.Join(r.next.Close(), r.release()); err != nil {
		return errors.Join(refused, err, r.handoff.Close(), r.releaseLocks())
	}
	err = selfexe.Restart(args, env, replace)
	runtime.KeepAlive(r.handoff)
	return errors.Join(refused, err, r.handoff.Close(), r.releaseLocks())
}

// passOn lets the next process inherit the handoff, the card store's lock
// and any start lock, and returns the environment it starts with: the
// variables that name them and r.env without any earlier value of those
// variables.
func (r *serverReplacement) passOn() ([]string, error) {
	// Fd puts the descriptor in blocking mode, as the next process expects
	// of one it inherits; clearing close-on-exec is what makes it inherited.
	handoff := r.handoff.Fd()
	if _, err := unix.FcntlInt(handoff, unix.F_SETFD, 0); err != nil {
		return nil, fmt.Errorf("pass the server handoff on: %w", err)
	}
	cards, err := r.cards.Inherit()
	if err != nil {
		return nil, err
	}
	env := []string{
		handoffVariable + "=" + strconv.FormatUint(uint64(handoff), 10),
		cardsLockVariable + "=" + strconv.FormatUint(uint64(cards), 10),
	}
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

// giveUp gives the bound executable, the installer's lock, the handoff and
// the locks up, when the server does not become the release.
func (r *serverReplacement) giveUp() error {
	return errors.Join(r.next.Close(), r.release(), r.handoff.Close(), r.releaseLocks())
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
