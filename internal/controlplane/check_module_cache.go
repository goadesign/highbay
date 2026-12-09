// This file validates the retained dependency input at server and helper ingress.
// The cache lives outside operation storage so recovery cannot remove it.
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

// validateStartupCheckCaches ensures any configured Docker module and build
// caches are private, physical, separate from storage/source, and separate
// from each other.
func validateStartupCheckCaches(
	opts Options, runsDir, initStageDir string, verif verifier, protectedDirs []string,
) error {
	if opts.CheckModuleCacheDir == "" && opts.CheckBuildCacheDir == "" {
		return nil
	}
	excluded := append([]string{opts.CardsDir, runsDir, initStageDir, opts.BuildCacheDir}, protectedDirs...)
	if cfg := verifierRuns(verif); cfg != nil {
		excluded = append(excluded, cfg.RunsDir, cfg.Plan.ReportDir)
	}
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

// validateCheckModuleCacheDir admits an existing physical, private directory
// owned by the effective user. excluded contains source and independently
// cleaned storage roots; neither may contain the other. The server validates
// configuration once, and the helper validates its transient process input
// before allocating scratch or contacting Docker.
func validateCheckModuleCacheDir(dir string, excluded ...string) error {
	return validateCheckCacheDir("check module cache directory", dir, excluded...)
}

// validateCheckBuildCacheDir admits an existing physical, private directory
// owned by the effective user for retained Linux Docker GOCACHE entries.
func validateCheckBuildCacheDir(dir string, excluded ...string) error {
	return validateCheckCacheDir("check build cache directory", dir, excluded...)
}

// validateCheckCacheDir verifies a retained Docker check cache directory is an
// absolute physical private directory outside every excluded root.
func validateCheckCacheDir(label, dir string, excluded ...string) error {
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
	if st.Uid != uint32(os.Geteuid()) || st.Mode&0o777 != 0o700 {
		return fmt.Errorf("%s %s must be owned by effective uid %d with mode 0700", label, dir, os.Geteuid())
	}
	if err := unix.Faccessat(unix.AT_FDCWD, dir, unix.R_OK|unix.W_OK|unix.X_OK, unix.AT_EACCESS); err != nil {
		return fmt.Errorf("%s %s is not accessible: %w", label, dir, err)
	}
	for _, root := range excluded {
		if root == "" {
			continue
		}
		physicalRoot, err := abspath.EvalMissing(root)
		if err != nil {
			return fmt.Errorf("resolve %s exclusion %s: %w", label, root, err)
		}
		inside, err := filepath.Rel(physicalRoot, dir)
		if err != nil {
			return err
		}
		contains, err := filepath.Rel(dir, physicalRoot)
		if err != nil {
			return err
		}
		if filepath.IsLocal(inside) || filepath.IsLocal(contains) {
			return fmt.Errorf("%s %s must be separate from source and operation storage %s", label, dir, physicalRoot)
		}
	}
	return nil
}
