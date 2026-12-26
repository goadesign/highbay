// This file collects mocks using the compiler's staged module, where Go can
// resolve the authored external clients and their SDK types accurately.
package designeval

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"

	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/internal/repoclass"
)

// GenerateExternalMocks stages files in an isolated temporary directory under
// the evaluator's concurrency slot, streams pinned replacement packages,
// pre-fetches dependencies without exposing module command stderr,
// and renders only the external client mocks listed in inventory offline with
// CGO_ENABLED=0, GOENV=off, GOWORK=off, GOPROXY=off, and the evaluator's build cache.
func (e *Evaluator) GenerateExternalMocks(
	ctx context.Context, snapshot ModuleSnapshot, inventory importguard.Inventory,
) (map[string][]byte, error) {
	var out map[string][]byte
	err := e.admitted(ctx, func(ctx context.Context, workDir string) error {
		var genErr error
		out, genErr = generateExternalMocks(ctx, snapshot, inventory, workDir, e.buildCacheDir)
		return genErr
	})
	return out, err
}

// generateExternalMocks validates and stages a clean snapshot, pre-fetches
// required module archives without leaking proxy/HOME stderr, runs
// importguard.ExternalMocks offline, and classifies failures with phaseError
// and scrubbed commandOutputError diagnostics.
func generateExternalMocks(
	ctx context.Context,
	snapshot ModuleSnapshot,
	inventory importguard.Inventory,
	workDir, buildCacheDir string,
) (out map[string][]byte, retErr error) {
	phase := phaseCheckFiles
	defer func() {
		if retErr != nil {
			retErr = &phaseError{phase: phase, err: retErr}
		}
	}()
	if buildCacheDir == "" {
		buildCacheDir = filepath.Join(workDir, "gocache")
	}
	mod, err := validateModuleSnapshot(snapshot.Files, nil, repoclass.StandardDesignDir)
	if err != nil {
		return nil, &snapshotValidationError{err: err}
	}
	phase = "preparing the design compiler"
	tc, err := resolveToolchainEnv(ctx)
	if err != nil {
		return nil, err
	}
	phase = "preparing the temporary compiler files"
	tmpDir, err := os.MkdirTemp(filepath.Dir(workDir), "highbay-extmocks-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	defer func() {
		// A load whose processes remain may still use the folder: keep it.
		if stuck := (*procgroup.StopError)(nil); errors.As(retErr, &stuck) {
			retErr = fmt.Errorf("%w; the temporary directory %s is kept because the load's processes may still use it", retErr, tmpDir)
			return
		}
		opErr := retErr
		if rmErr := os.RemoveAll(tmpDir); rmErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("remove temp dir: %w", rmErr))
			if opErr == nil {
				phase = "removing the temporary compiler files"
			}
		}
	}()
	targetDir := filepath.Join(tmpDir, "target")
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		return nil, fmt.Errorf("mkdir target: %w", err)
	}
	if err := stageSnapshot(targetDir, snapshot.Files); err != nil {
		return nil, err
	}

	patterns := importguard.ExternalClientPatterns(inventory)
	if len(patterns) == 0 {
		return map[string][]byte{}, nil
	}
	embedded := snapshot.Embedded
	if embedded == nil {
		embedded = snapshot.Source
	}
	if err := stageRootEmbeddedFiles(ctx, targetDir, snapshot.Files, embedded, repoclass.StandardDesignDir); err != nil {
		return nil, err
	}
	if _, err := stagePackageInputs(ctx, targetDir, mod, snapshot.Source, snapshot.Files, patterns); err != nil {
		return nil, err
	}

	// Pre-fetch required archives in phaseLoadModules using the operator's Go
	// download settings while withholding raw module-command stderr (which can
	// contain GOPROXY URLs, credentials, or HOME paths).
	phase = phaseLoadModules
	loadArgs := append([]string{"list", "-mod=readonly", "-e", "-deps", "-f", ""}, patterns...)
	loadCmd := exec.CommandContext(ctx, filepath.Join(tc.goroot, "bin", "go"), loadArgs...)
	loadCmd.Dir = targetDir
	loadCmd.Env = append(GoEnv(),
		"PATH="+filepath.Join(tc.goroot, "bin"), "GOROOT="+tc.goroot,
		"GOMODCACHE="+tc.modCache, "GOCACHE="+buildCacheDir, "GOENV=off",
	)
	loadCmd.Stdout, loadCmd.Stderr = io.Discard, io.Discard
	if err := runInGroup(loadCmd, ModuleCommandStop); err != nil {
		return nil, fmt.Errorf("load external client module dependencies: %w", err)
	}
	tc.modCache, err = abspath.EvalMissing(tc.modCache)
	if err != nil {
		phase = "preparing the design compiler"
		return nil, fmt.Errorf("resolve compiler module cache: %w", err)
	}
	paths := diagnosticPaths{
		source: targetDir, temporary: tmpDir, work: workDir, buildCache: buildCacheDir,
		goroot: tc.goroot, modCache: tc.modCache,
	}

	// Render mocks completely offline (GOPROXY=off, no HOME, CGO_ENABLED=0).
	phase = phaseEvaluateDSL
	offlineEnv := generatorEnv(tc, buildCacheDir, "")
	mocks, err := importguard.ExternalMocks(ctx, targetDir, offlineEnv, inventory)
	if err != nil {
		return nil, &commandOutputError{err: errors.New("generate external client mocks"), output: err.Error(), paths: paths}
	}
	return mocks, nil
}

// collectExternalMocks uses the exact generated package inventory. New client
// scaffolds are staged into the temporary module before the shared renderer
// checks the Client declarations and builds the mock.
func collectExternalMocks(ctx context.Context, output programOutput, sources map[string][]byte) (retErr error) {
	rawInventory, present := sources[importguard.InventoryPath]
	if !present {
		return nil
	}
	inventory, err := importguard.ParseInventory(rawInventory)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(output.targetDir)
	if err != nil {
		return fmt.Errorf("open staged target for external mocks: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	for _, service := range inventory {
		for _, external := range service.ExternalClients {
			dir := path.Join(service.Implementation, "clients", external)
			name := path.Join(dir, "client.go")
			source, scaffolded := sources[name]
			if !scaffolded {
				continue
			}
			if err := root.MkdirAll(dir, 0o750); err != nil {
				return fmt.Errorf("stage external client %s: %w", name, err)
			}
			file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return fmt.Errorf("stage external client %s: %w", name, err)
			}
			_, writeErr := file.Write(source)
			if err := errors.Join(writeErr, file.Close()); err != nil {
				return fmt.Errorf("stage external client %s: %w", name, err)
			}
		}
	}
	if output.packageStage != nil {
		// The selected clients use the same pinned source as the design. Their
		// additional packages are staged after the design dependency digest.
		if err := output.packageStage.selectPackages(ctx, output.targetFiles, importguard.ExternalClientPatterns(inventory)); err != nil {
			return err
		}
	}
	mocks, err := importguard.ExternalMocks(ctx, output.targetDir, output.moduleEnv, inventory)
	if err != nil {
		return err
	}
	maps.Copy(sources, mocks)
	return nil
}
