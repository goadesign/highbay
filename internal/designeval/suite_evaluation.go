// This file compiles a tester's eval module with the agreed system contract
// and reads its declared scenarios. The compiler never stages service handlers.
package designeval

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/goadesign/highbay/internal/repoclass"
)

// maxSuiteResultBytes bounds what the server allocates when reading one
// compiler's suite report. It applies only to the JSON metadata file, which
// contains scenario names and holdout markers, and is read into memory whole.
const maxSuiteResultBytes = 16 << 20

// suiteEvaluationSource reads only the evaluated suite declarations. The
// parent verifies the dependency graph before it starts this program.
const suiteEvaluationSource = `package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"

	_ {{DESIGN_IMPORT}}
	evalexpr "goa.design/goa-ai/eval/expr"
	"goa.design/goa/v3/eval"
)

type scenario struct {
	ID string ` + "`json:\"id\"`" + `
	Holdout bool ` + "`json:\"holdout\"`" + `
	FlowKey string ` + "`json:\"flow_key,omitempty\"`" + `
	CoveredExampleIDs []string ` + "`json:\"covered_example_ids,omitempty\"`" + `
}

type storyTable interface {
	StoryScenarioCoverage(func(name, flowKey string, exampleIDs []string))
}

func main() {
	output := flag.String("out", "", "Path for the evaluated suite result")
	flag.Parse()
	if err := eval.RunDSL(); err != nil {
		fail(err)
	}
	if count := len(evalexpr.Root.Suites); count != 1 {
		fail(fmt.Errorf("eval/design must declare exactly one Suite, found %d", count))
	}
	suite := evalexpr.Root.Suites[0]
	if suite.Agent != nil {
		fail(fmt.Errorf("eval/design must declare its Suite at the top level"))
	}
	roots, err := eval.Context.Roots()
	if err != nil {
		fail(err)
	}
	byScenario := make(map[string]scenario)
	var foundTable bool
	for _, root := range roots {
		table, ok := root.(storyTable)
		if !ok {
			continue
		}
		if foundTable {
			fail(fmt.Errorf("eval/design declares more than one generated Story table"))
		}
		foundTable = true
		table.StoryScenarioCoverage(func(name, flowKey string, exampleIDs []string) {
			byScenario[name] = scenario{FlowKey: flowKey, CoveredExampleIDs: exampleIDs}
		})
	}
	result := struct {
		SuiteID string ` + "`json:\"suite_id\"`" + `
		Scenarios []scenario ` + "`json:\"scenarios\"`" + `
	}{SuiteID: suite.Name, Scenarios: make([]scenario, len(suite.Scenarios))}
	for i, sc := range suite.Scenarios {
		item := byScenario[sc.Name]
		item.ID, item.Holdout = sc.Name, slices.Contains(sc.Tags, "holdout")
		result.Scenarios[i] = item
	}
	data, err := json.Marshal(result)
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(*output, data, 0600); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
`

// suiteGenerationSource asks the registered Goa-AI plugins to plan with the
// real system roots, then renders only the independent suite's files.
const suiteGenerationSource = `package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	_ {{DESIGN_IMPORT}}
	_ "goa.design/goa-ai/eval/codegen"
	evalexpr "goa.design/goa-ai/eval/expr"
	"goa.design/goa/v3/codegen"
	"goa.design/goa/v3/codegen/generator"
	"goa.design/goa/v3/eval"
	{{SUITE_TOPOLOGY_IMPORTS}}
)

func main() {
	output := flag.String("sources", "", "Path for the generated suite files")
	module := flag.String("module", "", "Staged evaluator module")
	protobuf := flag.Bool("protobuf", false, "Pinned protobuf tools are available")
	flag.String("cmd", "", "Command line recorded in generated file headers")
	flag.Parse()
	if err := eval.RunDSL(); err != nil {
		fail(err)
	}
	if count := len(evalexpr.Root.Suites); count != 1 {
		fail(fmt.Errorf("eval/design must declare exactly one Suite, found %d", count))
	}
	if evalexpr.Root.Suites[0].Agent != nil {
		fail(fmt.Errorf("eval/design must declare its Suite at the top level"))
	}
	roots, err := eval.Context.Roots()
	if err != nil {
		fail(err)
	}
	{{SUITE_TOPOLOGY_SETUP}}
	generator.RegisterPluginLast("highbay-suite-output", "gen", func() generator.Plugin {
		return generator.Plugin{Generate: {{SUITE_OUTPUT}}}
	})
	sources, err := renderSuiteSources({{GEN_IMPORT}}, roots, *module, *protobuf, {{SUITE_PROTOBUF}})
	if err != nil {
		fail(err)
	}
	{{SUITE_LIVE_LAUNCH}}
	writeGeneratedSources(*output, sources)
}

func renderSuiteSources(genpkg string, roots []eval.Root, module string, protobuf, needsProtobuf bool) (map[string][]byte, error) {
	if !needsProtobuf {
		return generator.CompleteSources(genpkg, roots)
	}
	if !protobuf {
		os.Exit({{PROTOBUF_REQUIRED_EXIT}})
	}
	{{SUITE_VALIDATE_PROTOBUF}}
	if err := os.Chdir(module); err != nil { return nil, err }
	// Only the suite's new outputs count as generation results. The module is
	// the compiler's staged copy and the retained plan excludes base protobufs.
	if err := os.RemoveAll("gen"); err != nil { return nil, err }
	if _, err := generator.Generate(".", "gen", false); err != nil { return nil, err }
	result := make(map[string][]byte)
	err := fs.WalkDir(os.DirFS("."), "gen", func(name string, item fs.DirEntry, err error) error {
		if err != nil || item.IsDir() { return err }
		if !item.Type().IsRegular() { return fmt.Errorf("generated suite file %q is not regular", name) }
		data, err := os.ReadFile(name)
		if err != nil { return err }
		result[name] = data
		return nil
	})
	return result, err
}

func retainSuiteOutputs(_ *generator.Plan, files []*codegen.File) ([]*codegen.File, error) {
	return slices.DeleteFunc(files, func(file *codegen.File) bool {
		return !strings.HasPrefix(filepath.ToSlash(file.Path), "gen/evals/")
	}), nil
}
` + generatedOutputSource

// suiteTopologySetup links the system design staged in the suite closure.
// The suite's own Goa services may define fakes but only C4 service-backed
// containers from the system project can become candidate processes.
const suiteTopologySetup = `
	var topology *c4Topology
	var generation *c4Generation
	var suiteCommand string
	if model, _ := evaluatedStudioModel(); model != nil {
		{{SUITE_PULSE}}
		generation, err = newC4Generation(goaexpr.Root, model.Model, {{SUITE_RESOURCES}})
		if err != nil { fail(err) }
		topology, err = buildC4Topology(generation, model.Model)
		if err != nil { fail(err) }
	}
`

// suiteTopologyOutput emits the launcher and command after filtering away
// the system's generated outputs. Each was already pinned in the suite base.
const suiteTopologyOutput = `func(plan *generator.Plan, files []*codegen.File) ([]*codegen.File, error) {
			if topology == nil || len(topology.services) == 0 { return retainSuiteOutputs(plan, files) }
			fakes, err := planC4EvalExternals(plan, generation)
			if err != nil { return nil, err }
			files = retainC4EvalExternals(files, fakes)
			launcher, liveOptions, err := topology.evalTopologyFile(generation, fakes)
			if err != nil { return nil, err }
			command := c4SuiteCommandFile(plan.Generation().GenPkg(), evalexpr.Root.Suites[0].Name, topology.temporal, liveOptions)
			suiteCommand = command.Path
			return append(files, launcher, command), nil
		}`

// EvaluateSuite checks the saved system contract and evaluates the suite's DSL
// in a separate module. It returns the observed scenario declarations and the
// design dependency identities selected by the suite.
func (e *Evaluator) EvaluateSuite(
	ctx context.Context, base ContractFilesClosure, files map[string]string,
) (*SuiteEvaluation, error) {
	var result SuiteEvaluation
	err := e.admitted(ctx, func(ctx context.Context, workDir string) error {
		deps, err := runProgram(ctx, ModuleSnapshot{Files: files}, workDir, e.buildCacheDir,
			func(designLoad) (map[string]string, error) {
				return map[string]string{"main.go": suiteEvaluationSource}, nil
			},
			programExecution{
				designDir:           repoclass.StandardDesignDir,
				requireSystemMatrix: true,
				suiteBase:           &base,
				args: func(stateDir string) []string {
					return []string{"-out", filepath.Join(stateDir, "suite.json")}
				},
			},
			func(output programOutput) error {
				return readSuiteResult(output.stateDir, &result)
			})
		result.DesignDeps = deps
		return err
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

// GenerateSuite verifies the suite's dependency graph against the agreed
// system and generates the suite's own Goa-AI packages. The caller publishes
// the returned, eval-relative paths.
func (e *Evaluator) GenerateSuite(
	ctx context.Context, base ContractFilesClosure, files map[string]string,
) (map[string][]byte, error) {
	var result map[string][]byte
	err := e.admitted(ctx, func(ctx context.Context, workDir string) error {
		var err error
		result, err = e.generateSuite(ctx, workDir, base, files)
		return err
	})
	return result, err
}

// generateSuite runs GenerateSuite's work inside an evaluation its caller has
// already admitted, with workDir as that evaluation's shared workspace.
func (e *Evaluator) generateSuite(
	ctx context.Context, workDir string, base ContractFilesClosure, files map[string]string,
) (map[string][]byte, error) {
	isC4Base := false
	for name := range base.Files {
		if strings.HasPrefix(name, "services/") {
			isC4Base = true
			break
		}
	}
	var result map[string][]byte
	_, err := runProgram(ctx, ModuleSnapshot{Files: files}, workDir, e.buildCacheDir,
		func(loaded designLoad) (map[string]string, error) {
			return suiteGenerationProgram(isC4Base && loaded.modules[harnessModelModule],
				loaded.modules[harnessStoryModule], loaded), nil
		},
		programExecution{
			designDir:           repoclass.StandardDesignDir,
			isGeneration:        true,
			requireSystemMatrix: true,
			suiteBase:           &base,
			resolveProtobuf:     e.protobufResolver,
			args: func(stateDir string) []string {
				return []string{"-sources", filepath.Join(stateDir, "sources.json"), "--cmd=$ highbay gen"}
			},
		},
		func(output programOutput) error {
			files, err := readSources(output.stateDir)
			if err != nil {
				return err
			}
			for name := range files {
				if !IsContractClosurePath(name, "") || !(strings.HasPrefix(name, "gen/evals/") ||
					isC4Base && strings.HasPrefix(name, "gen/")) {
					return fmt.Errorf("suite generator returned unexpected output %q", name)
				}
			}
			result = files
			return nil
		})
	return result, err
}

// suiteGenerationProgram extends the standalone Goa generator only for C4
// systems. Loading the same embedded selection code keeps the two entry
// points consistent even though the evaluator is a distinct Go module.
func suiteGenerationProgram(c4, pulse bool, loaded designLoad) map[string]string {
	imports, setup, output := "", "", "retainSuiteOutputs"
	native, validate, liveLaunch := "false", "", ""
	program := make(map[string]string)
	if c4 {
		program = generateProgram(studioGeneration{
			model: true, clients: true, pulse: pulse, legacyModel: loaded, composition: highbayComposition,
		})
		imports, output = `_ "goa.design/goa-ai/codegen/mcp"
	goaexpr "goa.design/goa/v3/expr"`, suiteTopologyOutput
		native = "needsExternalProtobuf(generation)"
		liveLaunch = `if suiteCommand != "" {
			if err := recordSuiteLiveLaunch(sources, suiteCommand, topology.temporal); err != nil { fail(err) }
		}`
		validate = `
	if _, found := goaexpr.Root.API.Meta["protoc:cmd"]; found {
		return nil, fmt.Errorf("Highbay runs pinned protobuf tools. Remove protoc:cmd from the eval API")
	}
	for _, service := range goaexpr.Root.API.GRPC.Services {
		if _, found := service.ServiceExpr.Meta["protoc:cmd"]; found {
			return nil, fmt.Errorf("Highbay runs pinned protobuf tools. Remove protoc:cmd from service %q", service.ServiceExpr.Name)
		}
	}`
		prepare, resources := "", "nil"
		if pulse {
			prepare = `resources, pulseErr := pulseResourceAttributes(); if pulseErr != nil { fail(pulseErr) }`
			resources = "resources"
		}
		setup = strings.NewReplacer("{{SUITE_PULSE}}", prepare, "{{SUITE_RESOURCES}}", resources).
			Replace(suiteTopologySetup)
	}
	program["main.go"] = strings.NewReplacer(
		"{{SUITE_TOPOLOGY_IMPORTS}}", imports, "{{SUITE_TOPOLOGY_SETUP}}", setup, "{{SUITE_OUTPUT}}", output,
		"{{SUITE_PROTOBUF}}", native, "{{SUITE_VALIDATE_PROTOBUF}}", validate,
		"{{SUITE_LIVE_LAUNCH}}", liveLaunch,
		"{{PROTOBUF_REQUIRED_EXIT}}", strconv.Itoa(protobufRequiredExit),
	).Replace(suiteGenerationSource)
	return program
}

// readSuiteResult admits only a bounded regular result from the suite program.
func readSuiteResult(stateDir string, result *SuiteEvaluation) (err error) {
	_, root, err := OpenModuleRoot(stateDir)
	if err != nil {
		return fmt.Errorf("open suite output directory: %w", err)
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	data, err := ReadRegularFile(root, "suite.json", maxSuiteResultBytes)
	if err != nil {
		return fmt.Errorf("read evaluated suite: %w", err)
	}
	if err := json.Unmarshal(data, result); err != nil {
		return fmt.Errorf("decode evaluated suite: %w", err)
	}
	return nil
}

// validateSuiteClosure admits only the saved contract and its manifests. It
// returns the system module name for the one local replacement eval may use.
func validateSuiteClosure(base ContractFilesClosure) (*modfile.File, error) {
	if base.DesignDeps == nil {
		return nil, errors.New("the agreed system has no resolved design dependency inventory")
	}
	if err := validateModuleManifests(base.Manifests); err != nil {
		return nil, err
	}
	entryDir := cmp.Or(base.EntryDir, repoclass.StandardDesignDir)
	hasDesignPackage := false
	for _, name := range slices.Sorted(maps.Keys(base.Files)) {
		if !IsContractClosurePath(name, entryDir) {
			return nil, fmt.Errorf("file %q is outside the agreed contract closure", name)
		}
		if IsGoaEntrySourcePath(name, entryDir) {
			hasDesignPackage = true
		}
	}
	if !hasDesignPackage {
		return nil, fmt.Errorf("the agreed contract closure has no %s file", path.Join(entryDir, "*.go"))
	}
	return parseSnapshotModule(base.Manifests, nil)
}
