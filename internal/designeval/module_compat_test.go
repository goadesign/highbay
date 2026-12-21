// This file tests the Wave 1.5 pre-DSL module version matrix and
// goa.design/goa/v3/codegen/generator export probe (Plan §1.2).
package designeval

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/testmodule"
	"golang.org/x/mod/modfile"
)

// TestSystemModuleFloorsUseSelectedVersionsForDeclaredDependencies covers a
// runtime library that adds Goa-AI to the graph without a project requirement.
func TestSystemModuleFloorsUseSelectedVersionsForDeclaredDependencies(t *testing.T) {
	const olderGoaAI = "v0.90.0"
	evalMod, err := evaluatorGoMod()
	require.NoError(t, err)
	project := &modfile.File{}
	require.NoError(t, project.AddModuleStmt("example.com/library"))
	require.NoError(t, project.AddRequire(harnessGoaModule, preCompleteSourcesGoa))
	resolved := map[string]listedModule{
		harnessGoaModule:   {Path: harnessGoaModule, Version: minimumGoaVersion},
		harnessGoaAIModule: {Path: harnessGoaAIModule, Version: olderGoaAI},
	}
	blocks, err := systemModuleFloorBlocks(evalMod, project, resolved)
	require.NoError(t, err)
	assert.Empty(t, blocks)

	require.NoError(t, project.AddRequire(harnessGoaAIModule, olderGoaAI))
	blocks, err = systemModuleFloorBlocks(evalMod, project, resolved)
	require.NoError(t, err)
	assert.Equal(t, []ModuleFloorBlock{{
		Module: harnessGoaAIModule, ResolvedVersion: olderGoaAI,
		UpdateVersion: testmodule.HighbayVersion(t, harnessGoaAIModule),
	}}, blocks)
}

// TestEvaluateSystemEnforcesMinimumModuleMatrixBeforeRunningDSL verifies that
// EvaluateSystem accepts Highbay's pinned generator matrix and rejects an older
// goa.design/goa/v3 version during module loading before compiling or executing
// target init/DSL code, naming the exact GOWORK=off go get upgrade command.
func TestEvaluateSystemEnforcesMinimumModuleMatrixBeforeRunningDSL(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite covers it")
	}
	updateVersion := testmodule.HighbayVersion(t, harnessGoaModule)

	// 1. Current pinned matrix passes EvaluateSystem.
	validSnap := testmodule.Snapshot(t, "", minimalDesign)
	authored := map[string]string{"design/design.go": validSnap["design/design.go"]}
	manifests := map[string]string{"go.mod": validSnap["go.mod"], "go.sum": validSnap["go.sum"]}
	sysEval, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: authored, Manifests: manifests})
	require.NoError(t, err)
	assert.Contains(t, sysEval.Declarations, "Service:orders/Method:get_order")
	assert.NotEmpty(t, sysEval.DesignDeps)
	authored["design/design.go"] += "\nfunc init() { panic(\"dependency resolution ran the design\") }\n"
	deps, err := testEvaluator.ResolveSystemDesignDependencies(
		t.Context(), SystemSnapshot{Authored: authored, Manifests: manifests},
	)
	require.NoError(t, err)
	assert.Equal(t, sysEval.DesignDeps, deps)
	blocks, err := testEvaluator.InspectModuleFloors(t.Context(), manifests, nil)
	require.NoError(t, err)
	assert.Empty(t, blocks)

	// 2. Older goa/v3 version fails in phaseLoadModules BEFORE executing init().
	panicMarker := filepath.Join(t.TempDir(), "dsl-ran")
	oldSnap := testmodule.Snapshot(t, preCompleteSourcesGoa, `package design

import (
	"os"
	. "goa.design/goa/v3/dsl"
)

func init() {
	if err := os.WriteFile(`+"`"+panicMarker+"`"+`, []byte("executed"), 0o600); err != nil {
		panic(err)
	}
}

var _ = API("orders", func() {})
`)
	old := SystemSnapshot{
		Authored:  map[string]string{"design/design.go": oldSnap["design/design.go"]},
		Manifests: map[string]string{"go.mod": oldSnap["go.mod"], "go.sum": oldSnap["go.sum"]},
	}
	_, err = testEvaluator.EvaluateSystem(t.Context(), old)
	require.Error(t, err)
	assert.Contains(t, ModuleFloorBlocks(err), ModuleFloorBlock{
		Module: harnessGoaModule, ResolvedVersion: preCompleteSourcesGoa, UpdateVersion: updateVersion,
	})
	assert.True(t, FailedOnModule(err))
	assert.True(t, FailedLoadingDependencies(err))
	_, statErr := os.Stat(panicMarker)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "target init() must never execute when module matrix check fails")

	diag := GenerationDiagnostic(err)
	assert.Contains(t, diag, "GOWORK=off go get goa.design/goa/v3@"+updateVersion)
	assert.NotContains(t, diag, minimumGoaVersion)
	_, resolveErr := testEvaluator.ResolveSystemDesignDependencies(t.Context(), old)
	require.Error(t, resolveErr)
	assert.Equal(t, ModuleFloorBlocks(err), ModuleFloorBlocks(resolveErr))

	// The archive selected by a replace sets the effective floor even when
	// the declared require version already meets Highbay's minimum.
	replaced := testmodule.Tidy(t, map[string]string{
		"go.mod":           validSnap["go.mod"] + "\nreplace goa.design/goa/v3 => goa.design/goa/v3 " + preCompleteSourcesGoa + "\n",
		"design/design.go": minimalDesign,
	})
	blocks, err = testEvaluator.InspectModuleFloors(t.Context(), map[string]string{
		"go.mod": replaced["go.mod"], "go.sum": replaced["go.sum"],
	}, nil)
	require.NoError(t, err)
	assert.Equal(t, []ModuleFloorBlock{{
		Module: harnessGoaModule, ResolvedVersion: preCompleteSourcesGoa, UpdateVersion: updateVersion,
	}}, blocks)
}

// TestCheckSystemModuleCompatibilityProbesLocalReplacedGoaGenerator verifies
// that when goa.design/goa/v3 is replaced by a local directory (without a
// semver string), CheckSystemModuleCompatibility inspects the Go AST of
// goa.design/goa/v3/codegen/generator and fails fast if RegisterPluginLast or
// Plan is missing.
func TestCheckSystemModuleCompatibilityProbesLocalReplacedGoaGenerator(t *testing.T) {
	tc, err := resolveToolchainEnv(t.Context())
	require.NoError(t, err)
	harnessMod, err := evaluatorGoMod()
	require.NoError(t, err)

	root := t.TempDir()
	fakeGoaDir := filepath.Join(root, "fake-goa")
	genPkgDir := filepath.Join(fakeGoaDir, "codegen", "generator")
	require.NoError(t, os.MkdirAll(genPkgDir, 0o750))
	require.NoError(t, os.WriteFile(
		filepath.Join(fakeGoaDir, "go.mod"),
		[]byte("module goa.design/goa/v3\n\ngo 1.24\n"),
		0o600,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(genPkgDir, "generator.go"),
		[]byte("package generator\n\nfunc Generate(dir, cmd string, debug bool) ([]string, error) { return nil, nil }\n"),
		0o600,
	))

	probeDir := filepath.Join(root, "probe")
	logDir := filepath.Join(root, "logs")
	require.NoError(t, os.MkdirAll(probeDir, 0o750))
	require.NoError(t, os.MkdirAll(logDir, 0o750))
	require.NoError(t, os.WriteFile(
		filepath.Join(probeDir, "go.mod"),
		[]byte("module example.com/probe\n\ngo 1.24\n\nrequire goa.design/goa/v3 v3.99.0\n\nreplace goa.design/goa/v3 => ../fake-goa\n"),
		0o600,
	))

	gocmd := goCommand{bin: filepath.Join(tc.goroot, "bin", "go")}
	resolved, err := gocmd.listModules(t.Context(), probeDir, filepath.Join(logDir, "mods.log"), "-mod=readonly")
	require.NoError(t, err)

	err = CheckSystemModuleCompatibility(t.Context(), gocmd, probeDir, logDir, harnessMod, harnessMod, resolved)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "active replace v3.99.0 => ../fake-goa")
	assert.Contains(t, err.Error(), "upgrade the replaced goa.design/goa/v3 checkout/fork or drop the replace directive")
	assert.Contains(t, err.Error(), "Plan, RegisterPluginLast")
	assert.Empty(t, ModuleFloorBlocks(err), "a local replacement has no selected version")
	_, runCmd, hasRunCmd := strings.Cut(err.Error(), "; run: ")
	require.True(t, hasRunCmd)
	updateVersion := testmodule.HighbayVersion(t, harnessGoaModule)
	assert.Equal(t, "GOWORK=off go mod edit -dropreplace=goa.design/goa/v3 -dropreplace=goa.design/goa/v3@v3.99.0 && GOWORK=off go get goa.design/goa/v3@"+updateVersion, runCmd)
	syntaxOut, syntaxErr := exec.CommandContext(t.Context(), "bash", "-n", "-c", runCmd).CombinedOutput()
	require.NoError(t, syntaxErr, "run: suffix must be copyable shell syntax: %s", syntaxOut)

	// Option A: upgrading the replaced fork/directory to expose Plan and
	// RegisterPluginLast satisfies the AST probe while keeping the replace.
	require.NoError(t, os.WriteFile(
		filepath.Join(genPkgDir, "generator.go"),
		[]byte("package generator\n\ntype Plan struct{}\n\nfunc RegisterPluginLast(name, cmd string, fn any) {}\n"),
		0o600,
	))
	require.NoError(t, CheckSystemModuleCompatibility(t.Context(), gocmd, probeDir, logDir, harnessMod, harnessMod, resolved))

	// Option B: running the emitted go mod edit -dropreplace command removes the
	// active replace directive from go.mod.
	require.NoError(t, gocmd.run(
		t.Context(), probeDir, filepath.Join(logDir, "drop-replace.log"),
		"mod", "edit",
		"-dropreplace=goa.design/goa/v3",
		"-dropreplace=goa.design/goa/v3@v3.99.0",
	))
	editedGoMod, err := os.ReadFile(filepath.Join(probeDir, "go.mod"))
	require.NoError(t, err)
	assert.NotContains(t, string(editedGoMod), "fake-goa")
}

// TestTestModulesUseTheEvaluatorsMinimumGoaAI keeps the goa-ai release that
// the cache primer and test fixtures use for a design without goa-ai equal to
// the release the evaluator builds such a design with.
func TestTestModulesUseTheEvaluatorsMinimumGoaAI(t *testing.T) {
	assert.Equal(t, minimumGoaAIVersion, testmodule.MinimumGoaAIVersion)
}
