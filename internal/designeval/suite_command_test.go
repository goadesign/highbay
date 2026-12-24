package designeval

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	gen, err := testEvaluator.Generate(t.Context(), ModuleSnapshot{Files: without})
	require.NoError(t, err)
	assert.NotContains(t, gen, "gen/cmd/shop-evals/main.go", "no program is written")
	assert.Contains(t, gen, "gen/evals/shop_acceptance/suite.go", "ordinary Goa-AI suite code is generated")

	module := maps.Clone(without)
	for p, b := range gen {
		module[p] = string(b)
	}
	dir := t.TempDir()
	require.NoError(t, stageSnapshot(dir, module))
	resolveGeneratedFixturePackages(t, dir, GoEnv(), "./...")
	build := exec.CommandContext(t.Context(), "go", "build", "-trimpath", "-buildvcs=false", "-mod=readonly", "./...")
	build.Dir = dir
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off", "GOTOOLCHAIN=local")
	out, err := build.CombinedOutput()
	require.NoError(t, err, "the module builds:\n%s", out)
}

// legacyEvalModule supplies a standalone Goa-AI suite at an /eval path.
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
