// This file reads the Go package links in the project commit a proposal uses.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	"github.com/goadesign/highbay/internal/testwriter"
)

// proposalSourceError retains a committed source failure for the Go caller
// and identifies the retrieval or validation step for Story refresh.
type proposalSourceError struct {
	kind string
	err  error
}

// missingProgramEntrypoint names an adopted command with no usable Go entrypoint.
type missingProgramEntrypoint struct{ command string }

// Error names the command and the missing declaration.
func (e *missingProgramEntrypoint) Error() string {
	return fmt.Sprintf("the selected program at %s needs a func main in its active Go files", e.command)
}

const (
	// proposalTreeUnreadable identifies a failed Git read of the pinned project.
	proposalTreeUnreadable = "project_commit_unreadable"
	// proposalInventoryUnreadable identifies a failed Git read of the inventory.
	proposalInventoryUnreadable = "inventory_unreadable"
	// proposalInventoryInvalid identifies a committed inventory that needs replacement.
	proposalInventoryInvalid = "inventory_invalid"
)

// Error retains the original cause for callers that own the source.
func (e *proposalSourceError) Error() string { return e.err.Error() }

// Unwrap keeps cancellation and Git failures visible to Go callers.
func (e *proposalSourceError) Unwrap() error { return e.err }

// recovery tells the Architect what can be repaired without including Git
// output, repository locations or values from the inventory.
func (e *proposalSourceError) recovery() string {
	switch e.kind {
	case proposalInventoryInvalid:
		return " The committed " + importguard.InventoryPath + " is invalid. Restore it from generated output or regenerate the project's code, commit the result, and check the design again."
	case proposalInventoryUnreadable:
		return " Git could not read " + importguard.InventoryPath + " from the project commit. Make sure the commit and its files are available in the local repository, then check the design again."
	default:
		return " Git could not read the project commit. Make sure the commit and its files are available in the local repository, then check the design again."
	}
}

// resolveProposalServices saves the locations the Architect can propose and
// the locations that need code. Agreement uses those same placements.
func (c *ControlPlane) resolveProposalServices(
	ctx context.Context, repo, prefix, commit string, eval *designeval.SystemEvaluation,
) error {
	project := designeval.ProjectServiceLayout{UnpublishedDesignOnly: commit == ""}
	if commit != "" {
		var err error
		project, err = c.readCommittedServicePackages(ctx, repo, prefix, commit, eval)
		if err != nil {
			return err
		}
	}
	project.Selections = eval.ServiceSelections
	for key, selection := range project.Selections {
		if _, published := project.Published[key]; published || project.Managed[key] {
			continue
		}
		if _, found := project.MainPackage(selection.Command); !found {
			continue
		}
		if project.ProgramAdoptions == nil {
			project.ProgramAdoptions = make(map[string]string)
		}
		project.ProgramAdoptions[key] = selection.Command
	}
	locations, newCode, issues := designeval.ResolveProjectServiceLocations(eval.ServicePackages, project)
	eval.ServiceLocations = locations
	eval.AdoptedPrograms = nil
	for _, key := range newCode {
		if _, found := project.ProgramAdoptions[key]; !found {
			continue
		}
		location := locations[key]
		if err := checkCommittedProgramEntrypoint(ctx, repo, prefix, commit, project, location.Command); err != nil {
			var missing *missingProgramEntrypoint
			if !errors.As(err, &missing) {
				return err
			}
			issues[key] = err
			delete(locations, key)
			continue
		}
		generated, err := testwriter.SliceHighbayGeneratedFiles(ctx, repo, prefix, commit, location)
		if err != nil {
			return err
		}
		files, err := listCommittedProposalCommandFiles(ctx, repo, prefix, commit, location, generated)
		if err != nil {
			return err
		}
		if len(files) == 0 {
			return fmt.Errorf("the selected main at %s has no committed command files", location.Command)
		}
		if eval.AdoptedPrograms == nil {
			eval.AdoptedPrograms = make(map[string]designeval.AdoptedProgram)
		}
		eval.AdoptedPrograms[key] = designeval.AdoptedProgram{ModulePrefix: prefix, FileCount: len(files)}
	}
	eval.NewServiceCode = slices.DeleteFunc(newCode, func(key string) bool { return issues[key] != nil })
	for _, key := range slices.Sorted(maps.Keys(issues)) {
		diagnostic := &genhighbay.StudioDesignDiagnostic{
			Code: "service_location", TargetKey: &key, Message: issues[key].Error(),
		}
		var missing *missingProgramEntrypoint
		if errors.As(issues[key], &missing) {
			diagnostic.Code = "missing_program_entrypoint"
			diagnostic.CommandDir = &missing.command
			diagnostic.Message += ". Use the program selected in Discover. If it needs a main function, ask the owner to restore and commit it and reopen the saved request in Discover on the new commit before you refresh the Story."
		}
		eval.Diagnostics = append(eval.Diagnostics, diagnostic)
	}
	if len(issues) > 0 {
		eval.Outcome = designeval.OutcomeSucceededWithDiagnostics
	}
	return nil
}

// checkCommittedProgramEntrypoint reads only a claimed command's active Go
// files. Ordinary generated, linked, and worker placements keep their checks.
func checkCommittedProgramEntrypoint(
	ctx context.Context, repo, prefix, commit string, project designeval.ProjectServiceLayout, command string,
) error {
	main, found := project.MainPackage(command)
	if !found {
		return &missingProgramEntrypoint{command: command}
	}
	source := gitread.NewModuleSource(ctx, repo, prefix, commit)
	entrypoint, err := designeval.HasMainEntrypoint(main, source.OpenFile)
	if err := errors.Join(err, source.Close()); err != nil {
		return err
	}
	if !entrypoint {
		return &missingProgramEntrypoint{command: command}
	}
	return nil
}

// checkProposedProgram binds a refresh's plain program to the person's saved
// choice for this request. The caller holds the card lock through publication.
func checkProposedProgram(brief briefRecord, snapshot refreshedSnapshot) error {
	if snapshot.systemEval == nil || len(snapshot.systemEval.AdoptedPrograms) == 0 {
		return nil
	}
	if len(snapshot.systemEval.AdoptedPrograms) != 1 {
		return genhighbay.MakeUnprocessable(errors.New("a proposal can adopt only the main package selected for this request"))
	}
	if brief.Delivery == nil || brief.Delivery.Service == nil || snapshot.madeFrom == nil {
		return genhighbay.MakeUnprocessable(errors.New("the saved request must select this existing main package in Discover"))
	}
	selected, existing := brief.Delivery.Service.AsExisting()
	for key := range snapshot.systemEval.AdoptedPrograms {
		if !existing || selected.PackageDir != snapshot.systemEval.ServiceLocations[key].Command {
			return genhighbay.MakeUnprocessable(errors.New("the proposal must use the main package selected for this request in Discover"))
		}
	}
	if string(brief.Delivery.Commit) != snapshot.madeFrom.projectCommit() {
		return genhighbay.MakeUnprocessable(errors.New("the proposal must use the project commit saved with the selected program in Discover"))
	}
	return nil
}

// servicePlacements projects the evaluated locations and whether they need
// source. Refresh includes every resolved service; a proposal includes only
// those that reserve new source.
func servicePlacements(eval *designeval.SystemEvaluation, keys []string) []*genhighbay.ServicePlacement {
	placements := make([]*genhighbay.ServicePlacement, 0, len(keys))
	for _, key := range keys {
		location := eval.ServiceLocations[key]
		code := "existing"
		if slices.Contains(eval.NewServiceCode, key) {
			code = "new"
		}
		placement := &genhighbay.ServicePlacement{
			ServiceKey: key, ImplementationDir: location.Implementation, Code: code,
		}
		if location.Command != "" {
			placement.CommandDir = new(location.Command)
		}
		if program, adopts := eval.AdoptedPrograms[key]; adopts {
			placement.AdoptedCommandFileCount = new(program.FileCount)
		}
		placements = append(placements, placement)
	}
	return placements
}

// readCommittedServicePackages loads main-module packages that can name a
// service contract. It exports their source from the pinned Git tree without
// reading the person's working files or copying unrelated project assets.
func (c *ControlPlane) readCommittedServicePackages(
	ctx context.Context, repo, prefix, commit string, eval *designeval.SystemEvaluation,
) (_ designeval.ProjectServiceLayout, retErr error) {
	entries, err := lsCommittedTreeEntries(ctx, repo, commit, prefix)
	if err != nil {
		return designeval.ProjectServiceLayout{}, &proposalSourceError{kind: proposalTreeUnreadable, err: err}
	}
	occupied := make(map[string]bool, len(entries))
	for name, entry := range entries {
		occupied[name] = entry.regular()
	}
	project := designeval.ProjectServiceLayout{
		Occupied:            func(importguard.ServiceLocation) (map[string]bool, error) { return occupied, nil },
		WorkerAgentPackages: eval.WorkerAgentPackages,
	}
	project.WorkerCode = func(pkg designeval.ProjectPackage) (bool, error) {
		blobs := gitread.NewBlobReader(ctx, repo)
		authored, err := designeval.HasAuthoredPackageCode(pkg, func(name string) (io.ReadCloser, error) {
			entry := entries[name]
			if !entry.regular() {
				return nil, fmt.Errorf("committed Go source %q must be a regular file", name)
			}
			return blobs.Open(entry.oid)
		})
		return authored, errors.Join(err, blobs.Close())
	}
	blobs := gitread.NewBlobReader(ctx, repo)
	designOnly, err := designeval.UnpublishedDesignOnly(occupied, func(name string) (io.ReadCloser, error) {
		return blobs.Open(entries[name].oid)
	})
	if err := errors.Join(err, blobs.Close()); err != nil {
		return designeval.ProjectServiceLayout{}, err
	}
	if designOnly {
		project.UnpublishedDesignOnly = true
		return project, nil
	}
	candidates, err := proposalPackageDirectories(ctx, repo, prefix, commit, eval)
	if err != nil {
		return designeval.ProjectServiceLayout{}, &proposalSourceError{kind: proposalTreeUnreadable, err: err}
	}
	var workerImplementations []string
	for key, selection := range eval.ServiceSelections {
		if selection.Implementation != "" {
			candidates[selection.Implementation] = true
		}
		if selection.Command != "" {
			candidates[selection.Command] = true
		}
		if len(eval.WorkerAgentPackages[key]) > 0 {
			if selection.Implementation != "" {
				workerImplementations = append(workerImplementations, selection.Implementation)
			}
		}
	}
	var published map[string]importguard.ServiceLocation
	if entry, found := entries[importguard.InventoryPath]; found {
		if !entry.regular() {
			return designeval.ProjectServiceLayout{}, &proposalSourceError{
				kind: proposalInventoryInvalid,
				err:  fmt.Errorf("committed %s must be a regular file", importguard.InventoryPath),
			}
		}
		raw, _, err := readGitBlob(ctx, repo, commit, path.Join(prefix, importguard.InventoryPath))
		if err != nil {
			return designeval.ProjectServiceLayout{}, &proposalSourceError{kind: proposalInventoryUnreadable, err: err}
		}
		inventory, err := importguard.ParseInventory(raw)
		if err != nil {
			return designeval.ProjectServiceLayout{}, &proposalSourceError{kind: proposalInventoryInvalid, err: err}
		}
		published = inventory.Locations()
	}
	evidence := map[string]bool{
		genpublish.ManifestPath:        true,
		genpublish.PendingManifestPath: true,
	}
	services := make(map[string]bool, len(eval.ServicePackages)+len(published))
	for key := range eval.ServicePackages {
		services[key] = true
		location := importguard.HighbayServiceLocation(key)
		candidates[location.Implementation] = true
		candidates[location.Command] = true
	}
	for key, location := range published {
		services[key] = true
		if location.Command != "" {
			candidates[location.Command] = true
		}
	}
	for key := range services {
		location := importguard.HighbayServiceLocation(key)
		evidence[path.Join(location.Implementation, "dependencies_gen.go")] = true
		evidence[path.Join(location.Command, "main.go")] = true
	}
	var files []baselineFile
	for name, entry := range entries {
		if !entry.regular() {
			continue
		}
		if evidence[name] || path.Base(name) == "go.mod" || path.Base(name) == "go.sum" ||
			proposalPackageSource(name, candidates, workerImplementations) {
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
	managed, outputs, err := genpublish.ServiceOwnership(root)
	if err != nil {
		return designeval.ProjectServiceLayout{}, err
	}
	packages, err := designeval.ReadProjectPackages(ctx, module)
	if err != nil {
		return designeval.ProjectServiceLayout{}, err
	}
	for name := range outputs {
		if occupied[name] {
			delete(occupied, name)
		}
	}
	project.Packages, project.Managed, project.Published = packages, managed, published
	return project, nil
}

// proposalPackageSource includes selected worker implementation subpackages,
// which can supply the worker's code without importing its generated contract.
func proposalPackageSource(name string, candidates map[string]bool, workerImplementations []string) bool {
	if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
		return false
	}
	dir := path.Dir(name)
	return candidates[dir] || slices.ContainsFunc(workerImplementations, func(root string) bool {
		return strings.HasPrefix(dir, root+"/")
	})
}

// proposalPackageDirectories finds possible importers in the committed tree.
// The search is restricted at the source to eligible Go sources (non-test
// files outside the generated gen tree) so unrelated blobs (records,
// binaries, documents) are never opened. The Go tool decides which files
// and imports participate in those packages.
func proposalPackageDirectories(
	ctx context.Context, repo, prefix, commit string, eval *designeval.SystemEvaluation,
) (map[string]bool, error) {
	// gitread passes --literal-pathspecs for every query. This call site is
	// the one exception: fixed glob pathspecs below select eligible sources,
	// so re-enable pathspec interpretation immediately before grep only.
	args := []string{"--no-literal-pathspecs", "grep", "-a", "-E", "-l", "-z"}
	for _, key := range slices.Sorted(maps.Keys(eval.ServicePackages)) {
		args = append(args, "-e", regexp.QuoteMeta(eval.ServicePackages[key]))
		for _, agent := range eval.WorkerAgentPackages[key] {
			args = append(args, "-e", regexp.QuoteMeta(agent))
		}
	}
	// A Go import string may spell a package path using numeric escapes.
	args = append(args, "-e", `\\([xuU]|[0-7])`, commit, "--")
	// The module directory is escaped so the globs match it literally even
	// when it contains glob characters; a submodule path matches no files.
	base := ""
	moduleDir := path.Clean(prefix)
	if moduleDir != "." {
		base = strings.NewReplacer("\\", `[\\]`, "*", "[*]", "?", "[?]", "[", "[[]").
			Replace(moduleDir) + "/"
	}
	args = append(args,
		":(glob)"+base+"**/*.go",
		":(exclude,glob)"+base+"**/*_test.go",
		":(exclude,glob)"+base+"gen/**/*.go",
	)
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
		if moduleDir != "." {
			rel, found = strings.CutPrefix(name, moduleDir+"/")
			if !found {
				return nil, errors.New("git grep returned a path outside the project module")
			}
		}
		dirs[path.Dir(rel)] = true
	}
	return dirs, nil
}
