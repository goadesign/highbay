// These tests open only the original committed source of a named failure.
package controlplane

import (
	"encoding/json"
	"path/filepath"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGetBaselineTestSourceOpensOriginalFiles verifies authorization, exact
// path and physical line, the commit saved by repair, and historical evidence.
func TestGetBaselineTestSourceOpensOriginalFiles(t *testing.T) {
	repo := realTempDir(t)
	module := filepath.Join(repo, "backend")
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Empty repository")
	empty := adoptionTestGit(t, repo, "rev-parse", "HEAD")
	const testSource = "package calc_test\nimport \"testing\"\n//line other.go:999\n" +
		"func TestTotal(t *testing.T) { t.Fatal(\"original\") }\n"
	const reportedSource = "package other\n// Reported call site\n"
	writeTree(t, repo, map[string]string{
		"backend/go.mod":                     "module example.com/order\n",
		"backend/internal/calc/calc_test.go": testSource,
		"backend/other/calc_test.go":         reportedSource,
		"backend/ambiguous/a_test.go":        "package ambiguous\nfunc TestDuplicate() {}\n",
		"backend/ambiguous/b_test.go":        "package ambiguous\nfunc TestDuplicate() {}\n",
	})
	adoptionTestGit(t, repo, "add", "backend")
	adoptionTestGit(t, repo, "commit", "-m", "Starting module")
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	adoptionTestGit(t, repo, "switch", "--detach", empty)
	require.NoDirExists(t, module)

	team := testTeamBinding()
	cp := newControlPlane(t, Options{CardsDir: t.TempDir(), Team: team})
	cp.checkWorkDir = t.TempDir()
	owner := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	check := &genhighbay.BaselineCheck{
		OpID: newOperationID(), Commit: commit, ModulePath: "example.com/order", State: "tests_failed",
	}
	require.NoError(t, cp.cards.saveTestRepair(testRepairRecord{
		ID: genhighbay.TestRepairID(newOperationID()), Repo: repo, Prefix: "backend",
		TargetRef: "refs/heads/main",
		Target: adoptionTarget{
			Directory: module, Device: 1, Inode: 1, Commit: commit, Module: check.ModulePath,
		},
		Baseline: check, State: "working",
	}))
	const pkg = "example.com/order/internal/calc"
	record := baselineTestFailures{
		Complete: true,
		Failures: []baselineTestFailure{
			{Package: pkg, Test: "TestTotal/reported", Reported: &baselineTestSite{Path: "other/calc_test.go", Line: 2}},
			{Package: pkg, Test: "TestTotal/same", Reported: &baselineTestSite{Path: "internal/calc/calc_test.go", Line: 4}},
			{Package: pkg, Test: "TestTotal/legacy"},
			{Package: pkg, Test: "TestTotal/unsupported", Reported: &baselineTestSite{Path: "../secret.go", Line: 1}},
			{Package: "example.com/order/ambiguous", Test: "TestDuplicate"},
		},
	}
	raw, err := json.Marshal(record)
	require.NoError(t, err)
	writeTree(t, filepath.Join(cp.checkWorkDir, check.OpID), map[string]string{
		baselineTestFailuresFile: string(raw),
	})
	request := &genhighbay.GetBaselineTestSourcePayload{OpID: check.OpID, Package: pkg, Test: "TestTotal/reported"}
	result, err := cp.GetBaselineTestSource(owner, request)
	require.NoError(t, err)
	assert.Equal(t, commit, result.Commit)
	assert.Equal(t, []*genhighbay.BaselineTestSourceFile{
		{Path: "other/calc_test.go", Text: reportedSource,
			Locations: []*genhighbay.BaselineSourceLocation{{Line: 2, Kind: "reported_failure"}}},
		{Path: "internal/calc/calc_test.go", Text: testSource,
			Locations: []*genhighbay.BaselineSourceLocation{{Line: 4, Kind: "test_declaration"}}},
	}, result.Files)

	for _, tc := range []struct {
		name string
		kind string
	}{
		{name: "TestTotal/legacy", kind: "test_declaration"},
		{name: "TestTotal/unsupported", kind: "test_declaration"},
		{name: "TestTotal/same", kind: "both"},
	} {
		request.Test = tc.name
		result, err := cp.GetBaselineTestSource(owner, request)
		require.NoError(t, err, tc.name)
		require.Len(t, result.Files, 1, tc.name)
		assert.Equal(t, []*genhighbay.BaselineSourceLocation{{Line: 4, Kind: tc.kind}},
			result.Files[0].Locations, tc.name)
	}

	request.Package, request.Test = "example.com/order/ambiguous", "TestDuplicate"
	result, err = cp.GetBaselineTestSource(owner, request)
	require.NoError(t, err)
	assert.Empty(t, result.Files)
	request.Package, request.Test = pkg, "TestUnreported"
	_, err = cp.GetBaselineTestSource(owner, request)
	require.ErrorContains(t, err, "no recorded failure")
	outsider := WithPrincipal(t.Context(), Principal{ID: "not-owner", Kind: CallerUser})
	_, err = cp.GetBaselineTestSource(outsider, request)
	require.ErrorContains(t, err, "only the project owner")
}
