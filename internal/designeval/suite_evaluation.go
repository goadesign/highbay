// This file compiles a tester's eval module with the agreed system contract
// and reads its declared scenarios. The compiler never stages service handlers.
package designeval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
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
)

func main() {
	output := flag.String("sources", "", "Path for the generated suite files")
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
	generator.RegisterPluginLast("highbay-suite-output", "gen", func() generator.Plugin {
		return generator.Plugin{Generate: retainSuiteOutputs}
	})
	// CompleteSources checks for finalizers on the retained files before
	// rendering. A suite does not compile the parent system's protobufs.
	sources, err := generator.CompleteSources({{GEN_IMPORT}}, roots)
	if err != nil {
		fail(err)
	}
	writeGeneratedSources(*output, sources)
}

func retainSuiteOutputs(_ *generator.Plan, files []*codegen.File) ([]*codegen.File, error) {
	return slices.DeleteFunc(files, func(file *codegen.File) bool {
		return !strings.HasPrefix(filepath.ToSlash(file.Path), "gen/evals/")
	}), nil
}
` + generatedOutputSource

// EvaluateSuite checks the saved system contract and evaluates the suite's DSL
// in a separate module. It returns the observed scenario declarations and the
// design dependency identities selected by the suite.
func (e *Evaluator) EvaluateSuite(
	ctx context.Context, base ContractFilesClosure, files map[string]string,
) (*SuiteEvaluation, error) {
	var result SuiteEvaluation
	err := e.admitted(ctx, func(ctx context.Context, workDir string) error {
		deps, err := runProgram(ctx, files, workDir, e.buildCacheDir,
			func(map[string]bool) map[string]string {
				return map[string]string{"main.go": suiteEvaluationSource}
			},
			programExecution{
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
	result.Environment = suiteCommandEnvironment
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
		_, err := runProgram(ctx, files, workDir, e.buildCacheDir,
			func(map[string]bool) map[string]string {
				return map[string]string{"main.go": suiteGenerationSource}
			},
			programExecution{
				requireSystemMatrix: true,
				suiteBase:           &base,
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
					if !IsContractClosurePath(name) || !strings.HasPrefix(name, "gen/evals/") {
						return fmt.Errorf("suite generator returned unexpected output %q", name)
					}
				}
				result = files
				return nil
			})
		return err
	})
	return result, err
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
func validateSuiteClosure(base ContractFilesClosure) (string, error) {
	if base.DesignDeps == nil {
		return "", errors.New("the agreed system has no resolved design dependency inventory")
	}
	if err := validateModuleManifests(base.Manifests); err != nil {
		return "", err
	}
	hasDesignPackage := false
	for _, name := range slices.Sorted(maps.Keys(base.Files)) {
		if !IsContractClosurePath(name) {
			return "", fmt.Errorf("file %q is outside the agreed contract closure", name)
		}
		if path.Dir(name) == "design" {
			hasDesignPackage = true
		}
	}
	if !hasDesignPackage {
		return "", errors.New("the agreed contract closure has no design/*.go file")
	}
	mod, err := parseSnapshotModule(base.Manifests, "")
	if err != nil {
		return "", err
	}
	return mod.Module.Mod.Path, nil
}
