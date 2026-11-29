// This file tests the Wave 1.5 pre-DSL module version matrix and
// goa.design/goa/v3/codegen/generator export probe (Plan §1.2).
package designeval

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/testmodule"
)

// TestEvaluateSystemEnforcesMinimumModuleMatrixBeforeRunningDSL verifies that
// EvaluateSystem accepts Highbay's pinned generator matrix and rejects an older
// goa.design/goa/v3 version during module loading before compiling or executing
// target init/DSL code, naming the exact GOWORK=off go get upgrade command.
func TestEvaluateSystemEnforcesMinimumModuleMatrixBeforeRunningDSL(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite covers it")
	}

	evalMod, err := evaluatorGoMod()
	require.NoError(t, err)
	wantGoa, ok := requiredVersion(evalMod, harnessGoaModule)
	require.True(t, ok)

	// 1. Current pinned matrix passes EvaluateSystem.
	validSnap := testmodule.Snapshot(t, "", minimalDesign)
	authored := map[string]string{"design/design.go": validSnap["design/design.go"]}
	manifests := map[string]string{"go.mod": validSnap["go.mod"], "go.sum": validSnap["go.sum"]}
	sysEval, err := testEvaluator.EvaluateSystem(t.Context(), authored, manifests)
	require.NoError(t, err)
	assert.Contains(t, sysEval.Declarations, "Service:orders/Method:get_order")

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
	_, err = testEvaluator.EvaluateSystem(
		t.Context(),
		map[string]string{"design/design.go": oldSnap["design/design.go"]},
		map[string]string{"go.mod": oldSnap["go.mod"], "go.sum": oldSnap["go.sum"]},
	)
	require.Error(t, err)
	assert.True(t, FailedOnModule(err))
	assert.True(t, FailedLoadingDependencies(err))
	_, statErr := os.Stat(panicMarker)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "target init() must never execute when module matrix check fails")

	diag := GenerationDiagnostic(err)
	assert.Contains(t, diag, "GOWORK=off go get goa.design/goa/v3@"+wantGoa)
}

// TestCheckSystemModuleCompatibilityProbesLocalReplacedGoaGenerator verifies
// that when goa.design/goa/v3 is replaced by a local directory (without a
// semver string), CheckSystemModuleCompatibility inspects the Go AST of
// goa.design/goa/v3/codegen/generator and fails fast if RegisterPluginLast or
// Plan is missing.
func TestCheckSystemModuleCompatibilityProbesLocalReplacedGoaGenerator(t *testing.T) {
	tc, err := resolveToolchainEnv(t.Context())
	require.NoError(t, err)
	evalMod, err := evaluatorGoMod()
	require.NoError(t, err)
	wantGoa, ok := requiredVersion(evalMod, harnessGoaModule)
	require.True(t, ok)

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

	err = CheckSystemModuleCompatibility(t.Context(), gocmd, probeDir, logDir, evalMod, resolved)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Plan, RegisterPluginLast")
	assert.Contains(t, err.Error(), "GOWORK=off go get goa.design/goa/v3@"+wantGoa)

	// Adding RegisterPluginLast and Plan satisfies the AST probe.
	require.NoError(t, os.WriteFile(
		filepath.Join(genPkgDir, "generator.go"),
		[]byte("package generator\n\ntype Plan struct{}\n\nfunc RegisterPluginLast(name, cmd string, fn any) {}\n"),
		0o600,
	))
	require.NoError(t, CheckSystemModuleCompatibility(t.Context(), gocmd, probeDir, logDir, evalMod, resolved))
}
