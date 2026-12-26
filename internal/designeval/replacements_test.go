// This file checks what the evaluator streams from an in-module replacement.
package designeval

import (
	"archive/zip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStageLocalReplacementsSelectsBoundPackages exercises imports while the
// source tree also contains ignored tools, runtime code, and another module.
func TestStageLocalReplacementsSelectsBoundPackages(t *testing.T) {
	t.Parallel()
	const (
		rootModule     = "example.com/store"
		replacement    = rootModule + "/platform"
		replacementDir = "design/platform"
		protocol       = replacement + "/protocol"
		protocolDir    = replacementDir + "/protocol"
	)
	files := map[string]string{
		"go.mod": "module " + rootModule + "\n\nrequire " + replacement + " v0.0.0\nreplace " + replacement + " => ./" + replacementDir + "\n" +
			"require " + protocol + " v0.0.0\nreplace " + protocol + " => ./" + protocolDir + "\n",
		"go.sum":           "",
		"design/design.go": "package design\nimport _ " + strconv.Quote(replacement+"/contract") + "\nimport _ " + strconv.Quote(protocol) + "\n",
		"services/orders/clients/warehouse/client.go": "package warehouse\nimport _ " + strconv.Quote(replacement+"/runtime") + "\n",
	}
	sourceDir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		abs := filepath.Join(sourceDir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o700))
		require.NoError(t, os.WriteFile(abs, []byte(content), 0o600))
	}
	write(replacementDir+"/go.mod", "module "+replacement+"\n")
	write(protocolDir+"/go.mod", "module "+protocol+"\n")
	write(protocolDir+"/protocol.go", "package protocol\n")
	write(replacementDir+"/contract/contract.go", `package contract
import "embed"
//go:embed config.yaml templates/*.sql all:assets
var data embed.FS
`)
	write(replacementDir+"/contract/config.yaml", "enabled: true\n")
	write(replacementDir+"/contract/templates/query.sql", "SELECT 1\n")
	write(replacementDir+"/contract/templates/ignored.txt", "ignored\n")
	write(replacementDir+"/contract/assets/.hidden", "included by all:\n")
	write(replacementDir+"/contract/assets/child/go.mod", "module example.com/embedded-child\n")
	write(replacementDir+"/contract/assets/child/file.txt", "unrelated module\n")
	write(replacementDir+"/contract/portable_plan9.go", "package plancontract\nimport _ "+strconv.Quote(replacement+"/portable")+"\n")
	write(replacementDir+"/contract/generate.go", "//go:build ignore\n\npackage main\nimport _ "+strconv.Quote(replacement+"/unrelated")+"\n")
	write(replacementDir+"/portable/portable.go", "package portable\n")
	write(replacementDir+"/runtime/runtime.go", "package runtime\n")
	write(replacementDir+"/unrelated/unrelated.go", "package unrelated\n")
	write("independent/go.mod", "module example.com/independent\n")
	write("independent/program.go", "package independent\n")
	large := "package contract\nconst Generated = " + strconv.Quote(strings.Repeat("x", 3<<19)) + "\n"
	write(replacementDir+"/contract/large_gen.go", large)

	mod, err := validateSnapshot(files)
	require.NoError(t, err)
	root, err := os.OpenRoot(sourceDir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	stage := func() (string, *projectPackageStage) {
		t.Helper()
		dest := t.TempDir()
		selected, err := stagePackageInputs(t.Context(), dest, mod, SourceFromRoot(root), files, []string{"./design/..."})
		require.NoError(t, err)
		return dest, selected
	}

	dest, selected := stage()
	digest := selected.replacementDigests()[filepath.Join(dest, replacementDir)]
	protocolDigest := selected.replacementDigests()[filepath.Join(dest, protocolDir)]
	require.NotEmpty(t, digest)
	require.NotEmpty(t, protocolDigest)
	stagedLarge, err := os.ReadFile(filepath.Join(dest, replacementDir, "contract/large_gen.go"))
	require.NoError(t, err)
	assert.Equal(t, large, string(stagedLarge))
	assert.FileExists(t, filepath.Join(dest, replacementDir, "portable/portable.go"))
	assert.FileExists(t, filepath.Join(dest, replacementDir, "contract/config.yaml"))
	assert.FileExists(t, filepath.Join(dest, replacementDir, "contract/templates/query.sql"))
	assert.FileExists(t, filepath.Join(dest, replacementDir, "contract/assets/.hidden"))
	assert.NoFileExists(t, filepath.Join(dest, replacementDir, "contract/templates/ignored.txt"))
	assert.NoDirExists(t, filepath.Join(dest, replacementDir, "contract/assets/child"))
	assert.NoFileExists(t, filepath.Join(dest, replacementDir, "contract/generate.go"))
	assert.NoDirExists(t, filepath.Join(dest, replacementDir, "unrelated"))
	assert.NoDirExists(t, filepath.Join(dest, replacementDir, "runtime"))
	assert.NoDirExists(t, filepath.Join(dest, "independent"))

	err = selected.selectPackages(t.Context(), files, []string{"./services/orders/clients/warehouse"})
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(dest, replacementDir, "runtime/runtime.go"))

	write(replacementDir+"/unrelated/unrelated.go", "package unrelated\nconst Added = true\n")
	write(protocolDir+"/protocol.go", "package protocol\nconst Changed = true\n")
	dest, selected = stage()
	assert.Equal(t, digest, selected.replacementDigests()[filepath.Join(dest, replacementDir)])
	assert.NotEqual(t, protocolDigest, selected.replacementDigests()[filepath.Join(dest, protocolDir)])
	write(replacementDir+"/contract/config.yaml", "enabled: false\n")
	dest, selected = stage()
	assert.NotEqual(t, digest, selected.replacementDigests()[filepath.Join(dest, replacementDir)])
}

// TestStageLocalReplacementsSelectsMainModulePackages proves that an authored
// design can read packages from the pinned main module without copying unrelated
// or independently owned directories into the evaluator.
func TestStageLocalReplacementsSelectsMainModulePackages(t *testing.T) {
	t.Parallel()
	const modulePath = "example.com/store"
	const shared = "services/orders/rules"
	const common = "shared/limits"
	snapshot := map[string]string{
		"go.mod": "module " + modulePath + "\n",
		"go.sum": "",
		"design/design.go": "package design\nimport _ " + strconv.Quote(modulePath+"/"+shared) +
			"\nimport _ " + strconv.Quote(modulePath+"/design/removed") + "\n",
	}
	pinned := t.TempDir()
	pinnedFiles := map[string]string{
		shared + "/rules.go": "package rules\nimport _ " + strconv.Quote(modulePath+"/"+common) +
			"\nimport _ \"embed\"\n//go:embed assets/*.yaml\nvar rule string\n",
		shared + "/assets/default.yaml": "allow: true\n",
		common + "/limits.go": "package limits\nimport _ \"embed\"\n" +
			"//go:embed limits.yaml\nvar limits string\n",
		common + "/limits.yaml":     "orders: 12\n",
		"design/removed/removed.go": "package removed\n",
		"shared/unused/unused.go":   "package unused\n",
	}
	require.NoError(t, stageSnapshot(pinned, pinnedFiles))
	root, err := os.OpenRoot(pinned)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	mod, err := validateSnapshot(snapshot)
	require.NoError(t, err)

	dest := t.TempDir()
	inputs, err := stagePackageInputs(t.Context(), dest, mod, SourceFromRoot(root), snapshot, []string{"./design/..."})
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(dest, shared, "rules.go"))
	assert.FileExists(t, filepath.Join(dest, common, "limits.go"))
	assert.FileExists(t, filepath.Join(dest, common, "limits.yaml"))
	assert.NoDirExists(t, filepath.Join(dest, "design", "removed"))
	assert.NoDirExists(t, filepath.Join(dest, "shared", "unused"))

	deps := map[string]string{"./" + shared: SnapshotDigest(inputs.mainPackages[shared])}
	assert.Equal(t, []string{shared}, ReadOnlyDesignPackages(deps, "services/orders"))
	changed, err := ChangedBuildBasePackage(t.Context(), t.TempDir(), SourceFromRoot(root), deps)
	require.NoError(t, err)
	assert.Empty(t, changed)

	checkout := t.TempDir()
	require.NoError(t, stageSnapshot(checkout, pinnedFiles))
	nested := shared + "/other/child.go"
	require.NoError(t, stageSnapshot(checkout, map[string]string{nested: "package other\n"}))
	nextRoot, err := os.OpenRoot(checkout)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, nextRoot.Close()) })
	beforeSource, afterSource := SourceFromRoot(root), SourceFromRoot(nextRoot)
	edit, err := ChangedDesignPackage(t.Context(), t.TempDir(), beforeSource, afterSource, deps, "services/orders", []string{nested})
	require.NoError(t, err)
	assert.Nil(t, edit, "a child package outside the design closure stays editable")

	newAsset := shared + "/assets/extra.yaml"
	require.NoError(t, stageSnapshot(checkout, map[string]string{newAsset: "allow: false\n"}))
	edit, err = ChangedDesignPackage(t.Context(), t.TempDir(), beforeSource, afterSource, deps, "services/orders", []string{newAsset})
	require.NoError(t, err)
	assert.Equal(t, &DesignPackageEdit{Package: shared, File: newAsset}, edit)
	changed, err = ChangedBuildBasePackage(t.Context(), t.TempDir(), afterSource, deps)
	require.NoError(t, err)
	assert.Equal(t, shared, changed)
}

// TestLoadDesignExplainsArchiveImportsOfUnstagedReplacements uses a local
// module proxy so Go reports the missing package from actual archive source.
func TestLoadDesignExplainsArchiveImportsOfUnstagedReplacements(t *testing.T) {
	const version = "v0.0.0"
	const archiveModule = "example.com/archive"
	const localModule = "example.com/platform"
	const mainModule = "example.com/store"
	proxy := t.TempDir()
	versionDir := filepath.Join(proxy, archiveModule, "@v")
	archiveManifest := "module " + archiveModule + "\n\ngo 1.24\n"
	require.NoError(t, stageSnapshot(versionDir, map[string]string{
		version + ".mod":  archiveManifest,
		version + ".info": `{"Version":"v0.0.0","Time":"2020-01-01T00:00:00Z"}`,
	}))
	archiveFile, err := os.Create(filepath.Join(versionDir, version+".zip"))
	require.NoError(t, err)
	archive := zip.NewWriter(archiveFile)
	for name, content := range map[string]string{
		"go.mod":   archiveManifest,
		"entry.go": "package archive\nimport _ \"" + localModule + "/contract\"\n",
	} {
		file, err := archive.Create(archiveModule + "@" + version + "/" + name)
		require.NoError(t, err)
		_, err = file.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, archive.Close())
	require.NoError(t, archiveFile.Close())
	modCache := t.TempDir()
	t.Setenv("GOMODCACHE", modCache)
	t.Setenv("GOPROXY", (&url.URL{Scheme: "file", Path: filepath.ToSlash(proxy)}).String())
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOPRIVATE", "")
	t.Setenv("GONOPROXY", "")
	t.Setenv("GONOSUMDB", "")
	files := map[string]string{
		"go.mod": "module " + mainModule + "\n\ngo 1.24\n" +
			"require " + archiveModule + " " + version + "\n" +
			"require " + localModule + " " + version + "\n" +
			"replace " + localModule + " => ./platform\n",
		"design/design.go": "package design\nimport _ \"" + archiveModule + "\"\n",
	}
	repo := t.TempDir()
	require.NoError(t, stageSnapshot(repo, files))
	require.NoError(t, stageSnapshot(repo, map[string]string{
		"platform/go.mod":               "module " + localModule + "\n\ngo 1.24\n",
		"platform/contract/contract.go": "package contract\n",
	}))
	goBin, err := exec.LookPath("go")
	require.NoError(t, err)
	gocmd := goCommand{bin: goBin, modCache: modCache}
	require.NoError(t, gocmd.run(t.Context(), repo, filepath.Join(t.TempDir(), "tidy.log"), "mod", "tidy", "-modcacherw"))
	sum, err := os.ReadFile(filepath.Join(repo, "go.sum"))
	require.NoError(t, err)
	files["go.sum"] = string(sum)
	mod, err := validateSnapshot(files)
	require.NoError(t, err)
	root, err := os.OpenRoot(repo)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	target := t.TempDir()
	require.NoError(t, stageSnapshot(target, files))
	selected, err := stagePackageInputs(t.Context(), target, mod, SourceFromRoot(root), files, []string{"./design/..."})
	require.NoError(t, err)

	_, err = gocmd.loadDesign(t.Context(), target, filepath.Join(t.TempDir(), "load.log"), mainModule+"/design", mainModule, selected, "./design/...")
	require.Error(t, err)
	assert.Contains(t, GenerationDiagnostic(err),
		"example.com/archive imports example.com/platform/contract, which Highbay stages only when the main module or a local replacement imports it")
}
