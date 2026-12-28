// This file holds the standalone generation program that Evaluator.Generate
// compiles and runs with verify/candidate.Run. It is a separate
// program from the evaluation harness, so preview never needs protobuf tools.
package designeval

import (
	"embed"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/goadesign/highbay/internal/importguard"
)

// studioGeneration selects the files required by the evaluated project.
type studioGeneration struct {
	// model publishes an authored Model diagram alongside the Go packages.
	model bool
	// clients links the model to package owners in a multi-service project.
	clients bool
	// pulse reads the resources declared in a loaded portable Story module.
	pulse bool
	// legacyModel selects the authored packages used by the Goa Model plugin.
	legacyModel designLoad
	// composition identifies who provides the service commands.
	composition compositionOwner
	// project holds the repository facts for CLI generation. A Build already
	// knows its locations and does not inspect the working repository.
	project *ProjectServiceLayout
	// repositoryRoot supplies package metadata to repository generation. Builds
	// already have their agreed locations and don't read a CLI checkout.
	repositoryRoot *os.Root
	// locationFailure is reported only if the evaluated model needs the graph.
	locationFailure error
	// inventoryOnly skips ordinary generation when the package load finds no Model.
	inventoryOnly bool
	// workingDir and priorOutputs let CLI generation inspect the selected new
	// directories after the Model has been evaluated.
	workingDir   string
	priorOutputs map[string]string
	// locations holds service locations already established by publication
	// or saved in the Build's inventory.
	locations map[string]importguard.ServiceLocation
}

// compositionOwner controls which source renderer the generator links.
type compositionOwner uint8

const (
	// highbayComposition includes Highbay's service mains and constructors.
	highbayComposition compositionOwner = iota + 1
	// projectComposition leaves service composition to the application.
	projectComposition
)

// c4GeneratorFiles are compiled using the target's own Goa and Model versions.
//
//go:embed c4_adopted_layout.go c4_agent_packages.go c4_errors.go c4_external.go c4_generate.go c4_mcp.go c4_mocks.go c4_pulse.go c4_rpc.go c4_types.go c4_union_json.go c4_topology.go c4_eval_topology.go c4_eval_externals.go c4_suite_command.go c4_service_command.go c4_working_service_paths.go
var c4GeneratorFiles embed.FS

// c4OwnershipFiles link the authored topology and Goa package plan. The
// ownership evaluator needs these sources without the client or command emitters.
//
//go:embed c4_package_ownership.go studio_nodes.go studio_clients.go studio_pulse_links.go
var c4OwnershipFiles embed.FS

// c4HTTPContractSource is also compiled into the Studio evaluation program.
//
//go:embed c4_http_contract.go
var c4HTTPContractSource string

// generateMainTemplate evaluates the staged design and runs the target's Goa
// generator inside its module. Goa returns the planned outputs. Protobuf
// finalizers also write files beside the planned .proto output, so the
// program collects those files from the fresh gen directory.
const generateMainTemplate = `package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	_ {{DESIGN_IMPORT}}
	_ "goa.design/goa-ai/codegen/agent"
	_ "goa.design/goa-ai/codegen/mcp"
	"goa.design/goa/v3/codegen"
	"goa.design/goa/v3/codegen/generator"
	"goa.design/goa/v3/eval"
	"goa.design/goa/v3/expr"
)

func main() {
	sourcesPath := flag.String("sources", "", "Output JSON path")
	module := flag.String("module", "", "Staged target module")
	protobuf := flag.Bool("protobuf", false, "Pinned protobuf tools are available")
	flag.String("cmd", "", "Command line recorded in generated file headers")
	flag.Parse()

	codegen.RegisterPluginLast("highbay-quickstart", "gen", nil, highbayQuickstart)
	if err := eval.RunDSL(); err != nil {
		fail(err)
	}
	{{STUDIO_MODEL}}
	{{STUDIO_CLIENTS}}
	roots, err := eval.Context.Roots()
	if err != nil {
		fail(err)
	}
	for _, root := range roots {
		design, ok := root.(*expr.RootExpr)
		if !ok || design.API == nil || design.API.GRPC == nil ||
			len(design.API.GRPC.Services) == 0 {
			continue
		}
		if _, ok := design.API.Meta["protoc:cmd"]; ok {
			fail(fmt.Errorf("Highbay runs pinned protobuf tools. Remove protoc:cmd from API %q", design.API.Name))
		}
		for _, svc := range design.API.GRPC.Services {
			if _, ok := svc.ServiceExpr.Meta["protoc:cmd"]; ok {
				fail(fmt.Errorf("Highbay runs pinned protobuf tools. Remove protoc:cmd from service %q", svc.ServiceExpr.Name))
			}
		}
		if !*protobuf {
			os.Exit({{PROTOBUF_REQUIRED_EXIT}})
		}
	}
	if err := os.Chdir(*module); err != nil {
		fail(err)
	}
	// The compiled design may import prior generated Go packages, so they
	// were part of its build input. They cannot count as this run's output.
	if err := os.RemoveAll("gen"); err != nil {
		fail(err)
	}
	paths, err := generator.Generate(".", "gen", false)
	if err != nil {
		fail(err)
	}

	sources := make(map[string][]byte)
	for _, name := range paths {
		if err := collectSource(sources, name); err != nil {
			fail(err)
		}
	}
	if err := fs.WalkDir(os.DirFS("."), "gen", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		return collectSource(sources, name)
	}); err != nil {
		fail(err)
	}

	{{STUDIO_MODEL_OUTPUT}}
	{{STUDIO_CLIENT_SOURCES}}
	writeGeneratedSources(*sourcesPath, sources)
}

func collectSource(sources map[string][]byte, name string) error {
	name = filepath.ToSlash(name)
	if !fs.ValidPath(name) || name == "." {
		return fmt.Errorf("generator returned an output outside the staged module: %q", name)
	}
	if _, ok := sources[name]; ok {
		return nil
	}
	info, err := os.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("generated output %q is not a regular file", name)
	}
	content, err := os.ReadFile(name)
	if err == nil {
		sources[name] = content
	}
	return err
}

` + generatedOutputSource

// generateModelOutput copies the already evaluated Model to the output set.
// The publication owner adds the provenance marker and protects existing files.
const generateModelOutput = `
	if model != nil {
		modelJSON, err := json.Marshal(model)
		if err != nil {
			fail(err)
		}
		sources["diagram/design.json"] = modelJSON
	}`

// generateClients registers the client plugin with the same evaluated Model
// diagram rendered as diagram/design.json.
const generateClients = `
	var clients *c4Generation
	if model != nil {
		{{PULSE_PREPARE}}
		var err error
		clients, err = newC4Generation(expr.Root, model.Model, {{PULSE_RESOURCES}})
		if err != nil {
			fail(err)
		}
		if len(clients.targets) == 0 {
			clients = nil
		} else {
			generator.RegisterPluginLast("highbay-c4-clients", "gen", func() generator.Plugin {
				return generator.Plugin{Plan: {{CLIENT_PLANNER}}, Generate: clients.{{CLIENT_RENDERER}}}
			})
		}
	}`

// generateClientSources returns scaffolds for external clients without source.
const generateClientSources = `
	if clients != nil {
		if len(sources[InventoryPath]) == 0 {
			fail(fmt.Errorf("the C4 planner did not generate the service inventory"))
		}
		if err := clients.addExternalScaffolds(sources); err != nil {
			fail(err)
		}
	}`

// generatedOutputSource is shared by the staged system and suite generators.
// It preserves the filenames and exact bytes the compiler host reads.
const generatedOutputSource = `
type generatedFile struct {
	Path  string ` + "`json:\"path\"`" + `
	Bytes []byte ` + "`json:\"bytes\"`" + `
}

func writeGeneratedSources(output string, sources map[string][]byte) {
	files := make([]generatedFile, 0, len(sources))
	for _, path := range slices.Sorted(maps.Keys(sources)) {
		files = append(files, generatedFile{Path: path, Bytes: sources[path]})
	}
	data, err := json.Marshal(files)
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(output, data, 0o600); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
`

// generateProgram compiles the generator and its quickstart section text in a
// temporary module. It includes C4 source and command rules when the target
// declares service-backed containers.
func generateProgram(studio studioGeneration) map[string]string {
	var sections strings.Builder
	sections.WriteString("package main\n\nvar quickstartSections = map[string]string{\n")
	for _, name := range slices.Sorted(maps.Keys(quickstartSections)) {
		fmt.Fprintf(&sections, "\t%s: %s,\n", strconv.Quote(name), strconv.Quote(quickstartSections[name]))
	}
	sections.WriteString("}\n")
	var model, modelOutput, clientPlugin, clientSources string
	renderComposition := studio.composition == highbayComposition ||
		studio.project != nil && (studio.project.UnpublishedDesignOnly || len(studio.project.Managed) > 0)
	for _, location := range studio.locations {
		if location.Composition == importguard.HighbayComposition {
			renderComposition = true
			break
		}
	}
	if studio.model {
		model, modelOutput = "model, _ := evaluatedStudioModel()", generateModelOutput
	}
	if studio.clients {
		pulse := "nil"
		var prepare string
		if studio.pulse {
			pulse = "resources"
			prepare = `resources, pulseErr := pulseResourceAttributes()
		if pulseErr != nil {
			fail(pulseErr)
		}`
		}
		planner, renderer := "clients.planHighbayProject", "renderHighbayProject"
		if studio.composition == projectComposition {
			planner = "func(plan *generator.Plan) error { return clients.planAdoptedProject(plan, savedServiceLocations, projectLayout) }"
			if !renderComposition {
				renderer = "renderContracts"
			}
		}
		if studio.locationFailure != nil {
			planner = fmt.Sprintf("func(*generator.Plan) error { return fmt.Errorf(\"read project service locations: %%s\", %q) }",
				studio.locationFailure.Error())
		}
		clientPlugin = strings.NewReplacer(
			"{{PULSE_PREPARE}}", prepare,
			"{{PULSE_RESOURCES}}", pulse,
			"{{CLIENT_PLANNER}}", planner,
			"{{CLIENT_RENDERER}}", renderer,
		).Replace(generateClients)
		clientSources = generateClientSources
	}
	files := map[string]string{
		"main.go": strings.NewReplacer(
			"{{PROTOBUF_REQUIRED_EXIT}}", strconv.Itoa(protobufRequiredExit),
			"{{STUDIO_MODEL}}", model,
			"{{STUDIO_CLIENTS}}", clientPlugin,
			"{{STUDIO_CLIENT_SOURCES}}", clientSources,
			"{{STUDIO_MODEL_OUTPUT}}", modelOutput,
		).Replace(generateMainTemplate),
		"quickstart.go":          generatorMainSource("quickstart.go", quickstartSource),
		"quickstart_sections.go": sections.String(),
	}
	addModelProgram(files, studio.legacyModel, studio.model)
	if studio.clients {
		addC4OwnershipProgram(files, studio.pulse)
		files["test_layout.go"] = generatorMainSource("test_layout.go", testLayoutSource)
		files["c4_http_contract.go"] = generatorMainSource("c4_http_contract.go", c4HTTPContractSource)
		entries, err := c4GeneratorFiles.ReadDir(".")
		if err != nil {
			panic(err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if name == "c4_working_service_paths.go" && studio.project == nil {
				continue
			}
			switch studio.composition {
			case projectComposition:
				switch name {
				case "c4_eval_externals.go", "c4_eval_topology.go", "c4_suite_command.go":
					continue
				case "c4_service_command.go":
					if !renderComposition {
						continue
					}
				}
			case highbayComposition:
				if name == "c4_adopted_layout.go" {
					continue
				}
			}
			source, err := c4GeneratorFiles.ReadFile(name)
			if err != nil {
				panic(err)
			}
			files[name] = generatorMainSource(name, string(source))
		}
		files["client_inventory.go"] = strings.Replace(importguard.GeneratorInventorySource,
			"\npackage importguard\n", "\npackage main\n", 1)
		if studio.composition == projectComposition {
			files["adopted_packages.go"] = adoptedPackageSource(studio)
		}
	}
	return files
}

// addC4OwnershipProgram supplies only the shared package-planning sources
// and the Pulse reader when the target's Story DSL declares its resources.
func addC4OwnershipProgram(files map[string]string, pulse bool) {
	entries, err := c4OwnershipFiles.ReadDir(".")
	if err != nil {
		panic(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		source, err := c4OwnershipFiles.ReadFile(name)
		if err != nil {
			panic(err)
		}
		files[name] = generatorMainSource(name, string(source))
	}
	files["service_package_ownership.go"] = strings.Replace(importguard.ServicePackageOwnershipSource,
		"\npackage importguard\n", "\npackage main\n", 1)
	if pulse {
		files["pulse_resource_types.go"] = pulseResourceSource
	}
}

// generatorMainSource links a shared source into the standalone program.
// Its importguard declarations are compiled alongside it in package main.
func generatorMainSource(name, source string) string {
	_, body, ok := strings.Cut(source, "\npackage designeval\n")
	if !ok {
		panic(name + " has no package designeval clause")
	}
	return "package main\n" + strings.NewReplacer(
		"\n\t\"github.com/goadesign/highbay/internal/importguard\"\n", "\n",
		"importguard.", "",
	).Replace(body)
}

// adoptedPackageSource records the package data used by the staged generator.
func adoptedPackageSource(studio studioGeneration) string {
	var source strings.Builder
	source.WriteString("package main\n\nvar savedServiceLocations = map[string]ServiceLocation{\n")
	for _, key := range slices.Sorted(maps.Keys(studio.locations)) {
		location := studio.locations[key]
		fmt.Fprintf(&source, "\t%q: {Composition: %q, Implementation: %q, Command: %q},\n",
			key, location.Composition, location.Implementation, location.Command)
	}
	source.WriteString("}\n")
	source.WriteString("\nvar projectLayout = ProjectServiceLayout{\n")
	if project := studio.project; project != nil {
		source.WriteString("\tPackages: []ProjectPackage{\n")
		for _, pkg := range project.Packages {
			fmt.Fprintf(&source, "\t\t{Path: %q, Directory: %q, Name: %q, Imports: []string{", pkg.Path, pkg.Directory, pkg.Name)
			for _, imported := range pkg.Imports {
				fmt.Fprintf(&source, "%q,", imported)
			}
			source.WriteString("}")
			if pkg.Name != "main" && len(pkg.SourceFiles) > 0 {
				source.WriteString(", SourceFiles: []string{")
				for _, name := range pkg.SourceFiles {
					fmt.Fprintf(&source, "%q,", name)
				}
				source.WriteString("}")
			}
			source.WriteString("},\n")
		}
		source.WriteString("\t},\n\tManaged: map[string]bool{\n")
		for _, key := range slices.Sorted(maps.Keys(project.Managed)) {
			fmt.Fprintf(&source, "\t\t%q: true,\n", key)
		}
		source.WriteString("\t},\n\tPublished: map[string]ServiceLocation{\n")
		for _, key := range slices.Sorted(maps.Keys(project.Published)) {
			location := project.Published[key]
			fmt.Fprintf(&source, "\t\t%q: {Composition: %q, Implementation: %q, Command: %q},\n",
				key, location.Composition, location.Implementation, location.Command)
		}
		fmt.Fprintf(&source, "\t},\n\tUnpublishedDesignOnly: %t,\n", project.UnpublishedDesignOnly)
		fmt.Fprintf(&source, "\tOccupied: func(location ServiceLocation) (map[string]bool, error) {\n"+
			"\t\treturn workingServicePaths(%q, priorOutputs, location)\n\t},\n", studio.workingDir)
		fmt.Fprintf(&source, "\tWorkerCode: func(pkg ProjectPackage) (bool, error) {\n"+
			"\t\treturn workingWorkerCode(%q, pkg)\n\t},\n", studio.workingDir)
	}
	source.WriteString("}\n")
	if studio.project != nil {
		source.WriteString("\nvar priorOutputs = map[string]bool{\n")
		for _, name := range slices.Sorted(maps.Keys(studio.priorOutputs)) {
			if !strings.HasPrefix(name, "gen/") && !strings.HasPrefix(name, "diagram/") {
				fmt.Fprintf(&source, "\t%q: true,\n", name)
			}
		}
		source.WriteString("}\n")
	}
	return source.String()
}
