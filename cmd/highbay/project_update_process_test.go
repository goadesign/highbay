// These tests follow an update through real processes: a server that runs
// from its pinned build binds the release the installer checked, runs that
// release's setup and becomes it, while another install keeps replacing the
// installed path; a server the operating system refuses to replace serves
// again on its own build; and a bound release that reports another version
// is refused. Only the release download is left out: the installed executable
// already reports the target version, so the real installer opens it in
// place.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	runtimepkg "runtime"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/selfexe"
)

type (
	// releaseReport is what one process of the update reports about the
	// build it runs.
	releaseReport struct {
		// Installed is the path the process says its build was installed
		// at; for setup, the program it would register.
		Installed string `json:"installed"`
		// Executable is the file the process runs.
		Executable string `json:"executable"`
		// Digest is the build identity the process reports (selfexe.Digest).
		Digest string `json:"digest"`
		// Copies lists the copy folders left in the project's copies folder
		// once the server the update became started.
		Copies []string `json:"copies,omitempty"`
		// Handoff is what the server the update became took over.
		Handoff serverHandoff `json:"handoff"`
		// HandedOver reports whether it found a handoff at all.
		HandedOver bool `json:"handed_over"`
		// Leaked reports whether the handoff's or a lock's name stayed in
		// its environment.
		Leaked bool `json:"leaked"`
		// StartLocked reports whether it held the project's start lock it
		// inherited, so that a highbay command could not take it.
		StartLocked bool `json:"start_locked"`
		// CardsLocked reports whether it held the card store's lock it
		// inherited, so that a highbay command found the project in use,
		// and whether the store was free once it released that lock.
		CardsLocked bool `json:"cards_locked"`
		// Error is why the process failed, when it did.
		Error string `json:"error,omitempty"`
	}
)

const (
	// releaseStage names, in the environment of every process of
	// TestUpdateRunsTheReleaseItChecked and TestBindReleaseRefusesAnotherVersion,
	// that the test started it: the commands the update runs then report
	// instead of running.
	releaseStage = "HIGHBAY_TEST_RELEASE_STAGE"
	// releaseDir names, in that environment, the test's folder, which holds
	// the project state folder and the reports.
	releaseDir = "HIGHBAY_TEST_RELEASE_DIR"
	// releaseVersion is the version the release reports and the update
	// installs.
	releaseVersion = "0.5.1"
)

// TestUpdateRunsTheReleaseItChecked proves what no single process can: the
// release a server checked is what runs its setup and what the server
// becomes, although another install moves the installed file aside before
// setup and replaces it before the server becomes the release. A helper
// process plays the old server with the real installer, binding, setup
// launch and replacement; its setup commands, and the server it becomes,
// report the build they run and the installed path they would register or
// update next.
//
// It starts this test executable seven times: as the old server and, on
// macOS, its private copy, as the installer's and the binding's version
// checks, as the two setup commands and as the server the update becomes.
// That takes about seven seconds on a Linux CI runner and about ten on a
// Mac laptop, where most of it is the system's first-run check of each new
// copy of this large race-built executable.
// Nothing cheaper observes which file a replaced process runs.
func TestUpdateRunsTheReleaseItChecked(t *testing.T) {
	if os.Getenv(releaseStage) == "old-server" {
		runOldServer(t)
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	dir := t.TempDir()
	for _, folder := range []string{"bin", "state", "reports", "tmp", "path"} {
		require.NoError(t, os.Mkdir(filepath.Join(dir, folder), 0o700))
	}
	installed := filepath.Join(dir, "bin", "highbay")
	raw, err := os.ReadFile(os.Args[0])
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(installed, raw, 0o755))
	release, err := executableDigest(installed)
	require.NoError(t, err)
	destination, err := filepath.EvalSymlinks(installed)
	require.NoError(t, err)

	helper := exec.CommandContext(ctx, installed, "-test.run=^TestUpdateRunsTheReleaseItChecked$")
	// The installer finds no Homebrew, and setup does not take the
	// installed path for a temporary build.
	helper.Env = append(os.Environ(),
		releaseStage+"=old-server", releaseDir+"="+dir,
		"PATH="+filepath.Join(dir, "path"), "TMPDIR="+filepath.Join(dir, "tmp"), "HIGHBAY_NPM_LAUNCHER=",
	)
	started := time.Now()
	out, err := helper.CombinedOutput()
	require.NoError(t, err, "the update failed: %s", out)
	t.Logf("the update's processes took %s", time.Since(started))

	old := readReleaseReport(t, dir, "old-server")
	assert.Equal(t, installed, old.Installed, "the old server would update a path other than its installed one")
	for _, command := range []string{"up", "setup"} {
		report := readReleaseReport(t, dir, command)
		assert.Equal(t, release, report.Digest, "%s ran the file another install put at the installed path", command)
		assert.Equal(t, destination, report.Installed, "%s would register a path other than the installed one", command)
	}
	became := readReleaseReport(t, dir, "serve")
	assert.Equal(t, release, became.Digest, "the server became the file another install put at the installed path")
	assert.Equal(t, destination, became.Installed, "the next update would replace a path other than the installed one")
	if runtimepkg.GOOS == "darwin" {
		// The server removed its own copy as it ended; the folder stays.
		copies, err := filepath.EvalSymlinks(filepath.Join(dir, "state", "executables"))
		require.NoError(t, err)
		folder := filepath.Dir(became.Executable)
		parent, err := filepath.EvalSymlinks(filepath.Dir(folder))
		require.NoError(t, err)
		assert.Equal(t, copies, parent, "the server the update became runs outside a private copy")
		assert.NotEqual(t, old.Executable, became.Executable, "the server the update became runs the old server's copy")
		assert.Equal(t, []string{filepath.Base(folder)}, became.Copies,
			"the server the update became kept a copy no process holds, or lost its own")
	}
	want, model := fixtureHandoff(t)
	require.True(t, became.HandedOver, "the server the update became found no handoff")
	assert.Equal(t, want.Sessions, became.Handoff.Sessions)
	state, err := became.Handoff.modelState()
	require.NoError(t, err)
	assertModelState(t, model, state)
	assert.False(t, became.Leaked, "the server the update became kept the handoff's name in its environment")
	assert.True(t, became.CardsLocked, "a highbay command could start a second server while the update ran")
	assert.False(t, became.StartLocked, "an update passes no start lock on: the command that asked holds it")
	current, err := os.ReadFile(installed)
	require.NoError(t, err)
	assert.Equal(t, "another install", string(current), "the test did not replace the installed path")
}

// TestRefusedReplacementServesTheOldBuildAgain proves that when the
// operating system refuses to run the build that was to replace a server, the
// server runs its own build again with the same handoff, the card store's
// lock and the build replacement's start lock still held, and gives the
// refused build up. A helper process plays the old
// server; the server it becomes again reports the build it runs.
//
// It starts this test executable three times on macOS (the old server, its
// private copy, the server it becomes again) and twice on Linux. Nothing
// cheaper observes which file a replaced process runs.
func TestRefusedReplacementServesTheOldBuildAgain(t *testing.T) {
	if os.Getenv(releaseStage) == "refused-server" {
		runRefusedServer(t)
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	dir := t.TempDir()
	for _, folder := range []string{"bin", "state", "reports", "tmp"} {
		require.NoError(t, os.Mkdir(filepath.Join(dir, folder), 0o700))
	}
	installed := filepath.Join(dir, "bin", "highbay")
	raw, err := os.ReadFile(os.Args[0])
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(installed, raw, 0o755))

	helper := exec.CommandContext(ctx, installed, "-test.run=^TestRefusedReplacementServesTheOldBuildAgain$")
	helper.Env = append(os.Environ(), releaseStage+"=refused-server", releaseDir+"="+dir, "TMPDIR="+filepath.Join(dir, "tmp"))
	out, err := helper.CombinedOutput()
	require.NoError(t, err, "the refused replacement failed: %s", out)

	old := readReleaseReport(t, dir, "old-server")
	again := readReleaseReport(t, dir, "serve")
	assert.Equal(t, old.Executable, again.Executable, "the server did not run its own build again")
	assert.Equal(t, old.Installed, again.Installed, "the next update would replace a path other than the installed one")
	want, model := fixtureHandoff(t)
	require.True(t, again.HandedOver, "the server found no handoff")
	assert.Equal(t, want.Sessions, again.Handoff.Sessions)
	state, err := again.Handoff.modelState()
	require.NoError(t, err)
	assertModelState(t, model, state)
	assert.False(t, again.Leaked)
	assert.True(t, again.CardsLocked, "a highbay command could start a second server while the server started again")
	assert.True(t, again.StartLocked, "the highbay command that asked for the replacement stopped waiting before the server answered")
	if runtimepkg.GOOS == "darwin" {
		assert.Equal(t, []string{filepath.Base(filepath.Dir(old.Executable))}, again.Copies,
			"the refused build's copy was kept, or the server lost its own")
	}
}

// TestBindReleaseRefusesAnotherVersion binds a file that reports another
// version than the update's target, as a file that another install put at
// the installed path between the installer's checks and its open does. The
// update is refused, and the bound executable, its copy on macOS and the
// installer's lock are all given up. It starts this test executable once.
func TestBindReleaseRefusesAnotherVersion(t *testing.T) {
	// The test executable then answers its version command with v0.5.1.
	t.Setenv(releaseStage, "version")
	executable, err := os.Open(os.Args[0])
	require.NoError(t, err)
	copies := filepath.Join(t.TempDir(), "executables")
	released := 0
	_, err = bindRelease(t.Context(), copies, "0.5.2", os.Args[0], executable, func() error {
		released++
		return nil
	})
	assert.ErrorContains(t, err, "reports v"+releaseVersion+", not v0.5.2")
	assert.Equal(t, 1, released, "the refused release kept the installer's lock")
	_, err = executable.Stat()
	assert.ErrorIs(t, err, os.ErrClosed, "the refused release kept the executable open")
	if runtimepkg.GOOS == "darwin" {
		entries, err := os.ReadDir(copies)
		require.NoError(t, err)
		assert.Empty(t, entries, "the refused release kept its copy")
	}
}

// runReleaseCommand runs, in a process of TestUpdateRunsTheReleaseItChecked,
// the command the update started: the version check reports the release's
// version, the setup commands report the build they run and the path they
// would register, and serve reports the server the update became. It
// returns the process's exit status.
func runReleaseCommand(command string, args []string) int {
	if command == "version" {
		_, err := fmt.Println("v" + releaseVersion)
		return exitStatus(err)
	}
	report, err := becomeReleaseCommand(command, args)
	if err != nil {
		report.Error = err.Error()
	}
	writeErr := writeReleaseReport(os.Getenv(releaseDir), command, report)
	return exitStatus(errors.Join(err, writeErr))
}

// becomeReleaseCommand starts as runWithRuntime does and describes what the
// command would act on.
func becomeReleaseCommand(command string, args []string) (report releaseReport, err error) {
	if _, err := selfexe.Adopt(); err != nil {
		return releaseReport{}, err
	}
	defer func() { err = errors.Join(err, selfexe.Release()) }()
	switch command {
	case "up":
		report.Installed, err = selfexe.Installed()
	case "setup":
		var env setupEnvironment
		env, err = processSetupEnvironment()
		report.Installed = env.executable
	case "serve":
		if len(args) != 2 || args[0] != "-state" {
			return releaseReport{}, fmt.Errorf("serve got %q", args)
		}
		report, err = describeBecameServer(args[1])
	default:
		return releaseReport{}, fmt.Errorf("the update ran %q", command)
	}
	if err != nil {
		return releaseReport{}, err
	}
	if report.Executable, err = os.Executable(); err != nil {
		return releaseReport{}, err
	}
	report.Digest, err = selfexe.Digest()
	return report, err
}

// describeBecameServer starts as serve does, in stateDir, and reports the
// handoff it takes and the copies its start left.
func describeBecameServer(stateDir string) (releaseReport, error) {
	state := &project.State{Dir: stateDir}
	installed, err := productionProjectRuntime().pinBuild(state)
	if err != nil {
		return releaseReport{}, err
	}
	report := releaseReport{Installed: installed}
	report.Handoff, report.HandedOver, err = takeServerHandoff()
	if err != nil {
		return releaseReport{}, err
	}
	start, err := takeStartLock(state)
	if err != nil {
		return releaseReport{}, err
	}
	cards, err := takeCardsLock()
	if err != nil {
		return releaseReport{}, err
	}
	for _, variable := range []string{handoffVariable, startLockVariable, cardsLockVariable} {
		_, leaked := os.LookupEnv(variable)
		report.Leaked = report.Leaked || leaked
	}
	if cards != nil {
		// A highbay command opening the project probes the card store this
		// way. The store is free once this process releases the lock, so no
		// other process held it.
		held, err := controlplane.CardStoreInUse(state.CardsDir())
		if err != nil {
			return releaseReport{}, errors.Join(err, cards.Release())
		}
		if err := cards.Release(); err != nil {
			return releaseReport{}, err
		}
		free, err := controlplane.CardStoreInUse(state.CardsDir())
		if err != nil {
			return releaseReport{}, err
		}
		report.CardsLocked = held && !free
	}
	if start != nil {
		// A highbay command opening the project tries the lock this way.
		other, err := state.TryStartLock()
		if err != nil {
			return releaseReport{}, errors.Join(err, start.Close())
		}
		report.StartLocked = other == nil
		if other != nil {
			err = other.Close()
		}
		if err := errors.Join(err, start.Close()); err != nil {
			return releaseReport{}, err
		}
	}
	if runtimepkg.GOOS == "darwin" {
		entries, err := os.ReadDir(state.ExecutablesDir())
		if err != nil {
			return releaseReport{}, err
		}
		for _, entry := range entries {
			report.Copies = append(report.Copies, entry.Name())
		}
	}
	return report, nil
}

// runOldServer plays the old server in a helper process. It pins its build
// as serve does, which on macOS replaces the process with its private copy,
// and then accepts an update to the version its installed executable
// already reports. Another install moves that file aside before setup and
// replaces the path again before the server becomes the release. On success
// it never returns: the process becomes the release.
func runOldServer(t *testing.T) {
	_, err := selfexe.Adopt()
	require.NoError(t, err)
	dir := os.Getenv(releaseDir)
	state := &project.State{Dir: filepath.Join(dir, "state")}
	installed, err := productionProjectRuntime().pinBuild(state)
	require.NoError(t, err)
	executable, err := os.Executable()
	require.NoError(t, err)
	require.NoError(t, writeReleaseReport(dir, "old-server", releaseReport{Installed: installed, Executable: executable}))

	var replacement *serverReplacement
	updates, err := releaseUpdates(installed, state.ExecutablesDir(), func(next *serverReplacement) { replacement = next })
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	release, err := updates.Install(ctx, releaseVersion)
	require.NoError(t, err)

	// Another install moves the checked file aside and puts its own at the
	// installed path: the file the release runs now has another name.
	require.NoError(t, os.Rename(installed, installed+".old"))
	require.NoError(t, os.WriteFile(installed, []byte("a third install"), 0o755))
	require.NoError(t, release.Prepare(ctx))
	// And replaces the installed path once more before the server becomes
	// the release.
	require.NoError(t, os.WriteFile(installed+".next", []byte("another install"), 0o755))
	require.NoError(t, os.Rename(installed+".next", installed))

	// An update passes no start lock on: the highbay command that asked
	// holds it.
	require.NoError(t, release.Replace(nil, fixtureMemory(t)))
	require.NotNil(t, replacement, "the release did not hand itself to the server")
	replacement.env = os.Environ()
	replacement.cards = lockCardStore(t, state)
	err = replacement.become(state.Dir, syscall.Exec)
	require.NoError(t, err, "the old server did not become the release")
}

// runRefusedServer plays, in a helper process, an old server whose
// replacement the operating system refuses to run: it pins its build as
// serve does, binds its installed file as the release, holds the card
// store's lock and the start lock as an accepted build replacement does, and
// becomes the release through an exec that fails once. On success it never
// returns: the process runs its own build again.
func runRefusedServer(t *testing.T) {
	_, err := selfexe.Adopt()
	require.NoError(t, err)
	dir := os.Getenv(releaseDir)
	state := &project.State{Dir: filepath.Join(dir, "state")}
	installed, err := productionProjectRuntime().pinBuild(state)
	require.NoError(t, err)
	executable, err := os.Executable()
	require.NoError(t, err)
	require.NoError(t, writeReleaseReport(dir, "old-server", releaseReport{Installed: installed, Executable: executable}))
	file, err := os.Open(installed)
	require.NoError(t, err)
	next, err := selfexe.Bind(state.ExecutablesDir(), installed, file)
	require.NoError(t, err)
	start, err := state.TryStartLock()
	require.NoError(t, err)
	require.NotNil(t, start)
	replacement := &serverReplacement{
		next: next, release: func() error { return nil }, start: start, cards: lockCardStore(t, state), env: os.Environ(),
	}
	replacement.handoff, err = newServerHandoff(fixtureMemory(t)).offer()
	require.NoError(t, err)
	refused := false
	err = replacement.become(state.Dir, func(program string, argv, env []string) error {
		if !refused {
			refused = true
			return syscall.ENOEXEC
		}
		return syscall.Exec(program, argv, env)
	})
	require.NoError(t, err, "the old server did not start its own build again")
}

// lockCardStore takes the lock of state's card store through a descriptor of
// its own, as the old server's control plane holds it once it shut down, and
// returns it as the lock the server passes on.
func lockCardStore(t *testing.T, state *project.State) *controlplane.CardsLock {
	t.Helper()
	require.NoError(t, os.MkdirAll(state.CardsDir(), 0o700))
	fd, err := syscall.Open(filepath.Join(state.CardsDir(), "lock"), syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC, 0o600)
	require.NoError(t, err)
	require.NoError(t, syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB))
	lock, err := controlplane.InheritCardsLock(uintptr(fd))
	require.NoError(t, err)
	return lock
}

// writeReleaseReport saves report as the report of command in dir's reports
// folder, under a temporary name first, so the test reads whole reports.
func writeReleaseReport(dir, command string, report releaseReport) error {
	raw, err := json.Marshal(report)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "reports", command+".json")
	if err := os.WriteFile(path+".next", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".next", path)
}

// readReleaseReport reads the report of command, which must have succeeded.
func readReleaseReport(t *testing.T, dir, command string) releaseReport {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "reports", command+".json"))
	require.NoError(t, err, "%s reported nothing", command)
	var report releaseReport
	require.NoError(t, json.Unmarshal(raw, &report))
	require.Empty(t, report.Error, "%s failed", command)
	return report
}

// exitStatus is a helper command's exit status for err, which it reports on
// standard error.
func exitStatus(err error) int {
	if err == nil {
		return 0
	}
	if _, writeErr := io.WriteString(os.Stderr, err.Error()+"\n"); writeErr != nil {
		return 2
	}
	return 1
}
