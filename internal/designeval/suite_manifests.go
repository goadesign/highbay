// This file resolves the authored dependencies of a new evaluator module.
package designeval

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"

	"github.com/goadesign/highbay/internal/gomod"
	"github.com/goadesign/highbay/internal/procgroup"
)

// ResolveSuiteManifests resolves the starter's imports and the runtime used by
// its generated command against one system snapshot. It returns the two eval
// manifests from scratch. It does not compile or execute the system design.
func (e *Evaluator) ResolveSuiteManifests(
	ctx context.Context, snapshot SystemSnapshot, files map[string]string,
) (map[string]string, error) {
	var resolved map[string]string
	err := e.admitted(ctx, func(ctx context.Context, workDir string) (workErr error) {
		parent, err := parseSnapshotModule(snapshot.Manifests, nil)
		if err != nil {
			return err
		}
		eval, err := parseSnapshotModule(files, parent)
		if err != nil {
			return err
		}
		for _, replacement := range parent.Replace {
			replacementPath := replacement.New.Path
			if replacement.New.Version == "" {
				dir, ok := gomod.LocalReplacementDir(replacementPath)
				if !ok {
					return fmt.Errorf("cannot use project replacement %q in the test module", replacementPath)
				}
				replacementPath = path.Join("..", dir)
			}
			if err := eval.AddReplace(replacement.Old.Path, replacement.Old.Version,
				replacementPath, replacement.New.Version); err != nil {
				return err
			}
		}
		manifest, err := eval.Format()
		if err != nil {
			return err
		}
		dir, err := os.MkdirTemp(filepath.Dir(workDir), "highbay-suite-manifests-")
		if err != nil {
			return err
		}
		defer func() {
			// A listing whose processes remain may still use the folder: keep it.
			if stuck := (*procgroup.StopError)(nil); errors.As(workErr, &stuck) {
				workErr = fmt.Errorf("%w; the temporary directory %s is kept because the listing's processes may still use it", workErr, dir)
				return
			}
			workErr = errors.Join(workErr, os.RemoveAll(dir))
		}()
		if err := stageSnapshot(dir, snapshot.Manifests); err != nil {
			return err
		}
		if err := stageSnapshot(dir, snapshot.Authored); err != nil {
			return err
		}
		embedded := snapshot.Embedded
		if embedded == nil {
			embedded = snapshot.Source
		}
		if err := stageRootEmbeddedFiles(ctx, dir, snapshot.Authored, embedded, snapshot.EntryDir); err != nil {
			return err
		}
		if _, err := stagePackageInputs(ctx, dir, parent, snapshot.Source, snapshot.Authored,
			authoredDesignPatterns(snapshot.Authored, ".", snapshot.EntryDir)); err != nil {
			return err
		}
		suiteDir := filepath.Join(dir, gomod.TestModuleDir)
		if err := os.Mkdir(suiteDir, 0o700); err != nil {
			return err
		}
		if err := stageSnapshot(suiteDir, files); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(suiteDir, "go.mod"), manifest, 0o600); err != nil {
			return err
		}
		toolchain, err := resolveToolchainEnv(ctx)
		if err != nil {
			return err
		}
		goCmd := goCommand{bin: filepath.Join(toolchain.goroot, "bin", "go"), modCache: toolchain.modCache}
		err = goCmd.run(ctx, suiteDir, filepath.Join(dir, "load.log"), "list", "-mod=mod", "-deps",
			"./design/...", "github.com/goadesign/highbay/verify/suite")
		if err != nil {
			return fmt.Errorf("resolve the new eval/ module against the project design: %w", err)
		}
		resolved = make(map[string]string, 2)
		for _, name := range []string{"go.mod", "go.sum"} {
			data, err := os.ReadFile(filepath.Join(suiteDir, name))
			if err != nil {
				return err
			}
			resolved[name] = string(data)
		}
		return nil
	})
	return resolved, err
}
