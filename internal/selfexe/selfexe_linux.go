// This file names the running build on Linux, where the kernel keeps the
// image a process runs even after its path names another file.
package selfexe

import (
	"fmt"
	"os"
	"os/exec"
)

// runningPath names this process's own image, whatever its installed path now holds.
func runningPath() (string, error) { return "/proc/self/exe", nil }

// Installed returns the path this process's build was started from, which a
// self-update replaces. Go removes the suffix Linux adds once that file was
// replaced, so the path stays the install destination.
func Installed() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate the highbay executable: %w", err)
	}
	return exe, nil
}

// Pin returns nil at once on Linux: the process may serve as it is, because
// its helpers start from /proc/self/exe.
func Pin(string, []string, []string, func(string, []string, []string) error) error { return nil }

// Adopt reports false on Linux, where no process runs from a private copy.
func Adopt() (bool, error) { return false, nil }

// Pass leaves cmd unchanged on Linux, where no copy needs holding.
func Pass(*exec.Cmd) {}

// Release returns nil on Linux, where no process holds a copy.
func Release() error { return nil }
