// These tests open only the original committed source of a named failure.
package controlplane

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGetBaselineTestSourceOpensOriginalFiles verifies authorization, exact
// path and physical line, the commit saved by repair, and historical evidence.
func TestGetBaselineTestSourceOpensOriginalFiles(t *testing.T) {
	t.Parallel()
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
		"internal/calc/calc_test.go":         "package calc_test\nfunc TestTotal() { panic(\"wrong module\") }\n",
		"other/calc_test.go":                 "package other\n// Wrong module\n",
	})
	adoptionTestGit(t, repo, "add", "backend", "internal", "other")
	adoptionTestGit(t, repo, "commit", "-m", "Starting module")
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	adoptionTestGit(t, repo, "switch", "--detach", empty)
	require.NoDirExists(t, module)

	team := testTeamBinding()
	opts := Options{CardsDir: t.TempDir(), Team: team}
	workDir := t.TempDir()
	cp := newControlPlane(t, opts)
	cp.checkWorkDir = workDir
	owner := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	check := &genhighbay.BaselineCheck{
		OpID: newOperationID(), Commit: commit, ModulePath: "example.com/order", State: "tests_failed",
	}
	target := adoptionTarget{Directory: module, Device: 1, Inode: 1, Commit: commit, Module: check.ModulePath}
	require.NoError(t, cp.cards.saveAdoption(savedAdoption{Baseline: check, BaselineTarget: target}))
	require.NoError(t, cp.cards.saveTestRepair(testRepairRecord{
		ID: genhighbay.TestRepairID(newOperationID()), Repo: repo, Prefix: "backend",
		TargetRef: "refs/heads/main",
		Target:    target, Baseline: check, State: "working",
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
	dir := filepath.Join(cp.checkWorkDir, check.OpID)
	const accounting = `{"captured":17,"dropped":0}`
	writeTree(t, dir, map[string]string{
		baselineTestFailuresFile: string(raw),
		outputFile:               "original failure\n",
		outputMetaFile:           accounting,
	})
	require.NoError(t, saveBaselineSource(dir, repo, "backend"))
	request := &genhighbay.GetBaselineTestSourcePayload{OpID: check.OpID, Package: pkg, Test: "TestTotal/reported"}
	result, err := cp.GetBaselineTestSource(owner, request)
	require.NoError(t, err)
	assert.Equal(t, commit, result.Commit)
	expected := []*genhighbay.BaselineTestSourceFile{
		{Path: "other/calc_test.go", Text: reportedSource,
			Locations: []*genhighbay.BaselineSourceLocation{{Line: 2, Kind: "reported_failure"}}},
		{Path: "internal/calc/calc_test.go", Text: testSource,
			Locations: []*genhighbay.BaselineSourceLocation{{Line: 4, Kind: "test_declaration"}}},
	}
	assert.Equal(t, expected, result.Files)

	// Reopen when the same directory is a new root that holds the original
	// commit but would select the unrelated root-level files in that commit.
	require.NoError(t, cp.Close())
	adoptionTestGit(t, repo, "clone", "--no-hardlinks", "--no-checkout", repo, module)
	cp = newControlPlane(t, opts)
	cp.checkWorkDir = workDir
	result, err = cp.GetBaselineTestSource(owner, request)
	require.NoError(t, err)
	assert.Equal(t, expected, result.Files)

	// After Discover moves on, the same operation is still open through Repair.
	require.NoError(t, cp.cards.saveAdoption(savedAdoption{}))
	require.NoError(t, os.WriteFile(filepath.Join(dir, outputMetaFile), []byte("damaged log accounting"), 0o600))
	page, err := cp.GetBaselineTestFailures(owner, &genhighbay.GetBaselineTestFailuresPayload{
		OpID: check.OpID, LogDetails: new(true),
	})
	require.NoError(t, err)
	assert.Equal(t, new("unreadable"), page.LogStatus)
	assert.Len(t, page.Failures, len(record.Failures))
	result, err = cp.GetBaselineTestSource(owner, request)
	require.NoError(t, err)
	assert.Equal(t, expected, result.Files)
	require.NoError(t, os.WriteFile(filepath.Join(dir, outputMetaFile), []byte(accounting), 0o600))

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

	// A recorded failure without a saved source location keeps its log.
	require.NoError(t, os.Remove(filepath.Join(dir, baselineSourceFile)))
	request.Test = "TestTotal/reported"
	result, err = cp.GetBaselineTestSource(owner, request)
	require.NoError(t, err)
	assert.Empty(t, result.Files)
	output, err := cp.ReadCheckOutput(owner, &genhighbay.ReadCheckOutputPayload{OpID: &check.OpID})
	require.NoError(t, err)
	assert.Equal(t, "original failure\n", output.Text)

	// A damaged record cannot silently select the files at the Git root.
	incomplete, err := json.Marshal(map[string]string{"repo": repo})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, baselineSourceFile), incomplete, 0o600))
	_, err = cp.GetBaselineTestSource(owner, request)
	require.ErrorContains(t, err, "return to the saved output")
}
