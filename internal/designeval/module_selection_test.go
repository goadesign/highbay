// This file checks the target and harness module selections with a local Go proxy.
package designeval

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb/dirhash"
	modzip "golang.org/x/mod/zip"
)

// TestPrepareHarnessScopesBothModuleLists uses real Go resolution for each
// module. The unrelated requirement's manifest exists without version metadata.
func TestPrepareHarnessScopesBothModuleLists(t *testing.T) {
	const (
		targetPath = "fixture.test/target"
		contract   = "fixture.test/contract"
		fork       = "fixture.test/fork"
		diagram    = "fixture.test/diagram"
		unused     = "fixture.test/unused"
		version    = "v1.0.0"
		goaVersion = "v3.36.0"
	)
	for _, test := range []struct {
		name             string
		targetRequiresIt bool
		raisesCore       bool
	}{
		{name: "target", targetRequiresIt: true},
		{name: "harness"},
		{name: "refuse a higher harness version of an unimported declared core module", raisesCore: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			proxy := useSelectionProxy(t)

			var sums strings.Builder
			goaFiles := map[string]string{
				"goa.go": "package goa\n",
				"codegen/generator/generator.go": "package generator\n" +
					"func RegisterPluginLast() {}\ntype Plan struct{}\n",
			}
			writeSelectionModule(t, proxy, &sums, harnessGoaModule, goaVersion, "", true, goaFiles)
			var aiRequires string
			if !test.targetRequiresIt && !test.raisesCore {
				aiRequires = "require " + unused + " " + version + "\n"
			}
			if test.raisesCore {
				const raised = "v3.37.0"
				writeSelectionModule(t, proxy, &sums, harnessGoaModule, raised, "", true, goaFiles)
				aiRequires += "require " + harnessGoaModule + " " + raised + "\n"
			}
			writeSelectionModule(t, proxy, &sums, harnessGoaAIModule, minimumGoaAIVersion, aiRequires, true, map[string]string{
				"ai.go": "package ai\n",
			})
			writeSelectionModule(t, proxy, &sums, unused, version, "", false, nil)
			forkSum := writeSelectionModule(t, proxy, &sums, fork, version, "", true, map[string]string{
				"value.go": "package contract\n",
			})
			diagramSum := writeSelectionModule(t, proxy, &sums, diagram, version, "", true, map[string]string{
				"model.go": "package model\n",
			})
			manifest := fmt.Sprintf("module %s\n\ngo 1.24.0\n\nrequire (\n%s %s\n%s %s\n%s %s\n", targetPath,
				harnessGoaModule, goaVersion, contract, version, diagram, version)
			if test.targetRequiresIt {
				manifest += unused + " " + version + "\n"
			}
			manifest += ")\nreplace " + contract + " => " + fork + " " + version + "\n"
			buildDir, logDir := t.TempDir(), t.TempDir()
			require.NoError(t, stageSnapshot(filepath.Join(buildDir, "target"), map[string]string{
				"go.mod":           manifest,
				"go.sum":           sums.String(),
				"design/design.go": "package design\nimport _ \"" + contract + "\"\n",
				"diagram/model.go": "package diagram\nimport _ \"" + diagram + "\"\n",
			}))
			target, err := modfile.Parse("go.mod", []byte(manifest), nil)
			require.NoError(t, err)
			evalMod, err := evaluatorGoMod()
			require.NoError(t, err)
			input := harnessTarget{
				module: target, moduleDir: "target", designDir: "design",
				contractPatterns: []string{"./design/...", "./diagram/..."},
			}
			prepared, err := prepareHarnessModule(t.Context(), goCommand{bin: filepath.Join(runtime.GOROOT(), "bin", "go")},
				buildDir, logDir, input, evalMod, func(loaded designLoad) (map[string]string, error) {
					assert.True(t, loaded.modules[diagram])
					return map[string]string{"main.go": fmt.Sprintf("package main\nimport ( _ %q; _ %q; _ %q )\nfunc main() {}\n",
						targetPath+"/design", harnessGoaModule, harnessGoaAIModule)}, nil
				}, true)
			if test.raisesCore {
				require.ErrorContains(t, err, harnessGoaModule+": target selects "+goaVersion+", evaluator build selects v3.37.0")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, goaVersion, prepared.goa.Version, "the declared, unimported core stays at the target version")
			assert.Equal(t, map[string]string{contract: fork + "@" + version + "#" + forkSum, diagram: version + "#" + diagramSum},
				prepared.designDeps)
		})
	}
}

// TestPrepareHarnessScopesSuiteReplay keeps the parent-only authored package
// in the dependency comparison, even when the suite program never imports it.
func TestPrepareHarnessScopesSuiteReplay(t *testing.T) {
	const (
		parent        = "fixture.test/system"
		suite         = parent + "/eval"
		diagram       = "fixture.test/diagram"
		suiteOnly     = "fixture.test/suite-only"
		unused        = "fixture.test/unused"
		agreedVersion = "v1.0.0"
		newerVersion  = "v1.1.0"
		goaVersion    = "v3.36.0"
	)
	for _, test := range []struct {
		name        string
		changed     bool
		badSuiteSum bool
		plugin      bool
	}{
		{name: "parent-only checksum comes from the agreement"},
		{name: "suite selects a different version of the diagram dependency", changed: true},
		{name: "an authored suite checksum cannot be replaced", badSuiteSum: true},
		{name: "the Model plugin builds a diagram whose dependency eval does not list", plugin: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			proxy := useSelectionProxy(t)
			var suiteSums, parentSums strings.Builder
			writeSelectionModule(t, proxy, &suiteSums, harnessGoaModule, goaVersion, "", true, map[string]string{
				"goa.go": "package goa\n",
				"codegen/generator/generator.go": "package generator\n" +
					"func RegisterPluginLast() {}\ntype Plan struct{}\n",
			})
			writeSelectionModule(t, proxy, &suiteSums, harnessGoaAIModule, minimumGoaAIVersion, "", true,
				map[string]string{"ai.go": "package ai\n"})
			writeSelectionModule(t, proxy, &suiteSums, unused, agreedVersion, "", false, nil)
			suiteSum := writeSelectionModule(t, proxy, &suiteSums, suiteOnly, agreedVersion, "", true,
				map[string]string{"suite.go": "package suiteonly\n"})
			diagramFiles := map[string]string{"view.go": "package diagram\n"}
			diagramSum := writeSelectionModule(t, proxy, &parentSums, diagram, agreedVersion, "", true, diagramFiles)
			design, extraRequire := "package design\nimport _ \""+suiteOnly+"\"\n", ""
			if test.plugin {
				pluginModule, version := path.Dir(harnessModelPlugin), "v3.0.0"
				writeSelectionModule(t, proxy, &suiteSums, pluginModule, version, "", true,
					map[string]string{"model/plugin.go": "package model\n"})
				design += "import _ \"" + harnessModelPlugin + "\"\n"
				extraRequire = pluginModule + " " + version
			}
			version, sums := agreedVersion, suiteSums.String()
			if test.changed {
				version = newerVersion
				writeSelectionModule(t, proxy, &suiteSums, diagram, version, "", true, diagramFiles)
				sums = suiteSums.String()
			}
			if test.badSuiteSum {
				// The suite consumed this checksum before reading parent sums.
				fmt.Fprintf(&parentSums, "%s %s %s\n", suiteOnly, agreedVersion, suiteSum)
				sums = strings.Replace(sums, suiteOnly+" "+agreedVersion+" "+suiteSum,
					suiteOnly+" "+agreedVersion+" "+diagramSum, 1)
			}
			buildDir, logDir := t.TempDir(), t.TempDir()
			base := fmt.Sprintf("module %s\n\ngo 1.24.0\n\nrequire %s %s\n", parent, diagram, agreedVersion)
			require.NoError(t, stageSnapshot(filepath.Join(buildDir, "target"), map[string]string{
				"go.mod":           base,
				"go.sum":           parentSums.String(),
				"design/design.go": "package design\n",
				"diagram/model.go": "package diagram\nimport _ \"" + diagram + "\"\n",
			}))
			if !test.plugin {
				extraRequire = diagram + " " + version
			}
			manifest := fmt.Sprintf("module %s\n\ngo 1.24.0\n\nrequire (\n%s v0.0.0\n%s\n%s %s\n%s %s\n%s %s\n%s %s\n)\nreplace %s => ..\n",
				suite, parent, extraRequire, suiteOnly, agreedVersion, unused, agreedVersion,
				harnessGoaModule, goaVersion, harnessGoaAIModule, minimumGoaAIVersion, parent)
			moduleDir := filepath.Join("target", "eval")
			require.NoError(t, stageSnapshot(filepath.Join(buildDir, moduleDir), map[string]string{
				"go.mod":           manifest,
				"go.sum":           sums,
				"design/design.go": design,
			}))
			target, err := modfile.Parse("go.mod", []byte(manifest), nil)
			require.NoError(t, err)
			evalMod, err := evaluatorGoMod()
			require.NoError(t, err)
			agreed := map[string]string{diagram: agreedVersion + "#" + diagramSum}
			input := harnessTarget{
				module: target, moduleDir: moduleDir, designDir: "design",
				suiteParent: parent, suiteParentEntry: "design", agreedDeps: agreed,
				contractPatterns: []string{parent + "/design/...", parent + "/diagram/..."},
			}
			gocmd := goCommand{bin: filepath.Join(runtime.GOROOT(), "bin", "go")}
			prepared, err := prepareHarnessModule(t.Context(), gocmd,
				buildDir, logDir, input, evalMod, func(designLoad) (map[string]string, error) {
					return map[string]string{"main.go": fmt.Sprintf("package main\nimport ( _ %q; _ %q; _ %q )\nfunc main() {}\n",
						suite+"/design", harnessGoaModule, harnessGoaAIModule)}, nil
				}, true)
			switch {
			case test.changed:
				require.ErrorContains(t, err, "suite resolves different design dependency "+diagram)
				assert.Contains(t, GenerationDiagnosticSummary(err), fmt.Sprintf(
					"%s (project %s, test module %s).", diagram, agreedVersion, newerVersion))
				assert.Contains(t, SuiteDependencyVersions(err), fmt.Sprintf(
					"%s (project %s, test module %s).", diagram, agreedVersion, newerVersion))
				assert.Equal(t, []string{diagram + "@" + newerVersion}, SuiteDependencyUpdates(err))
			case test.badSuiteSum:
				require.ErrorContains(t, err, "checksum mismatch")
			default:
				require.NoError(t, err)
				assert.Equal(t, agreed, prepared.designDeps)
				if !test.plugin {
					return
				}
				// The plugin builds a program like this one inside eval.
				require.NoError(t, stageSnapshot(filepath.Join(buildDir, moduleDir, "mdl"), map[string]string{
					"main.go": "package main\nimport _ \"" + parent + "/diagram\"\nfunc main() {}\n",
				}))
				buildLog := filepath.Join(logDir, "diagram.log")
				err := gocmd.run(t.Context(), filepath.Join(buildDir, moduleDir, "mdl"), buildLog, "build", "-o", os.DevNull)
				require.NoError(t, err, tail(buildLog))
			}
		})
	}
}

// useSelectionProxy gives each fixture its own cache and a file-only module
// source, so an artifact omitted from the fixture is genuinely unavailable.
func useSelectionProxy(t *testing.T) string {
	t.Helper()
	proxy, cache := t.TempDir(), t.TempDir()
	t.Setenv("GOPROXY", (&url.URL{Scheme: "file", Path: filepath.ToSlash(proxy)}).String())
	t.Setenv("GONOPROXY", "none")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOMODCACHE", cache)
	// Go extracts archives into read-only directories. Let TempDir
	// remove this test's cache after the Go commands have exited.
	t.Cleanup(func() {
		err := filepath.WalkDir(cache, func(path string, entry os.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				return os.Chmod(path, 0o700)
			}
			return err
		})
		assert.NoError(t, err)
	})
	return proxy
}

// writeSelectionModule publishes a fixture manifest and, when present, its Go
// archive. The checksum lines let the read-only target validate each artifact.
func writeSelectionModule(
	t *testing.T, proxy string, sums *strings.Builder, modulePath, version, requires string, info bool,
	files map[string]string,
) string {
	t.Helper()
	dir := filepath.Join(proxy, filepath.FromSlash(modulePath), "@v")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	manifest := "module " + modulePath + "\n\ngo 1.24.0\n\n" + requires
	require.NoError(t, os.WriteFile(filepath.Join(dir, version+".mod"), []byte(manifest), 0o600))
	checksum, err := dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(manifest)), nil
	})
	require.NoError(t, err)
	fmt.Fprintf(sums, "%s %s/go.mod %s\n", modulePath, version, checksum)
	if info {
		versionInfo := fmt.Sprintf(`{"Version":%q,"Time":"2025-01-01T00:00:00Z"}`, version)
		require.NoError(t, os.WriteFile(filepath.Join(dir, version+".info"), []byte(versionInfo), 0o600))
	}
	if len(files) == 0 {
		return ""
	}
	archiveSource := t.TempDir()
	require.NoError(t, stageSnapshot(archiveSource, files))
	require.NoError(t, os.WriteFile(filepath.Join(archiveSource, "go.mod"), []byte(manifest), 0o600))
	archive, err := os.Create(filepath.Join(dir, version+".zip"))
	require.NoError(t, err)
	zipErr := modzip.CreateFromDir(archive, module.Version{Path: modulePath, Version: version}, archiveSource)
	require.NoError(t, errors.Join(zipErr, archive.Close()))
	checksum, err = dirhash.HashZip(archive.Name(), dirhash.Hash1)
	require.NoError(t, err)
	fmt.Fprintf(sums, "%s %s %s\n", modulePath, version, checksum)
	return checksum
}
