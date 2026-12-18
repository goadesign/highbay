// This file binds the chosen Chorus CLI to bare commands in managed terminals.
package project

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/goadesign/highbay/internal/abspath"
)

// ManagedChorusPath gives a new managed terminal its verified Chorus without
// changing any other program's search order. When a private path is needed,
// its single symlink lives as long as the project state, including across
// project server restarts. Existing terminals using that path see a refresh
// atomically when a later launch selects a different Chorus executable.
func (s *State) ManagedChorusPath(searchPath, executable string) (path string, err error) {
	if !filepath.IsAbs(executable) {
		return "", errors.New("managed Chorus requires an absolute executable path")
	}
	dir := filepath.Join(s.Dir, "agent-bin")
	needsAlias := !pathSelectsChorus(searchPath, executable)
	if !needsAlias {
		if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
			return searchPath, nil
		}
	}
	if err := privateDirectory(s.Dir); err != nil {
		return "", err
	}
	target, err := abspath.Eval(executable)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	projectDir := s.Record.Directory
	s.mu.Unlock()
	for _, candidate := range []string{filepath.Dir(executable), target} {
		inside, err := abspath.Within(projectDir, candidate)
		if err != nil {
			return "", err
		}
		if inside {
			return "", errors.New("managed Chorus binding cannot use an executable in the project directory")
		}
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if err := privateDirectory(dir); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.Name() != "chorus" || entry.Type()&os.ModeSymlink == 0 {
			return "", errors.New("managed agent executable directory contains an unexpected file")
		}
	}

	alias := filepath.Join(dir, "chorus")
	if old, readErr := os.Readlink(alias); readErr != nil || old != target {
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return "", fmt.Errorf("read managed Chorus link: %w", readErr)
		}
		stage, stageErr := os.MkdirTemp(s.Dir, ".agent-bin-")
		if stageErr != nil {
			return "", stageErr
		}
		defer func() { err = errors.Join(err, os.RemoveAll(stage)) }()
		staged := filepath.Join(stage, "chorus")
		if err := os.Symlink(target, staged); err != nil {
			return "", err
		}
		if err := os.Rename(staged, alias); err != nil {
			return "", err
		}
	}
	if !needsAlias {
		return searchPath, nil
	}
	return dir + string(os.PathListSeparator) + searchPath, nil
}

// pathSelectsChorus checks the managed process's search order without changing
// the server's environment. A relative directory could resolve in the project.
func pathSelectsChorus(searchPath, executable string) bool {
	for _, dir := range filepath.SplitList(searchPath) {
		if !filepath.IsAbs(dir) {
			return false
		}
		path, err := exec.LookPath(filepath.Join(dir, "chorus"))
		if err == nil {
			return path == executable
		}
	}
	return false
}
