// Package selfexe names the build this process runs, so that a Highbay
// project server and every helper process it starts run one build. The
// helpers are verification supervisors and executors, written test runs and
// live targets. An install, a highbay update or a go install can replace the
// file the server started from while the server runs, and a helper started
// from that path would run the new build beside the old server.
//
// On Linux the kernel keeps the running image: helpers start from
// /proc/self/exe and nothing is copied. On macOS a process cannot start its
// own image once its path names another file, so the project server runs from
// a private copy of its executable in the project's state folder (Pin), finds
// that copy again after it replaced itself (Adopt), and passes the copy's lock
// to the helpers that outlive it (Pass). A copy is removed only when no
// process holds its lock: by the last holder to end normally (Release), and
// otherwise by a later Pin.
//
// An update installs a newer build while the server still serves, and the
// server then runs that build's setup and becomes it. Between the
// installer's checks and those steps, another install can replace the
// installed path again. So the server binds the file the installer checked
// (Bind) and runs only that Image through a private copy. On Linux the
// copy is an unlinked regular file and the kernel holds it after exec.
// On macOS the copy stays in its private folder while a process holds its
// lock. Every process an Image starts learns the installed path from the
// Image, so setup registers and the next update replaces that installed path.
package selfexe

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// ExecuteAccessError reports why the Linux server could not bind a build
// while it was still serving. Callers can distinguish denial from a check
// that could not run with errors.Is.
type ExecuteAccessError struct {
	// SourceAllowed records whether the opened installed executable passed
	// the kernel execute check before the server tried to prepare a copy.
	SourceAllowed bool
	// cause identifies the refusal and includes any underlying kernel error.
	cause error
}

const (
	// copyVariable names, in a process's environment, the inherited
	// descriptor that holds the lock of the private copy it runs. Only Pin
	// and Pass set it, and Adopt removes it, so no other program sees it.
	copyVariable = "HIGHBAY_SERVER_COPY_FD"
	// lockName names a copy folder's lock file on macOS. Its content is the
	// installed path the copy was made from.
	lockName = "lock"
	// executableName names the copied executable in its folder on macOS.
	executableName = "highbay"
)

var (
	// ErrExecuteCheckUnavailable means the Linux server could not determine
	// whether it could execute the installed build or its private copy.
	ErrExecuteCheckUnavailable = errors.New("cannot check execute access")
	// ErrExecuteDenied means execution access was denied or the source has
	// special file permissions that would be lost when copying it.
	ErrExecuteDenied = errors.New("execute access denied")
)

// Command returns the argument list that starts this process's own build in
// a child process this process execs itself. On Linux it names
// /proc/self/exe; on macOS the executable path this process started from,
// which is the server's private copy after Adopt. The path is valid only for
// this process to exec: it is never handed to Herdr, an agent or any other
// program, which must start the installed path instead.
func Command() ([]string, error) {
	path, err := runningPath()
	if err != nil {
		return nil, err
	}
	return []string{path}, nil
}

// Digest returns the hex SHA-256 of the build this process runs. The project
// server reports it as its build identity, and highbay compares it with its
// own to decide whether it may attach. A server's private copy holds the same
// bytes as the installed file it was copied from, so both report one digest.
func Digest() (string, error) {
	path, err := runningPath()
	if err != nil {
		return "", err
	}
	return digestFile(path)
}

// Digest returns the hex SHA-256 of the build the Image binds: the bytes a
// process it starts runs, whatever its installed path holds by now. A
// server compares it with the build of a highbay command that asks the
// server to become the file at its installed path.
func (i *Image) Digest() (string, error) {
	return digestFile(i.program())
}

// Error describes the execute check and the file it refused to bind.
func (err *ExecuteAccessError) Error() string { return err.cause.Error() }

// Unwrap exposes the refusal and the kernel error for errors.Is.
func (err *ExecuteAccessError) Unwrap() error { return err.cause }

// digestFile returns the hex SHA-256 of the executable at path.
func digestFile(path string) (digest string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read the highbay executable: %w", err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", fmt.Errorf("read the highbay executable %s: %w", path, err)
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// withVariable returns env with name set to value: the entry comes first,
// and every other entry for name is dropped, so no inherited value can
// override it.
func withVariable(env []string, name, value string) []string {
	next := []string{name + "=" + value}
	for _, entry := range env {
		if !strings.HasPrefix(entry, name+"=") {
			next = append(next, entry)
		}
	}
	return next
}
