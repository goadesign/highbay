// These tests cover how a Studio slice check receives the service-source
// issues the owner approved and leaves out only those findings.
package controlplane

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/importguard"
)

// TestStudioSliceImportCheckLeavesOutApprovedImports runs the helper's
// package check with and without approved issues: an approved import passes,
// and a new import in the same file still fails the slice.
func TestStudioSliceImportCheckLeavesOutApprovedImports(t *testing.T) {
	t.Parallel()
	module := realTempDir(t)
	write := func(name, content string) {
		file := filepath.Join(module, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
		require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	}
	write("go.mod", "module example.com/shop\n\ngo 1.24\n")
	write("services/alpha/alpha.go", "package alpha\n\nimport _ \"example.com/shop/services/beta\"\n")
	inventory := importguard.Inventory{}
	for _, key := range []string{"alpha", "beta"} {
		inventory[key] = importguard.Service{
			ServiceLocation: importguard.HighbayServiceLocation(key),
			ServicePackageOwnership: importguard.ServicePackageOwnership{
				ServicePackage: "gen/" + key,
				Generated:      []string{},
				Clients:        []string{},
			},
		}
	}
	approved := importguard.SourceIssue{
		Rule: importguard.RuleOtherService, Service: "alpha", File: "services/alpha/alpha.go",
		Imported: "example.com/shop/services/beta",
	}
	check := func(known []importguard.SourceIssue) (bool, string) {
		t.Helper()
		dir := realTempDir(t)
		out, err := newTestCapWriter(t, dir)
		require.NoError(t, err)
		op := &checkOperation{
			dir: dir, grantRoot: module, out: out, checkTimeout: time.Minute, sliceServiceKey: "alpha",
			studioImportInventory: inventory, studioKnownImports: known,
		}
		// The check runs on a started operation, which has its temporary
		// folder and the short link Go commands receive as TMPDIR.
		require.NoError(t, os.Mkdir(filepath.Join(op.dir, "tmp"), 0o700))
		require.NoError(t, op.createTempLink())
		t.Cleanup(func() { assert.NoError(t, op.removeTempLink()) })
		_, ok, err := op.checkStudioImportGuard(t.Context(), module)
		require.NoError(t, err)
		require.NoError(t, out.close())
		saved, err := os.ReadFile(filepath.Join(dir, outputFile))
		require.NoError(t, err)
		return ok, string(saved)
	}

	ok, output := check(nil)
	assert.False(t, ok)
	assert.Contains(t, output, "example.com/shop/services/beta from another service")
	ok, output = check([]importguard.SourceIssue{approved})
	assert.True(t, ok, output)

	write("services/alpha/alpha.go",
		"package alpha\n\nimport (\n\t_ \"example.com/shop/services/beta\"\n\t_ \"example.com/shop/shared/enums\"\n)\n")
	ok, output = check([]importguard.SourceIssue{approved})
	assert.False(t, ok)
	assert.Contains(t, output, "example.com/shop/shared/enums")
	assert.NotContains(t, output, "services/beta from another service", "an approved import stays out of the report")

	// serve passes the approved issues through the helper's JSON input, and
	// only a Studio slice check accepts them.
	evidence := filepath.Join(realTempDir(t), strings.Repeat("ab", 16))
	spec := checkHelperSpec{
		Tool: checkToolProject, OpID: strings.Repeat("ab", 16), GrantRoot: module, WorkspaceRel: ".",
		CheckTimeout: time.Minute, Dir: evidence, ScratchDir: evidence,
		StudioKnownImports: []importguard.SourceIssue{approved},
	}
	raw, err := json.Marshal(spec)
	require.NoError(t, err)
	var decoded checkHelperSpec
	require.NoError(t, json.Unmarshal(raw, &decoded))
	assert.Equal(t, spec.StudioKnownImports, decoded.StudioKnownImports)
	assert.ErrorContains(t, spec.validate(), "only to a Studio slice check")
}
