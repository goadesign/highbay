// This file proves on macOS which copy folders Pin removes, what the copy it
// starts from holds, and which inherited descriptors Adopt refuses.
package selfexe

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// errReplaceRefused is the error the tests' replace function returns in
// place of replacing the test process.
var errReplaceRefused = errors.New("replace refused by the test")

// TestPinRemovesOnlyCopiesNoProcessHolds runs Pin over a copies folder that
// holds every kind of entry. Pin removes the copy folders whose creator ended
// before or after making the lock, keeps the one a live process holds, never
// touches an entry that is not a copy folder by name and type, and never
// follows a link. The copy it starts from holds the bytes of the running
// build and a lock that the program it becomes inherits; when that program
// does not start, Pin removes the copy.
func TestPinRemovesOnlyCopiesNoProcessHolds(t *testing.T) {
	dir := t.TempDir()
	copies := filepath.Join(dir, "executables")
	require.NoError(t, os.Mkdir(copies, 0o700))
	outside := filepath.Join(dir, "outside")
	require.NoError(t, os.Mkdir(outside, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "keep"), []byte("kept"), 0o600))
	name := func(n int) string { return copyPrefix + strings.Repeat(strconv.Itoa(n), 2*copyIDBytes) }

	// The creator ended before it made the lock file.
	noLock := filepath.Join(copies, name(1))
	require.NoError(t, os.Mkdir(noLock, 0o700))
	// The creator, or the last process that ran the copy, ended after.
	unlocked := filepath.Join(copies, name(2))
	require.NoError(t, os.Mkdir(unlocked, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(unlocked, lockName), []byte("/installed/highbay"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(unlocked, executableName), []byte("an old build"), 0o700))
	// A live process holds this copy.
	held := filepath.Join(copies, name(3))
	require.NoError(t, os.Mkdir(held, 0o700))
	holder, err := os.Create(filepath.Join(held, lockName))
	require.NoError(t, err)
	defer holder.Close()
	require.NoError(t, unix.Flock(int(holder.Fd()), unix.LOCK_SH))
	// Entries that are not copy folders stay as they are.
	untouched := map[string]func(path string) error{
		"notes.txt":              func(path string) error { return os.WriteFile(path, nil, 0o600) },
		copyPrefix + "zz":        func(path string) error { return os.Mkdir(path, 0o700) },
		strings.ToUpper(name(4)): func(path string) error { return os.Mkdir(path, 0o700) },
		copyPrefix + strings.Repeat("a", 2*copyIDBytes): func(path string) error { return os.WriteFile(path, nil, 0o600) },
		name(5): func(path string) error { return os.Symlink(outside, path) },
		name(6): func(path string) error {
			if err := os.Mkdir(path, 0o700); err != nil {
				return err
			}
			return os.Symlink(filepath.Join(outside, "keep"), filepath.Join(path, lockName))
		},
	}
	for entry, create := range untouched {
		require.NoError(t, create(filepath.Join(copies, entry)), entry)
	}

	self, err := os.Executable()
	require.NoError(t, err)
	running, err := os.ReadFile(self)
	require.NoError(t, err)
	var started []string
	err = Pin(copies, []string{"serve", "-state", dir}, []string{"KEEP=1", copyVariable + "=99"},
		func(program string, argv, env []string) error {
			started = argv
			copied, err := os.ReadFile(program)
			require.NoError(t, err)
			assert.True(t, bytes.Equal(running, copied), "the copy does not hold the running build")
			assert.Equal(t, []string{program, "serve", "-state", dir}, argv)
			require.NotEmpty(t, env)
			value, found := strings.CutPrefix(env[0], copyVariable+"=")
			require.True(t, found, "the copy variable is not first in %v", env)
			assert.Equal(t, []string{"KEEP=1"}, env[1:], "Pin kept an earlier copy variable or dropped another entry")
			fd, err := strconv.Atoi(value)
			require.NoError(t, err)
			flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
			require.NoError(t, err)
			assert.Zero(t, flags&unix.FD_CLOEXEC, "the program Pin starts would not inherit the copy's lock")
			var inherited, named unix.Stat_t
			require.NoError(t, unix.Fstat(fd, &inherited))
			require.NoError(t, unix.Stat(filepath.Join(filepath.Dir(program), lockName), &named))
			assert.Equal(t, named.Ino, inherited.Ino, "the descriptor is not the copy's lock")
			recorded, err := os.ReadFile(filepath.Join(filepath.Dir(program), lockName))
			require.NoError(t, err)
			assert.Equal(t, self, string(recorded))
			assertLocked(t, filepath.Join(filepath.Dir(program), lockName))
			return errReplaceRefused
		})
	require.ErrorIs(t, err, errReplaceRefused)
	require.NotEmpty(t, started, "Pin never tried to start its copy")
	assert.NoDirExists(t, filepath.Dir(started[0]), "Pin kept the copy of a server that did not start")
	assert.NoDirExists(t, noLock)
	assert.NoDirExists(t, unlocked)
	assert.DirExists(t, held, "Pin removed a copy a live process holds")
	for entry := range untouched {
		_, err := os.Lstat(filepath.Join(copies, entry))
		assert.NoError(t, err, "Pin removed %s, which is not a copy folder", entry)
	}
	kept, err := os.ReadFile(filepath.Join(outside, "keep"))
	require.NoError(t, err)
	assert.Equal(t, "kept", string(kept), "Pin followed a link out of the copies folder")
}

// TestPinRefusesACopiesFolderOthersCanChange keeps a server from running a
// copy from a folder another account can write to, or from a link.
func TestPinRefusesACopiesFolderOthersCanChange(t *testing.T) {
	for _, tc := range []struct {
		name   string
		create func(t *testing.T, copies string)
	}{
		{name: "open to others", create: func(t *testing.T, copies string) {
			require.NoError(t, os.Mkdir(copies, 0o700))
			require.NoError(t, os.Chmod(copies, 0o755))
		}},
		{name: "link", create: func(t *testing.T, copies string) {
			target := filepath.Join(filepath.Dir(copies), "elsewhere")
			require.NoError(t, os.Mkdir(target, 0o700))
			require.NoError(t, os.Symlink(target, copies))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copies := filepath.Join(t.TempDir(), "executables")
			tc.create(t, copies)
			err := Pin(copies, nil, nil, func(string, []string, []string) error {
				t.Error("Pin started a copy from a folder others can change")
				return errReplaceRefused
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "only this account can open")
		})
	}
}

// TestConcurrentPinsKeepEachOthersCopies starts two Pins at once. Each
// cleanup runs while the other copy exists, and neither removes it.
func TestConcurrentPinsKeepEachOthersCopies(t *testing.T) {
	copies := filepath.Join(t.TempDir(), "executables")
	// Both callers wait inside replace until the other has created its copy,
	// so each copy exists while the other Pin's cleanup could run.
	var created sync.WaitGroup
	created.Add(2)
	programs := make(chan string, 2)
	var pins sync.WaitGroup
	for range 2 {
		pins.Add(1)
		go func() {
			defer pins.Done()
			err := Pin(copies, nil, nil, func(program string, _, _ []string) error {
				programs <- program
				created.Done()
				created.Wait()
				_, err := os.Stat(program)
				assert.NoError(t, err, "a concurrent Pin removed a copy it did not create")
				return errReplaceRefused
			})
			assert.ErrorIs(t, err, errReplaceRefused)
		}()
	}
	pins.Wait()
	close(programs)
	var started []string
	for program := range programs {
		started = append(started, program)
	}
	require.Len(t, started, 2)
	assert.NotEqual(t, started[0], started[1], "two servers shared one copy")
}

// TestCopyExecutableReadsTheOpenedFile proves the copy holds the build Pin
// opened even when an install replaces the path before the copy is made.
func TestCopyExecutableReadsTheOpenedFile(t *testing.T) {
	dir := t.TempDir()
	installed := filepath.Join(dir, "highbay")
	require.NoError(t, os.WriteFile(installed, []byte("the build that serves"), 0o755))
	source, err := os.Open(installed)
	require.NoError(t, err)
	defer source.Close()
	require.NoError(t, os.WriteFile(installed+".next", []byte("a newer build"), 0o755))
	require.NoError(t, os.Rename(installed+".next", installed))

	copies := filepath.Join(dir, "executables")
	root, err := openCopies(copies)
	require.NoError(t, err)
	defer root.Close()
	require.NoError(t, root.Mkdir("copy", 0o700))
	require.NoError(t, copyExecutable(source, root, "copy"))
	copied, err := os.ReadFile(filepath.Join(copies, "copy", executableName))
	require.NoError(t, err)
	assert.Equal(t, "the build that serves", string(copied))
}

// TestCopiesOfInterruptedServersGoAtTheNextStart kills a server, as a crash
// does, so its copy stays. The next server's start removes it. A reset then
// removes the whole copies folder under that running server, which still
// stops cleanly. It starts this test binary twice (about 100 ms).
func TestCopiesOfInterruptedServersGoAtTheNextStart(t *testing.T) {
	dir := t.TempDir()
	copies := filepath.Join(dir, "executables")
	reports := filepath.Join(dir, "reports")
	require.NoError(t, os.Mkdir(reports, 0o700))
	crashed := startServer(t, os.Args[0], copies, reports)
	left := filepath.Dir(crashed.report(t).Executable)
	crashed.kill(t)
	assert.DirExists(t, left)

	next := startServer(t, os.Args[0], copies, reports)
	next.report(t)
	assert.NoDirExists(t, left, "the next start kept the copy of a server that crashed")
	require.NoError(t, os.RemoveAll(copies))
	next.stop(t)
}

// TestCopyExecutableCopiesBytesAcrossVolumes copies an executable from the
// sealed system volume, which no clone reaches from a temporary folder on the
// data volume, so the byte copy runs and the copy gets its own private mode.
func TestCopyExecutableCopiesBytesAcrossVolumes(t *testing.T) {
	const system = "/bin/sh"
	opened, err := os.Open(system)
	require.NoError(t, err)
	defer opened.Close()
	probe := t.TempDir()
	folder, err := os.Open(probe)
	require.NoError(t, err)
	defer folder.Close()
	switch err := unix.Fclonefileat(int(opened.Fd()), int(folder.Fd()), "probe", 0); {
	case err == nil:
		t.Skipf("%s clones into a temporary folder here, so no byte copy would run", system)
	case !errors.Is(err, unix.EXDEV) && !errors.Is(err, unix.ENOTSUP) && !errors.Is(err, unix.EOPNOTSUPP):
		require.NoError(t, err)
	}

	copies := filepath.Join(t.TempDir(), "executables")
	root, err := openCopies(copies)
	require.NoError(t, err)
	defer root.Close()
	require.NoError(t, root.Mkdir("copy", 0o700))
	require.NoError(t, copyExecutable(opened, root, "copy"))
	want, err := os.ReadFile(system)
	require.NoError(t, err)
	copied := filepath.Join(copies, "copy", executableName)
	got, err := os.ReadFile(copied)
	require.NoError(t, err)
	assert.True(t, bytes.Equal(want, got), "the byte copy differs from its source")
	info, err := os.Stat(copied)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

// TestAdoptRefusesWhatIsNotItsCopysLock checks every way the copy variable
// can fail to name the lock beside this process's executable. Each refusal
// removes the variable and adopts nothing.
func TestAdoptRefusesWhatIsNotItsCopysLock(t *testing.T) {
	other, err := os.Create(filepath.Join(t.TempDir(), lockName))
	require.NoError(t, err)
	defer other.Close()
	for _, tc := range []struct {
		name  string
		value func(t *testing.T) string
		want  string
	}{
		{name: "not a number", value: func(*testing.T) string { return "lock" }, want: "does not name an inherited descriptor"},
		{name: "standard descriptor", value: func(*testing.T) string { return "2" }, want: "does not name an inherited descriptor"},
		{name: "another file", value: func(t *testing.T) string {
			fd, err := syscall.Dup(int(other.Fd()))
			require.NoError(t, err)
			return strconv.Itoa(fd)
		}, want: "does not name the lock of the executable copy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(copyVariable, tc.value(t))
			pinned, err := Adopt()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.False(t, pinned)
			assert.Nil(t, adopted)
			_, kept := os.LookupEnv(copyVariable)
			assert.False(t, kept, "Adopt left the copy variable in the environment")
		})
	}
	t.Run("ordinary start", func(t *testing.T) {
		pinned, err := Adopt()
		require.NoError(t, err)
		assert.False(t, pinned)
	})
}

// lockInherited reports whether a program this process starts without Pass
// would inherit the lock of the copy it runs.
func lockInherited() bool {
	if adopted == nil {
		return false
	}
	flags, err := unix.FcntlInt(adopted.lock.Fd(), unix.F_GETFD, 0)
	return err != nil || flags&unix.FD_CLOEXEC == 0
}

// assertLocked checks that a process holds the lock file at path.
func assertLocked(t *testing.T, path string) {
	t.Helper()
	probe, err := os.Open(path)
	require.NoError(t, err)
	defer probe.Close()
	assert.ErrorIs(t, unix.Flock(int(probe.Fd()), unix.LOCK_EX|unix.LOCK_NB), unix.EWOULDBLOCK, "no process holds %s", path)
}
