package controlplane

import (
	"testing"

	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
)

// TestViewsPageOpensServiceImportFile follows a passing check's boundary
// review into one affected file beside the decision and back to its row.
func TestViewsPageOpensServiceImportFile(t *testing.T) {
	t.Parallel()
	const rates = "example.com/shop/services/billing/rates"
	const file = "services/shipping/refunds.go"
	refunds := "package shipping\n\nimport \"" + rates + "\"\n\nfunc refund(cents int) int {\n\treturn rates.AdjustRefund(cents)\n}\n"
	repo := realTempDir(t)
	writeTree(t, repo, map[string]string{
		"go.mod":                  "module example.com/shop\n\ngo 1.27\n",
		file:                      refunds,
		importguard.InventoryPath: "{}",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", file, importguard.InventoryPath)
	adoptionTestGit(t, repo, "commit", "-m", "Existing services")
	cp := pageControlPlane(t, Options{WorkspaceDir: repo, ObserveWorkspace: ObserveLocalWorkspace})
	cp.checkWorkDir = t.TempDir()
	owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
	_, target, err := cp.inspectAdoption(owner)
	require.NoError(t, err)
	saveServiceImportCheck(t, cp, target, []importguard.SourceFinding{{
		SourceIssue: importguard.SourceIssue{
			Rule: importguard.RuleOtherService, Service: "shipping", File: file, Imported: rates,
		},
		Message: "imports billing's rates package from another service",
	}})
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption)
	require.Equal(t, genhighbay.WorkspaceNextAction("review_service_imports"), view.Adoption.NextAction)
	ps := startPageServer(t, cp)

	runPageScript(t, ps, map[string]any{"file": file, "source": refunds, "rates": rates}, `
const page = await openPage(origin, { link: input.link });
const row = () => page.$$(".service-import-file-list .ui-link-button")
  .find((button) => button.textContent.trim() === input.file);
try {
  await until(row, "the boundary review did not list the affected file");
} catch (error) {
  throw new Error(error.message + ": " + page.status() + " " + page.text("main").slice(0, 600));
}
await until(() => page.sent("GET", "/workspace/adoption/service-imports/files").length > 0,
  "the review did not read the check's file list");
// A browser focuses a button when it is clicked; jsdom's click does not.
row().focus();
row().click();
await until(() => page.$('.source-code-line[data-mark="finding"]'), "the refused import was not marked");
const marked = page.$$('.source-code-line[data-mark="finding"]');
expect(marked.length === 1 && marked[0].dataset.line === "3" && marked[0].textContent.includes(input.rates),
  "the marked line is not the refused import on line 3");
expect(page.text(".source-code") === input.source, "the shown source differs from the committed file");
expect(page.text(".service-import-findings").includes("imports billing's rates package"),
  "the pane does not say why the check refused the file");
const close = page.$$("button").find((button) => button.getAttribute("aria-label") === "Close " + input.file);
expect(close, "the pane has no close control named for the file");
close.click();
await until(() => !page.$(".source-code"), "closing did not remove the pane");
expect(page.doc.activeElement === row(), "closing did not return focus to the file's row");
`)
}
