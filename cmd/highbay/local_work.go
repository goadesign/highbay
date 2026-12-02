// This file chooses operator-owned temporary storage for local CLI work.
// Builders may write the startup workspace and target directories, so compiler
// work, unpublished starters and command logs must be stored elsewhere.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/depinstall"
	"github.com/goadesign/highbay/internal/designeval"
)

// newLocalEvaluator constructs a design evaluator whose scratch directory lives
// under localEvalWorkDir(roots...) and shares either evalBuildCacheDir (when
// bound by a test runtime) or the operator-private build-cache directory beside
// designeval-work across CLI invocations.
func (runtime projectRuntime) newLocalEvaluator(roots ...string) (*designeval.Evaluator, error) {
	if runtime.evalBuildCacheDir != "" {
		evalWorkDir, err := runtime.localEvalWorkDir(roots...)
		if err != nil {
			return nil, err
		}
		return designeval.NewEvaluatorWithCache(evalWorkDir, runtime.evalBuildCacheDir)
	}
	evalWorkDir, buildCacheDir, err := runtime.localEvalStorage(roots...)
	if err != nil {
		return nil, err
	}
	return designeval.NewEvaluatorWithCache(evalWorkDir, buildCacheDir)
}

// protobufResolver binds the CLI's consent to one generation. A server
// uses the same installed tools with no installation consent.
func (runtime projectRuntime) protobufResolver(
	yes bool, output io.Writer, workspace string,
) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		tools, err := runtime.localBuildToolsDir(workspace)
		if err != nil {
			return "", err
		}
		opts := depinstall.Options{
			Input: os.Stdin, Output: output, Yes: yes, Interactive: upInteractive(os.Stdin),
		}
		return depinstall.ResolveBuildTools(ctx, tools, depinstall.Protobuf, opts)
	}
}

// localBuildToolsDir uses the same account-wide operator root as the project
// launcher. It checks both the startup and target Git workspaces before
// resolving an install path. This is read-only until installation is authorized.
func (runtime projectRuntime) localBuildToolsDir(workspaces ...string) (string, error) {
	startup, err := abspath.Eval(".")
	if err != nil {
		return "", err
	}
	protected, err := workspaceProtectedDirs(startup, context.WithTimeout)
	if err != nil {
		return "", err
	}
	for _, workspace := range workspaces {
		physical, err := abspath.Eval(workspace)
		if err != nil {
			return "", err
		}
		if slices.Contains(protected, physical) {
			continue
		}
		roots, err := workspaceProtectedDirs(physical, context.WithTimeout)
		if err != nil {
			return "", err
		}
		protected = append(protected, roots...)
	}
	root, err := runtime.operatorRootCandidate(protected[0], protected[1:]...)
	if err != nil {
		return "", err
	}
	dir, err := operatorBuildToolsDir(root)
	if err != nil {
		return "", err
	}
	return dir, validateWorkspaceDirSeparation("build tools directory", dir, protected...)
}

// operatorBuildToolsDir locates the account's tools without creating storage.
// An existing storage root must be private and owned by this account.
func operatorBuildToolsDir(root string) (string, error) {
	if err := validateOperatorPrivateDir(root); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", operatorRootError(root, err)
	}
	return filepath.Join(root, "tools"), nil
}

// localEvalWorkDir chooses a protected parent for a command's evaluator.
// roots are existing modules the command reads; startup is protected as well.
func (runtime projectRuntime) localEvalWorkDir(roots ...string) (string, error) {
	startup, err := abspath.Eval(".")
	if err != nil {
		return "", err
	}
	protected, err := physicalLocalRoots(append(roots, startup))
	if err != nil {
		return "", err
	}
	var failures []error
	for _, candidate := range runtime.localOperatorCandidates(startup) {
		work, err := createProtectedDir(filepath.Join(candidate, "designeval-work"), protected)
		if err == nil {
			return work, nil
		}
		failures = append(failures, err)
	}
	return "", fmt.Errorf("cannot find protected design evaluator storage outside the workspace: %w", errors.Join(failures...))
}

// localEvalStorage selects one operator candidate where both designeval-work
// and the shared 0o700 build-cache directory satisfy workspace separation and
// operator-private ownership checks.
func (runtime projectRuntime) localEvalStorage(roots ...string) (string, string, error) {
	startup, err := abspath.Eval(".")
	if err != nil {
		return "", "", err
	}
	protected, err := physicalLocalRoots(append(roots, startup))
	if err != nil {
		return "", "", err
	}
	var failures []error
	for _, candidate := range runtime.localOperatorCandidates(startup) {
		work, err := createProtectedDir(filepath.Join(candidate, "designeval-work"), protected)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		cacheTarget := filepath.Join(filepath.Dir(work), "build-cache")
		if err := validateWorkspaceDirSeparation("build cache directory", cacheTarget, protected...); err != nil {
			failures = append(failures, err)
			continue
		}
		if err := markOperatorPrivateDir(cacheTarget); err != nil {
			failures = append(failures, err)
			continue
		}
		cache, err := abspath.Eval(cacheTarget)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		return work, cache, nil
	}
	return "", "", fmt.Errorf("cannot find protected design evaluator storage outside the workspace: %w", errors.Join(failures...))
}

// localInitWorkDir chooses protected staging on the destination filesystem.
// targetParent may be anywhere; the CLI does not impose MCP's child-name rule.
func (runtime projectRuntime) localInitWorkDir(targetParent string) (string, error) {
	startup, err := abspath.Eval(".")
	if err != nil {
		return "", err
	}
	protected, err := physicalLocalRoots([]string{targetParent, startup})
	if err != nil {
		return "", err
	}
	parent := protected[0]
	candidates := runtime.localOperatorCandidates(startup)
	// A different destination mount may need protected storage beside its
	// parent, after every standard location has failed the complete check.
	candidates = append(candidates, filepath.Join(filepath.Dir(parent), fmt.Sprintf(".highbay-operator-%d", os.Getuid())))
	var failures []error
	for _, candidate := range candidates {
		work, err := createProtectedDir(filepath.Join(candidate, "init-stage"), protected)
		if err == nil {
			err = requireSameDevice(parent, work)
		}
		if err == nil {
			return work, nil
		}
		failures = append(failures, err)
	}
	return "", fmt.Errorf("cannot find protected init storage on the destination filesystem: %w", errors.Join(failures...))
}

// localOperatorCandidates lists the existing operator locations in preference
// order. Each owner applies all its requirements before selecting a location.
func (runtime projectRuntime) localOperatorCandidates(startup string) []string {
	var candidates []string
	if config, err := runtime.configRoot(); err == nil {
		candidates = append(candidates, filepath.Join(config, "highbay", "operator"))
	}
	return append(candidates,
		filepath.Join(os.TempDir(), fmt.Sprintf("highbay-operator-%d", os.Getuid())),
		filepath.Join(filepath.Dir(startup), fmt.Sprintf(".highbay-operator-%d", os.Getuid())),
	)
}

// physicalLocalRoots resolves existing roots before any temporary allocation.
func physicalLocalRoots(roots []string) ([]string, error) {
	resolved := make([]string, len(roots))
	for i, root := range roots {
		physical, err := abspath.Eval(root)
		if err != nil {
			return nil, err
		}
		resolved[i] = physical
	}
	return resolved, nil
}

// createProtectedDir checks existing ancestors before creating storage, so a
// symlinked parent cannot place new compiler files inside a builder's grant.
// A returned directory permits the current effective user to read, write, and
// search its entries: Go removes populated temporary children through their
// parent, which requires read permission as well as allocation permission.
func createProtectedDir(candidate string, protected []string) (string, error) {
	physical, err := abspath.EvalMissing(candidate)
	if err != nil {
		return "", err
	}
	for _, root := range protected {
		inside, err := abspath.Within(root, physical)
		if err != nil {
			return "", err
		}
		if inside {
			return "", fmt.Errorf("operator directory %s must be outside workspace %s", physical, root)
		}
	}
	if err := os.MkdirAll(physical, 0o700); err != nil {
		return "", err
	}
	physical, err = abspath.Eval(physical)
	if err != nil {
		return "", err
	}
	if err := unix.Faccessat(unix.AT_FDCWD, physical, unix.R_OK|unix.W_OK|unix.X_OK, unix.AT_EACCESS); err != nil {
		return "", fmt.Errorf("operator directory %s must allow allocating and cleaning up temporary files: %w", physical, err)
	}
	return physical, nil
}

// requireSameDevice rejects staging that a single directory rename cannot use.
func requireSameDevice(destination, work string) error {
	var a, b syscall.Stat_t
	if err := syscall.Stat(destination, &a); err != nil {
		return err
	}
	if err := syscall.Stat(work, &b); err != nil {
		return err
	}
	if a.Dev != b.Dev {
		return fmt.Errorf("init storage %s is on a different filesystem from %s", work, destination)
	}
	return nil
}
