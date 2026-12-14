// This file connects the project's package graph to the Goa service keys
// emitted by the contract generator.
package designeval

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/importguard"
	"goa.design/goa/v3/codegen/generator"
)

type (
	// ProjectPackage is a package of the pinned project module. Directory is
	// relative to that module and Imports contains Go import paths.
	ProjectPackage struct {
		Path      string
		Directory string
		Name      string
		Imports   []string
	}

	// servicePackageLink connects one implementation package to the main
	// packages that directly import it and the matching service contract.
	servicePackageLink struct {
		Implementation string
		Commands       []string
	}
)

// planAdoptedProject resolves existing service locations before planning
// generated clients. The service package path comes from Goa's name scope.
func (g *c4Generation) planAdoptedProject(
	plan *generator.Plan, packages []ProjectPackage, locations map[string]importguard.ServiceLocation,
) error {
	g.locations = make(map[string]importguard.ServiceLocation, len(g.services))
	for _, key := range slices.Sorted(maps.Keys(g.services)) {
		if location, found := locations[key]; found {
			g.locations[key] = location
			continue
		}
		contract, _, err := plan.Service(g.root).ServicePackageImports(g.services[key])
		if err != nil {
			return err
		}
		location, err := adoptedServiceLocation(key, servicePackageLinks(packages, contract.Path))
		if err != nil {
			return err
		}
		g.locations[key] = location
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
			"ask the Architect to identify the implementation of service %q in the committed project", key,
		)
	}
}

// servicePackageLinks reports all direct links to the named generated service
// contract. A package may have a known directory even when no main imports
// it. Several packages or mains can match and must be resolved by the caller.
func servicePackageLinks(packages []ProjectPackage, contract string) []servicePackageLink {
	implementations := make(map[string]servicePackageLink)
	for _, pkg := range packages {
		if pkg.Name == "main" || pkg.Directory == "gen" || strings.HasPrefix(pkg.Directory, "gen/") {
			continue
		}
		if slices.Contains(pkg.Imports, contract) {
			implementations[pkg.Path] = servicePackageLink{
				Implementation: pkg.Directory,
				Commands:       []string{},
			}
		}
	}
	for _, pkg := range packages {
		if pkg.Name != "main" || !slices.Contains(pkg.Imports, contract) {
			continue
		}
		for _, imported := range pkg.Imports {
			link, match := implementations[imported]
			if !match {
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
