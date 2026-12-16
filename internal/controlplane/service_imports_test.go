// The checks in this file exercise evidence handling without running any Go
// source from the selected module.
package controlplane

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/goadesign/highbay/internal/importguard"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRepairServiceImportEvidence distinguishes absent evidence from an
// unreadable inventory or a link at either boundary.
func TestRepairServiceImportEvidence(t *testing.T) {
	t.Parallel()
	cp := &ControlPlane{checkWorkDir: t.TempDir()}
	opID := newOperationID()
	dir := filepath.Join(cp.checkWorkDir, opID)
	module := filepath.Join(dir, "committed-module")
	require.NoError(t, os.MkdirAll(module, 0o700))

	// A previous operation or an ordinary Go project has no exceptions.
	findings, err := cp.checkedServiceImports(opID)
	require.NoError(t, err)
	assert.Nil(t, findings)
	require.NoError(t, captureServiceImports(t.Context(), module))
	writeTree(t, module, map[string]string{"gen/file.go": "package gen\n"})
	require.NoError(t, captureServiceImports(t.Context(), module))
	assert.NoFileExists(t, filepath.Join(dir, serviceImportsFile))

	// A broken inventory must stop the check before any test can run.
	inventory := filepath.Join(module, importguard.InventoryPath)
	require.NoError(t, os.Symlink("missing", inventory))
	assert.ErrorContains(t, captureServiceImports(t.Context(), module), importguard.InventoryPath)
	require.NoError(t, os.Remove(inventory))
	writeTree(t, module, map[string]string{importguard.InventoryPath: "{"})
	assert.ErrorContains(t, captureServiceImports(t.Context(), module), importguard.InventoryPath)
	writeTree(t, module, map[string]string{importguard.InventoryPath: "{}"})
	assert.ErrorContains(t, captureServiceImports(t.Context(), module), "go.mod")

	// Check output must have room for all findings before the tests run.
	writeTree(t, module, map[string]string{"go.mod": "module example.com/shop\n", "services/old/report.go": "package old\n"})
	require.NoError(t, captureServiceImports(t.Context(), module))
	op := &checkOperation{dir: dir, out: &capWriter{}}
	assert.ErrorContains(t, op.reportServiceImports(), "complete list")
	evidence := filepath.Join(dir, serviceImportsFile)
	info, err := os.Lstat(evidence)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode())
	require.NoError(t, os.WriteFile(evidence, []byte("null"), 0o600))
	_, err = cp.checkedServiceImports(opID)
	assert.ErrorContains(t, err, "no findings")
	require.NoError(t, os.Remove(evidence))

	// Even a valid JSON file supplied by the project cannot be substituted
	// for the record that the server saved outside the module.
	writeTree(t, module, map[string]string{serviceImportsFile: "[]"})
	require.NoError(t, os.Symlink(filepath.Join(module, serviceImportsFile), evidence))
	_, err = cp.checkedServiceImports(opID)
	assert.ErrorContains(t, err, "symbolic link")
}
