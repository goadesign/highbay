// This file tests the Wave 1.5 pre-DSL module version matrix and
// goa.design/goa/v3/codegen/generator export probe (Plan §1.2).
package designeval

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/testmodule"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/sumdb/dirhash"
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
	delete(resolved, harnessGoaAIModule)
	resolved[harnessGoaAIModule+"/child"] = listedModule{Path: harnessGoaAIModule + "/child", Version: olderGoaAI}
	_, err = systemModuleFloorBlocks(evalMod, project, resolved)
	assert.ErrorContains(t, err, "declared dependency "+harnessGoaAIModule+" has no resolved module")
}

// TestInspectModuleFloorsScopesMetadata uses a file-only Go proxy. Go still
// selects the entire graph and checks its manifests and sums before Highbay
// compares the versions of the declared floor modules.
func TestInspectModuleFloorsScopesMetadata(t *testing.T) {
	const (
		olderGoa     = "v3.35.0"
		newerGoa     = "v3.36.0"
		support      = "example.test/support"
		forcesRaise  = "example.test/forces-raise"
		missing      = "example.test/missing"
		fixtureV1    = "v1.0.0"
		olderRequire = harnessGoaModule + " " + olderGoa
		newerRequire = harnessGoaModule + " " + newerGoa
	)
	proxy := t.TempDir()
	t.Setenv("GOPROXY", (&url.URL{Scheme: "file", Path: filepath.ToSlash(proxy)}).String())
	t.Setenv("GONOPROXY", "none")
	t.Setenv("GOSUMDB", "off")

	var sums strings.Builder
	for _, fixture := range []struct {
		path, version, requires string
		info                    bool
	}{
		{path: harnessGoaModule, version: olderGoa, info: true},
		{path: harnessGoaModule, version: newerGoa, info: true},
		{path: support, version: fixtureV1},
		{path: forcesRaise, version: fixtureV1, requires: newerRequire, info: true},
		{path: missing, version: fixtureV1, info: true},
	} {
		dir := filepath.Join(proxy, filepath.FromSlash(fixture.path), "@v")
		require.NoError(t, os.MkdirAll(dir, 0o700))
		manifest := "module " + fixture.path + "\n\ngo 1.24.0\n"
		if fixture.requires != "" {
			manifest += "\nrequire " + fixture.requires + "\n"
		}
		if fixture.path != missing {
			require.NoError(t, os.WriteFile(filepath.Join(dir, fixture.version+".mod"), []byte(manifest), 0o600))
		}
		checksum, err := dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(manifest)), nil
		})
		require.NoError(t, err)
		fmt.Fprintf(&sums, "%s %s/go.mod %s\n", fixture.path, fixture.version, checksum)
		if fixture.info {
			info := fmt.Sprintf(`{"Version":%q,"Time":"2024-01-01T00:00:00Z"}`, fixture.version)
			require.NoError(t, os.WriteFile(filepath.Join(dir, fixture.version+".info"), []byte(info), 0o600))
		}
	}
	local := filepath.Join(proxy, "local-goa")
	require.NoError(t, os.MkdirAll(local, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(local, "go.mod"),
		[]byte("module "+harnessGoaModule+"\n\ngo 1.24.0\n"), 0o600))
	root, err := os.OpenRoot(proxy)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	source := SourceFromRoot(root)

	for _, tc := range []struct {
		name      string
		requires  []string
		replace   string
		omitSums  bool
		wantError string
		wantFloor string
	}{
		{
			name:      "an unrelated module needs no information lookup",
			requires:  []string{olderRequire, support + " " + fixtureV1},
			wantFloor: olderGoa,
		},
		{
			name:      "a required manifest outside the floor still blocks",
			requires:  []string{olderRequire, missing + " " + fixtureV1},
			wantError: fixtureV1 + ".mod",
		},
		{
			name:      "readonly selection refuses a required sum that was not committed",
			requires:  []string{olderRequire, support + " " + fixtureV1},
			omitSums:  true,
			wantError: "go.sum",
		},
		{
			name:      "a dependency can raise a declared version and require readonly reconciliation",
			requires:  []string{olderRequire, forcesRaise + " " + fixtureV1},
			wantError: "updates to go.mod needed",
		},
		{
			name:     "the reconciled graph selects the raised version",
			requires: []string{newerRequire, forcesRaise + " " + fixtureV1, support + " " + fixtureV1},
		},
		{
			name:      "the selected versioned replacement determines the floor",
			requires:  []string{newerRequire, support + " " + fixtureV1},
			replace:   harnessGoaModule + " => " + olderRequire,
			wantFloor: olderGoa,
		},
		{
			name:     "a local replacement has no floor version",
			requires: []string{olderRequire, support + " " + fixtureV1},
			replace:  harnessGoaModule + " => ./local-goa",
		},
		{
			name:     "without declared floors unrelated version metadata is unnecessary",
			requires: []string{support + " " + fixtureV1},
		},
		{
			name:      "without declared floors a missing required manifest still blocks",
			requires:  []string{missing + " " + fixtureV1},
			wantError: fixtureV1 + ".mod",
		},
		{
			name:      "without declared floors the readonly graph still requires sums",
			requires:  []string{support + " " + fixtureV1},
			omitSums:  true,
			wantError: "go.sum",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOMODCACHE", t.TempDir())
			sum := sums.String()
			if tc.omitSums {
				sum = ""
			}
			manifest := "module example.test/root\n\ngo 1.24.0\n\nrequire (\n" + strings.Join(tc.requires, "\n") + "\n)\n"
			if tc.replace != "" {
				manifest += "\nreplace " + tc.replace + "\n"
			}
			manifests := map[string]string{"go.mod": manifest, "go.sum": sum}
			blocks, err := testEvaluator.InspectModuleFloors(t.Context(), manifests, source)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				assert.Empty(t, blocks)
				return
			}
			require.NoError(t, err)
			if tc.wantFloor == "" {
				assert.Empty(t, blocks)
				return
			}
			require.Len(t, blocks, 1)
			assert.Equal(t, harnessGoaModule, blocks[0].Module)
			assert.Equal(t, tc.wantFloor, blocks[0].ResolvedVersion)
		})
	}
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
	replaced := withGoaReplace(t, updateVersion, preCompleteSourcesGoa)
	blocks, err = testEvaluator.InspectModuleFloors(t.Context(), map[string]string{
		"go.mod": replaced["go.mod"], "go.sum": replaced["go.sum"],
	}, nil)
	require.NoError(t, err)
	assert.Equal(t, []ModuleFloorBlock{{
		Module: harnessGoaModule, ResolvedVersion: preCompleteSourcesGoa, UpdateVersion: updateVersion,
	}}, blocks)
}

// TestEvaluateSystemRejectsStoryWithoutToolDeclarations verifies that the
// evaluator asks the project to upgrade Story before building its harness.
func TestEvaluateSystemRejectsStoryWithoutToolDeclarations(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite covers it")
	}
	const older = "v0.0.0-20261206235228-f92b7124876d"
	current := testmodule.HighbayVersion(t, harnessStoryModule)
	manifests := testmodule.FixtureManifests(t, "testdata/incidents_v2")
	manifests = testmodule.Replace(t, manifests, "go.mod", harnessStoryModule+" "+current, harnessStoryModule+" "+older)
	manifests["go.sum"] += harnessStoryModule + " " + older + " h1:kqg2c9oPICm4ysFs69oj3u0ipRycBtHtmREaZNgbw68=\n" +
		harnessStoryModule + " " + older + "/go.mod h1:Ijn8jDMbkUcZ9c6laGxwA1lWJvR/L0TZZHTtqO7t2qs=\n"
	_, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{
		Authored:  map[string]string{"design/design.go": minimalDesign},
		Manifests: manifests,
	})
	require.Error(t, err)
	assert.True(t, FailedLoadingDependencies(err), "the incompatibility must be reported before compiling the harness")
	assert.Contains(t, ModuleFloorBlocks(err), ModuleFloorBlock{
		Module: harnessStoryModule, ResolvedVersion: older, UpdateVersion: current,
	})
	assert.Contains(t, GenerationDiagnostic(err), "GOWORK=off go get "+harnessStoryModule+"@"+current)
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
	manifest := []byte("module example.com/probe\n\ngo 1.24\n\nrequire goa.design/goa/v3 v3.99.0\n\nreplace goa.design/goa/v3 => ../fake-goa\n")
	require.NoError(t, os.WriteFile(filepath.Join(probeDir, "go.mod"), manifest, 0o600))
	harnessMod, err := modfile.Parse("go.mod", manifest, nil)
	require.NoError(t, err)

	gocmd := goCommand{bin: filepath.Join(tc.goroot, "bin", "go")}
	resolved, err := gocmd.listModules(t.Context(), probeDir, filepath.Join(logDir, "mods.log"), "all")
	require.NoError(t, err)

	err = CheckSystemModuleCompatibility(t.Context(), gocmd, probeDir, logDir, evalMod, harnessMod, resolved)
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
	require.NoError(t, CheckSystemModuleCompatibility(t.Context(), gocmd, probeDir, logDir, evalMod, harnessMod, resolved))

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
