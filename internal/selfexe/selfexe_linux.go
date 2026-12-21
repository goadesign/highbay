// This file names the running build on Linux, where the kernel keeps the
// image a process runs even after its path names another file.
package selfexe

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"

	"golang.org/x/sys/unix"
)

type (
	// Image holds a private, read-only snapshot of an installed executable.
	// Its file allows commands to run the same bytes they checked, even
	// when a later install rewrites the original file in place.
	Image struct {
		// installed is the path the executable was installed at, which the
		// processes the Image starts learn from installedVariable.
		installed string
		// file is an unlinked regular file opened read-only and close-on-exec.
		// Become runs it through this process's descriptor, and a command
		// through the descriptor Command passes it at.
		file *os.File
	}
)

const (
	// installedVariable names, in the environment of a process an Image
	// started, the path its build was installed at. Linux names a running
	// image by the path its file has now, which a rename or a replacement
	// changes, so the installed path travels beside it. Only an Image sets
	// the variable, and Adopt removes it, so no other program sees it.
	installedVariable = "HIGHBAY_INSTALLED_PATH"
	// childImagePath names, in a process Command starts, the Image's file:
	// Command passes it as the only extra descriptor, which Go numbers 3.
	childImagePath = "/proc/self/fd/3"
)

var (
	// adoptedInstalled is the installed path Adopt read from
	// installedVariable. Adopt sets it once, at process start; it stays
	// empty in a process no Image started.
	adoptedInstalled string
	// adopting guards adoptedInstalled.
	adopting sync.Mutex
)

// runningPath names this process's own image, whatever its installed path now holds.
func runningPath() (string, error) { return "/proc/self/exe", nil }

// Installed returns the path this process's build was installed at, which a
// self-update replaces: the path the Image that started this process
// recorded, and otherwise the path this process started from. Go removes the
// suffix Linux adds once that file was replaced, so the path of an ordinary
// start stays the install destination.
func Installed() (string, error) {
	adopting.Lock()
	installed := adoptedInstalled
	adopting.Unlock()
	if installed != "" {
		return installed, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate the highbay executable: %w", err)
	}
	return exe, nil
}

// Restart replaces this process with the build it runs again, which the
// kernel keeps at /proc/self/exe whatever its installed path holds by now,
// running args, which follow the program name, in env plus the variable that
// names its installed path, through replace, which acts as syscall.Exec. A
// server calls it when the operating system refused to start the build that
// was to replace it, so that the server serves again on its own build.
// Restart returns only when replace failed.
func Restart(args, env []string, replace func(program string, argv, env []string) error) error {
	installed, err := Installed()
	if err != nil {
		return err
	}
	program, err := runningPath()
	if err != nil {
		return err
	}
	err = replace(program, append([]string{program}, args...), withVariable(env, installedVariable, installed))
	return fmt.Errorf("start highbay again from its running executable: %w", err)
}

// Pin returns nil at once on Linux: the process may serve as it is, because
// its helpers start from /proc/self/exe.
func Pin(string, []string, []string, func(string, []string, []string) error) error { return nil }

// Adopt reads the installed path an Image recorded for this process, when an
// Image started it, and removes the variable, so no program this process
// starts sees it. It refuses a path that is not absolute. It reports false
// because the kernel holds the running file and no copy lock was inherited.
// It runs at process start before any goroutine uses this package.
func Adopt() (bool, error) {
	installed, declared := os.LookupEnv(installedVariable)
	if !declared {
		return false, nil
	}
	if err := os.Unsetenv(installedVariable); err != nil {
		return false, fmt.Errorf("remove %s from the environment: %w", installedVariable, err)
	}
	if !filepath.IsAbs(installed) {
		return false, fmt.Errorf("%s does not name an absolute path", installedVariable)
	}
	adopting.Lock()
	adoptedInstalled = installed
	adopting.Unlock()
	return false, nil
}

// Pass leaves cmd unchanged on Linux, where the kernel holds the running file.
func Pass(*exec.Cmd) {}

// Release returns nil on Linux, where the process has no copy lock to release.
func Release() error { return nil }

// Bind closes file after copying its bytes into a private executable in dir.
// It refuses a source that lacks execute access or would run with file-granted
// privileges, and a copy that lacks execute access. The caller verifies and
// runs the resulting Image and closes it when no more commands need it.
func Bind(dir, installed string, file *os.File) (*Image, error) {
	snapshot, err := snapshotExecutable(dir, file)
	if closeErr := file.Close(); closeErr != nil {
		if snapshot != nil {
			closeErr = errors.Join(closeErr, snapshot.Close())
		}
		return nil, errors.Join(err, fmt.Errorf("close the installed highbay: %w", closeErr))
	}
	if err != nil {
		return nil, err
	}
	return &Image{installed: installed, file: snapshot}, nil
}

// Command returns a command that runs args with the Image's file, in env,
// which must hold the command's whole environment, plus the variable that
// names the installed path. The child receives the file as its only extra
// descriptor, number 3, and its exec opens the file there: Go places only the
// descriptors a command passes, and may reuse the number of any other one
// while it arranges the child's descriptors. The started program keeps that
// read-only descriptor open, and so does anything it starts, so use Command
// only for a program that starts nothing, as the version probe does. Leave
// its ExtraFiles as they are, and keep the Image open until the command started.
func (i *Image) Command(ctx context.Context, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, childImagePath, args...)
	cmd.ExtraFiles = []*os.File{i.file}
	cmd.Env = withVariable(env, installedVariable, i.installed)
	return cmd
}

// Become replaces this process with the Image's file running args, which
// follow the program name, in env plus the variable that names the installed
// path, through replace, which acts as syscall.Exec. Become returns only
// when replace failed; the caller then closes the Image.
func (i *Image) Become(args, env []string, replace func(program string, argv, env []string) error) error {
	program := i.program()
	err := replace(program, append([]string{program}, args...), withVariable(env, installedVariable, i.installed))
	// Reached only when this process was not replaced. Until then the file
	// must stay open.
	runtime.KeepAlive(i.file)
	return fmt.Errorf("start highbay from its installed executable %s: %w", i.installed, err)
}

// Close gives the Image up and closes its file.
func (i *Image) Close() error {
	if err := i.file.Close(); err != nil {
		return fmt.Errorf("close the highbay executable: %w", err)
	}
	return nil
}

// program names the Image's file through this process's descriptor, where
// Become runs it and Digest reads it.
func (i *Image) program() string {
	return descriptorPath(i.file)
}

// snapshotExecutable checks the source and copies exactly its observed size.
// It leaves both source ownership and installed-path tracking to Bind.
func snapshotExecutable(dir string, file *os.File) (*os.File, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("read the installed highbay: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("the installed highbay must be a regular file")
	}
	if info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return nil, fmt.Errorf("%w: the installed highbay has set-user-ID or set-group-ID permissions", ErrExecuteDenied)
	}
	_, err = unix.Fgetxattr(int(file.Fd()), "security.capability", nil)
	switch {
	case err == nil:
		return nil, fmt.Errorf("%w: the installed highbay has file capabilities", ErrExecuteDenied)
	case !errors.Is(err, unix.ENODATA) && !errors.Is(err, unix.ENOTSUP):
		return nil, fmt.Errorf("%w: check file capabilities on the installed highbay: %w", ErrExecuteCheckUnavailable, err)
	}
	if err := checkLinuxExecute(file, false); err != nil {
		return nil, err
	}

	root, err := openCopies(dir)
	if err != nil {
		return nil, err
	}
	snapshot, err := copyLinuxExecutable(root, file, info.Size())
	if closeErr := root.Close(); closeErr != nil {
		if snapshot != nil {
			closeErr = errors.Join(closeErr, snapshot.Close())
		}
		return nil, errors.Join(err, fmt.Errorf("close the executable copies folder: %w", closeErr))
	}
	if err != nil {
		return nil, err
	}
	if err := checkLinuxExecute(snapshot, true); err != nil {
		return nil, errors.Join(err, snapshot.Close())
	}
	return snapshot, nil
}

// copyLinuxExecutable unlinks the private file before copying and closes its
// only writer before returning the descriptor that verification and exec use.
func copyLinuxExecutable(root *os.Root, file *os.File, size int64) (snapshot *os.File, err error) {
	name := "snapshot-" + rand.Text()
	writer, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create a private highbay copy: %w", err)
	}
	defer func() {
		if closeErr := writer.Close(); closeErr != nil {
			if snapshot != nil {
				closeErr = errors.Join(closeErr, snapshot.Close())
				snapshot = nil
			}
			err = errors.Join(err, fmt.Errorf("close the writable highbay copy: %w", closeErr))
		}
	}()
	if err := root.Remove(name); err != nil {
		return nil, fmt.Errorf("unlink the private highbay copy: %w", err)
	}
	copied, err := io.Copy(writer, io.NewSectionReader(file, 0, size))
	if err != nil {
		return nil, fmt.Errorf("copy the installed highbay: %w", err)
	}
	if copied != size {
		return nil, fmt.Errorf("copy the installed highbay: %w", io.ErrUnexpectedEOF)
	}
	if err := writer.Chmod(0o500); err != nil {
		return nil, fmt.Errorf("make the highbay copy executable: %w", err)
	}
	snapshot, err = os.Open(descriptorPath(writer))
	if err != nil {
		return nil, fmt.Errorf("open the highbay copy read-only: %w", err)
	}
	return snapshot, nil
}

// checkLinuxExecute asks the kernel about an open file and its mount using
// the current effective credentials. When checking the copy, sourceAllowed
// records that the installed executable already passed the same check.
func checkLinuxExecute(file *os.File, sourceAllowed bool) error {
	// The x/sys Faccessat fallback only checks mode bits when the syscall
	// cannot run, so ask for the kernel's operation directly.
	err := unix.Faccessat2(int(file.Fd()), "", unix.X_OK, unix.AT_EMPTY_PATH|unix.AT_EACCESS)
	if err == nil {
		return nil
	}
	refusal := ErrExecuteCheckUnavailable
	if errors.Is(err, unix.EACCES) {
		refusal = ErrExecuteDenied
	}
	if sourceAllowed {
		return fmt.Errorf("%w: %w: %w", ErrCopyRefused, refusal, err)
	}
	return fmt.Errorf("%w for the installed highbay: %w", refusal, err)
}

// descriptorPath names a file without returning to the path it was opened at.
func descriptorPath(file *os.File) string {
	return "/proc/self/fd/" + strconv.FormatUint(uint64(file.Fd()), 10)
}
