// This file admits private Docker check inputs outside operation storage
// so recovery cannot remove the operator's proxy or the retained caches.
package controlplane

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/abspath"
)

// resolveStartupCheckCache resolves an optional retained Docker check cache
// path at startup, rejecting symlinks before path normalization.
func resolveStartupCheckCache(label, dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", fmt.Errorf("inspect %s: %w", label, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%s must not be a symlink", label)
	}
	resolved, err := abspath.Eval(dir)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", label, err)
	}
	return resolved, nil
}

// validateStartupCheckCaches admits only the retained caches at startup.
// The helper checks local proxies when a dependency command needs them.
func validateStartupCheckCaches(
	opts Options, runsDir, initStageDir string, verif verifier, protectedDirs []string,
) error {
	if opts.CheckModuleCacheDir == "" && opts.CheckBuildCacheDir == "" {
		return nil
	}
	excluded := checkProtectedDirs(protectedDirs, runsDir, initStageDir, opts.BuildCacheDir, verif)
	excluded = append(excluded, opts.CardsDir)
	if opts.CheckModuleCacheDir != "" {
		modExcluded := append(slices.Clone(excluded), opts.CheckBuildCacheDir)
		if err := validateCheckModuleCacheDir(opts.CheckModuleCacheDir, modExcluded...); err != nil {
			return err
		}
	}
	if opts.CheckBuildCacheDir != "" {
		buildExcluded := append(slices.Clone(excluded), opts.CheckModuleCacheDir)
		if err := validateCheckBuildCacheDir(opts.CheckBuildCacheDir, buildExcluded...); err != nil {
			return err
		}
	}
	return nil
}

// checkProtectedDirs keeps both caches and local proxies separate from the
// original checkout and server storage, even when the helper checks a snapshot
// and the operator stores verification reports outside project state.
func checkProtectedDirs(
	workspace []string, runsDir, initStageDir, buildCacheDir string, verif verifier,
) []string {
	dirs := append([]string{runsDir, initStageDir, buildCacheDir}, workspace...)
	if cfg := verifierRuns(verif); cfg != nil {
		dirs = append(dirs, cfg.RunsDir, cfg.Plan.ReportDir)
	}
	return dirs
}

// validateCheckModuleCacheDir admits an existing physical, private directory
// owned by the effective user. excluded contains source and independently
// cleaned storage roots; neither may contain the other. The server validates
// configuration once, and the helper validates its transient process input
// before allocating scratch or contacting Docker.
func validateCheckModuleCacheDir(dir string, excluded ...string) error {
	return validateCheckInputDir("check module cache directory", dir, unix.R_OK|unix.W_OK|unix.X_OK, excluded...)
}

// validateCheckBuildCacheDir admits an existing physical, private directory
// owned by the effective user for retained Linux Docker GOCACHE entries.
func validateCheckBuildCacheDir(dir string, excluded ...string) error {
	return validateCheckInputDir("check build cache directory", dir, unix.R_OK|unix.W_OK|unix.X_OK, excluded...)
}

// validateCheckInputDir admits a physical, private directory with the access
// needed for its use. Caches must also be writable. Compare real filesystem
// identities so a case alias cannot bypass a protected root.
func validateCheckInputDir(label, dir string, access uint32, excluded ...string) error {
	physical, err := abspath.Eval(dir)
	if err != nil {
		return fmt.Errorf("resolve %s %s: %w", label, dir, err)
	}
	if !filepath.IsAbs(dir) || physical != dir {
		return fmt.Errorf("%s %s must be an absolute physical path", label, dir)
	}
	fd, err := unix.Open(dir, openDirFlags, 0)
	if err != nil {
		return fmt.Errorf("open %s %s: %w", label, dir, err)
	}
	var st unix.Stat_t
	err = errors.Join(unix.Fstat(fd, &st), unix.Close(fd))
	if err != nil {
		return fmt.Errorf("stat %s %s: %w", label, dir, err)
	}
	mode := st.Mode & 0o777
	readOnly := access&unix.W_OK == 0 && mode == 0o500
	if st.Uid != uint32(os.Geteuid()) || mode != 0o700 && !readOnly {
		return fmt.Errorf("%s %s must be owned by effective uid %d with mode 0700", label, dir, os.Geteuid())
	}
	if err := unix.Faccessat(unix.AT_FDCWD, dir, access, unix.AT_EACCESS); err != nil {
		return fmt.Errorf("%s %s is not accessible: %w", label, dir, err)
	}
	for _, root := range excluded {
		if root == "" {
			continue
		}
		contains, err := abspath.Within(dir, root)
		if err != nil {
			return err
		}
		inside, err := abspath.Within(root, dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if contains || inside {
			return fmt.Errorf("%s %s must be separate from source and operation storage %s", label, dir, root)
		}
	}
	return nil
}
