package controlplane

import (
	"testing"

	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
)

// TestViewsPageOpensServiceImportFile follows a passing check's boundary
// review into its affected files beside the decision: one evidence pane at a
// time, the shown file's exact text, and focus back on the row that opened it.
func TestViewsPageOpensServiceImportFile(t *testing.T) {
	t.Parallel()
	const rates = "example.com/shop/services/billing/rates"
	const refundsPath, quotePath = "services/shipping/refunds.go", "services/shipping/quote.go"
	refunds := "package shipping\n\nimport \"" + rates + "\"\n\nfunc refund(cents int) int {\n\treturn rates.AdjustRefund(cents)\n}\n"
	// A valid Go file may end without a newline; the pane shows it as committed.
	quote := "package shipping\n\nimport \"" + rates + "\"\n\nfunc quote(cents int) int { return rates.AdjustQuote(cents) }"
	repo := realTempDir(t)
	writeTree(t, repo, map[string]string{
		"go.mod":                  "module example.com/shop\n\ngo 1.27\n",
		refundsPath:               refunds,
		quotePath:                 quote,
		importguard.InventoryPath: "{}",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", refundsPath, quotePath, importguard.InventoryPath)
	adoptionTestGit(t, repo, "commit", "-m", "Existing services")
	cp := pageControlPlane(t, Options{WorkspaceDir: repo, ObserveWorkspace: ObserveLocalWorkspace})
	cp.checkWorkDir = t.TempDir()
	owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
	_, target, err := cp.inspectAdoption(owner)
	require.NoError(t, err)
	finding := func(file string) importguard.SourceFinding {
		return importguard.SourceFinding{
			SourceIssue: importguard.SourceIssue{
				Rule: importguard.RuleOtherService, Service: "shipping", File: file, Imported: rates,
			},
			Message: "imports billing's rates package from another service",
		}
	}
	saveServiceImportCheck(t, cp, target, []importguard.SourceFinding{finding(refundsPath), finding(quotePath)})
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption)
	require.Equal(t, genhighbay.WorkspaceNextAction("review_service_imports"), view.Adoption.NextAction)
	ps := startPageServer(t, cp)

	runPageScript(t, ps, map[string]any{
		"refundsPath": refundsPath, "quotePath": quotePath, "refunds": refunds, "quote": quote, "rates": rates,
	}, `
const page = await openPage(origin, { link: input.link });
const row = (path) => page.$$(".service-import-file-list .ui-link-button")
  .find((button) => button.textContent.trim() === path);
// A browser focuses a button when it is clicked; jsdom's click does not.
const open = (element) => { element.focus(); element.click(); };
const panes = () => page.$$(".dp");
try {
  await until(() => row(input.refundsPath) && row(input.quotePath), "the boundary review did not list both files");
} catch (error) {
  throw new Error(error.message + ": " + page.status() + " " + page.text("main").slice(0, 600));
}

// One file opens with its refused import marked on its own line.
open(row(input.refundsPath));
await until(() => page.$('.source-code-line[data-mark="finding"]'), "the refused import was not marked");
const marked = page.$$('.source-code-line[data-mark="finding"]');
expect(marked.length === 1 && marked[0].dataset.line === "3" && marked[0].textContent.includes(input.rates),
  "the marked line is not the refused import on line 3");
expect(page.text(".source-code") === input.refunds, "the shown source differs from the committed file");
expect(page.text(".service-import-findings").includes("Imports billing's rates package from another service"),
  "the pane does not say why the check refused the file");

// Opening a second file while one is open replaces it, and closing returns
// focus to the row that opened the file now shown.
open(row(input.quotePath));
await until(() => page.text(".dp h2").trim() === input.quotePath && page.$(".source-code"),
  "the second file did not replace the first");
expect(page.text(".source-code") === input.quote, "a file without a final newline gained one");
page.$$("button").find((button) => button.getAttribute("aria-label") === "Close " + input.quotePath).click();
await until(() => panes().length === 0, "closing did not remove the pane");
expect(page.doc.activeElement === row(input.quotePath), "focus did not return to the second file's row");

// The check output and a file share one evidence place: opening either
// closes the other, so one pane answers Escape.
open(row(input.refundsPath));
await until(() => page.$(".source-code"), "the file did not reopen");
const output = page.$$(".adoption-service button").find((button) => button.textContent.trim() === "View check output");
expect(output, "the review has no check output action");
open(output);
await until(() => page.$("[data-baseline-output] .dp") && !page.$(".source-code"),
  "opening the check output did not replace the file");
expect(panes().length === 1, "two evidence panes are open");
open(row(input.quotePath));
await until(() => page.$(".source-code") && !page.$("[data-baseline-output] .dp"),
  "opening a file did not replace the check output");
expect(panes().length === 1, "two evidence panes are open");
page.doc.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
await until(() => panes().length === 0, "Escape did not close the file");
expect(page.doc.activeElement === row(input.quotePath), "Escape did not return focus to the file's row");

// Reference shares the same side place.
open(row(input.refundsPath));
await until(() => page.$(".source-code"), "the file did not reopen");
page.$('button[title="Reference"]').click();
await until(() => panes().length === 1 && !page.$(".source-code"), "Reference did not replace the file");
open(row(input.quotePath));
await until(() => page.$(".source-code") && panes().length === 1, "opening a file did not replace Reference");

// A file belongs to the page it was opened on: leaving and coming back
// shows the review without reopening it.
page.win.history.pushState(null, "", "/views?view=build");
page.win.dispatchEvent(new page.win.PopStateEvent("popstate"));
await until(() => panes().length === 0, "leaving the review left the file open");
page.win.history.pushState(null, "", "/views");
page.win.dispatchEvent(new page.win.PopStateEvent("popstate"));
await until(() => row(input.refundsPath), "the review did not return");
await new Promise((resolve) => setTimeout(resolve, 200));
expect(panes().length === 0, "returning to the review reopened the file");
`)
}
