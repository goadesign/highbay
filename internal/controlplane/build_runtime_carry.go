// This file carries runtime dependencies from the last published Build target.
// A newer project commit owns its manifest edits, including removed checksums.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	goa "goa.design/goa/v3/pkg"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
)

// buildRuntimeAdditions lists requirements and checksums a previous Build can
// supply beyond the currently agreed manifests.
type buildRuntimeAdditions struct {
	requirements []*modfile.Require
	checksums    string
}

// checkBuildRuntimeDependencies reads the manifests of two fixed commits and
// uses the same dependency decision as staging. Build admission can refuse
// edits it cannot carry before it saves a target.
func (c *ControlPlane) checkBuildRuntimeDependencies(
	ctx context.Context, repo, prefix, commit string, previous buildFile, revision storedRevision,
) error {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	project, err := readDependencyManifests(ctx, repo, prefix, commit, dependencyFiles[:])
	if err != nil {
		return genhighbay.MakeUnavailable(err)
	}
	agreed, err := readDependencyManifests(
		ctx, filepath.Join(c.cards.dir, designRepoName), "", revision.designCommit, dependencyFiles[:],
	)
	if err != nil {
		return genhighbay.MakeUnavailable(err)
	}
	_, err = c.resolveBuildDependencies(ctx, repo, prefix, commit, previous, revision, agreed, project)
	if err == nil {
		return nil
	}
	var refusal *goa.ServiceError
	if errors.As(err, &refusal) {
		return err
	}
	return genhighbay.MakeUnavailable(err)
}

// resolveBuildDependencies writes the manifests the exact target will stage
// into its Agreement files. Build admission uses the same decision to refuse
// incompatible outside edits before saving a successor.
func (c *ControlPlane) resolveBuildDependencies(
	ctx context.Context, repo, prefix, commit string, previous buildFile,
	revision storedRevision, agreed, project map[string]string,
) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	approvedSum := agreed["go.sum"]
	if reviewed := revision.madeFrom.projectCommit(); approvedSum != "" && reviewed != "" && reviewed != commit {
		files, err := readDependencyManifests(ctx, repo, prefix, reviewed, []genhighbay.DependencyFile{"go.sum"})
		if err != nil {
			return false, fmt.Errorf("read the project's reviewed checksums: %w", err)
		}
		approvedSum = newChecksumLines(files["go.sum"], approvedSum)
	}
	agreedMod, agreedPresent := agreed["go.mod"]
	module, runtimeSum, runtimeChanged, err := c.carryBuildRuntimeDependencies(
		ctx, repo, prefix, commit, previous, revision, agreedMod, approvedSum, project,
	)
	if err != nil {
		return false, err
	}
	projectMod, projectPresent := project["go.mod"]
	current := committedGoMod{text: projectMod, present: projectPresent}
	approved := committedGoMod{text: agreedMod, present: agreedPresent}
	staged := committedGoMod{text: module, present: agreedPresent}
	if err := checkBuildGoMod(
		ctx, repo, prefix, commit, revision.madeFrom, revision.dependencyReview, current, approved, staged,
	); err != nil {
		return false, err
	}
	if staged.present {
		agreed["go.mod"] = staged.text
	}
	if sum, present := studioBuildGoSum(project, approvedSum, runtimeSum); present {
		agreed["go.sum"] = sum
	} else {
		delete(agreed, "go.sum")
	}
	return runtimeChanged, nil
}

// carryBuildRuntimeDependencies builds the approved go.mod with any permitted
// runtime requirements and returns the checksum lines the previous Build may add.
func (c *ControlPlane) carryBuildRuntimeDependencies(
	ctx context.Context, repo, prefix, projectCommit string, previous buildFile,
	revision storedRevision, agreedMod, approvedSum string, project map[string]string,
) (string, []byte, bool, error) {
	base := previous.CurrentBaseCommit()
	if base == "" {
		return agreedMod, nil, false, nil
	}
	files, err := readDependencyManifests(ctx, repo, prefix, base, dependencyFiles[:])
	if err != nil {
		return "", nil, false, err
	}
	next, err := modfile.Parse("go.mod", []byte(agreedMod), nil)
	if err != nil {
		return "", nil, false, fmt.Errorf("parse the agreed go.mod: %w", err)
	}
	if files["go.mod"] == "" {
		return "", nil, false, errors.New("the current Build base has no go.mod")
	}
	carried, err := modfile.Parse("go.mod", []byte(files["go.mod"]), nil)
	if err != nil {
		return "", nil, false, fmt.Errorf("parse the current Build's go.mod: %w", err)
	}
	additions := buildRuntimeAdditions{checksums: files["go.sum"]}
	agreedVersions := runtimeModuleVersions(next)
	for _, requirement := range carried.Require {
		mod := requirement.Mod
		if previous.DesignDeps[mod.Path] == "" && revision.designDeps[mod.Path] == "" &&
			semver.Compare(mod.Version, agreedVersions[mod.Path]) > 0 {
			additions.requirements = append(additions.requirements, requirement)
		}
	}
	if len(previous.Targets) > 0 {
		published := previous.Targets[len(previous.Targets)-1]
		if projectCommit != published.ProjectCommit {
			additions, err = c.checkMovedProjectRuntimeDependencies(
				ctx, repo, prefix, projectCommit, published, approvedSum, project, additions,
			)
			if err != nil {
				return "", nil, false, err
			}
		}
	}
	if len(additions.requirements) == 0 {
		return agreedMod, []byte(additions.checksums), false, nil
	}
	for _, requirement := range additions.requirements {
		mod := requirement.Mod
		if agreedVersions[mod.Path] == "" {
			next.AddNewRequire(mod.Path, mod.Version, requirement.Indirect)
		} else if err := next.AddRequire(mod.Path, mod.Version); err != nil {
			return "", nil, false, err
		}
	}
	next.Cleanup()
	return string(modfile.Format(next.Syntax)), []byte(additions.checksums), true, nil
}

// checkMovedProjectRuntimeDependencies identifies Builder additions by
// subtracting the preceding target's reviewed and committed dependencies.
// It refuses carry that would restore a dependency the project since removed.
func (c *ControlPlane) checkMovedProjectRuntimeDependencies(
	ctx context.Context, repo, prefix, commit string, published publishedBuildTarget,
	approvedSum string, project map[string]string, additions buildRuntimeAdditions,
) (buildRuntimeAdditions, error) {
	paths := make([]genhighbay.DependencyFile, 0, 2)
	if len(additions.requirements) > 0 {
		paths = append(paths, "go.mod")
	}
	if additions.checksums != "" {
		paths = append(paths, "go.sum")
	}
	if len(paths) == 0 {
		return additions, nil
	}
	c.mu.RLock()
	_, priorAgreement, err := c.agreementMetadata(published.Agreements[len(published.Agreements)-1])
	c.mu.RUnlock()
	if err != nil {
		return buildRuntimeAdditions{}, err
	}
	spawnedFrom, err := readDependencyManifests(ctx, repo, prefix, published.ProjectCommit, paths)
	if err != nil {
		return buildRuntimeAdditions{}, err
	}
	priorAgreed, err := readDependencyManifests(
		ctx, filepath.Join(c.cards.dir, designRepoName), "", priorAgreement.designCommit, paths,
	)
	if err != nil {
		return buildRuntimeAdditions{}, err
	}

	var priorVersions, currentVersions map[string]string
	if len(additions.requirements) > 0 {
		priorVersions, err = parseRuntimeModuleVersions(spawnedFrom["go.mod"])
		if err != nil {
			return buildRuntimeAdditions{}, fmt.Errorf("read go.mod at %s: %w", published.ProjectCommit, err)
		}
		oldAgreedVersions, err := parseRuntimeModuleVersions(priorAgreed["go.mod"])
		if err != nil {
			return buildRuntimeAdditions{}, fmt.Errorf("read the preceding agreement's go.mod: %w", err)
		}
		currentVersions, err = parseRuntimeModuleVersions(project["go.mod"])
		if err != nil {
			return buildRuntimeAdditions{}, fmt.Errorf("read go.mod at %s: %w", commit, err)
		}
		additions.requirements = filterRuntimeRequirements(
			additions.requirements, priorVersions, oldAgreedVersions, currentVersions,
		)
	}
	if additions.checksums != "" {
		priorReviewed, err := readRuntimeReviewedChecksums(ctx, repo, prefix, priorAgreement, published.ProjectCommit, spawnedFrom["go.sum"])
		if err != nil {
			return buildRuntimeAdditions{}, err
		}
		approved := newChecksumLines(priorReviewed, priorAgreed["go.sum"])
		additions.checksums = newChecksumLines(spawnedFrom["go.sum"]+"\n"+approved, additions.checksums)
	}
	requestedChecksums := newChecksumLines(project["go.sum"]+"\n"+approvedSum, additions.checksums)
	requestedRequirements := make(map[string]string)
	for _, requirement := range additions.requirements {
		mod := requirement.Mod
		if currentVersions[mod.Path] != mod.Version {
			requestedRequirements[mod.Path] = mod.Version
		}
	}
	if err := checkRuntimeDependencyHistory(
		ctx, repo, prefix, published.ProjectCommit, commit,
		priorVersions, requestedRequirements, requestedChecksums,
	); err != nil {
		return buildRuntimeAdditions{}, err
	}
	return additions, nil
}

// checkRuntimeDependencyHistory reads only commits changing files whose earlier
// runtime additions would overwrite the newly selected project manifests.
func checkRuntimeDependencyHistory(
	ctx context.Context, repo, prefix, before, after string,
	previous, requirements map[string]string, checksums string,
) error {
	files := make([]genhighbay.DependencyFile, 0, 2)
	paths := make([]string, 0, 2)
	if len(requirements) > 0 {
		files = append(files, "go.mod")
		paths = append(paths, path.Join(prefix, "go.mod"))
	}
	if checksums != "" {
		files = append(files, "go.sum")
		paths = append(paths, path.Join(prefix, "go.sum"))
	}
	if len(files) == 0 {
		return nil
	}
	if err := checkRuntimeHistoryCompleteness(ctx, repo, before, after); err != nil {
		return err
	}
	commits, err := gainedProjectCommits(ctx, repo, after, before, paths...)
	if err != nil {
		return err
	}
	modules := slices.Sorted(maps.Keys(requirements))
	for _, commit := range commits {
		manifests, err := readDependencyManifests(ctx, repo, prefix, commit, files)
		if err != nil {
			return err
		}
		if len(requirements) > 0 {
			versions, err := parseRuntimeModuleVersions(manifests["go.mod"])
			if err != nil {
				return fmt.Errorf("read go.mod at %s: %w", commit, err)
			}
			for _, module := range modules {
				if versions[module] != previous[module] {
					return runtimeDependencyConflict(path.Join(prefix, "go.mod"), after,
						"the requirement for "+module+" "+requirements[module])
				}
			}
		}
		if checksums != "" {
			missing := newChecksumLines(manifests["go.sum"], checksums)
			if missing != checksums {
				line, _, _ := strings.Cut(newChecksumLines(missing, checksums), "\n")
				fields := strings.Fields(line)
				return runtimeDependencyConflict(path.Join(prefix, "go.sum"), after,
					"the checksum for "+strings.Join(fields[:min(2, len(fields))], " "))
			}
		}
	}
	return nil
}

// checkRuntimeHistoryCompleteness distinguishes a true root from a shallow
// boundary in the history newly reached by the project's selected commit.
func checkRuntimeHistoryCompleteness(ctx context.Context, repo, before, after string) error {
	out, err := runGitRead(ctx, repo, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(out)) == "false" {
		return nil
	}
	roots, err := runGitRead(ctx, repo, "rev-list", "--max-parents=0", after, "--not", before)
	if err != nil {
		return err
	}
	for _, root := range strings.Fields(string(roots)) {
		raw, err := runGitRead(ctx, repo, "cat-file", "commit", root)
		if err != nil {
			return err
		}
		headers, _, _ := strings.Cut(string(raw), "\n\n")
		if strings.Contains(headers, "\nparent ") {
			return fmt.Errorf(
				"Highbay cannot verify the dependency edits leading to project commit %s. Fetch the missing Git history, then resume the Build",
				after,
			)
		}
	}
	return nil
}

// runtimeDependencyConflict tells the owner which earlier Builder dependency
// conflicts with the project's history at the selected commit.
func runtimeDependencyConflict(file, commit, dependency string) error {
	return genhighbay.MakeConflict(fmt.Errorf(
		"%s at project commit %s changed %s, which this Build needs.",
		file, commit, dependency,
	))
}

// readRuntimeReviewedChecksums uses the project commit reconciled into the
// saved draft, which can precede the commit selected by Build.
func readRuntimeReviewedChecksums(
	ctx context.Context, repo, prefix string, revision storedRevision, selected, selectedSum string,
) (string, error) {
	if revision.madeFrom == nil {
		return "", errors.New("the saved agreement does not identify the project commit it was drafted from")
	}
	reviewed := revision.madeFrom.projectCommit()
	if reviewed == "" {
		return "", nil
	}
	if reviewed == selected {
		return selectedSum, nil
	}
	manifests, err := readDependencyManifests(ctx, repo, prefix, reviewed, []genhighbay.DependencyFile{"go.sum"})
	return manifests["go.sum"], err
}

// filterRuntimeRequirements keeps the selected project's exact versions and
// the versions that were added beyond the previous Build's reviewed inputs.
func filterRuntimeRequirements(
	requirements []*modfile.Require, priorProject, priorAgreement, selectedProject map[string]string,
) []*modfile.Require {
	var result []*modfile.Require
	for _, requirement := range requirements {
		mod := requirement.Mod
		if selectedProject[mod.Path] == mod.Version ||
			semver.Compare(mod.Version, priorProject[mod.Path]) > 0 &&
				semver.Compare(mod.Version, priorAgreement[mod.Path]) > 0 {
			result = append(result, requirement)
		}
	}
	return result
}

// parseRuntimeModuleVersions extracts require directives from a historical
// regular go.mod. The absence of that file means there are no requirements.
func parseRuntimeModuleVersions(text string) (map[string]string, error) {
	if text == "" {
		return nil, nil
	}
	file, err := modfile.Parse("go.mod", []byte(text), nil)
	if err != nil {
		return nil, err
	}
	return runtimeModuleVersions(file), nil
}

// runtimeModuleVersions indexes require directives by module path.
func runtimeModuleVersions(file *modfile.File) map[string]string {
	versions := make(map[string]string, len(file.Require))
	for _, require := range file.Require {
		versions[require.Mod.Path] = require.Mod.Version
	}
	return versions
}
