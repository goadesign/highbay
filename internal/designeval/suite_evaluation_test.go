// These tests run the compiler with an eval module next to the frozen system
// contract, exercising the Go module graph before target code can run.
package designeval

import (
	"cmp"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goadesign/highbay/internal/gomod"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"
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
	const entryDir = "api/public"
	const entry = entryDir + "/contract.go"
	source := strings.Replace(grpcTestDesign(), "package design\n", "package public\n\nimport _ \"embed\"\n", 1)
	source += `
//go:embed policy.txt
var policy string

func init() {
	if policy != "Approved policy\n" {
		panic("wrong embedded API policy")
	}
}
`
	root := map[string]string{
		entry: source,
		"diagram/view.go": `package diagram
import (
	_ "embed"
	_ "github.com/kr/text"
)

//go:embed templates/*.md
var DiagramTemplate string

func init() {
	if DiagramTemplate != "Shared diagram\n" {
		panic("wrong embedded diagram input")
	}
}
`,
		"services/extra/design/design.go": `package design
import _ "github.com/davecgh/go-spew/spew"
`,
	}
	maps.Copy(root, testmodule.FixtureManifests(t, "testdata/suite-parent"))
	const diagramDependency = "github.com/kr/text"
	const serviceDependency = "github.com/davecgh/go-spew"
	const platformDependency = "example.com/design/platform"
	root["go.mod"] += "\nrequire " + platformDependency + " v0.0.0\nreplace " + platformDependency + " => ./platform\n"
	root["diagram/view.go"] = strings.Replace(root["diagram/view.go"],
		"\n\t_ \"github.com/kr/text\"", "\n\t_ \"github.com/kr/text\"\n\t_ \""+platformDependency+"/contract\"\n\t_ \"example.com/design/internal/limits\"", 1)
	local := t.TempDir()
	require.NoError(t, stageSnapshot(local, map[string]string{
		entryDir + "/policy.txt":      "Approved policy\n",
		"diagram/templates/shared.md": "Shared diagram\n",
		"internal/limits/limits.go": `package limits
import _ "embed"

//go:embed defaults.yaml
var defaults string

func Read() string { return defaults }
`,
		"internal/limits/defaults.yaml": "cases: 12\n",
		"platform/go.mod":               "module " + platformDependency + "\n\ngo 1.24\n",
		"platform/contract/contract.go": `package contract
import _ "embed"
//go:embed config.yaml
var Configuration string

func init() {
	if Configuration != "enabled: true\n" {
		panic("wrong embedded configuration")
	}
}
`,
		"platform/contract/optional_cgo.go": `//go:build cgo

package contract
import "C"

var _ = C.this_symbol_does_not_exist
`,
		"platform/contract/config.yaml": "enabled: true\n",
		"independent/go.mod":            "module example.com/independent\n",
	}))
	localRoot, err := os.OpenRoot(local)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, localRoot.Close()) })
	base := ContractFilesClosure{
		Files: map[string]string{
			entry:                             root[entry],
			"diagram/view.go":                 root["diagram/view.go"],
			"services/extra/design/design.go": root["services/extra/design/design.go"],
		},
		Manifests: map[string]string{"go.mod": root["go.mod"], "go.sum": root["go.sum"]},
		Source:    SourceFromRoot(localRoot),
		EntryDir:  entryDir,
	}
	system, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{
		Authored: base.Files, Manifests: base.Manifests, Source: base.Source, EntryDir: entryDir,
	})
	require.NoError(t, err)
	base.DesignDeps = system.DesignDeps
	require.Contains(t, base.DesignDeps, harnessGoaModule)
	require.Contains(t, base.DesignDeps, diagramDependency)
	require.Contains(t, base.DesignDeps, serviceDependency)
	require.Contains(t, base.DesignDeps, platformDependency)
	require.NotEmpty(t, base.DesignDeps["./internal/limits"])
	assert.True(t, strings.HasPrefix(base.DesignDeps[platformDependency], "local:"+platformDependency+"@v0.0.0#"))
	assert.NotContains(t, base.DesignDeps, harnessGoaAIModule,
		"the suite and compiler may load Goa-AI even when the authored design does not")

	suiteDir, files := stageSuiteFixture(t, base)
	storyTable, _, err := StoryTests(os.DirFS(suiteDir), []StorySummary{{
		Name: "Responder review",
		Flows: []StoryFlow{{
			Key: "inspect-case", Title: "Inspect case", Complete: true,
			ExampleIDs: []string{"sev_1", "sev_2"},
		}},
	}})
	require.NoError(t, err)
	files[StoryTestsPath] = string(storyTable)
	require.NoError(t, stageSnapshot(suiteDir, map[string]string{StoryTestsPath: string(storyTable)}))
	result, err := testEvaluator.EvaluateSuite(t.Context(), base, files)
	require.NoError(t, err)
	assert.Equal(t, "incident_checks", result.SuiteID)
	assert.Equal(t, base.DesignDeps, result.DesignDeps)
	assert.Equal(t, []SuiteScenario{
		{ID: "intake_accepts_alert"},
		{ID: "mitigation_requires_confirmation", Holdout: true},
		{ID: "inspect_case", FlowKey: "inspect-case", CoveredExampleIDs: []string{"sev_1", "sev_2"}},
	}, result.Scenarios)

	generated, err := testEvaluator.GenerateSuite(t.Context(), base, files)
	require.NoError(t, err)
	assert.Contains(t, generated, "gen/evals/incident_checks/suite.go")
	generatedText := make(map[string]string, len(generated))
	for name := range generated {
		assert.True(t, strings.HasPrefix(name, "gen/evals/"), "unexpected suite output %s", name)
		generatedText[name] = string(generated[name])
	}
	require.NoError(t, stageSnapshot(suiteDir, generatedText))
	build := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "./gen/evals/...")
	build.Dir = suiteDir
	build.Env = append(GoEnv(), "GOPROXY=off", "GOCACHE="+testmodule.CompilerCache(t))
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

	t.Run("agreed repository package asset changes", func(t *testing.T) {
		config := filepath.Join(local, "internal/limits/defaults.yaml")
		require.NoError(t, os.WriteFile(config, []byte("cases: 13\n"), 0o600))
		t.Cleanup(func() {
			assert.NoError(t, os.WriteFile(config, []byte("cases: 12\n"), 0o600))
		})
		_, err := testEvaluator.EvaluateSuite(t.Context(), base, files)
		require.ErrorContains(t, err, "suite resolves different design dependency ./internal/limits")
	})

	t.Run("additional design dependency", func(t *testing.T) {
		stale := base
		stale.DesignDeps = maps.Clone(base.DesignDeps)
		delete(stale.DesignDeps, serviceDependency)
		_, err := testEvaluator.EvaluateSuite(t.Context(), stale, files)
		require.ErrorContains(t, err, "suite loads additional design dependency "+serviceDependency)
	})
}

// stageSuiteFixture prepares the eval fixture beside its actual agreed parent.
// Callers can compile generated files in the returned eval module directory.
func stageSuiteFixture(t *testing.T, base ContractFilesClosure) (string, map[string]string) {
	t.Helper()
	entryDir := cmp.Or(base.EntryDir, repoclass.StandardDesignDir)
	source := strings.Replace(suiteTestDesign, "example.com/design/design", path.Join("example.com/design", entryDir), 1)
	files := testmodule.Snapshot(t, "", source)
	files["go.mod"] = strings.Replace(files["go.mod"], "module example.com/design\n", "module example.com/design/eval\n", 1) +
		"\nrequire example.com/design v0.0.0\nreplace example.com/design => ..\n"
	parent, err := parseSnapshotModule(base.Manifests, nil)
	require.NoError(t, err)
	manifest, err := modfile.Parse("go.mod", []byte(files["go.mod"]), nil)
	require.NoError(t, err)
	for _, replacement := range parent.Replace {
		if dir, inside := gomod.LocalReplacementDir(replacement.New.Path); replacement.New.Version == "" && inside {
			require.NoError(t, manifest.AddReplace(replacement.Old.Path, replacement.Old.Version, "../"+dir, ""))
		}
	}
	formatted, err := manifest.Format()
	require.NoError(t, err)
	files["go.mod"] = string(formatted)
	staged := t.TempDir()
	suiteDir := filepath.Join(staged, "eval")
	require.NoError(t, stageSnapshot(staged, base.Files))
	require.NoError(t, stageSnapshot(staged, base.Manifests))
	require.NoError(t, StageContractPackageInputs(t.Context(), staged, base.Files, base.Manifests, base.Source, entryDir))
	require.NoError(t, stageSnapshot(suiteDir, files))
	env := append(GoEnv(), "GOPROXY=off", "GOCACHE="+testmodule.CompilerCache(t))
	resolveGeneratedFixturePackages(t, suiteDir, env, "./design")
	for _, name := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join(suiteDir, name))
		require.NoError(t, err)
		files[name] = string(data)
	}
	return suiteDir, files
}

// TestValidateSuiteGoModule checks the suite's module identity and file scope
// before the compiler stages any content.
func TestValidateSuiteGoModule(t *testing.T) {
	t.Parallel()

	const parent = "example.com/system"
	parentMod, parseErr := parseSnapshotModule(map[string]string{"go.mod": "module " + parent + "\n", "go.sum": ""}, nil)
	require.NoError(t, parseErr)
	const replacement = "replace " + parent + " => ..\n"
	for _, tc := range []struct {
		name        string
		module      string
		replace     string
		invalidFile string
		message     string
	}{
		{"same module", parent, replacement, "", "suite go.mod must declare module " + parent + "/eval"},
		{"design prefix", parent + "/design", replacement, "", "suite go.mod must declare module " + parent + "/eval"},
		{"no parent replacement", parent + "/eval", "", "", "must declare replace " + parent + " => .."},
		{"parent escapes module", parent + "/eval", replacement, "../escape.go", "leaves the module"},
		{"nested module", parent + "/eval", replacement, "sub/go.mod", "is a nested module file"},
		{"go workspace", parent + "/eval", replacement, "go.work", "is not a .go, go.mod or go.sum file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{
				"go.mod":           "module " + tc.module + "\n\ngo 1.24\n\n" + tc.replace,
				"go.sum":           "",
				"design/design.go": "package design\n",
			}
			if tc.invalidFile != "" {
				files[tc.invalidFile] = "unused"
			}
			_, err := validateModuleSnapshot(files, parentMod, repoclass.StandardDesignDir)
			require.ErrorContains(t, err, tc.message)
		})
	}
}

// TestValidateSuiteClosureRequiresAgreedInputs checks that a suite cannot
// start from an unbound dependency graph or a closure with no entry package.
func TestValidateSuiteClosureRequiresAgreedInputs(t *testing.T) {
	t.Parallel()

	base := ContractFilesClosure{
		Manifests: map[string]string{"go.mod": "module example.com/system\n\ngo 1.24\n", "go.sum": ""},
		Files:     map[string]string{"diagram/model.go": "package diagram\n"},
	}
	_, err := validateSuiteClosure(base)
	require.ErrorContains(t, err, "no resolved design dependency inventory")
	base.DesignDeps = map[string]string{}
	_, err = validateSuiteClosure(base)
	require.ErrorContains(t, err, "no design/*.go file")
}

// TestReadSuiteResultRefusesSymlink checks that a complete suite reply
// still has to be a regular file owned by the compiler output directory.
func TestReadSuiteResultRefusesSymlink(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "other.json"), []byte(`{"suite_id":"incidents"}`), 0o600))
	require.NoError(t, os.Symlink("other.json", filepath.Join(dir, "suite.json")))
	var result SuiteEvaluation
	assert.ErrorIs(t, readSuiteResult(dir, &result), ErrNotRegularFile)
}
