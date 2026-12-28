// This file resolves the dependencies of a test module Highbay is creating.
package designeval

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"

	"github.com/goadesign/highbay/internal/gomod"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/internal/repoclass"
)

// ResolveSuiteManifests completes the go.mod and go.sum of a test module that
// Highbay is creating, so the command generated for it loads without edits.
// files is that new module. designDeps is snapshot's evaluated dependency
// record. stories are its flows once the design can generate tests.
//
// With a finished flow it generates the test command in private files and
// resolves what that command imports. The generator refuses a module without
// a scenario, so with none it resolves only the module's design. A later call
// with a finished flow completes the manifests. Neither files nor the system's
// own modules are changed.
func (e *Evaluator) ResolveSuiteManifests(
	ctx context.Context, snapshot SystemSnapshot, designDeps map[string]string,
	stories []StorySummary, files map[string]string,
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
		resolve := func(packages ...string) error {
			args := append([]string{"list", "-mod=mod", "-deps", "./design/..."}, packages...)
			if err := goCmd.run(ctx, suiteDir, filepath.Join(dir, "load.log"), args...); err != nil {
				return fmt.Errorf("resolve the new eval/ module against the project design: %w", err)
			}
			manifests, err := readSuiteManifests(suiteDir)
			if err != nil {
				return err
			}
			resolved = manifests
			return nil
		}
		table, scenarios, err := StoryTests(os.DirFS(suiteDir), stories)
		if err != nil {
			return fmt.Errorf("render the new eval/ module's Story tests: %w", err)
		}
		if len(scenarios) == 0 {
			return resolve()
		}
		// The generator loads the design with the Story table in it, so its
		// imports must resolve first.
		if err := stageSnapshot(suiteDir, map[string]string{StoryTestsPath: string(table)}); err != nil {
			return err
		}
		if err := resolve(); err != nil {
			return err
		}
		suite := maps.Clone(files)
		maps.Copy(suite, resolved)
		suite[StoryTestsPath] = string(table)
		generated, err := e.generateSuite(ctx, workDir, snapshot.contractFiles(designDeps), suite)
		if err != nil {
			return fmt.Errorf("generate the new eval/ module's test command: %w", err)
		}
		command := SuiteCommandPackage(parent.Module.Mod.Path)
		if _, ok := generated[path.Join(command, "main.go")]; !ok {
			// A design without services has no program for a test to start.
			return nil
		}
		outputs := make(map[string]string, len(generated))
		for name, content := range generated {
			outputs[name] = string(content)
		}
		if err := stageSnapshot(suiteDir, outputs); err != nil {
			return err
		}
		return resolve(command)
	})
	return resolved, err
}

// contractFiles returns the part of the snapshot that suite generation stages
// beside eval/, bound to the design's evaluated dependencies.
func (s SystemSnapshot) contractFiles(designDeps map[string]string) ContractFilesClosure {
	entryDir := cmp.Or(s.EntryDir, repoclass.StandardDesignDir)
	files := make(map[string]string, len(s.Authored))
	for name, content := range s.Authored {
		if IsContractClosurePath(name, entryDir) {
			files[name] = content
		}
	}
	return ContractFilesClosure{
		Files: files, Manifests: s.Manifests, DesignDeps: designDeps,
		Source: s.Source, Embedded: s.Embedded, EntryDir: entryDir,
	}
}

// readSuiteManifests reads the module files Go updated in a staged suite.
func readSuiteManifests(suiteDir string) (map[string]string, error) {
	manifests := make(map[string]string, 2)
	for _, name := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join(suiteDir, name))
		if err != nil {
			return nil, err
		}
		manifests[name] = string(data)
	}
	return manifests, nil
}
