// This file gives a repository without eval/ its first test module without
// editing the owner's checkout. The accepted design carries the same bytes.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/scaffold"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/mod/modfile"
)

// draftSuitePaths lists the test module files that draft setup can contribute
// to a Build. An Architect's other working files never enter the Agreement.
var draftSuitePaths = []string{
	scaffold.SuiteDir + "/go.mod",
	scaffold.SuiteDir + "/go.sum",
	scaffold.SuiteDir + "/acceptance/acceptance.go",
	scaffold.SuiteDir + "/design/design.go",
}

// draftSuiteConflict points to the owner action that preserves an occupied
// eval path. Projects already configured with an evaluator can still use it.
const draftSuiteConflict = "The project already has files at eval/ that are not a Highbay test module. Move that path aside and commit the change, or configure an evaluator with highbay verification set, then try again."

// prepareDraftSuite selects a committed project suite or prepares the starter
// files after the existing repository passes its adoption baseline.
func (c *ControlPlane) prepareDraftSuite(
	ctx context.Context, project *os.Root, manifests map[string]string, restoredCommit, entryDir string,
) (map[string]string, error) {
	if c.storedEvaluator() {
		return nil, nil
	}
	c.mu.RLock()
	adoption, err := c.cards.loadAdoption()
	c.mu.RUnlock()
	if err != nil || adoption.Baseline == nil || adoption.Baseline.State != "passed" ||
		adoption.BaselineTarget.Directory != project.Name() {
		return nil, err
	}
	info, statErr := project.Lstat(scaffold.SuiteDir)
	switch {
	case statErr == nil:
		if !info.IsDir() {
			return nil, errors.New(draftSuiteConflict)
		}
		modPath := path.Join(scaffold.SuiteDir, "go.mod")
		suiteMod, err := designeval.ReadRegularFile(project, modPath, maxLayoutFileBytes)
		if err == nil {
			if _, err := designeval.SuiteCommandFromManifests([]byte(manifests["go.mod"]), suiteMod); err != nil {
				return nil, errors.New(draftSuiteConflict)
			}
			return nil, nil
		}
		if errors.Is(err, designeval.ErrNotRegularFile) || errors.Is(err, designeval.ErrFileTooLarge) {
			return nil, errors.New(draftSuiteConflict)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		dir, err := project.Open(scaffold.SuiteDir)
		if err != nil {
			return nil, err
		}
		_, readErr := dir.Readdirnames(1)
		if err := dir.Close(); err != nil {
			return nil, err
		}
		switch {
		case readErr == nil:
			return nil, errors.New(draftSuiteConflict)
		case !errors.Is(readErr, io.EOF):
			return nil, readErr
		}
	case !errors.Is(statErr, fs.ErrNotExist):
		return nil, statErr
	}
	if restoredCommit != "" {
		files, err := c.cards.readDraftSuiteCommit(ctx, restoredCommit)
		if err != nil || len(files) > 0 {
			return files, err
		}
	}
	if err := requireProjectGenerationVersion(c.highbayVersion, "retry creating the draft"); err != nil {
		trace.SpanFromContext(ctx).AddEvent("draft_initialization_refused",
			trace.WithAttributes(attribute.String("highbay.draft.refusal_reason", highbayVersionUnavailable)))
		return nil, err
	}
	projectMod, err := modfile.Parse("go.mod", []byte(manifests["go.mod"]), nil)
	if err != nil {
		return nil, fmt.Errorf("read the adopted module for eval/: %w", err)
	}
	if projectMod.Module == nil {
		return nil, errors.New("the project go.mod must declare a module before Highbay can initialize eval/")
	}
	files, err := scaffold.AdoptedSuite(projectMod.Module.Mod.Path, entryDir, c.highbayVersion, manifests["go.sum"])
	if err != nil {
		return nil, fmt.Errorf("prepare the adopted project's test module: %w", err)
	}
	return files, nil
}

// readDraftSuite reads the starter files when the draft holds a test module.
// Existing project suites stay at their project commit.
func readDraftSuite(draft *os.Root) (map[string]string, error) {
	var files map[string]string
	for _, name := range draftSuitePaths {
		content, err := designeval.ReadRegularFile(draft, name, maxLayoutFileBytes)
		if errors.Is(err, fs.ErrNotExist) && files == nil {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read the draft's test module: %w", err)
		}
		if files == nil {
			files = make(map[string]string, len(draftSuitePaths))
		}
		files[name] = string(content)
	}
	return files, nil
}

// readDraftSuiteCommit retrieves the optional, exact starter module from the
// private design commit saved with a revision.
func (s *cardStore) readDraftSuiteCommit(
	ctx context.Context, commit string,
) (map[string]string, error) {
	if commit == "" {
		return nil, nil
	}
	repo := filepath.Join(s.dir, designRepoName)
	var files map[string]string
	for _, name := range draftSuitePaths {
		content, found, err := readGitBlob(ctx, repo, commit, name)
		if err != nil {
			return nil, err
		}
		if !found {
			if files == nil {
				return nil, nil
			}
			return nil, fmt.Errorf("recorded draft test module is missing %s", name)
		}
		if files == nil {
			files = make(map[string]string, len(draftSuitePaths))
		}
		files[name] = string(content)
	}
	return files, nil
}

// isDraftSuitePath keeps these files out of the authored system design.
func isDraftSuitePath(name string) bool {
	return slices.Contains(draftSuitePaths, name)
}

// writeDraftSuiteToBuild copies the files in the agreed seed into a staged
// project whose exact commit did not have eval/. It cannot overwrite a file.
func writeDraftSuiteToBuild(stage *os.Root, files map[string]string) error {
	if len(files) == 0 {
		return errors.New("The agreed design did not record the project's test module")
	}
	for _, name := range draftSuitePaths {
		if err := stage.MkdirAll(path.Dir(name), 0o700); err != nil {
			return err
		}
		file, err := stage.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, writeErr := file.WriteString(files[name])
		if err := errors.Join(writeErr, file.Close()); err != nil {
			return err
		}
	}
	return nil
}

// resolveDraftSuiteAt records the resolved test module next to the exact
// design and embedded files that the Story refresh evaluated.
func (c *ControlPlane) resolveDraftSuiteAt(
	ctx context.Context, repo, prefix, commit string, prepared preparedDesignCommit,
	authored, manifests map[string]string, entryDir string, evaluated *designeval.SystemEvaluation,
) (_ preparedDesignCommit, retErr error) {
	files, err := c.cards.readDraftSuiteCommit(ctx, prepared.commit)
	if err != nil || len(files) == 0 {
		return prepared, err
	}
	embedded := gitread.NewModuleSource(ctx, filepath.Join(c.cards.dir, designRepoName), "", prepared.commit)
	source := gitread.NewModuleSource(ctx, repo, prefix, commit)
	defer func() { retErr = errors.Join(retErr, embedded.Close(), source.Close()) }()
	suiteFiles := make(map[string]string, len(files))
	for name, content := range files {
		suiteFiles[strings.TrimPrefix(name, scaffold.SuiteDir+"/")] = content
	}
	// A diagnostic that blocks Agreement can also stop test generation. Leave
	// the flows out until the design can be agreed. The refresh after the fix
	// resolves the module again.
	var stories []designeval.StorySummary
	if len(studioPersonDiagnostics(evaluated.Diagnostics, map[string]bool{}, unfinishedFlowKeysOf(evaluated))) == 0 {
		stories = evaluated.Stories
	}
	resolved, err := c.evaluator.ResolveSuiteManifests(ctx, designeval.SystemSnapshot{
		Authored: authored, Manifests: manifests, Source: source, Embedded: embedded, EntryDir: entryDir,
	}, evaluated.DesignDeps, stories, suiteFiles)
	if err != nil {
		return preparedDesignCommit{}, err
	}
	treeFiles := maps.Clone(authored)
	maps.Copy(treeFiles, manifests)
	maps.Copy(treeFiles, files)
	for name, content := range resolved {
		treeFiles[path.Join(scaffold.SuiteDir, name)] = content
	}
	paths, err := designeval.EmbeddedDesignPaths(ctx, authored, embedded, entryDir)
	if err != nil {
		return preparedDesignCommit{}, err
	}
	return c.cards.prepareDesignTree(ctx, treeFiles, entryDir, embeddedDesignInputs{names: paths, source: embedded})
}
