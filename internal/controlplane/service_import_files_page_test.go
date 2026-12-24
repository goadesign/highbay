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
	const missingPath = "services/outside/missing.go"
	saveServiceImportCheck(t, cp, target, []importguard.SourceFinding{finding(refundsPath), finding(quotePath), {
		SourceIssue: importguard.SourceIssue{Rule: importguard.RuleUnknownService, File: missingPath, Content: "digest"},
		Message:     "package belongs to a service absent from the system design",
	}})
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption)
	require.Equal(t, genhighbay.WorkspaceNextAction("review_service_imports"), view.Adoption.NextAction)
	ps := startPageServer(t, cp)

	runPageScript(t, ps, map[string]any{
		"refundsPath": refundsPath, "quotePath": quotePath, "missingPath": missingPath,
		"refunds": refunds, "quote": quote, "rates": rates,
	}, `
const page = await openPage(origin, { link: input.link });
const button = (label) => page.$$("button").find((button) => button.textContent.trim() === label);
const example = () => button(input.refundsPath);
const review = () => button("Review affected files");
const row = (path) => page.$$(".file-review-rows button").find((button) => button.dataset.fileKey === path);
// A browser focuses a button when it is clicked; jsdom's click does not.
const open = (element) => { element.focus(); element.click(); };
const panes = () => page.$$(".dp");
try {
  await until(() => example() && review(), "the boundary review did not retain its example and list action");
} catch (error) {
  throw new Error(error.message + ": " + page.status() + " " + page.text("main").slice(0, 600));
}

// One file opens with its refused import marked on its own line.
open(example());
await until(() => page.$('.source-code-line[data-mark="finding"]'), "the refused import was not marked");
const marked = page.$$('.source-code-line[data-mark="finding"]');
expect(marked.length === 1 && marked[0].dataset.line === "3" && marked[0].textContent.includes(input.rates),
  "the marked line is not the refused import on line 3");
expect(page.text(".source-code") === input.refunds, "the shown source differs from the committed file");
expect(page.text(".service-import-findings").includes("Imports billing's rates package from another service"),
  "the pane does not say why the check refused the file");

// Opening the full list replaces the example. A file inside it goes back to
// the exact row, then closing returns to the Discover action.
open(review());
await until(() => row(input.refundsPath) && row(input.quotePath), "the list did not include both checked files");
expect(panes().length === 1, "the full list did not replace the separate example");
const search = page.$('input[aria-label="Find a file"]');
page.type(search, "QUOTE");
open(button("Search"));
await until(() => row(input.quotePath) && !row(input.refundsPath), "the whole-file list did not apply search");
open(row(input.quotePath));
await until(() => page.text(".dp h2").trim() === input.quotePath && page.$(".source-code"),
  "the second file did not replace the first");
expect(page.text(".source-code") === input.quote, "a file without a final newline gained one");
page.$('button[aria-label="Back to affected files"]').click();
await until(() => page.doc.activeElement === row(input.quotePath), "Back did not return to the exact file row");
expect(search.value === "QUOTE" && !row(input.refundsPath), "Back lost the applied search");
open(button("Clear search"));
await until(() => row(input.missingPath), "Clear search did not restore the full list");
const rule = page.$('button[aria-label="Rule"]');
rule.focus();
rule.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
const outside = () => page.$$("[role=option]").find((option) => option.textContent === "Go files outside a declared service (1)");
await until(() => outside(), "the full rule list did not include the outside-service rule and its count");
outside().focus();
outside().dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
await until(() => row(input.missingPath) && !row(input.refundsPath), "the rule did not go directly to its affected file");
open(row(input.missingPath));
await until(() => page.$('.dp [role="alert"]') && button("Try again"), "the unavailable file did not show a specific failure");
expect(page.$('.dp [role="alert"]').textContent === "Highbay could not read this file from the checked commit.",
  "the read failure is not the server's complete sentence");
expect(!page.$(".source-code"), "the missing file showed another file’s text");
page.$('button[aria-label="Back to affected files"]').click();
await until(() => page.doc.activeElement === row(input.missingPath), "Back lost the selected rule and file");
page.$('button[aria-label="Close Affected files"]').click();
await until(() => panes().length === 0, "closing did not remove the pane");
expect(page.doc.activeElement === review(), "focus did not return to the Discover review action");

// The check output and a file share one evidence place: opening either
// closes the other, so one pane answers Escape.
open(example());
await until(() => page.$(".source-code"), "the file did not reopen");
const output = page.$$(".adoption-service button").find((button) => button.textContent.trim() === "View check output");
expect(output, "the review has no check output action");
open(output);
await until(() => page.$("[data-baseline-output] .dp") && !page.$(".source-code"),
  "opening the check output did not replace the file");
expect(panes().length === 1, "two evidence panes are open");
open(example());
await until(() => page.$(".source-code") && !page.$("[data-baseline-output] .dp"),
  "opening a file did not replace the check output");
expect(panes().length === 1, "two evidence panes are open");
await until(() => panes()[0]?.contains(page.doc.activeElement), "focus did not enter the checked file pane");
page.doc.activeElement.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
await until(() => panes().length === 0, "Escape did not close the file");
expect(page.doc.activeElement === example(), "Escape did not return focus to the example");

// Reference shares the same side place.
open(example());
await until(() => page.$(".source-code"), "the file did not reopen");
page.$('button[title="Reference"]').click();
await until(() => panes().length === 1 && !page.$(".source-code"), "Reference did not replace the file");
open(example());
await until(() => page.$(".source-code") && panes().length === 1, "opening a file did not replace Reference");

// A file belongs to the page it was opened on: leaving and coming back
// shows the review without reopening it.
page.win.history.pushState(null, "", "/views?view=build");
page.win.dispatchEvent(new page.win.PopStateEvent("popstate"));
await until(() => panes().length === 0, "leaving the review left the file open");
page.win.history.pushState(null, "", "/views");
page.win.dispatchEvent(new page.win.PopStateEvent("popstate"));
await until(() => example(), "the review did not return");
await new Promise((resolve) => setTimeout(resolve, 200));
expect(panes().length === 0, "returning to the review reopened the file");
`)
}
