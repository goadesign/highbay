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

// prepareDraftSuite uses the project's test module when present. It seeds a
// missing module for a Highbay starter or a project admitted through adoption,
// including one that previously used a stored evaluator.
// adopted records the passed baseline and Start at the moment the draft pinned
// its commit. A check on a newer commit can replace the saved baseline while
// the draft is still preparing the approved commit.
func (c *ControlPlane) prepareDraftSuite(
	ctx context.Context, project *os.Root, manifests map[string]string, restoredCommit, entryDir string, adopted bool,
) (map[string]string, error) {
	if c.storedEvaluator() {
		return nil, nil
	}
	if !adopted {
		c.mu.RLock()
		_, canSeed, err := c.readWorkspaceRecord()
		if err == nil && !canSeed {
			var adoption savedAdoption
			adoption, err = c.cards.loadAdoption()
			canSeed = adoption.Baseline != nil && adoption.Baseline.State == "passed" &&
				adoption.BaselineTarget.Directory == project.Name()
		}
		c.mu.RUnlock()
		if err != nil || !canSeed {
			return nil, err
		}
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
	return c.adoptedSuiteSeed(ctx, manifests, entryDir)
}

// adoptedSuiteSeed builds the initial eval module from the project's module
// contract and the running Highbay version. Its caller owns checkout admission.
func (c *ControlPlane) adoptedSuiteSeed(
	ctx context.Context, manifests map[string]string, entryDir string,
) (map[string]string, error) {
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
	resolved, err := c.evaluator.ResolveSuiteManifests(ctx, designeval.SystemSnapshot{
		Authored: authored, Manifests: manifests, Source: source, Embedded: embedded, EntryDir: entryDir,
	}, evaluated.DesignDeps, suiteFlows(evaluated), suiteFiles)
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

// suiteFlows returns the flows whose tests a new test module's command
// imports. A diagnostic that blocks Agreement can also stop test generation,
// so a design with one contributes no flows. The next check after the fix
// resolves the module again.
func suiteFlows(evaluated *designeval.SystemEvaluation) []designeval.StorySummary {
	blocking := studioPersonDiagnostics(evaluated.Diagnostics, map[string]bool{}, unfinishedFlowKeysOf(evaluated))
	if len(blocking) > 0 {
		return nil
	}
	return evaluated.Stories
}

// draftSuiteVersionAdvice says how the owner can raise the project to the
// versions its new test module needs, and what the Architect does before and
// after that for source. It is empty unless every difference is a released
// module the project selects at an older version. Agreement does not show a
// version raised only in the draft, and Build would write it over the
// project's go.mod. An assigned folder keeps its proposal's versions, so its
// request is withdrawn before the work continues in the ordinary draft.
func draftSuiteVersionAdvice(err error, source assignedStoryTarget) string {
	updates := designeval.SuiteDependencyUpdates(err)
	if len(updates) == 0 {
		return ""
	}
	report := "so the Architect does not raise them only in the draft. " +
		"It tells the owner which versions differ and that the new test module needs the project to select its versions. " +
		"If they agree, they run"
	finish := "Then it calls refresh_story."
	if _, assigned := source.(designUpdateRefreshTarget); assigned {
		report = "and this assigned folder keeps the versions of its proposal, so the Architect does not raise them here. " +
			"It calls report_design_update_attention with cannot_apply and a reason that names the versions that differ. " +
			"If the owner agrees to the new versions, they withdraw this request, then run"
		finish = "Then it calls refresh_story and revise_change. The owner can send the request again on that proposal."
	}
	return "\nThe owner decides the project's dependency versions, " + report +
		" this in the project folder and commit go.mod and go.sum: GOWORK=off go get " + strings.Join(updates, " ") +
		"\nAfter the commit, the Architect calls get_brief and follows its next_action. When the design can continue, it calls update_draft, " +
		"sets the versions it lists in the draft's go.mod, and adds the lines of the project's go.sum that the draft's go.sum lacks. " +
		finish
}
