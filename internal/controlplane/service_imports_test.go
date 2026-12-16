// The checks in this file exercise evidence handling without running any Go
// source from the selected module.
package controlplane

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/verify/candidate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAdoptionUpgradesPassingCheck uses Git to distinguish the old tested
// commit from uncommitted edits. No helper or container should run again.
func TestAdoptionUpgradesPassingCheck(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	const source = "services/orders/order.go"
	writeTree(t, repo, map[string]string{
		"go.mod":                  "module example.com/shop\n\ngo 1.27\n",
		source:                    "package orders\n",
		importguard.InventoryPath: "{}",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", source, importguard.InventoryPath)
	adoptionTestGit(t, repo, "commit", "-m", "Existing service")
	team := testTeamBinding()
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		Checker: candidate.NewContainerRunner(), CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
	}
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	cp := newControlPlane(t, opts)
	_, target, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	baseline := genhighbay.BaselineCheck{
		OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "passed",
	}
	dir := filepath.Join(cp.checkWorkDir, baseline.OpID)
	require.NoError(t, os.Mkdir(dir, 0o700))
	out, err := newCapWriter(filepath.Join(dir, outputFile))
	require.NoError(t, err)
	log := strings.Repeat("a", maxCheckMessageBytes) + "end of previous output\n"
	_, err = out.Write([]byte(log))
	require.NoError(t, err)
	require.NoError(t, out.close())
	page, err := cp.ReadCheckOutput(user, &genhighbay.ReadCheckOutputPayload{OpID: &baseline.OpID})
	require.NoError(t, err)
	require.NotNil(t, page.NextCursor)
	require.NoError(t, cp.cards.saveAdoption(savedAdoption{Baseline: &baseline, BaselineTarget: target}))
	require.NoError(t, cp.Close())

	// A pass from another commit stays untouched until its checkout returns.
	adoptionTestGit(t, repo, "switch", "-c", "later")
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Another commit")
	stale := newControlPlane(t, opts)
	other, err := stale.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), other.Adoption.NextAction)
	assert.NoFileExists(t, filepath.Join(dir, serviceImportsFile))
	require.NoError(t, stale.Close())
	adoptionTestGit(t, repo, "switch", "main")
	writeTree(t, repo, map[string]string{importguard.InventoryPath: "broken working copy"})

	reopened := newControlPlane(t, opts)
	reopened.work.wait(checkWork)
	view, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption)
	assert.Equal(t, genhighbay.WorkspaceNextAction("review_service_imports"), view.Adoption.NextAction)
	assert.Equal(t, &baseline, view.Adoption.Baseline)
	reused, err := reopened.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: target.Commit})
	require.NoError(t, err)
	assert.Equal(t, &baseline, reused)
	next, err := reopened.ReadCheckOutput(user, &genhighbay.ReadCheckOutputPayload{Cursor: page.NextCursor})
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(next.Text, "end of previous output\n"))
	assert.Equal(t, 1, strings.Count(next.Text, source))
	assert.Equal(t, int64(len(page.Text)+len(next.Text)), next.CapturedBytes)
	require.NoError(t, reopened.Close())
	again := newControlPlane(t, opts)
	again.work.wait(checkWork)
	after, err := again.ReadCheckOutput(user, &genhighbay.ReadCheckOutputPayload{Cursor: page.NextCursor})
	require.NoError(t, err)
	assert.Equal(t, next, after)
}

// TestReviewedDesignIssuesReadTheReviewedCommit checks that a review which
// left an unowned service design file as it is keeps only what today's rules
// refuse in that file of the reviewed commit. A later change to a package the
// unchanged file imports cannot gain an exception.
func TestReviewedDesignIssuesReadTheReviewedCommit(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	const (
		design  = "services/orders/design/design.go"
		runtime = "example.com/shop/apps/orders"
		enums   = "backend/shared/enums/values.go"
		// orders is implemented in apps/orders, apart from its design.
		inventoryJSON = `{"orders": {"composition": "project_without_command", "implementation_dir": "apps/orders", ` +
			`"service_package": "gen/orders", "generated": [], "clients": []}}`
	)
	source := "package design\n\nimport (\n\t_ \"" + runtime + "\"\n\t_ \"example.com/shop/shared/enums\"\n)\n"
	writeTree(t, repo, map[string]string{
		"backend/go.mod":                       "module example.com/shop\n\ngo 1.27\n",
		"backend/" + importguard.InventoryPath: inventoryJSON,
		"backend/apps/orders/handler.go":       "package orders\n",
		enums:                                  "package enums\n\nconst Paid = 1\n",
		"backend/" + design:                    source,
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "backend")
	adoptionTestGit(t, repo, "commit", "-m", "Reviewed project")
	reviewed := adoptionTestGit(t, repo, "rev-parse", "HEAD")
	writeTree(t, repo, map[string]string{enums: "package enums\n\nvar Paid = 1\n"})
	adoptionTestGit(t, repo, "commit", "-am", "Make the shared value a variable")

	sum := sha256.Sum256([]byte(source))
	accepted := importguard.SourceIssue{Rule: importguard.RuleUnknownService, File: design, Content: hex.EncodeToString(sum[:])}
	issues, err := currentReviewedIssues(t.Context(), repo, "backend", reviewed, []importguard.SourceIssue{accepted})
	require.NoError(t, err)
	assert.Equal(t, []importguard.SourceIssue{
		{Rule: importguard.RuleOtherService, File: design, Imported: runtime},
	}, issues)

	inventory, err := importguard.ParseInventory([]byte(inventoryJSON))
	require.NoError(t, err)
	findings, err := importguard.ScanServiceSources(t.Context(), filepath.Join(repo, "backend"), inventory)
	require.NoError(t, err)
	_, unmatched := importguard.PartitionSourceFindings(findings, issues)
	require.Len(t, unmatched, 1)
	assert.Equal(t, importguard.SourceIssue{
		Rule: importguard.RuleModulePackage, File: design, Imported: "example.com/shop/shared/enums",
	}, unmatched[0].SourceIssue)
}

// TestRepairServiceImportEvidence distinguishes absent evidence from an
// unreadable inventory or a link at either boundary.
func TestRepairServiceImportEvidence(t *testing.T) {
	t.Parallel()
	cp := &ControlPlane{checkWorkDir: t.TempDir()}
	opID := newOperationID()
	dir := filepath.Join(cp.checkWorkDir, opID)
	module := filepath.Join(dir, "committed-module")
	require.NoError(t, os.MkdirAll(module, 0o700))
	capture := func() error {
		unparsable, err := captureServiceImports(t.Context(), module, dir)
		return errors.Join(unparsable, err)
	}

	// A previous operation or an ordinary Go project has no exceptions.
	findings, err := cp.checkedServiceImports(opID)
	require.NoError(t, err)
	assert.Nil(t, findings)
	require.NoError(t, capture())
	writeTree(t, module, map[string]string{"gen/file.go": "package gen\n"})
	require.NoError(t, capture())
	scan, err := readServiceImports(dir)
	require.NoError(t, err)
	assert.Equal(t, noImportInventory, scan.Outcome)

	// A broken inventory must stop the check before any test can run.
	inventory := filepath.Join(module, importguard.InventoryPath)
	require.NoError(t, os.Symlink("missing", inventory))
	assert.ErrorContains(t, capture(), importguard.InventoryPath)
	require.NoError(t, os.Remove(inventory))
	writeTree(t, module, map[string]string{importguard.InventoryPath: "{"})
	assert.ErrorContains(t, capture(), importguard.InventoryPath)
	writeTree(t, module, map[string]string{importguard.InventoryPath: "{}"})
	assert.ErrorContains(t, capture(), "go.mod")
	writeTree(t, module, map[string]string{"go.mod": "module example.com/shop\n"})
	require.NoError(t, capture())
	scan, err = readServiceImports(dir)
	require.NoError(t, err)
	assert.Equal(t, importsChecked, scan.Outcome)
	assert.Empty(t, scan.Findings)

	// Check output must have room for all findings before the tests run.
	writeTree(t, module, map[string]string{"services/old/report.go": "package old\n"})
	require.NoError(t, capture())
	op := &checkOperation{dir: dir, out: &capWriter{}}
	assert.ErrorContains(t, op.reportServiceImports(), "complete list")
	evidence := filepath.Join(dir, serviceImportsFile)
	info, err := os.Lstat(evidence)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode())
	require.NoError(t, os.WriteFile(evidence, []byte("null"), 0o600))
	_, err = cp.checkedServiceImports(opID)
	assert.ErrorContains(t, err, "not a JSON object")
	require.NoError(t, os.Remove(evidence))

	// Even a valid JSON file supplied by the project cannot be substituted
	// for the record that the server saved outside the module.
	writeTree(t, module, map[string]string{serviceImportsFile: `{"outcome":"checked"}`})
	require.NoError(t, os.Symlink(filepath.Join(module, serviceImportsFile), evidence))
	_, err = cp.checkedServiceImports(opID)
	assert.ErrorContains(t, err, "symbolic link")
}
