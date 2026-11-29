// These tests run the compiler with an eval module next to the frozen system
// contract, exercising the Go module graph before target code can run.
package designeval

import (
	"maps"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const suiteTestDesign = `package design

import (
	_ "example.com/design/design"
	aidsl "goa.design/goa-ai/dsl"
	. "goa.design/goa-ai/eval/dsl"
	"goa.design/goa/v3/dsl"
)

var _ = Suite("incident_checks", func() {
	dsl.Description("Checks the incident response workflow.")
	dsl.Timeout("30s")
	Scenario("intake_accepts_alert", func() {
		dsl.Description("Checks that intake accepts a canary alert.")
		aidsl.Tags("repair")
	})
	Scenario("mitigation_requires_confirmation", func() {
		dsl.Description("Checks that a mitigation pauses for confirmation.")
		aidsl.Tags("holdout")
	})
})
`

// TestEvaluateSuiteUsesAgreedContract executes one valid suite and proves
// closure and dependency failures occur before the designed program runs.
func TestEvaluateSuiteUsesAgreedContract(t *testing.T) {
	if testing.Short() {
		t.Skip("loads and compiles the staged Go modules")
	}
	root := testmodule.Snapshot(t, "", grpcTestDesign())
	base := ContractFilesClosure{
		Files:     map[string]string{"design/design.go": root["design/design.go"]},
		Manifests: map[string]string{"go.mod": root["go.mod"], "go.sum": root["go.sum"]},
	}
	system, err := testEvaluator.EvaluateSystem(t.Context(), base.Files, base.Manifests)
	require.NoError(t, err)
	base.DesignDeps = system.DesignDeps
	require.Contains(t, base.DesignDeps, harnessGoaModule)
	assert.NotContains(t, base.DesignDeps, harnessGoaAIModule,
		"the suite and compiler may load Goa-AI even when the authored design does not")

	files := testmodule.Snapshot(t, "", suiteTestDesign)
	files["go.mod"] = strings.Replace(files["go.mod"], "module example.com/design\n", "module example.com/design/eval\n", 1) +
		"\nrequire example.com/design v0.0.0\nreplace example.com/design => ..\n"
	result, err := testEvaluator.EvaluateSuite(t.Context(), base, files)
	require.NoError(t, err)
	assert.Equal(t, "incident_checks", result.SuiteID)
	assert.Equal(t, suiteCommandEnvironment, result.Environment)
	assert.Equal(t, base.DesignDeps, result.DesignDeps)
	assert.Equal(t, []SuiteScenario{
		{ID: "intake_accepts_alert"},
		{ID: "mitigation_requires_confirmation", Holdout: true},
	}, result.Scenarios)

	generated, err := testEvaluator.GenerateSuite(t.Context(), base, files)
	require.NoError(t, err)
	assert.Contains(t, generated, "gen/evals/incident_checks/suite.go")
	generatedText := make(map[string]string, len(generated))
	for name := range generated {
		assert.True(t, strings.HasPrefix(name, "gen/evals/"), "unexpected suite output %s", name)
		generatedText[name] = string(generated[name])
	}
	staged := t.TempDir()
	suiteDir := filepath.Join(staged, "eval")
	require.NoError(t, stageSnapshot(staged, base.Files))
	require.NoError(t, stageSnapshot(staged, base.Manifests))
	require.NoError(t, stageSnapshot(suiteDir, files))
	require.NoError(t, stageSnapshot(suiteDir, generatedText))
	build := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "./gen/evals/...")
	build.Dir = suiteDir
	build.Env = append(goEnv(), "GOPROXY=off", "GOCACHE="+testmodule.CompilerCache(t))
	output, err := build.CombinedOutput()
	require.NoError(t, err, "compile the staged suite's generated package:\n%s", output)

	t.Run("arbitrary local replacement", func(t *testing.T) {
		wrong := maps.Clone(files)
		wrong["go.mod"] = strings.Replace(wrong["go.mod"], "=> ..\n", "=> ../somewhere-else\n", 1)
		_, err := testEvaluator.EvaluateSuite(t.Context(), base, wrong)
		require.ErrorContains(t, err, "must replace example.com/design with the agreed system at ..")
	})

	t.Run("service implementation rejected", func(t *testing.T) {
		unstripped := base
		unstripped.Files = maps.Clone(base.Files)
		unstripped.Files["services/intake/service.go"] = "package intake\n"
		_, err := testEvaluator.EvaluateSuite(t.Context(), unstripped, files)
		require.ErrorContains(t, err, `file "services/intake/service.go" is outside the agreed contract closure`)
	})

	t.Run("business package unavailable to suite imports", func(t *testing.T) {
		wrong := maps.Clone(files)
		wrong["design/design.go"] = strings.Replace(wrong["design/design.go"], `import (`, `import (
	_ "example.com/design/services/intake"`, 1)
		_, err := testEvaluator.EvaluateSuite(t.Context(), base, wrong)
		require.ErrorContains(t, err, "target module is incomplete or unresolvable")
	})

	t.Run("checksum changed before DSL runs", func(t *testing.T) {
		stale := base
		stale.DesignDeps = maps.Clone(base.DesignDeps)
		stale.DesignDeps[harnessGoaModule] += "-different"
		wrong := maps.Clone(files)
		wrong["design/design.go"] += `
func init() { panic("suite design must not have run") }
`
		_, err := testEvaluator.EvaluateSuite(t.Context(), stale, wrong)
		require.ErrorContains(t, err, "suite resolves different design dependency "+harnessGoaModule)
		assert.NotContains(t, err.Error(), "suite design must not have run")
		_, err = testEvaluator.GenerateSuite(t.Context(), stale, wrong)
		require.ErrorContains(t, err, "suite resolves different design dependency "+harnessGoaModule)
		assert.NotContains(t, err.Error(), "suite design must not have run")
	})
}
