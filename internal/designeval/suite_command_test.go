package designeval

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	evalexpr "goa.design/goa-ai/eval/expr"
	"goa.design/goa/v3/codegen"
	"goa.design/goa/v3/eval"
)

// TestTestModuleServiceRecognizesHighbaysLayout checks the one rule that names
// a Highbay test module and the program written for it, below, at and beside
// its boundaries.
func TestTestModuleServiceRecognizesHighbaysLayout(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		module, service string
		ok              bool
	}{
		{module: "example.com/shop/eval", service: "shop", ok: true},
		{module: "github.com/acme/orders2/eval", service: "orders2", ok: true},
		{module: "example.com/shop", ok: false},
		{module: "eval", ok: false},
		{module: "example.com/eval", ok: false},
		{module: "example.com/my-shop/eval", ok: false},
		{module: "example.com/Shop/eval", ok: false},
		{module: "example.com/2shop/eval", ok: false},
		{module: "example.com/main/eval", ok: false},
		{module: "example.com/func/eval", ok: false},
		{module: "example.com/shop/eval/x", ok: false},
		{module: "example.com/shop/evals", ok: false},
	} {
		t.Run(tc.module, func(t *testing.T) {
			service, ok := TestModuleService(tc.module)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.service, service)
		})
	}
	assert.Equal(t, "./gen/cmd/shop-evals", SuiteCommandPackage("shop"))
}

// TestHighbaySuiteCommandWritesTheProgramOfAHighbayTestModule calls the plugin as
// Goa does. A Highbay test module, with exactly one suite and an acceptance
// package, gets the program at its package and the quickstart section, added
// to Goa-AI's guide or as the guide's only section; any other module is left
// as it is, including one at the layout's path without an acceptance
// package; a suite whose package Goa-AI did not plan is an error naming the
// file.
func TestHighbaySuiteCommandWritesTheProgramOfAHighbayTestModule(t *testing.T) {
	t.Parallel()
	suiteFile := func(name string) *codegen.File { return &codegen.File{Path: "gen/evals/" + name + "/suite.go"} }
	roots := func(names ...string) []eval.Root {
		root := &evalexpr.RootExpr{}
		for _, n := range names {
			root.Suites = append(root.Suites, &evalexpr.SuiteExpr{Name: n})
		}
		return []eval.Root{root}
	}
	t.Run("a Highbay test module with one suite", func(t *testing.T) {
		guide := namedGuide([]string{"header", "faq"})
		files, err := highbaySuiteCommand(true)("example.com/shop/eval/gen", roots("shop_acceptance"), []*codegen.File{suiteFile("shop_acceptance"), guide})
		require.NoError(t, err)
		require.Len(t, files, 3)
		program := files[2]
		assert.Equal(t, "gen/cmd/shop-evals/main.go", program.Path)
		require.Len(t, program.SectionTemplates, 2)
		header := program.SectionTemplates[0]
		imports := header.Data.(map[string]any)["Imports"].([]*codegen.ImportSpec)
		paths := map[string]string{}
		for _, spec := range imports {
			paths[spec.Path] = spec.Name
		}
		assert.Contains(t, paths, "example.com/shop/eval/acceptance")
		assert.Equal(t, "genevals", paths["example.com/shop/eval/gen/evals/shop_acceptance"])
		assert.Contains(t, paths, "github.com/goadesign/highbay/verify/suite")
		body := program.SectionTemplates[1]
		for _, call := range []string{"acceptance.Name", "&acceptance.Hooks{}", "acceptance.New(", "acceptance.Live(", "acceptance.LiveThroughGateway("} {
			assert.Contains(t, body.Source, call)
		}
		assert.Equal(t, suiteCommandData{Service: "shop", Suite: "shop_acceptance", Command: "./gen/cmd/shop-evals", Environment: "scripted-model"}, body.Data)
		last := guide.SectionTemplates[len(guide.SectionTemplates)-1]
		assert.Equal(t, "highbay-test-program", last.Name, "the section is added to Goa-AI's guide")
		assert.Equal(t, testProgramSection, last.Source)
	})
	t.Run("a Highbay test module with a Story table", func(t *testing.T) {
		withTable := append(roots("shop_acceptance"), &storyScenarioRoot{})
		files, err := highbaySuiteCommand(true)("example.com/shop/eval/gen", withTable, []*codegen.File{suiteFile("shop_acceptance")})
		require.NoError(t, err)
		require.Len(t, files, 3)
		want := suiteCommandData{Service: "shop", Suite: "shop_acceptance", Command: "./gen/cmd/shop-evals", Environment: "scripted-model", StoryTests: true}
		assert.Equal(t, want, files[1].SectionTemplates[1].Data, "the program is the same")
		assert.Equal(t, want, files[2].SectionTemplates[0].Data, "the section says what the table declares")
	})
	t.Run("a Highbay test module without Goa-AI's guide", func(t *testing.T) {
		files, err := highbaySuiteCommand(true)("example.com/shop/eval/gen", roots("shop_acceptance"), []*codegen.File{suiteFile("shop_acceptance")})
		require.NoError(t, err)
		require.Len(t, files, 3)
		assert.Equal(t, quickstartPath, files[2].Path)
		require.Len(t, files[2].SectionTemplates, 1)
		assert.Equal(t, "highbay-test-program", files[2].SectionTemplates[0].Name)
	})
	for _, tc := range []struct {
		name, genpkg string
		roots        []eval.Root
		acceptance   bool
	}{
		{name: "no suite", genpkg: "example.com/shop/eval/gen", roots: roots(), acceptance: true},
		{name: "two suites", genpkg: "example.com/shop/eval/gen", roots: roots("a", "b"), acceptance: true},
		{name: "no eval root", genpkg: "example.com/shop/eval/gen", acceptance: true},
		{name: "a module outside Highbay's layout", genpkg: "example.com/shop/gen", roots: roots("shop_acceptance"), acceptance: true},
		{name: "a module at the layout's path without an acceptance package", genpkg: "example.com/shop/eval/gen", roots: roots("shop_acceptance")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := []*codegen.File{suiteFile("a"), suiteFile("shop_acceptance")}
			files, err := highbaySuiteCommand(tc.acceptance)(tc.genpkg, tc.roots, in)
			require.NoError(t, err)
			assert.Equal(t, in, files, "nothing is written")
		})
	}
	t.Run("a suite Goa-AI planned elsewhere", func(t *testing.T) {
		_, err := highbaySuiteCommand(true)("example.com/shop/eval/gen", roots("shop_acceptance"), nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "gen/evals/shop_acceptance/suite.go")
	})
}

// TestHasAcceptancePackage recognizes the acceptance package by a non-test
// Go file directly in its folder, and nothing else.
func TestHasAcceptancePackage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  bool
	}{
		{name: "a Go file", files: map[string]string{"go.mod": "", "acceptance/acceptance.go": ""}, want: true},
		{name: "only a test file", files: map[string]string{"acceptance/acceptance_test.go": ""}},
		{name: "a file below it", files: map[string]string{"acceptance/sub/x.go": ""}},
		{name: "another folder", files: map[string]string{"design/design.go": "", "scripted/acceptance.go": ""}},
		{name: "not Go", files: map[string]string{"acceptance/README.md": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, HasAcceptancePackage(tc.files))
		})
	}
}

// TestTestProgramSectionNamesTheFiveNames checks that the quickstart section
// names every name the generated program calls in the author's package.
func TestTestProgramSectionNamesTheFiveNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"`Name`", "`Hooks`", "`New`", "`Live`", "`LiveThroughGateway`", "{{ .Command }}", "{{ .Environment }}"} {
		assert.Contains(t, testProgramSection, name)
	}
	assert.True(t, strings.HasPrefix(testProgramSection, "\n---\n\n## "), "it starts at a separator, as Goa-AI's sections do")
}

// TestGeneratedProgramRunsTheStarterSuite compiles the worked example's
// evaluator beside its system, lists the declared and Story scenarios, and
// checks how live startup refuses incomplete model settings.
func TestGeneratedProgramRunsTheStarterSuite(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	starter := starterEvalModule(t)
	generated := starter.generated
	require.Contains(t, generated, "gen/topology/cluster_gen.go")
	assert.Contains(t, string(generated[StoryTestsPath]), "prices_cookie")
	program := string(generated["gen/cmd/shop-evals/main.go"])
	require.NotEmpty(t, program, "the program is generated at "+SuiteCommandPackage("shop"))
	assert.Contains(t, program, "$ highbay gen")
	assert.Contains(t, program, `genevals "example.com/shop/eval/gen/evals/shop_acceptance"`)
	assert.Contains(t, program, `const environment = "scripted-model"`)

	dir := starter.stage(t, starter.fullTree, generated)
	bin, out, err := buildEvalCommand(t, dir)
	require.NoError(t, err, "build the generated program:\n%s", out)
	declared := describeEvalSuite(t, bin)
	assert.Equal(t, []string{"prices_tea", "unknown_item", "prices_cookie"}, scenarioIDs(declared))
	assert.Equal(t, "scripted-model", declared.Environment)
	for _, sc := range declared.Scenarios {
		assert.NotContains(t, sc.Tags, "holdout", "the starter hides no scenario")
	}

	artifact := filepath.Join(t.TempDir(), "shop")
	require.NoError(t, os.WriteFile(artifact, []byte("stand-in program under test"), 0o700))
	for _, tc := range []struct {
		name    string
		env     []string
		wantErr string
	}{
		{name: "none", wantErr: "configure a live model gateway or a provider and model in Highbay"},
		{name: "gateway and provider", env: []string{"HIGHBAY_LIVE_MODEL_GATEWAY=127.0.0.1:9090", "HIGHBAY_LIVE_MODEL_PROVIDER=anthropic"},
			wantErr: "both a model gateway and a direct provider"},
		{name: "gateway and name", env: []string{"HIGHBAY_LIVE_MODEL_GATEWAY=127.0.0.1:9090", "HIGHBAY_LIVE_MODEL_NAME=m"},
			wantErr: "both a model gateway and a direct provider"},
		{name: "provider without name", env: []string{"HIGHBAY_LIVE_MODEL_PROVIDER=anthropic"}, wantErr: "configure a live model gateway or a provider and model in Highbay"},
		{name: "name without provider", env: []string{"HIGHBAY_LIVE_MODEL_NAME=m"}, wantErr: "configure a live model gateway or a provider and model in Highbay"},
		{name: "unknown provider", env: []string{"HIGHBAY_LIVE_MODEL_PROVIDER=other", "HIGHBAY_LIVE_MODEL_NAME=m"}, wantErr: `unsupported model provider "other"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), bin, "--live", "--artifact", "shop="+artifact)
			cmd.Env = append([]string{"TMPDIR=" + t.TempDir(), "HIGHBAY_LIVE_TARGET_KEY=k", "PATH=" + os.Getenv("PATH")}, tc.env...)
			out, err := cmd.CombinedOutput()
			require.Error(t, err)
			assert.Contains(t, string(out), tc.wantErr)
		})
	}
}

// TestAModuleOnlyAtTheLayoutsPathGetsNoProgram generates a standalone eval
// module without an acceptance package. Its generated suite builds, but there
// is no Highbay command or quickstart section for it.
func TestAModuleOnlyAtTheLayoutsPathGetsNoProgram(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	without := legacyEvalModule(t)
	require.False(t, HasAcceptancePackage(without))
	gen, err := testEvaluator.Generate(t.Context(), without)
	require.NoError(t, err)
	assert.NotContains(t, gen, "gen/cmd/shop-evals/main.go", "no program is written")
	assert.NotContains(t, string(gen[quickstartPath]), "The test program Highbay builds", "no test-program section is written")

	module := maps.Clone(without)
	for p, b := range gen {
		module[p] = string(b)
	}
	dir := t.TempDir()
	require.NoError(t, stageSnapshot(dir, testmodule.Tidy(t, module)))
	build := exec.CommandContext(t.Context(), "go", "build", "-trimpath", "-buildvcs=false", "-mod=readonly", "./...")
	build.Dir = dir
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off", "GOTOOLCHAIN=local")
	out, err := build.CombinedOutput()
	require.NoError(t, err, "the module builds:\n%s", out)
}

// legacyEvalModule supplies one standalone suite for the old generator's
// program-selection and quickstart tests, independently of the Studio starter.
func legacyEvalModule(t *testing.T) map[string]string {
	t.Helper()
	const design = `package design
import (
	. "goa.design/goa-ai/eval/dsl"
	. "goa.design/goa/v3/dsl"
)
var _ = API("shop", func() { Description("Shop API.") })
var _ = Suite("shop_acceptance", func() {
	Description("Acceptance suite.")
	Timeout("30s")
	Scenario("sample_check", func() { Description("Checks the sample API.") })
})
`
	return testmodule.Module(t, "example.com/shop/eval", "", map[string]string{"design/design.go": design})
}
