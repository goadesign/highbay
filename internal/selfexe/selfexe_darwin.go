// This file runs a macOS project server from a private copy of its
// executable, and keeps that copy while any process may still start it.
package selfexe

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

type (
	// heldCopy is the private copy this process runs, as Adopt found it.
	heldCopy struct {
		// lock is the copy folder's lock file. Every process that may start
		// this build again shares one open file description of it, locked
		// with LOCK_SH, and nothing ever unlocks it: the lock ends when the
		// last of those processes closes it, at Release or at its exit.
		lock *os.File
		// installed is the path the copy was made from, which a self-update
		// replaces.
		installed string
	}

	// Image is a highbay executable bound as the file it was opened from
	// held: a private copy, made from that file, in a new copy folder of the
	// project's copies folder, whose lock the Image holds with LOCK_SH from
	// Bind to Close. Whatever the installed path holds later, every process
	// the Image starts runs that copy and holds its lock.
	Image struct {
		// installed is the path the executable was installed at, which the
		// copy's lock records for the processes the Image starts.
		installed string
		// dir is the copies folder, and name the copy folder in it.
		dir, name string
		// lock is the copy folder's lock file, opened close-on-exec.
		lock *os.File
	}
)

const (
	// copyPrefix starts the name of every copy folder. Cleanup considers no
	// other entry.
	copyPrefix = "copy-"
	// copyIDBytes is the number of random bytes in a copy folder's name,
	// which follow copyPrefix as lowercase hexadecimal.
	copyIDBytes = 16
	// installedLimit bounds the installed path a lock file may record.
	installedLimit = 4096
)

var (
	// adopted is the copy this process holds. Adopt sets it once, at process
	// start, before any goroutine reads it, and Release clears it as the
	// process ends; it stays nil in a process that runs no copy.
	adopted *heldCopy
	// releasing orders Release after every Pass: a request the server cut
	// off at shutdown can still be starting a verification run.
	releasing sync.Mutex
)

// Pin replaces this process with a private copy of its executable and
// returns only when that failed. dir is the folder of copies inside the
// project's private state folder. The copy runs args, which follow the
// program name, with env plus the variable that names its lock, through
// replace, which acts as syscall.Exec.
//
// Pin binds the file it opened at the installed path (Bind), so exactly that
// build serves, even when an install replaces the path meanwhile, and then
// becomes it (Image.Become). A failed copy or replacement removes the new
// folder. When this process already runs a private copy (Adopt found one),
// as the server an update became does, Pin only removes the copies no
// process holds, the replaced server's among them, and returns nil.
func Pin(
	dir string, args, env []string, replace func(program string, argv, env []string) error,
) error {
	releasing.Lock()
	held := adopted
	releasing.Unlock()
	if held != nil {
		return removeUnheldCopies(dir)
	}
	installed, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate the highbay executable: %w", err)
	}
	source, err := os.Open(installed)
	if err != nil {
		return fmt.Errorf("read the highbay executable %s: %w", installed, err)
	}
	image, err := Bind(dir, installed, source)
	if err != nil {
		return err
	}
	return errors.Join(image.Become(args, env, replace), image.Close())
}

// Bind binds file, an executable a caller opened, as the build every process
// the returned Image starts runs, and installed as the path that build was
// installed at. dir is the folder of copies inside the project's private
// state folder. Bind takes file over and closes it.
//
// Under an exclusive lock on dir, Bind first removes every copy folder that
// no process holds, then creates a new folder and locks it, so cleanup never
// sees a folder that a live process is still creating. It then clones file
// into the folder, or copies its bytes when the volume cannot clone, reading
// only the open file, never a path. A failed copy removes the new folder.
func Bind(dir, installed string, file *os.File) (*Image, error) {
	image, err := bindCopy(dir, installed, file)
	if err := errors.Join(err, file.Close()); err != nil {
		if image != nil {
			err = errors.Join(err, image.Close())
		}
		return nil, err
	}
	return image, nil
}

// Command returns a command that runs args with the Image's private copy, in
// env, which must hold the command's whole environment. The command inherits
// the copy's lock, which the variable Command adds to env names, so the copy
// stays while it runs, and its Installed reports the installed path. Add no
// ExtraFiles to it, and keep the Image open until the command ends.
func (i *Image) Command(ctx context.Context, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, i.program(), args...)
	cmd.ExtraFiles = []*os.File{i.lock}
	cmd.Env = withVariable(env, copyVariable, "3")
	return cmd
}

// Become replaces this process with the Image's private copy running args,
// which follow the program name, in env plus the variable that names the
// copy's lock, through replace, which acts as syscall.Exec. The process it
// becomes holds the lock from then on (Adopt). Become returns only when
// replace failed; the caller then closes the Image.
func (i *Image) Become(args, env []string, replace func(program string, argv, env []string) error) error {
	// Fd puts the descriptor in blocking mode, as a process that inherits it
	// expects; clearing close-on-exec is what passes it on.
	fd := i.lock.Fd()
	if _, err := unix.FcntlInt(fd, unix.F_SETFD, 0); err != nil {
		return fmt.Errorf("pass the executable copy's lock on: %w", err)
	}
	program := i.program()
	err := replace(program, append([]string{program}, args...),
		withVariable(env, copyVariable, strconv.FormatUint(uint64(fd), 10)))
	// Reached only when this process was not replaced.
	syscall.CloseOnExec(int(fd))
	return fmt.Errorf("start highbay from its private copy %s: %w", program, err)
}

// Close gives the Image up: it releases the copy's lock and removes the copy
// unless a process the Image started still holds it. It runs once, when the
// Image will start nothing more.
func (i *Image) Close() error {
	return releaseCopy(i.dir, i.name, i.lock)
}

// Adopt finds the private copy this process runs, when Pin or a parent's
// Pass named its lock in this process's environment, and holds that lock
// until Release or the process's exit. It removes the variable, so no
// program this process starts sees it, and sets close-on-exec on the
// descriptor, so only the children Pass names inherit it. It refuses a
// descriptor that is not the lock beside this process's executable. It
// reports false when the process was started in the ordinary way. It runs
// once, at process start, before the process starts any goroutine or process
// that uses this package.
func Adopt() (bool, error) {
	value, declared := os.LookupEnv(copyVariable)
	if !declared {
		return false, nil
	}
	if err := os.Unsetenv(copyVariable); err != nil {
		return false, fmt.Errorf("remove %s from the environment: %w", copyVariable, err)
	}
	fd, err := strconv.ParseUint(value, 10, 31)
	if err != nil || fd < 3 {
		return false, fmt.Errorf("%s does not name an inherited descriptor", copyVariable)
	}
	syscall.CloseOnExec(int(fd))
	lock := os.NewFile(uintptr(fd), lockName)
	if lock == nil {
		return false, fmt.Errorf("%s does not name an open descriptor", copyVariable)
	}
	installed, err := readCopyLock(lock)
	if err != nil {
		return false, errors.Join(err, lock.Close())
	}
	adopted = &heldCopy{lock: lock, installed: installed}
	return true, nil
}

// Release ends this process's hold on the private copy it runs, when Adopt
// found one, and removes the copy when no other process holds it: the server
// and the verification supervisors that share a copy remove it as the last
// of them ends normally, and a later Pin removes the copies of processes that
// ended otherwise. It runs once, as the process ends. A copy another process
// already removed, and a copies folder a reset already removed, are not
// errors.
func Release() error {
	releasing.Lock()
	held := adopted
	adopted = nil
	releasing.Unlock()
	if held == nil {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return errors.Join(fmt.Errorf("locate the highbay executable: %w", err), held.lock.Close())
	}
	folder := filepath.Dir(exe)
	return releaseCopy(filepath.Dir(folder), filepath.Base(folder), held.lock)
}

// Restart replaces this process with the build it runs again: its private
// copy, running args, which follow the program name, in env plus the variable
// that names the copy's lock, through replace, which acts as syscall.Exec. A
// server calls it when the operating system refused to start the build that
// was to replace it, so that no code of that build ran: the server then
// serves again on its own build. It refuses in a process that runs no private
// copy, since the installed path can hold another build by then. Restart
// returns only when replace failed.
func Restart(args, env []string, replace func(program string, argv, env []string) error) error {
	releasing.Lock()
	held := adopted
	releasing.Unlock()
	if held == nil {
		return errors.New("this process runs no private copy of its build to start again")
	}
	program, err := runningPath()
	if err != nil {
		return err
	}
	// Fd puts the descriptor in blocking mode, as a process that inherits it
	// expects; clearing close-on-exec is what passes it on.
	fd := held.lock.Fd()
	if _, err := unix.FcntlInt(fd, unix.F_SETFD, 0); err != nil {
		return fmt.Errorf("pass the executable copy's lock on: %w", err)
	}
	err = replace(program, append([]string{program}, args...),
		withVariable(env, copyVariable, strconv.FormatUint(uint64(fd), 10)))
	// Reached only when this process was not replaced.
	syscall.CloseOnExec(int(fd))
	return fmt.Errorf("start highbay again from its private copy %s: %w", program, err)
}

// Installed returns the path this process's build was installed at, which a
// self-update replaces: the path its private copy was made from after Adopt,
// and otherwise the path this process started from.
func Installed() (string, error) {
	releasing.Lock()
	held := adopted
	releasing.Unlock()
	if held != nil {
		return held.installed, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate the highbay executable: %w", err)
	}
	return exe, nil
}

// Pass lets cmd hold the private copy this process runs for as long as cmd
// lives. cmd inherits the copy's lock, through the same open file
// description, at the descriptor Pass names in cmd's environment; cmd.Env
// must already hold cmd's whole environment. Pass leaves cmd unchanged when
// this process runs no copy, or released it; a cmd started after Release
// fails or holds nothing. Only a launcher whose child may outlive this
// process and later start this build again calls it.
func Pass(cmd *exec.Cmd) {
	releasing.Lock()
	defer releasing.Unlock()
	if adopted == nil {
		return
	}
	cmd.ExtraFiles = append(cmd.ExtraFiles, adopted.lock)
	cmd.Env = append(cmd.Env, copyVariable+"="+strconv.Itoa(2+len(cmd.ExtraFiles)))
}

// runningPath names the executable this process started from: its private
// copy after Adopt.
func runningPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate the highbay executable: %w", err)
	}
	return exe, nil
}

// bindCopy makes the Image's private copy of file in a new copy folder of
// dir, as Bind describes.
func bindCopy(dir, installed string, file *os.File) (_ *Image, err error) {
	root, err := openCopies(dir)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	name, lock, err := createCopy(root, installed)
	if err != nil {
		return nil, err
	}
	if err := copyExecutable(file, root, name); err != nil {
		// The folder goes before its lock, so no other process can remove
		// it first.
		return nil, errors.Join(err, root.RemoveAll(name), lock.Close())
	}
	return &Image{installed: installed, dir: dir, name: name, lock: lock}, nil
}

// releaseCopy closes lock, the lock of the copy folder name in dir, and then
// removes that folder unless another process holds its lock. A copy another
// process already removed, and a copies folder a reset already removed, are
// not errors.
func releaseCopy(dir, name string, lock *os.File) (err error) {
	// This process's own hold refuses every claim, its own included, until
	// it closes.
	if err := lock.Close(); err != nil {
		return fmt.Errorf("release the executable copy: %w", err)
	}
	root, err := openExistingCopies(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	guard, err := lockCopies(root)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, guard.Close()) }()
	return removeFreeCopy(root, name)
}

// removeUnheldCopies removes, under the exclusive lock on dir, every copy
// folder in dir that no process holds. A copies folder a reset removed is
// not an error.
func removeUnheldCopies(dir string) (err error) {
	root, err := openExistingCopies(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	guard, err := lockCopies(root)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, guard.Close()) }()
	return removeFreeCopies(root)
}

// program is the path of the Image's private copy.
func (i *Image) program() string {
	return filepath.Join(i.dir, i.name, executableName)
}

// openCopies creates dir when it is missing and opens it. It refuses a link
// or a folder another account can open, so every copy runs from a folder
// only this account can change.
func openCopies(dir string) (*os.Root, error) {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("create the executable copies folder %s: %w", dir, err)
	}
	return openExistingCopies(dir)
}

// openExistingCopies opens dir, which must exist, with the checks of
// openCopies. Its error matches fs.ErrNotExist when dir is missing.
func openExistingCopies(dir string) (*os.Root, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("read the executable copies folder %s: %w", dir, err)
	}
	if !privateFolder(info) {
		return nil, fmt.Errorf("the executable copies folder %s must be a folder of this account that only this account can open", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open the executable copies folder %s: %w", dir, err)
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.Join(fmt.Errorf("the executable copies folder %s changed while it was opened", dir), err, root.Close())
	}
	return root, nil
}

// createCopy removes the copies no process holds and creates a new copy
// folder that holds only its lock, all under an exclusive lock on root. It
// returns the folder's name and its lock, held with LOCK_SH and recording
// installed.
func createCopy(root *os.Root, installed string) (name string, lock *os.File, err error) {
	guard, err := lockCopies(root)
	if err != nil {
		return "", nil, err
	}
	defer func() { err = errors.Join(err, guard.Close()) }()
	if err := removeFreeCopies(root); err != nil {
		return "", nil, err
	}
	id := make([]byte, copyIDBytes)
	rand.Read(id) // crypto/rand.Read never fails.
	name = copyPrefix + hex.EncodeToString(id)
	if err := root.Mkdir(name, 0o700); err != nil {
		return "", nil, fmt.Errorf("create an executable copy folder: %w", err)
	}
	lock, err = root.OpenFile(filepath.Join(name, lockName), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return "", nil, errors.Join(fmt.Errorf("create the executable copy's lock: %w", err), root.RemoveAll(name))
	}
	fail := func(cause error) (string, *os.File, error) {
		return "", nil, errors.Join(cause, root.RemoveAll(name), lock.Close())
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		return fail(fmt.Errorf("lock the executable copy: %w", err))
	}
	if _, err := lock.WriteString(installed); err != nil {
		return fail(fmt.Errorf("record where the executable copy comes from: %w", err))
	}
	return name, lock, nil
}

// lockCopies takes the exclusive lock on root under which copy folders are
// created and removed, and returns the file whose close releases it.
func lockCopies(root *os.Root) (*os.File, error) {
	guard, err := root.Open(".")
	if err != nil {
		return nil, fmt.Errorf("open the executable copies folder: %w", err)
	}
	if err := unix.Flock(int(guard.Fd()), unix.LOCK_EX); err != nil {
		return nil, errors.Join(fmt.Errorf("lock the executable copies folder: %w", err), guard.Close())
	}
	return guard, nil
}

// removeFreeCopies removes each copy folder whose lock no process holds. The
// caller holds root's lock, so a copy folder without its lock file is one
// whose creator ended before it made the file. Entries that are not copy
// folders by name and type, including links, stay untouched, and a removal
// never follows a link.
func removeFreeCopies(root *os.Root) (err error) {
	folder, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("open the executable copies folder: %w", err)
	}
	entries, err := folder.ReadDir(-1)
	if err := errors.Join(err, folder.Close()); err != nil {
		return fmt.Errorf("list the executable copies: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() || !copyName(entry.Name()) {
			continue
		}
		if err := removeFreeCopy(root, entry.Name()); err != nil {
			return err
		}
	}
	return nil
}

// removeFreeCopy removes the copy folder name when no process holds its
// lock. A lock entry that is not the regular file Highbay writes leaves the
// folder in place.
func removeFreeCopy(root *os.Root, name string) (err error) {
	path := filepath.Join(name, lockName)
	named, err := root.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return removeCopy(root, name)
	}
	if err != nil {
		return fmt.Errorf("read the executable copy lock %s: %w", path, err)
	}
	if !named.Mode().IsRegular() {
		return nil
	}
	lock, err := root.Open(path)
	if err != nil {
		return fmt.Errorf("open the executable copy lock %s: %w", path, err)
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	opened, err := lock.Stat()
	if err != nil {
		return fmt.Errorf("read the executable copy lock %s: %w", path, err)
	}
	if !os.SameFile(named, opened) {
		return nil
	}
	switch err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); {
	case errors.Is(err, unix.EWOULDBLOCK):
		return nil
	case err != nil:
		return fmt.Errorf("check whether the executable copy %s is in use: %w", name, err)
	}
	return removeCopy(root, name)
}

// removeCopy removes the copy folder name and everything in it.
func removeCopy(root *os.Root, name string) error {
	if err := root.RemoveAll(name); err != nil {
		return fmt.Errorf("remove the unused executable copy %s: %w", name, err)
	}
	return nil
}

// copyExecutable writes the build that source opened into the copy folder
// name: a clone of the opened file where the volume supports it, and a byte
// copy otherwise. Either way it reads only the opened file, never the
// installed path again.
func copyExecutable(source *os.File, root *os.Root, name string) (err error) {
	folder, err := root.Open(name)
	if err != nil {
		return fmt.Errorf("open the executable copy folder: %w", err)
	}
	defer func() { err = errors.Join(err, folder.Close()) }()
	err = unix.Fclonefileat(int(source.Fd()), int(folder.Fd()), executableName, 0)
	if err == nil {
		return nil
	}
	if !errors.Is(err, unix.ENOTSUP) && !errors.Is(err, unix.EOPNOTSUPP) && !errors.Is(err, unix.EXDEV) {
		return fmt.Errorf("copy the highbay executable: %w", err)
	}
	target, err := root.OpenFile(filepath.Join(name, executableName), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		return fmt.Errorf("create the highbay executable copy: %w", err)
	}
	if _, err := io.Copy(target, source); err != nil {
		return errors.Join(fmt.Errorf("copy the highbay executable: %w", err), target.Close())
	}
	if err := target.Close(); err != nil {
		return fmt.Errorf("copy the highbay executable: %w", err)
	}
	return nil
}

// readCopyLock checks that lock is the lock file beside this process's
// executable and returns the installed path it records.
func readCopyLock(lock *os.File) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate the highbay executable: %w", err)
	}
	held, err := lock.Stat()
	if err != nil {
		return "", fmt.Errorf("read the executable copy's lock: %w", err)
	}
	named, err := os.Lstat(filepath.Join(filepath.Dir(exe), lockName))
	if err != nil || !held.Mode().IsRegular() || !os.SameFile(held, named) {
		return "", errors.Join(fmt.Errorf("%s does not name the lock of the executable copy %s", copyVariable, exe), err)
	}
	raw := make([]byte, installedLimit+1)
	n, err := lock.ReadAt(raw, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read the executable copy's lock: %w", err)
	}
	installed := string(raw[:n])
	if n > installedLimit || !filepath.IsAbs(installed) {
		return "", fmt.Errorf("the executable copy %s does not record the path it was installed at", exe)
	}
	return installed, nil
}

// privateFolder reports whether info is a folder, not a link, that only this
// account owns and can open.
func privateFolder(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.IsDir() && info.Mode().Perm() == 0o700 && int(stat.Uid) == os.Geteuid()
}

// copyName reports whether name is one Pin gives a copy folder.
func copyName(name string) bool {
	id, found := strings.CutPrefix(name, copyPrefix)
	if !found || len(id) != 2*copyIDBytes || strings.ToLower(id) != id {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}
