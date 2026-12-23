// This file connects the project's package graph to the Goa service keys
// emitted by the contract generator.
package designeval

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/importguard"
	"goa.design/goa/v3/codegen/generator"
	"golang.org/x/mod/module"
)

// ErrServiceImplementationMissing means the compiled service contract has no
// implementation package in the inspected project.
var ErrServiceImplementationMissing = errors.New("no committed implementation found")

type (
	// ProjectPackage is a package of the pinned project module. Directory is
	// relative to that module and Imports contains Go import paths.
	ProjectPackage struct {
		Path      string
		Directory string
		Name      string
		Imports   []string
		// SourceFiles lists selected Go files for commands and their direct
		// imports, relative to the project module.
		SourceFiles []string
	}

	// ProjectServiceLayout contains the repository's Go package imports and
	// the evidence that identifies services whose commands Highbay generates.
	ProjectServiceLayout struct {
		Packages   []ProjectPackage
		Managed    map[string]bool
		Selections map[string]ProjectServiceSelection
		// ProgramAdoptions names the exact existing commands under proposal
		// evaluation or rechecked from an Agreement. Independent generation
		// relies on ordinary package links and leaves these unset.
		ProgramAdoptions map[string]string
		// WorkerAgentPackages supplies generated roots for authored zero-method services.
		WorkerAgentPackages map[string][]string
		// WorkerCode reads implementation evidence from the same tree as Packages.
		WorkerCode func(ProjectPackage) (bool, error)
		// Published records keys and locations in the pinned generated inventory.
		Published map[string]importguard.ServiceLocation
		// Occupied reads entries at a validated new location. True marks a
		// regular file. A layout without project files supplies no reader.
		Occupied func(importguard.ServiceLocation) (map[string]bool, error)
		// UnpublishedDesignOnly means the project module has design source but
		// has neither application Go files nor earlier generated service ownership.
		UnpublishedDesignOnly bool
	}

	// servicePackageLink connects one implementation package to the main
	// packages that directly import it and the matching service contract.
	servicePackageLink struct {
		Implementation string
		Commands       []string
	}
)

// MainPackage finds the command at directory in the pinned module.
func (project ProjectServiceLayout) MainPackage(directory string) (ProjectPackage, bool) {
	for _, pkg := range project.Packages {
		if pkg.Name == "main" && pkg.Directory == directory {
			return pkg, true
		}
	}
	return ProjectPackage{}, false
}

// ResolveProjectServiceLocations binds declared paths to the pinned project.
// The returned new-code keys identify placements that still need a Builder.
func ResolveProjectServiceLocations(
	contracts map[string]string, project ProjectServiceLayout,
) (map[string]importguard.ServiceLocation, []string, map[string]error) {
	locations := make(map[string]importguard.ServiceLocation, len(contracts))
	issues := make(map[string]error)
	keys := slices.Sorted(maps.Keys(contracts))
	var unresolved, newCode []string
	projectCommands := false
	for key, location := range project.Published {
		if _, exists := project.MainPackage(location.Command); !project.Managed[key] && exists {
			projectCommands = true
			break
		}
	}
	for _, key := range keys {
		selection := project.Selections[key]
		if command, adopting := project.ProgramAdoptions[key]; adopting {
			if _, exists := project.MainPackage(command); selection.Command != command || !exists {
				issues[key] = fmt.Errorf("service %q needs the selected main package at %s", key, command)
				continue
			}
		}
		if project.Managed[key] {
			location := importguard.HighbayServiceLocation(key)
			if !selectionMatches(selection, location) {
				issues[key] = fmt.Errorf("Highbay owns service %q's published command in %s", key, location.Command)
			} else {
				locations[key] = location
			}
			continue
		}
		links := servicePackageLinks(project.Packages, key, contracts[key], selection.Implementation)
		projectCommands = projectCommands || slices.ContainsFunc(links, func(link servicePackageLink) bool {
			return len(link.Commands) > 0
		})
		selected := selectedPackageLinks(links, selection)
		// Keep ordinary matches, including their ambiguity, authoritative when
		// another main in the same project also imports a generated agent.
		if roots := project.WorkerAgentPackages[key]; len(selected) == 0 && len(roots) > 0 && selection.Command != "" {
			location, found, err := adoptedAgentWorkerLocation(key, roots, project, selection)
			if found {
				if err != nil {
					issues[key] = err
				} else {
					projectCommands = true
					locations[key] = location
				}
				continue
			}
		}
		if len(links) == 0 {
			unresolved = append(unresolved, key)
			continue
		}
		location, err := adoptedServiceLocation(key, selected)
		if err != nil {
			issues[key] = err
			continue
		}
		locations[key] = location
	}
	neighbors := placementExamples(keys, locations)
	highbayCommands := !projectCommands && (len(project.Managed) > 0 || project.UnpublishedDesignOnly)
	for _, key := range unresolved {
		_, adopting := project.ProgramAdoptions[key]
		location, err := newServiceLocation(key, project, highbayCommands && !adopting, neighbors)
		if err != nil {
			issues[key] = err
			continue
		}
		locations[key] = location
		newCode = append(newCode, key)
	}
	owned := maps.Clone(locations)
	for key, place := range project.Published {
		if _, proposed := locations[key]; !proposed && place.Implementation != "" {
			owned[key] = place
		}
	}
	for key, err := range importguard.ServiceLocationIssues(owned) {
		if _, proposed := contracts[key]; !proposed {
			continue
		}
		issues[key] = err
		delete(locations, key)
	}
	return locations, slices.DeleteFunc(newCode, func(key string) bool { return issues[key] != nil }), issues
}

// newServiceLocation applies the pinned repository's ownership to a service
// with no package link. Only the Architect can name new project paths.
func newServiceLocation(
	key string, project ProjectServiceLayout, highbayCommands bool, neighbors string,
) (importguard.ServiceLocation, error) {
	selection := project.Selections[key]
	location := importguard.ServiceLocation{
		Composition: importguard.ProjectComposition, Implementation: selection.Implementation,
		Command: selection.Command,
	}
	if published, known := project.Published[key]; known && published != location {
		return importguard.ServiceLocation{}, fmt.Errorf("%w for published service %q", ErrServiceImplementationMissing, key)
	}
	if highbayCommands {
		canonical := importguard.HighbayServiceLocation(key)
		if selection != (ProjectServiceSelection{}) &&
			(selection.Implementation != canonical.Implementation || selection.Command != canonical.Command) {
			return importguard.ServiceLocation{}, fmt.Errorf(
				"Highbay composes service %q at implementation %s and command %s",
				key, canonical.Implementation, canonical.Command,
			)
		}
		location = canonical
	}
	if location.Implementation == "" || location.Command == "" {
		return importguard.ServiceLocation{}, fmt.Errorf(
			"%w for service %q. Declare both implementationPackage and commandPackage.%s",
			ErrServiceImplementationMissing, key, neighbors,
		)
	}
	if err := checkNewServicePaths(key, location, project); err != nil {
		return importguard.ServiceLocation{}, err
	}
	return location, nil
}

// checkNewServicePaths protects the files that an exclusive Builder assignment
// would make writable. A service's own regular design files remain read-only.
func checkNewServicePaths(
	key string, location importguard.ServiceLocation, project ProjectServiceLayout,
) error {
	if location.Implementation == location.Command {
		return fmt.Errorf("service %q needs separate implementation and command packages", key)
	}
	command, adoptsProgram := project.ProgramAdoptions[key]
	adoptsProgram = adoptsProgram && command == location.Command && location.Composition == importguard.ProjectComposition
	for _, dir := range []string{location.Implementation, location.Command} {
		if dir == "." && adoptsProgram && dir == location.Command {
			continue
		}
		first, _, _ := strings.Cut(dir, "/")
		parts := strings.Split(dir, "/")
		if dir == "." || !fs.ValidPath(dir) || module.CheckImportPath(dir) != nil ||
			slices.ContainsFunc(parts, func(part string) bool { return strings.HasPrefix(part, ".") || part == "vendor" }) ||
			slices.Contains([]string{"gen", "design", "diagram", "docs", "eval"}, first) ||
			first == "services" && len(parts) > 2 && parts[2] == "design" {
			return fmt.Errorf("invalid directory %q for service %q", dir, key)
		}
	}
	if project.Occupied == nil {
		return nil
	}
	occupied, err := project.Occupied(location)
	if err != nil {
		return fmt.Errorf("check directories for service %q: %w", key, err)
	}
	for _, dir := range []string{location.Implementation, location.Command} {
		for parent := dir; parent != "."; parent = path.Dir(parent) {
			if _, found := occupied[parent]; found {
				return fmt.Errorf("directory %s for service %q is blocked by %s", dir, key, parent)
			}
			if _, nested := occupied[path.Join(parent, "go.mod")]; nested {
				return fmt.Errorf("directory %s for service %q is inside a nested module", dir, key)
			}
		}
	}
	design := path.Join(location.Implementation, "design") + "/"
	obstruction := ""
	for file, regular := range occupied {
		withinImplementation := strings.HasPrefix(file, location.Implementation+"/")
		withinCommand := !adoptsProgram && (path.Dir(file) == location.Command || strings.HasPrefix(file, location.Command+"/"))
		if withinImplementation || withinCommand {
			if regular && strings.HasPrefix(file, design) && !withinCommand {
				continue
			}
			if obstruction == "" || file < obstruction {
				obstruction = file
			}
		}
	}
	if obstruction != "" {
		return fmt.Errorf("new paths for service %q would take over %s", key, obstruction)
	}
	return nil
}

// placementExamples gives the Architect the established paths beside a
// request to name a new placement.
func placementExamples(keys []string, locations map[string]importguard.ServiceLocation) string {
	var examples []string
	for _, key := range keys {
		if location := locations[key]; location.Command != "" {
			examples = append(examples, fmt.Sprintf("%s uses implementation %s and command %s", key, location.Implementation, location.Command))
		}
	}
	if len(examples) == 0 {
		return ""
	}
	return " Existing service paths: " + strings.Join(examples, "; ") + "."
}

// selectionMatches checks only paths the Architect declared.
func selectionMatches(selection ProjectServiceSelection, location importguard.ServiceLocation) bool {
	return (selection.Implementation == "" || selection.Implementation == location.Implementation) &&
		(selection.Command == "" || selection.Command == location.Command)
}

// selectedPackageLinks narrows the exact repository matches to the packages
// chosen in the service's Model container.
func selectedPackageLinks(links []servicePackageLink, selection ProjectServiceSelection) []servicePackageLink {
	var selected []servicePackageLink
	for _, link := range links {
		if selection.Implementation != "" && link.Implementation != selection.Implementation {
			continue
		}
		if selection.Command != "" {
			if !slices.Contains(link.Commands, selection.Command) {
				continue
			}
			link.Commands = []string{selection.Command}
		}
		selected = append(selected, link)
	}
	return selected
}

// adoptedAgentWorkerLocation checks the Architect's selected main for a
// direct agent import and a direct import of its authored implementation.
// A command that does not exist yet goes through ordinary reservation.
func adoptedAgentWorkerLocation(
	key string, roots []string, project ProjectServiceLayout, selection ProjectServiceSelection,
) (importguard.ServiceLocation, bool, error) {
	index := slices.IndexFunc(project.Packages, func(pkg ProjectPackage) bool {
		return pkg.Name == "main" && pkg.Directory == selection.Command
	})
	if index < 0 {
		return importguard.ServiceLocation{}, false, nil
	}
	if selection.Implementation == "" {
		return importguard.ServiceLocation{}, true, fmt.Errorf(
			`Select the existing worker for service %q in its Model container. `+
				`Declare both implementationPackage and commandPackage.`, key,
		)
	}
	command := project.Packages[index]
	if !slices.ContainsFunc(roots, func(root string) bool {
		return slices.Contains(command.Imports, root)
	}) {
		return importguard.ServiceLocation{}, true, fmt.Errorf(
			"command %q must directly import a generated agent package for service %q", selection.Command, key,
		)
	}
	for _, pkg := range project.Packages {
		withinImplementation := pkg.Directory == selection.Implementation ||
			strings.HasPrefix(pkg.Directory, selection.Implementation+"/")
		if !withinImplementation || pkg.Name == "main" || !slices.Contains(command.Imports, pkg.Path) {
			continue
		}
		authored, err := project.WorkerCode(pkg)
		if err != nil {
			return importguard.ServiceLocation{}, true, err
		}
		if authored {
			return importguard.ServiceLocation{
				Composition: importguard.ProjectComposition, Implementation: selection.Implementation,
				Command: selection.Command,
			}, true, nil
		}
	}
	return importguard.ServiceLocation{}, true, fmt.Errorf(
		"command %q for service %q must directly import an authored Go package in %q",
		selection.Command, key, selection.Implementation,
	)
}

// planAdoptedProject resolves existing service locations before planning
// generated clients. The service package path comes from Goa's name scope.
func (g *c4Generation) planAdoptedProject(
	plan *generator.Plan, locations map[string]importguard.ServiceLocation, project ProjectServiceLayout,
) error {
	g.locations = make(map[string]importguard.ServiceLocation, len(g.services))
	toResolve := make(map[string]string)
	project.Selections = g.selections
	for _, key := range slices.Sorted(maps.Keys(g.services)) {
		if location, found := locations[key]; found {
			g.locations[key] = location
			continue
		}
		contract, _, err := plan.Service(g.root).ServicePackageImports(g.services[key])
		if err != nil {
			return err
		}
		toResolve[key] = contract.Path
	}
	if len(toResolve) > 0 {
		agents, err := workerAgentPackages(plan, g.root, slices.Collect(maps.Values(g.services)))
		if err != nil {
			return err
		}
		project.WorkerAgentPackages = agents
	}
	resolved, _, issues := ResolveProjectServiceLocations(toResolve, project)
	if err := importguard.JoinLocationIssues(issues); err != nil {
		return err
	}
	maps.Copy(g.locations, resolved)
	if err := importguard.JoinLocationIssues(importguard.ServiceLocationIssues(g.locations)); err != nil {
		return err
	}
	return g.planClients(plan)
}

// adoptedServiceLocation uses the single proved command link when there is
// one. An otherwise unique implementation can have no main package.
func adoptedServiceLocation(key string, links []servicePackageLink) (importguard.ServiceLocation, error) {
	var commandLinks []importguard.ServiceLocation
	for _, link := range links {
		for _, command := range link.Commands {
			commandLinks = append(commandLinks, importguard.ServiceLocation{
				Composition:    importguard.ProjectComposition,
				Implementation: link.Implementation,
				Command:        command,
			})
		}
	}
	switch {
	case len(commandLinks) == 1:
		return commandLinks[0], nil
	case len(commandLinks) > 1:
		matches := make([]string, 0, len(commandLinks))
		for _, location := range commandLinks {
			matches = append(matches, fmt.Sprintf("%s uses %s", location.Command, location.Implementation))
		}
		return importguard.ServiceLocation{}, fmt.Errorf(
			`Choose which command starts service %q and which package implements it. `+
				`In its Model container, select a pair with Prop("commandPackage", "<command directory>") `+
				`and Prop("implementationPackage", "<implementation directory>"). The project has these matches. %s.`,
			key, strings.Join(matches, ", "),
		)
	case len(links) == 1:
		return importguard.ServiceLocation{
			Composition:    importguard.ProjectServiceWithoutCommand,
			Implementation: links[0].Implementation,
		}, nil
	case len(links) > 1:
		matches := make([]string, 0, len(links))
		for _, link := range links {
			matches = append(matches, link.Implementation)
		}
		return importguard.ServiceLocation{}, fmt.Errorf(
			`Choose which package implements service %q. In its Model container, `+
				`set Prop("implementationPackage", "<implementation directory>"). Matching directories are %s.`,
			key, strings.Join(matches, ", "),
		)
	default:
		return importguard.ServiceLocation{}, fmt.Errorf(
			"%w for service %q", ErrServiceImplementationMissing, key,
		)
	}
}

// servicePackageLinks finds implementations that import the contract.
// An implementation selected by the Architect also matches when a main
// imports it and the contract. The starter can have only health endpoints:
// its command imports Highbay's listener and the service's own package.
func servicePackageLinks(
	packages []ProjectPackage, key, contract, selectedImplementation string,
) []servicePackageLink {
	implementations := make(map[string]servicePackageLink)
	starter := importguard.HighbayServiceLocation(key)
	var selectedPath, starterPath string
	for _, pkg := range packages {
		if pkg.Name == "main" || pkg.Directory == "gen" || strings.HasPrefix(pkg.Directory, "gen/") {
			continue
		}
		if pkg.Directory == starter.Implementation {
			starterPath = pkg.Path
		}
		if pkg.Directory == selectedImplementation {
			selectedPath = pkg.Path
		}
		if slices.Contains(pkg.Imports, contract) {
			implementations[pkg.Path] = servicePackageLink{
				Implementation: pkg.Directory,
				Commands:       []string{},
			}
		}
	}
	for _, pkg := range packages {
		if pkg.Name != "main" {
			continue
		}
		usesContract := slices.Contains(pkg.Imports, contract)
		startsStarter := pkg.Directory == starter.Command &&
			slices.Contains(pkg.Imports, "github.com/goadesign/highbay/verify/service")
		for _, imported := range pkg.Imports {
			link, match := implementations[imported]
			switch {
			case usesContract && match:
			case usesContract && imported == selectedPath:
				link.Implementation = selectedImplementation
			case startsStarter && imported == starterPath:
				link.Implementation = starter.Implementation
			default:
				continue
			}
			link.Commands = append(link.Commands, pkg.Directory)
			implementations[imported] = link
		}
	}
	out := make([]servicePackageLink, 0, len(implementations))
	for _, link := range implementations {
		slices.Sort(link.Commands)
		out = append(out, link)
	}
	slices.SortFunc(out, func(a, b servicePackageLink) int {
		return strings.Compare(a.Implementation, b.Implementation)
	})
	return out
}
