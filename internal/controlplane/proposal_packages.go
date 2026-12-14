// This file reads the Go package links in the project commit a proposal uses.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/importguard"
)

// proposalServiceBaseline holds the committed design used to tell an added
// service from a service whose repository binding needs repair.
type proposalServiceBaseline struct {
	evaluation *designeval.SystemEvaluation
	design     preparedDesignCommit
}

// resolveProposalServices saves the locations the Architect can propose and
// returns any baseline it read. The usual Agreement readiness check consumes
// the same diagnostics the Architect sees while evaluating the draft.
func (c *ControlPlane) resolveProposalServices(
	ctx context.Context, repo, prefix, commit string, authored map[string]string,
	eval *designeval.SystemEvaluation, agreed map[string]importguard.ServiceLocation,
) (*proposalServiceBaseline, error) {
	project := designeval.ProjectServiceLayout{UnpublishedDesignOnly: commit == ""}
	var baseline *proposalServiceBaseline
	if commit != "" {
		var err error
		project, err = c.readCommittedServicePackages(ctx, repo, prefix, commit, eval)
		if err != nil {
			return nil, err
		}
	}
	project.Selections = eval.ServiceSelections
	project.Agreed = agreed
	locations, issues := designeval.ResolveProjectServiceLocations(eval.ServicePackages, project)
	for _, issue := range issues {
		if !errors.Is(issue, designeval.ErrServiceImplementationMissing) {
			continue
		}
		previous, design, err := c.evaluateProjectCommitBaseline(ctx, commit)
		if err != nil {
			return nil, err
		}
		baseline = &proposalServiceBaseline{evaluation: previous, design: design}
		var previousFiles map[string]string
		if (previous == nil || previous.Outcome == designeval.OutcomeFailed) && design.commit != "" {
			previousFiles, err = c.cards.readAuthoredDesign(ctx, design.commit)
			if err != nil {
				return nil, err
			}
		}
		project.Added = addedServices(eval.ServicePackages, authored, previous, previousFiles)
		locations, issues = designeval.ResolveProjectServiceLocations(eval.ServicePackages, project)
		break
	}
	eval.ServiceLocations = locations
	for _, key := range slices.Sorted(maps.Keys(issues)) {
		eval.Diagnostics = append(eval.Diagnostics, &genhighbay.StudioDesignDiagnostic{
			Code: "service_location", TargetKey: &key, Message: issues[key].Error(),
		})
	}
	if len(issues) > 0 {
		eval.Outcome = designeval.OutcomeSucceededWithDiagnostics
	}
	return baseline, nil
}

// addedServices compares the proposed contracts with the project's earlier
// design. If the earlier design could not be evaluated, an authored service
// folder must show that the service is new.
func addedServices(
	contracts map[string]string, authored map[string]string,
	previous *designeval.SystemEvaluation, previousFiles map[string]string,
) map[string]bool {
	prior := make(map[string]bool)
	authoredOnly := len(previousFiles) != 0
	if previous != nil && previous.Outcome != designeval.OutcomeFailed {
		authoredOnly = false
		for _, service := range previous.ServiceContracts {
			prior[service.ServiceKey] = true
		}
	} else if authoredOnly {
		prior = designeval.AuthoredServiceKeys(previousFiles)
	}
	proposed := designeval.AuthoredServiceKeys(authored)
	added := make(map[string]bool)
	for key := range contracts {
		if !prior[key] && (!authoredOnly || proposed[key]) {
			added[key] = true
		}
	}
	return added
}

// readCommittedServicePackages loads main-module packages that can name a
// service contract. It exports their source from the pinned Git tree without
// reading the person's working files or copying unrelated project assets.
func (c *ControlPlane) readCommittedServicePackages(
	ctx context.Context, repo, prefix, commit string, eval *designeval.SystemEvaluation,
) (_ designeval.ProjectServiceLayout, retErr error) {
	entries, err := lsCommittedTreeEntries(ctx, repo, commit, prefix)
	if err != nil {
		return designeval.ProjectServiceLayout{}, err
	}
	if unpublishedDesignOnly(entries) {
		return designeval.ProjectServiceLayout{UnpublishedDesignOnly: true}, nil
	}
	candidates, err := proposalPackageDirectories(ctx, repo, prefix, commit, eval.ServicePackages)
	if err != nil {
		return designeval.ProjectServiceLayout{}, err
	}
	for _, selection := range eval.ServiceSelections {
		if selection.Implementation != "" {
			candidates[selection.Implementation] = true
		}
	}
	if entry, found := entries[importguard.InventoryPath]; found && entry.mode != "100644" && entry.mode != "100755" {
		return designeval.ProjectServiceLayout{}, fmt.Errorf("committed %s must be a regular file", importguard.InventoryPath)
	}
	evidence := map[string]bool{
		"gen/highbay_manifest.json":    true,
		genpublish.PendingManifestPath: true,
		importguard.InventoryPath:      true,
	}
	for key := range eval.ServicePackages {
		location := importguard.HighbayServiceLocation(key)
		evidence[path.Join(location.Implementation, "dependencies_gen.go")] = true
		evidence[path.Join(location.Command, "main.go")] = true
	}
	var files []baselineFile
	for name, entry := range entries {
		if entry.mode != "100644" && entry.mode != "100755" {
			continue
		}
		if evidence[name] || path.Base(name) == "go.mod" || path.Base(name) == "go.sum" ||
			candidates[path.Dir(name)] && strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			files = append(files, baselineFile{name: name, mode: entry.mode, oid: entry.oid})
		}
	}
	slices.SortFunc(files, func(a, b baselineFile) int { return strings.Compare(a.name, b.name) })

	module, err := os.MkdirTemp(c.cards.dir, "proposal-go-packages-")
	if err != nil {
		return designeval.ProjectServiceLayout{}, err
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(module)) }()
	if len(files) > 0 {
		if err := exportBaselineFiles(ctx, repo, files, module); err != nil {
			return designeval.ProjectServiceLayout{}, err
		}
	}
	root, err := os.OpenRoot(module)
	if err != nil {
		return designeval.ProjectServiceLayout{}, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	managed, err := genpublish.ManagedServiceCommands(root)
	if err != nil {
		return designeval.ProjectServiceLayout{}, err
	}
	published, err := importguard.ReadInventoryKeys(root)
	if err != nil {
		return designeval.ProjectServiceLayout{}, err
	}
	packages, err := designeval.ReadProjectPackages(ctx, module)
	if err != nil {
		return designeval.ProjectServiceLayout{}, err
	}
	return designeval.ProjectServiceLayout{Packages: packages, Managed: managed, Published: published}, nil
}

// unpublishedDesignOnly proves the pinned module has no application files
// that need preserving. A nested module does not implement its parent.
func unpublishedDesignOnly(entries map[string]committedTreeEntry) bool {
	if _, present := entries[importguard.InventoryPath]; present {
		return false
	}
	nested := nestedModuleDirs(entries)
	for name := range entries {
		if designeval.IsApplicationGoSource(name) && !slices.ContainsFunc(nested, func(dir string) bool {
			return strings.HasPrefix(name, dir+"/")
		}) {
			return false
		}
	}
	return true
}

// proposalPackageDirectories finds possible importers in the committed tree.
// The Go tool decides which files and imports participate in those packages.
func proposalPackageDirectories(
	ctx context.Context, repo, prefix, commit string, contracts map[string]string,
) (map[string]bool, error) {
	args := []string{"grep", "-a", "-E", "-l", "-z"}
	for _, key := range slices.Sorted(maps.Keys(contracts)) {
		args = append(args, "-e", regexp.QuoteMeta(contracts[key]))
	}
	// A Go import string may spell a package path using numeric escapes.
	args = append(args, "-e", `\\([xuU]|[0-7])`, commit, "--")
	clean := cleanPrefixDir(prefix)
	if clean != "." {
		args = append(args, clean)
	}
	data, err := gitread.Command(ctx, repo, args...).Output()
	dirs := make(map[string]bool)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return dirs, nil
		}
		return nil, fmt.Errorf("find imports of service contracts in the project commit: %w", err)
	}
	for _, entry := range strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00") {
		name, found := strings.CutPrefix(entry, commit+":")
		if !found {
			return nil, errors.New("git grep returned a path outside the requested commit")
		}
		rel := name
		if clean != "." {
			rel, found = strings.CutPrefix(name, clean+"/")
			if !found {
				return nil, errors.New("git grep returned a path outside the project module")
			}
		}
		if strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_test.go") &&
			!strings.HasPrefix(rel, "gen/") {
			dirs[path.Dir(rel)] = true
		}
	}
	return dirs, nil
}
