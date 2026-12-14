// This file checks what the evaluator streams from an in-module replacement.
package designeval

import (
	"os"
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
	write(replacementDir+"/contract/contract.go", "package contract\n")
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
	stage := func() (string, *replacementStage) {
		t.Helper()
		dest := t.TempDir()
		selected, err := stageLocalReplacements(t.Context(), dest, mod, SourceFromRoot(root), files, []string{"./design/..."})
		require.NoError(t, err)
		return dest, selected
	}

	dest, selected := stage()
	digest := selected.digests()[filepath.Join(dest, replacementDir)]
	protocolDigest := selected.digests()[filepath.Join(dest, protocolDir)]
	require.NotEmpty(t, digest)
	require.NotEmpty(t, protocolDigest)
	stagedLarge, err := os.ReadFile(filepath.Join(dest, replacementDir, "contract/large_gen.go"))
	require.NoError(t, err)
	assert.Equal(t, large, string(stagedLarge))
	assert.FileExists(t, filepath.Join(dest, replacementDir, "portable/portable.go"))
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
	assert.Equal(t, digest, selected.digests()[filepath.Join(dest, replacementDir)])
	assert.NotEqual(t, protocolDigest, selected.digests()[filepath.Join(dest, protocolDir)])
	write(replacementDir+"/contract/new.go", "package contract\nconst Added = true\n")
	dest, selected = stage()
	assert.NotEqual(t, digest, selected.digests()[filepath.Join(dest, replacementDir)])
}
