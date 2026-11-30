// This file holds the standalone generation program that Evaluator.Generate
// compiles and runs with verify/candidate.Run. It is a separate
// program from the evaluation harness, so preview never needs protobuf tools.
package designeval

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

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
	codegen.RegisterPluginLast("highbay-suite-command", "gen", nil, highbaySuiteCommand({{ACCEPTANCE_PACKAGE}}))
	if err := eval.RunDSL(); err != nil {
		fail(err)
	}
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
	modelJSON, err := marshalStudioModel()
	if err != nil {
		fail(err)
	}
	if len(modelJSON) > 0 {
		sources["diagram/design.json"] = modelJSON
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

// generateProgram returns the generation program's files: main.go from
// generateMainTemplate; quickstart.go, suite_command.go and test_layout.go
// (the highbayQuickstart and highbaySuiteCommand plugins and the layout rule they
// use, with their package clauses changed to main); and
// quickstart_sections.go, which declares quickstartSections as Go string
// literals, with testProgramSection, because the program cannot read this
// package's embedded files.
func generateProgram(acceptance, studioModel bool) map[string]string {
	asMain := func(name, source string) string {
		_, body, ok := strings.Cut(source, "\npackage designeval\n")
		if !ok {
			panic(name + " has no package designeval clause")
		}
		return "package main\n" + body
	}
	var sections strings.Builder
	sections.WriteString("package main\n\nvar quickstartSections = map[string]string{\n")
	for _, name := range slices.Sorted(maps.Keys(quickstartSections)) {
		fmt.Fprintf(&sections, "\t%s: %s,\n", strconv.Quote(name), strconv.Quote(quickstartSections[name]))
	}
	sections.WriteString("}\n\n")
	fmt.Fprintf(&sections, "var testProgramSection = %s\n", strconv.Quote(testProgramSection))
	var modelOutput string
	if studioModel {
		modelOutput = generateModelOutput
	}
	files := map[string]string{
		"main.go": strings.NewReplacer(
			"{{ACCEPTANCE_PACKAGE}}", strconv.FormatBool(acceptance),
			"{{PROTOBUF_REQUIRED_EXIT}}", strconv.Itoa(protobufRequiredExit),
			"{{STUDIO_MODEL_OUTPUT}}", modelOutput,
		).Replace(generateMainTemplate),
		"quickstart.go":          asMain("quickstart.go", quickstartSource),
		"suite_command.go":       asMain("suite_command.go", suiteCommandSourceFile),
		"test_layout.go":         asMain("test_layout.go", testLayoutSource),
		"quickstart_sections.go": sections.String(),
	}
	if studioModel {
		files["model_output.go"] = modelOutputSource
	}
	return files
}
