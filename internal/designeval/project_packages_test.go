// These tests exercise the directory and command links used for an adopted
// service without starting the application.
package designeval

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/goadesign/highbay/internal/importguard"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResolveAgentWorkerPlacement checks the particular imports that allow
// an existing project to own a methodless agent's worker.
func TestResolveAgentWorkerPlacement(t *testing.T) {
	t.Parallel()
	const service = "reports"
	const directory = "services/reports"
	const command = "cmd/report-worker"
	const module = "example.com/project"
	const contract = module + "/gen/reports"
	const agent = contract + "/agents/summary"
	const implementation = module + "/services/reports/jobs"
	full := ProjectServiceSelection{Implementation: directory, Command: command}
	tests := []struct {
		name           string
		selection      ProjectServiceSelection
		imports        []string
		implementation string
		authored       bool
		diagnostic     string
	}{
		{
			name: "authored implementation subpackage", selection: full, imports: []string{agent, implementation},
			implementation: directory + "/jobs", authored: true,
		},
		{
			name: "no explicit selection", imports: []string{agent, implementation},
			implementation: directory + "/jobs", authored: true, diagnostic: "Declare both",
		},
		{
			name: "no explicit command", selection: ProjectServiceSelection{Implementation: directory},
			imports: []string{agent, implementation}, implementation: directory + "/jobs",
			authored: true, diagnostic: "Declare both",
		},
		{
			name: "no explicit implementation", selection: ProjectServiceSelection{Command: command},
			imports: []string{agent, implementation}, implementation: directory + "/jobs",
			authored: true, diagnostic: "Declare both",
		},
		{
			name: "another service's agent", selection: full,
			imports:        []string{module + "/gen/billing/agents/summary", implementation},
			implementation: directory + "/jobs", authored: true, diagnostic: "directly import a generated agent package",
		},
		{
			name: "agent auxiliary package", selection: full,
			imports:        []string{agent + "/specs", implementation},
			implementation: directory + "/jobs", authored: true, diagnostic: "directly import a generated agent package",
		},
		{
			name: "implementation outside directory", selection: full,
			imports:        []string{agent, module + "/services/reports-other/jobs"},
			implementation: directory + "-other/jobs", authored: true, diagnostic: "directly import an authored Go package",
		},
		{
			name: "generated implementation", selection: full, imports: []string{agent, implementation},
			implementation: directory + "/jobs", diagnostic: "directly import an authored Go package",
		},
		{
			name: "indirect implementation import", selection: full, imports: []string{agent},
			implementation: directory + "/jobs", authored: true, diagnostic: "directly import an authored Go package",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			locations, newCode, issues := ResolveProjectServiceLocations(
				map[string]string{service: contract}, ProjectServiceLayout{
					WorkerAgentPackages: map[string][]string{service: {agent}},
					Selections:          map[string]ProjectServiceSelection{service: tt.selection},
					WorkerCode:          func(ProjectPackage) (bool, error) { return tt.authored, nil },
					Packages: []ProjectPackage{
						{Directory: command, Name: "main", Imports: tt.imports},
						{Path: module + "/" + tt.implementation, Directory: tt.implementation, Name: "jobs"},
					},
				},
			)
			assert.Empty(t, newCode)
			if tt.diagnostic != "" {
				assert.ErrorContains(t, issues[service], tt.diagnostic)
				assert.NotContains(t, locations, service)
				return
			}
			assert.Empty(t, issues)
			assert.Equal(t, importguard.ServiceLocation{
				Composition: importguard.ProjectComposition, Implementation: directory, Command: command,
			}, locations[service])
		})
	}

	const ordinaryCommand = "cmd/report-api"
	const secondCommand = "cmd/secondary-report-api"
	const ordinaryImplementation = module + "/" + directory
	ordinary := ProjectPackage{Directory: ordinaryCommand, Name: "main", Imports: []string{contract, ordinaryImplementation}}
	worker := ProjectPackage{Directory: command, Name: "main", Imports: []string{agent, ordinaryImplementation}}
	combined := ProjectPackage{Directory: command, Name: "main", Imports: []string{contract, agent, ordinaryImplementation}}
	commandless := importguard.ServiceLocation{
		Composition: importguard.ProjectServiceWithoutCommand, Implementation: directory,
	}
	for _, tt := range []struct {
		name, selection, wantCommand, diagnostic string
		mains                                    []ProjectPackage
		published                                map[string]importguard.ServiceLocation
	}{
		{
			name: "separate worker leaves ordinary choice valid", selection: ordinaryCommand, wantCommand: ordinaryCommand,
			mains: []ProjectPackage{ordinary, worker},
		},
		{
			name: "ordinary main can also import the agent", selection: command, wantCommand: command,
			mains: []ProjectPackage{combined},
		},
		{
			name: "worker leaves a published commandless placement valid", mains: []ProjectPackage{worker},
			published: map[string]importguard.ServiceLocation{service: commandless},
		},
		{
			name: "worker does not hide ordinary command ambiguity", diagnostic: "Choose which command starts service",
			mains: []ProjectPackage{
				ordinary,
				worker,
				{Directory: secondCommand, Name: "main", Imports: ordinary.Imports},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			packages := append([]ProjectPackage{
				{Path: ordinaryImplementation, Directory: directory, Name: "reports", Imports: []string{contract}},
			}, tt.mains...)
			locations, newCode, issues := ResolveProjectServiceLocations(
				map[string]string{service: contract}, ProjectServiceLayout{
					WorkerAgentPackages: map[string][]string{service: {agent}},
					Selections: map[string]ProjectServiceSelection{service: {
						Implementation: directory, Command: tt.selection,
					}},
					Packages:  packages,
					Published: tt.published,
					WorkerCode: func(ProjectPackage) (bool, error) {
						t.Error("ordinary placement requested worker evidence")
						return false, nil
					},
				},
			)
			assert.Empty(t, newCode)
			if tt.diagnostic != "" {
				assert.ErrorContains(t, issues[service], tt.diagnostic)
				assert.NotContains(t, locations, service)
				return
			}
			assert.Empty(t, issues)
			if tt.wantCommand == "" {
				assert.Equal(t, commandless, locations[service])
				return
			}
			assert.Equal(t, importguard.ServiceLocation{
				Composition: importguard.ProjectComposition, Implementation: directory, Command: tt.wantCommand,
			}, locations[service])
		})
	}

	for _, tt := range []struct {
		name        string
		selection   ProjectServiceSelection
		withManaged bool
		occupied    map[string]bool
		want        importguard.ServiceLocation
		diagnostic  string
	}{
		{
			name: "inspector leaves a declared reservation available", selection: full,
			want: importguard.ServiceLocation{
				Composition: importguard.ProjectComposition, Implementation: directory, Command: command,
			},
		},
		{
			name: "inspector does not change default managed reservations", withManaged: true,
			want: importguard.HighbayServiceLocation(service),
		},
		{
			name: "reservation still rejects occupied project paths", selection: full,
			occupied: map[string]bool{command + "/existing.go": true}, diagnostic: "would take over",
		},
		{
			name: "unproved selected main does not change sibling reservations", withManaged: true,
			selection:  ProjectServiceSelection{Implementation: directory, Command: "cmd/inspect"},
			diagnostic: "directly import an authored Go package",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			contracts := map[string]string{service: contract}
			project := ProjectServiceLayout{
				Packages:            []ProjectPackage{{Directory: "cmd/inspect", Name: "main", Imports: []string{agent}}},
				Selections:          map[string]ProjectServiceSelection{service: tt.selection},
				WorkerAgentPackages: map[string][]string{service: {agent}},
				Occupied:            func(importguard.ServiceLocation) (map[string]bool, error) { return tt.occupied, nil },
			}
			if tt.withManaged {
				project.Managed = map[string]bool{"published": true}
				contracts["published"] = module + "/gen/published"
				contracts["receipts"] = module + "/gen/receipts"
			}
			locations, newCode, issues := ResolveProjectServiceLocations(contracts, project)
			if tt.withManaged {
				assert.Equal(t, importguard.HighbayServiceLocation("published"), locations["published"])
				assert.Equal(t, importguard.HighbayServiceLocation("receipts"), locations["receipts"])
				assert.Contains(t, newCode, "receipts")
			}
			if tt.diagnostic != "" {
				assert.ErrorContains(t, issues[service], tt.diagnostic)
				return
			}
			assert.Empty(t, issues)
			assert.Equal(t, tt.want, locations[service])
			assert.Contains(t, newCode, service)
		})
	}
}

// TestResolveProjectServiceLocationsReservesDeclaredProjectPaths proves that
// the Architect can place a new service alongside a project-owned command.
func TestResolveProjectServiceLocationsReservesDeclaredProjectPaths(t *testing.T) {
	const orders = "example.com/project/gen/orders"
	refunds := importguard.ServiceLocation{
		Composition:    importguard.ProjectComposition,
		Implementation: "services/refunds-api",
		Command:        "services/refunds-api/cmd/refunds",
	}
	locations, newCode, issues := ResolveProjectServiceLocations(
		map[string]string{"orders": orders, "refunds": "example.com/project/gen/refunds"},
		ProjectServiceLayout{
			Packages: []ProjectPackage{
				{Path: "example.com/project/orders", Directory: "orders", Imports: []string{orders}},
				{Name: "main", Directory: "cmd/orders", Imports: []string{orders, "example.com/project/orders"}},
			},
			Selections: map[string]ProjectServiceSelection{
				"refunds": {Implementation: refunds.Implementation, Command: refunds.Command},
			},
		},
	)
	assert.Empty(t, issues)
	assert.Equal(t, refunds, locations["refunds"])
	assert.Equal(t, []string{"refunds"}, newCode)
}

// TestNewServicePlacementUsesPinnedCommandOwnership covers the ownership
// table before any service package has been written.
func TestNewServicePlacementUsesPinnedCommandOwnership(t *testing.T) {
	const contract = "example.com/project/gen/orders"
	const service = "refunds"
	canonical := importguard.HighbayServiceLocation(service)
	custom := ProjectServiceSelection{
		Implementation: "services/refunds-api", Command: "services/refunds-api/cmd/run",
	}
	canonicalPair := ProjectServiceSelection{Implementation: canonical.Implementation, Command: canonical.Command}
	project := ProjectServiceLayout{
		Packages: []ProjectPackage{
			{Path: "example.com/project/orders", Directory: "orders", Imports: []string{contract}},
			{Name: "main", Directory: "cmd/orders", Imports: []string{contract, "example.com/project/orders"}},
		},
	}
	for _, row := range []struct {
		name       string
		project    ProjectServiceLayout
		selection  ProjectServiceSelection
		want       importguard.Composition
		diagnostic string
	}{
		{name: "unpublished design", project: ProjectServiceLayout{UnpublishedDesignOnly: true}, want: importguard.HighbayComposition},
		{name: "managed repository", project: ProjectServiceLayout{Managed: map[string]bool{"orders": true}}, want: importguard.HighbayComposition},
		{name: "managed canonical pair", project: ProjectServiceLayout{Managed: map[string]bool{"orders": true}}, selection: canonicalPair, want: importguard.HighbayComposition},
		{name: "managed other paths", project: ProjectServiceLayout{Managed: map[string]bool{"orders": true}}, selection: custom, diagnostic: canonical.Command},
		{name: "project canonical pair", project: project, selection: canonicalPair, want: importguard.ProjectComposition},
		{name: "project other paths", project: project, selection: custom, want: importguard.ProjectComposition},
		{name: "project no declaration", project: project, diagnostic: "orders uses implementation orders and command cmd/orders"},
		{name: "populated without command", project: ProjectServiceLayout{Packages: []ProjectPackage{{Directory: ".", Name: "app"}}}, diagnostic: "Declare both"},
		{name: "declared without command", project: ProjectServiceLayout{Packages: []ProjectPackage{{Directory: ".", Name: "app"}}}, selection: custom, want: importguard.ProjectComposition},
		{name: "partial pair", project: project, selection: ProjectServiceSelection{Implementation: custom.Implementation}, diagnostic: "Declare both"},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.project.Selections = map[string]ProjectServiceSelection{service: row.selection}
			locations, keys, issues := ResolveProjectServiceLocations(
				map[string]string{"orders": contract, service: "example.com/project/gen/refunds"}, row.project,
			)
			if row.diagnostic != "" {
				assert.NotContains(t, locations, service)
				assert.NotContains(t, keys, service)
				assert.ErrorContains(t, issues[service], row.diagnostic)
				return
			}
			assert.NotContains(t, issues, service)
			assert.Contains(t, keys, service)
			assert.Equal(t, row.want, locations[service].Composition)
		})
	}
}

// TestNewServicePlacementRefusesExistingOwnership protects the repository
// entries a declared Builder location could otherwise absorb.
func TestNewServicePlacementRefusesExistingOwnership(t *testing.T) {
	const service = "refunds"
	const dir = "services/refunds-api"
	command := dir + "/cmd/run"
	for _, row := range []struct {
		name, implementation, command, diagnostic string
		occupied                                  map[string]bool
		published                                 map[string]importguard.ServiceLocation
	}{
		{name: "source exists", occupied: map[string]bool{dir + "/site.go": true}, diagnostic: "take over"},
		{name: "symlink ancestor", occupied: map[string]bool{"services": false}, diagnostic: "blocked by services"},
		{name: "nested module", occupied: map[string]bool{"services/go.mod": true}, diagnostic: "inside a nested module"},
		{name: "generated root", command: "gen/refunds", diagnostic: "invalid directory"},
		{name: "escapes module", implementation: "../refunds", diagnostic: "invalid directory"},
		{name: "same package", command: dir, diagnostic: "separate implementation and command"},
		{name: "published service", published: map[string]importguard.ServiceLocation{
			service: {Composition: importguard.ProjectComposition, Implementation: "orders", Command: "cmd/orders"},
		}, diagnostic: "published service"},
		{name: "another service's command", command: "cmd/orders", published: map[string]importguard.ServiceLocation{
			"orders": {Composition: importguard.ProjectComposition, Implementation: "orders", Command: "cmd/orders"},
		}, diagnostic: "share command package"},
	} {
		t.Run(row.name, func(t *testing.T) {
			placement := ProjectServiceSelection{Implementation: dir, Command: command}
			if row.implementation != "" {
				placement.Implementation = row.implementation
			}
			if row.command != "" {
				placement.Command = row.command
			}
			locations, pending, issues := ResolveProjectServiceLocations(
				map[string]string{service: "example.com/project/gen/refunds"},
				ProjectServiceLayout{
					Occupied:   func(importguard.ServiceLocation) (map[string]bool, error) { return row.occupied, nil },
					Published:  row.published,
					Selections: map[string]ProjectServiceSelection{service: placement}},
			)
			assert.Empty(t, locations)
			assert.Empty(t, pending)
			assert.ErrorContains(t, issues[service], row.diagnostic)
		})
	}
}

// TestSelectedProgramPlacementAllowsOnlyTheChosenMain checks the difference
// between reusing a program and reserving a new, unoccupied command package.
func TestSelectedProgramPlacementAllowsOnlyTheChosenMain(t *testing.T) {
	const key = "orders"
	const implementation = "services/orders"
	const command = "cmd/orders"
	contracts := map[string]string{key: "example.com/project/gen/orders"}
	for _, test := range []struct {
		name, directory, packageName, adopted, diagnostic string
		occupied                                          map[string]bool
		published                                         map[string]importguard.ServiceLocation
	}{
		{name: "selected command", directory: command, packageName: "main", adopted: command,
			occupied: map[string]bool{command + "/run.go": true}},
		{name: "module root", directory: ".", packageName: "main", adopted: ".",
			occupied: map[string]bool{"run.go": true, "README.md": true}},
		{name: "Model alone", directory: command, packageName: "main",
			occupied: map[string]bool{command + "/run.go": true}, diagnostic: "would take over " + command + "/run.go"},
		{name: "different selection", directory: command, packageName: "main", adopted: "cmd/report",
			diagnostic: "needs the selected main package at cmd/report"},
		{name: "main removed at new base", directory: command, adopted: command,
			diagnostic: "needs the selected main package at " + command},
		{name: "implementation occupied", directory: command, packageName: "main", adopted: command,
			occupied: map[string]bool{implementation + "/old.go": true}, diagnostic: "would take over " + implementation + "/old.go"},
		{name: "command owned by another service", directory: command, packageName: "main", adopted: command,
			published: map[string]importguard.ServiceLocation{
				"other": {Composition: importguard.ProjectComposition, Implementation: "services/other", Command: command},
			}, diagnostic: "share command package " + command},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := ProjectServiceLayout{
				Selections: map[string]ProjectServiceSelection{key: {Implementation: implementation, Command: test.directory}},
				Published:  test.published,
				Occupied:   func(importguard.ServiceLocation) (map[string]bool, error) { return test.occupied, nil },
			}
			if test.packageName != "" {
				project.Packages = []ProjectPackage{{Name: test.packageName, Directory: test.directory}}
			}
			if test.adopted != "" {
				project.ProgramAdoptions = map[string]string{key: test.adopted}
			}
			locations, pending, issues := ResolveProjectServiceLocations(contracts, project)
			if test.diagnostic != "" {
				assert.Empty(t, locations)
				assert.Empty(t, pending)
				assert.ErrorContains(t, issues[key], test.diagnostic)
				return
			}
			assert.Empty(t, issues)
			assert.Equal(t, []string{key}, pending)
			assert.Equal(t, importguard.ServiceLocation{
				Composition: importguard.ProjectComposition, Implementation: implementation, Command: test.directory,
			}, locations[key])
		})
	}
}

// TestResolveProjectServiceLocationsDoesNotReplaceAPublishedCommand proves
// that a prior Agreement cannot authorize regenerating a published service
// once the package graph and command digests no longer establish ownership.
func TestResolveProjectServiceLocationsDoesNotReplaceAPublishedCommand(t *testing.T) {
	const service = "orders"
	contracts := map[string]string{service: "example.com/adopted/gen/orders"}
	locations, _, issues := ResolveProjectServiceLocations(contracts, ProjectServiceLayout{
		Published: map[string]importguard.ServiceLocation{service: importguard.HighbayServiceLocation(service)},
	})
	assert.Empty(t, locations)
	assert.ErrorIs(t, issues[service], ErrServiceImplementationMissing)
}

// TestApplicationPackagesControlFirstServicePlacement checks that dependency
// pins and the selected design package retain automatic service placement.
func TestApplicationPackagesControlFirstServicePlacement(t *testing.T) {
	const dependencyPin = "package app\n\nimport _ \"example.com/tools/func\" // func pins a tool\n"
	const service = "orders"
	contracts := map[string]string{service: "example.com/project/gen/orders"}
	for _, test := range []struct {
		name        string
		source      string
		file        string
		application bool
	}{
		{name: "tools build tag", file: "tools.go", source: "//go:build tools\n\n" + dependencyPin},
		{name: "ordinary Go file", file: "tools.go", source: dependencyPin},
		{name: "function", file: "tools.go", source: dependencyPin + "\nfunc run() {}\n", application: true},
		{name: "malformed source", file: "tools.go", source: "package app\nimport )\n", application: true},
		{name: "selected Goa package", file: "api/public/contract.go", source: "package public\nvar Contract = 1\n"},
		{name: "neighboring package", file: "api/private/logic.go", source: "package private\nvar Logic = 1\n", application: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, filepath.FromSlash(test.file))
			require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
			require.NoError(t, os.WriteFile(file, []byte(test.source), 0o600))
			root, err := os.OpenRoot(dir)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, root.Close()) })

			const entryDir = "api/public"
			application, err := hasWorkingApplicationGo(root, entryDir)
			require.NoError(t, err)
			assert.Equal(t, test.application, application)
			designOnly, err := UnpublishedDesignOnly(map[string]bool{test.file: true}, entryDir, func(name string) (io.ReadCloser, error) {
				return root.Open(name)
			})
			require.NoError(t, err)
			assert.Equal(t, !test.application, designOnly)
			locations, _, issues := ResolveProjectServiceLocations(
				contracts, ProjectServiceLayout{UnpublishedDesignOnly: designOnly},
			)
			if test.application {
				assert.ErrorContains(t, issues[service], "Declare both implementationPackage and commandPackage")
				return
			}
			assert.Empty(t, issues)
			assert.Equal(t, importguard.HighbayServiceLocation(service), locations[service])
		})
	}
}

// A reservation examines both of its directories and the entries that can
// obstruct them, without gathering files from an unrelated tree.
func TestWorkingServicePathsLimitsDiscoveryToTheSelectedPlacement(t *testing.T) {
	dir := t.TempDir()
	const (
		untracked = "services/refunds/cmd/run/notes.txt"
		published = "services/refunds/clients/orders/client_gen.go"
		unrelated = "node_modules/checkout/replay/fixture.go"
	)
	for _, name := range []string{untracked, published, unrelated} {
		file := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
		require.NoError(t, os.WriteFile(file, []byte("contents\n"), 0o600))
	}
	location := importguard.ServiceLocation{
		Composition: importguard.ProjectComposition, Implementation: "services/refunds", Command: "services/refunds/cmd/run",
	}
	entries, err := workingServicePaths(dir, map[string]bool{published: true}, location)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{untracked: true}, entries)
}

func TestReadProjectPackagesLinksExistingCommand(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{
		"go.mod": "module example.com/adopted\n\ngo 1.27.3\n",
		"gen/orders_api/service.go": `package ordersapi
type Service interface { Ready() bool }`,
		"gen/http/orders_api/server/server.go": `package server
import "example.com/adopted/gen/orders_api"
type Handler struct{ Service ordersapi.Service }`,
		"services/orders-api/service.go": `package ordersapi
import "example.com/adopted/gen/orders_api"
type App struct{}
func (App) Ready() bool { return true }
var _ ordersapi.Service = App{}`,
		"services/orders-api/cmd/run/main.go": `package main
import (
	"example.com/adopted/gen/http/orders_api/server"
	contracts "example.com/adopted/gen/orders_api"
	"example.com/adopted/services/orders-api"
)
func main() {
	var app contracts.Service = ordersapi.App{}
	_ = server.Handler{Service: app}
}`,
		"services/orders-api/cmd/migrate/main.go": `package main
import "example.com/adopted/services/orders-api"
func main() { _ = ordersapi.App{} }`,
	} {
		path := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}

	cwd, err := os.Getwd()
	require.NoError(t, err)
	relativeRoot, err := filepath.Rel(cwd, root)
	require.NoError(t, err)
	packages, err := ReadProjectPackages(t.Context(), relativeRoot)
	require.NoError(t, err)
	assert.Equal(t, []servicePackageLink{{
		Implementation: "services/orders-api",
		Commands:       []string{"services/orders-api/cmd/run"},
	}}, servicePackageLinks(packages, "orders", "example.com/adopted/gen/orders_api", ""))
}

func TestServicePackageLinksReportsAmbiguityAndAbsentCommands(t *testing.T) {
	const contract = "example.com/adopted/gen/orders"
	packages := []ProjectPackage{
		{Path: "example.com/adopted/other", Directory: "other", Imports: []string{contract}},
		{Path: "example.com/adopted/orders", Directory: "orders", Imports: []string{contract}},
		{Directory: "cmd/worker", Name: "main", Imports: []string{contract, "example.com/adopted/orders"}},
		{Directory: "cmd/server", Name: "main", Imports: []string{contract, "example.com/adopted/orders"}},
	}
	links := servicePackageLinks(packages, "orders", contract, "")
	assert.Equal(t, []servicePackageLink{
		{Implementation: "orders", Commands: []string{"cmd/server", "cmd/worker"}},
		{Implementation: "other", Commands: []string{}},
	}, links)
	_, err := adoptedServiceLocation("orders", links)
	assert.ErrorContains(t, err, "which command starts service \"orders\"")
	assert.ErrorContains(t, err, "cmd/server uses orders, cmd/worker uses orders")
	assert.ErrorContains(t, err, `Prop("commandPackage",`)
	assert.ErrorContains(t, err, `Prop("implementationPackage",`)
	_, err = adoptedServiceLocation("orders", servicePackageLinks(packages[:2], "orders", contract, ""))
	assert.ErrorContains(t, err, `Prop("implementationPackage",`)
	location, err := adoptedServiceLocation("other", links[1:])
	require.NoError(t, err)
	assert.Equal(t, "other", location.Implementation)
	assert.Empty(t, location.Command)
}

// TestServicePackageLinksFindsTheHealthOnlyStarter proves that only the
// starter command's actual listener and implementation imports are enough
// when it has no Goa endpoint imports.
func TestServicePackageLinksFindsTheHealthOnlyStarter(t *testing.T) {
	const (
		dir      = "services/orders"
		command  = dir + "/cmd/orders"
		app      = "example.com/adopted/" + dir
		listener = "github.com/goadesign/highbay/verify/service"
	)
	for _, test := range []struct {
		name    string
		command string
		imports []string
		linked  bool
	}{
		{name: "starter", command: command, imports: []string{app, listener}, linked: true},
		{name: "another command", command: dir + "/cmd/debug", imports: []string{app, listener}},
		{name: "no listener import", command: command, imports: []string{app}},
		{name: "no implementation import", command: command, imports: []string{listener}},
	} {
		t.Run(test.name, func(t *testing.T) {
			packages := []ProjectPackage{
				{Path: app, Directory: dir, Name: "orders"},
				{Directory: test.command, Name: "main", Imports: test.imports},
			}
			links := servicePackageLinks(packages, "orders", "example.com/adopted/gen/orders", "")
			if !test.linked {
				assert.Empty(t, links)
				return
			}
			assert.Equal(t, []servicePackageLink{{Implementation: dir, Commands: []string{command}}}, links)
		})
	}
}

// TestResolveProjectServiceLocationsRejectsUnassignableLayout checks the
// same ownership boundary that the generated inventory enforces for Build.
func TestResolveProjectServiceLocationsRejectsUnassignableLayout(t *testing.T) {
	const orders = "example.com/adopted/gen/orders"
	const shipping = "example.com/adopted/gen/shipping"
	t.Run("module root implementation", func(t *testing.T) {
		locations, _, issues := ResolveProjectServiceLocations(map[string]string{"orders": orders}, ProjectServiceLayout{
			Packages: []ProjectPackage{
				{Path: "example.com/adopted", Directory: ".", Name: "orders", Imports: []string{orders}},
			},
		})
		assert.Empty(t, locations)
		assert.ErrorContains(t, issues["orders"], "module root")
	})
	t.Run("shared command", func(t *testing.T) {
		contracts := map[string]string{"orders": orders, "shipping": shipping}
		locations, _, issues := ResolveProjectServiceLocations(contracts, ProjectServiceLayout{
			Packages: []ProjectPackage{
				{Path: "example.com/adopted/orders", Directory: "orders", Name: "orders", Imports: []string{orders}},
				{Path: "example.com/adopted/shipping", Directory: "shipping", Name: "shipping", Imports: []string{shipping}},
				{Directory: "cmd/run", Name: "main", Imports: []string{
					orders, shipping, "example.com/adopted/orders", "example.com/adopted/shipping",
				}},
			},
		})
		assert.Empty(t, locations)
		assert.ErrorContains(t, issues["orders"], "share command package cmd/run")
		assert.ErrorContains(t, issues["shipping"], "share command package cmd/run")
	})
}
