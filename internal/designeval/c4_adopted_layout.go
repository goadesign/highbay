// This file connects the project's package graph to the Goa service keys
// emitted by the contract generator.
package designeval

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/importguard"
	"goa.design/goa/v3/codegen/generator"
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
	}

	// ProjectServiceLayout contains the repository's Go package imports and
	// the evidence that identifies services whose commands Highbay generates.
	ProjectServiceLayout struct {
		Packages   []ProjectPackage
		Managed    map[string]bool
		Added      map[string]bool
		Selections map[string]ProjectServiceSelection
		// Published lists service keys already in the pinned generated inventory.
		Published map[string]bool
		// Agreed holds the exact accepted locations eligible to be carried forward.
		Agreed map[string]importguard.ServiceLocation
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

// ResolveProjectServiceLocations matches each service to its implementation
// and command. A newly declared service can receive Highbay's command when
// the repository has no existing implementation for it.
func ResolveProjectServiceLocations(
	contracts map[string]string, project ProjectServiceLayout,
) (map[string]importguard.ServiceLocation, map[string]error) {
	locations := make(map[string]importguard.ServiceLocation, len(contracts))
	issues := make(map[string]error)
	for _, key := range slices.Sorted(maps.Keys(contracts)) {
		selection := project.Selections[key]
		if project.Managed[key] {
			location := importguard.HighbayServiceLocation(key)
			if selection.Command != "" && selection.Command != location.Command ||
				selection.Implementation != "" && selection.Implementation != location.Implementation {
				issues[key] = fmt.Errorf("Highbay owns service %q's published command in %s", key, location.Command)
			} else {
				locations[key] = location
			}
			continue
		}
		links := servicePackageLinks(project.Packages, key, contracts[key], selection.Implementation)
		if selection != (ProjectServiceSelection{}) {
			links = selectedPackageLinks(links, selection)
			if len(links) == 0 {
				issues[key] = fmt.Errorf("the selected packages do not link to the contract of service %q", key)
				continue
			}
		} else if len(links) == 0 && !project.Published[key] &&
			(project.UnpublishedDesignOnly || project.Added[key] || project.Agreed[key].Composition == importguard.HighbayComposition) {
			locations[key] = importguard.HighbayServiceLocation(key)
			continue
		}
		location, err := adoptedServiceLocation(key, links)
		if err != nil {
			issues[key] = err
			continue
		}
		locations[key] = location
	}
	for key, err := range importguard.ServiceLocationIssues(locations) {
		issues[key] = err
		delete(locations, key)
	}
	return locations, issues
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

// planAdoptedProject resolves existing service locations before planning
// generated clients. The service package path comes from Goa's name scope.
func (g *c4Generation) planAdoptedProject(
	plan *generator.Plan, packages []ProjectPackage, locations map[string]importguard.ServiceLocation,
	previous map[string]bool,
) error {
	g.locations = make(map[string]importguard.ServiceLocation, len(g.services))
	toResolve := make(map[string]string)
	project := ProjectServiceLayout{Packages: packages, Added: make(map[string]bool), Selections: g.selections}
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
		project.Added[key] = previous != nil && !previous[key]
	}
	resolved, issues := ResolveProjectServiceLocations(toResolve, project)
	for _, key := range slices.Sorted(maps.Keys(issues)) {
		return issues[key]
	}
	maps.Copy(g.locations, resolved)
	issues = importguard.ServiceLocationIssues(g.locations)
	for _, key := range slices.Sorted(maps.Keys(issues)) {
		return issues[key]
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
			"ask the Architect which command starts service %q. The project has %s",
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
			"ask the Architect which package implements service %q. The project has %s",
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
