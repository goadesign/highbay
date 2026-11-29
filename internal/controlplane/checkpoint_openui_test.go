// This file tests the views page's OpenUI Decision Studio and the checks on
// rendered content: the built page matches its sources, authored sources
// never inject HTML, a valid composition drives the one shared draft, and
// every invalid composition falls back to the standard Change Workspace.
package controlplane

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestCheckpointUIBuildIsCurrentAndInjectsNoHTML checks that the served page
// and catalog match ui/checkpoint/src, that no authored source writes raw
// HTML, and that the bundle carries no legacy Zod v3 code.
func TestCheckpointUIBuildIsCurrentAndInjectsNoHTML(t *testing.T) {
	node := requirePageTools(t)
	check := exec.Command(node, "../../ui/checkpoint/build.mjs", "--check")
	check.Env = append(os.Environ(), "CI=true")
	out, err := check.CombinedOutput()
	require.NoError(t, err, "views page bundle drift check failed:\n%s", out)
	err = filepath.Walk("../../ui/checkpoint/src", func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil || info.IsDir() {
			return walkErr
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, writer := range []string{"innerHTML", "dangerouslySetInnerHTML", "outerHTML", "insertAdjacentHTML", "createContextualFragment", "document.write"} {
			require.NotContains(t, string(raw), writer, "authored UI source %s must not write raw HTML", path)
		}
		return nil
	})
	require.NoError(t, err)
	for _, legacy := range []string{"ZodEffects", "ZodParsedType"} {
		require.NotContains(t, viewsPageHTML, legacy, "the page still bundles legacy Zod v3 code")
	}
	for _, embedded := range []string{"window.parent", "parent.postMessage", "mcp-app", "ui/initialize", "Content-Security-Policy"} {
		require.NotContains(t, viewsPageHTML, embedded, "the page still carries embedding code or an in-document policy")
	}
}

// TestCheckpointUIOpenUIDecisionStudio verifies through the page's real
// requests that:
//  1. A Change Card carrying a valid ui_composition offers the table comparison
//     toggle (#highbay-toggle-openui) and renders #highbay-openui-workspace.
//  2. Choosing a non-draft option in PolicySimulatorTable transparently holds
//     Agree disabled with Updating plan… and automatically dispatches
//     revise_answers; switching back to draft_option clears pending_answers
//     and re-enables Agree without exposing internal "In the plan" badges.
//  3. Editing an example surfaces #highbay-openui-local-edit-notice.
//  4. Malformed, incomplete, out-of-range, mismatched, revision-skewed or
//     forged compositions render #highbay-openui-error while the standard
//     questions and examples remain usable, and undeclared wire fields are
//     rejected at the response boundary.
func TestCheckpointUIOpenUIDecisionStudio(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{snapshot: pageTeamSnapshot("ready")}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: team}})
	ps := startPageServer(t, cp)
	validProgram := strings.Join([]string{
		`root = DecisionWorkspace("Refund Threshold Decision Studio", [sim, choice, timeline, callout])`,
		`sim = PolicySimulatorTable("Tax Inclusion Matrix", 1, [row1, row2])`,
		`row1 = PolicySimulatorRow("Borderline $48 order + $4 tax", "$48 subtotal / $52 total", ["Auto-approved (< $50 subtotal)", "Manager approval required (>= $50 total)"], 1)`,
		`row2 = PolicySimulatorRow("Large $75 order", "$75 subtotal / $81 total", ["Manager approval required", "Manager approval required"], 2)`,
		`choice = AmbiguityChoiceCard(1, "Subtotal keeps tax fluctuations out of approval routing.")`,
		`timeline = WorkflowTimeline("Refund Execution Flow", [step1, step2])`,
		`step1 = WorkflowStep("Validate Request", "orders.service", "Checks tenant isolation and order status.")`,
		`step2 = WorkflowStep("Evaluate Threshold", "refund_agent", "Routes orders above limit to manager approval.", "Confirmation")`,
		`callout = ImpactCallout("warning", "Tenant Isolation Invariant", "Cross-tenant lookups always return 404.")`,
	}, "\n")
	runPageScript(t, ps, map[string]any{"program": validProgram}, `
function analysis(program, questions, twoQuestions = false) {
  const ambiguities = !questions
    ? []
    : twoQuestions
    ? [
        {
          question: "Does the $50 limit include tax?",
          explanation: "Tax-inclusive caps vary by state.",
          options: ["subtotal_only", "total_with_tax"],
          draft_option: "subtotal_only",
        },
        {
          question: "How should refunds settle?",
          options: ["Original payment", "Store credit"],
          draft_option: "Original payment",
        },
      ]
    : [{ question: "Does the $50 limit include tax?", options: ["subtotal_only", "total_with_tax"], draft_option: "subtotal_only" }];
  return {
    summary: "Route refunds >= $50 to manager approval.",
    ambiguities,
    examples: [
      { scenario: "Borderline $48 order", input_summary: "$48 subtotal + $4 tax", expected_outcome: "Auto-approved", verification_kind: "deterministic" },
      { scenario: "Large $75 order", input_summary: "$75 subtotal + $6 tax", expected_outcome: "Manager approval required", verification_kind: "deterministic" },
    ],
    preserved_behaviors: ["Cross-tenant lookups return 404."],
    ...(program === undefined ? {} : { ui_composition: program }),
  };
}
async function propose(changeId, program, questions = true, twoQuestions = false) {
  const out = await api(origin, "POST", "/changes/propose", { change_id: changeId, prompt: "Route refunds >= $50 to manager approval.", analysis: analysis(program, questions, twoQuestions) }, input.guide);
  expect(out.status === 200, "could not propose " + changeId + ": " + JSON.stringify(out));
  return out.body;
}
const badCases = [
  { id: "chg-bad-1", program: 'root = DecisionWorkspace("Bad", [AmbiguityChoiceCard(99, "oob")])', wantErr: "out of bounds" },
  { id: "chg-bad-2", program: 'root = DecisionWorkspace("Bad", [PolicySimulatorTable("Sim", 1, [PolicySimulatorRow("S", "I", ["Only one outcome"])])])', wantErr: "outcomes must have exactly 2 non-empty strings" },
  { id: "chg-bad-3", program: input.program, wantErr: "does not match card.request_revision", skew: true },
  { id: "chg-bad-4", program: 'root = DecisionWorkspace("Unclosed", [AmbiguityChoiceCard(1', wantErr: "incomplete" },
  { id: "chg-bad-5", program: 'root = DecisionWorkspace("D", [PolicySimulatorRow("S", "I", ["X", "Y"])])', wantErr: "Unsupported component type PolicySimulatorRow" },
  { id: "chg-bad-6", program: 'root = DecisionWorkspace("D", [WorkflowTimeline("Flow", [AmbiguityChoiceCard(99)])])', wantErr: "Unsupported component type AmbiguityChoiceCard" },
  { id: "chg-bad-7", program: " \n\t", wantErr: "OpenUI program is empty" },
  { id: "chg-bad-8", program: 'root = DecisionWorkspace("D", [WorkflowTimeline("Flow", [{type: "element", typeName: "WorkflowStep", props: {}, partial: false, hasDynamicProps: false}])])', wantErr: "WorkflowStep props failed schema validation" },
  { id: "chg-bad-9", program: 'root = DecisionWorkspace("D", [WorkflowTimeline("Flow", [WorkflowStep("S", "A", {bad: "x"})])])', wantErr: "validation failed" },
  { id: "chg-bad-10", program: 'root = DecisionWorkspace("D", [{type: "element", typeName: "ImpactCallout", props: {variant: "info", title: "Shown", summary: "Shown", unexpected: "Dropped model field"}, partial: false}])', wantErr: "ImpactCallout props failed schema validation" },
];
await propose("chg-openui", input.program, true, true);
await propose("chg-zero-amb", undefined, false);
await propose("chg-extra-field", undefined);
await propose("chg-timeline-only", 'root = DecisionWorkspace("Flow Only", [WorkflowTimeline("Steps", [WorkflowStep("S1", "api", "D1")]), ImpactCallout("info", "Invariant", "Preserved")])', false);
for (const tc of badCases) {
  await propose(tc.id, tc.program);
}
const page = await openPage(origin, { link: input.link });
const workspaceRoot = () => page.$(".highbay-change-workspace");
const open = async (changeId) => {
  if (!page.$("#highbay-kanban-board")) {
    page.$("#highbay-nav-changes").click();
    await until(() => page.$("#highbay-kanban-board"), "board did not open");
  }
  await until(() => page.$("#highbay-open-change-" + changeId), "board missing " + changeId);
  page.$("#highbay-open-change-" + changeId).click();
  await until(() => workspaceRoot()?.dataset.changeId === changeId, changeId + " did not open");
};
await until(() => page.$$(".highbay-kanban-card").length === 14, "board did not list all 14 changes");

// 1. Valid OpenUI composition toggles on and renders cleanly.
await open("chg-openui");
await until(() => page.$("#highbay-toggle-openui"), "expected Compare in table toggle");
page.$("#highbay-toggle-openui").click();
await until(() => page.$("#highbay-openui-workspace"), "OpenUI workspace did not mount after toggle");
const card = (await api(origin, "GET", "/changes/chg-openui", undefined, input.guide)).body;
const workspace = page.$("#highbay-openui-workspace");
expect(workspace && workspace.getAttribute("data-composed-for-revision") === card.request_revision && !page.$("#highbay-openui-error"), "expected #highbay-openui-workspace to render valid OpenUI composition");
for (const want of ["Refund Threshold Decision Studio", "Tax Inclusion Matrix", "Borderline $48 order + $4 tax", "Auto-approved (< $50 subtotal)", "Subtotal keeps tax fluctuations out of approval routing.", "Refund Execution Flow", "Tenant Isolation Invariant"]) {
  expect(workspace.textContent.includes(want), "OpenUI workspace missing expected content " + JSON.stringify(want));
}

// 2. OpenUI renders More info explanations, uncovered checklist questions below the table,
//    inline Retry on 503 (preserving local choice across re-reads), custom answer input,
//    and transparent auto-sync + take-back without "In the plan" badges.
const q1 = "chg-openui-ambiguity-01";
const q2 = "chg-openui-ambiguity-02";
expect(page.$("#highbay-question-" + q2), "uncovered question 2 vanished in Compare in table view");
page.$('[data-ambiguity-id="' + q2 + '"][data-option="Original payment"]').click();

const openuiInfoBtn = workspace.querySelector("#highbay-openui-info-btn-" + q1);
expect(openuiInfoBtn && workspace.querySelector("#highbay-custom-answer-" + q1),
       "OpenUI card omitted More info toggle or inline custom answer input");
openuiInfoBtn.click();
await until(
  () => workspace.querySelector("#highbay-openui-info-" + q1) &&
        !workspace.querySelector("#highbay-openui-info-" + q1).hasAttribute("hidden") &&
        workspace.textContent.includes("Tax-inclusive caps vary by state."),
  "OpenUI More info toggle did not reveal explanation"
);

const draftMatch = workspace.querySelector('[data-openui-option="subtotal_only"]');
const draftMismatch = workspace.querySelector('[data-openui-option="total_with_tax"]');
expect(!draftMatch.textContent.includes("In the plan") && !draftMismatch.textContent.includes("In the plan"),
       "OpenUI choice leaked obsolete In the plan badge");
await control(origin, "reply", {
  key: "POST /team/messages",
  status: 503,
  body: { id: "e503", name: "team_unavailable", message: "Chorus temporarily unreachable.", temporary: true, timeout: false, fault: true },
});
draftMismatch.click();
await until(
  () => workspace.querySelector("#highbay-retry-question-" + q1),
  "OpenUI view omitted inline Retry button when POST /team/messages returned 503"
);
// Navigate to Board and back so GET /changes/chg-openui runs while Retry is pending; local choice must survive.
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-kanban-board"), "board did not open");
page.$("#highbay-open-change-chg-openui").click();
await until(() => page.$("#highbay-toggle-openui"), "chg-openui did not reopen");
if (!page.$("#highbay-openui-workspace")) {
  page.$("#highbay-toggle-openui").click();
  await until(() => page.$("#highbay-openui-workspace"), "OpenUI did not remount");
}
page.$("#highbay-openui-workspace").querySelector("#highbay-retry-question-" + q1).click();
await until(
  () =>
    page.$("#highbay-confirm-intent")?.disabled &&
    page.text("#highbay-agree-bar").includes("Updating plan") &&
    page.sent("POST", "/team/messages").filter((r) => r.status === 201).length === 1,
  "OpenUI Retry did not re-send non-draft option and hold Agree disabled"
);
const revision = page.sent("POST", "/team/messages").find((r) => r.status === 201).body;
expect(revision.to === "guide" && revision.context.type === "revise_answers" &&
       revision.context.value.change_id === "chg-openui" &&
       revision.context.value.answers[q1] === "total_with_tax",
       "unexpected revise_answers payload after Retry: " + JSON.stringify(revision));

page.$("#highbay-openui-workspace").querySelector('[data-openui-option="subtotal_only"]').click();
await until(
  () =>
    page.sent("POST", "/team/messages").filter((r) => r.status === 201).length === 2 &&
    page.$("#highbay-confirm-intent") &&
    !page.$("#highbay-confirm-intent").disabled,
  "reverting to draft_option did not clear pending_answers and re-enable Agree"
);

// 3. Editing an example surfaces #highbay-openui-local-edit-notice and saves on Agree.
expect(!page.$("#highbay-openui-local-edit-notice"), "unexpected local-edit notice before editing examples");
page.$("#highbay-edit-example-check_01").click();
await until(() => page.$('input[data-example-id="check_01"][data-field="expected_outcome"]'), "inline example input did not open");
page.type(page.$('input[data-example-id="check_01"][data-field="expected_outcome"]'), "Auto-approved with audit log");
await until(() => page.$("#highbay-openui-local-edit-notice"), "expected #highbay-openui-local-edit-notice after editing example locally");

page.$("#highbay-confirm-intent").click();
await until(() => page.sent("POST", "/changes/confirm").length === 1, "Agree did not send confirm_intent");
const sent = page.sent("POST", "/changes/confirm")[0].body;
expect(sent.answers["chg-openui-ambiguity-01"] === "subtotal_only" && sent.examples[0].expected_outcome === "Auto-approved with audit log", "confirm_intent did not send the OpenUI answer and edited example: " + JSON.stringify(sent));

// 4. Every invalid composition falls back to the standard questions & examples.
const skewed = (await api(origin, "GET", "/changes/chg-bad-3", undefined, input.guide)).body;
skewed.ui_composition.composed_for_revision = "rev-stale-mismatch";
await control(origin, "reply", { key: "GET /changes/chg-bad-3", status: 200, body: skewed });
for (const tc of badCases) {
  await open(tc.id);
  const errEl = page.$("#highbay-openui-error");
  const errDetails = errEl && errEl.querySelector("details.highbay-details");
  expect(errEl && errDetails && errDetails.textContent.includes(tc.wantErr) && !page.$("#highbay-openui-workspace"),
         "case " + tc.id + " did not render #highbay-openui-error (" + tc.wantErr + ")");
  expect(workspaceRoot().querySelector('[data-ambiguity-id="' + tc.id + '-ambiguity-01"][data-option="total_with_tax"]'),
         "case " + tc.id + " broke standard question fallback");
}

// 5. An answer carrying an undeclared field is refused at the response boundary.
const extra = (await api(origin, "GET", "/changes/chg-extra-field", undefined, input.guide)).body;
extra.unexpected_wire_field = "must be rejected by generated schema";
await control(origin, "reply", { key: "GET /changes/chg-extra-field", status: 200, body: extra });
await open("chg-extra-field").catch(() => {});
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-open-change-chg-extra-field"), "board missing chg-extra-field");
await control(origin, "reply", { key: "GET /changes/chg-extra-field", status: 200, body: extra });
page.$("#highbay-open-change-chg-extra-field").click();
await until(() => page.$("#highbay-change-open-error"), "an answer with an undeclared field was accepted");
expect(page.text("#highbay-change-open-error").includes("did not match its declared result"), "the refused answer was not flagged");

// 6. A timeline-only composition renders when toggled on.
await open("chg-timeline-only");
await until(() => page.$("#highbay-toggle-openui"), "expected Compare in table toggle on chg-timeline-only");
page.$("#highbay-toggle-openui").click();
await until(() => page.$("#highbay-openui-workspace"), "timeline-only OpenUI did not render");
const timeline = page.$("#highbay-openui-workspace");
expect(timeline && timeline.textContent.includes("Model-Proposed Illustration"), "expected Model-Proposed Illustration badge");
page.close();
`)
}
