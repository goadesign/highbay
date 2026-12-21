// This file names the running build on Linux, where the kernel keeps the
// image a process runs even after its path names another file.
package selfexe

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
)

type (
	// Image is a highbay executable bound as the open file a caller opened.
	// Every process the Image starts runs that file through /proc/self/fd,
	// so the kernel runs its bytes whatever the installed path holds by
	// then, even after the file was renamed or unlinked.
	Image struct {
		// installed is the path the executable was installed at, which the
		// processes the Image starts learn from installedVariable.
		installed string
		// file is the executable, opened close-on-exec: a process the Image
		// starts reaches it through /proc/self/fd until its exec opens it,
		// and inherits no descriptor of it.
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
// starts sees it. It refuses a path that is not absolute. It reports false:
// on Linux no process runs from a private copy. It runs once, at process
// start, before the process starts any goroutine that uses this package.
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

// Pass leaves cmd unchanged on Linux, where no copy needs holding.
func Pass(*exec.Cmd) {}

// Release returns nil on Linux, where no process holds a copy.
func Release() error { return nil }

// Bind binds file, an executable a caller opened, as the build every process
// the returned Image starts runs, and installed as the path that build was
// installed at. It takes file over: Close closes it. The copies folder, its
// first argument, serves only macOS.
func Bind(_, installed string, file *os.File) (*Image, error) {
	return &Image{installed: installed, file: file}, nil
}

// Command returns a command that runs args with the Image's file, in env,
// which must hold the command's whole environment, plus the variable that
// names the installed path. The command finds the file at its descriptor in
// this process, which the child holds until its exec opens the file. Add no
// ExtraFiles to it, which could take that descriptor's number, and keep the
// Image open until the command started.
func (i *Image) Command(ctx context.Context, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, i.program(), args...)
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

// program names the Image's file through this process's descriptor.
func (i *Image) program() string {
	return "/proc/self/fd/" + strconv.FormatUint(uint64(i.file.Fd()), 10)
}
