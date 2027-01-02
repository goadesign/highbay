// These tests open evaluated designs through the same browser routes a developer uses.
package controlplane

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestViewsPageWalksEvaluatedPaths drives the saved case, parallel group, and
// alternate branch through the real proposal and snapshot handlers. It keeps
// the original branch when a revision arrives during reading or while the
// person writes a question.
func TestViewsPageWalksEvaluatedPaths(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{}
	team.send = func(_ context.Context, input *genhighbay.SendTeamMessagePayload) (*genhighbay.TeamMessage, error) {
		post := fixtureTeamMessage(input.Text)
		team.mu.Lock()
		defer team.mu.Unlock()
		post.Seq = len(team.conversation.Messages) + 1
		post.ID = fmt.Sprintf("%s:%d", fixtureTeamChannel, post.Seq)
		post.SentAtMs = int64(post.Seq)
		team.conversation.Messages = append(team.conversation.Messages, post)
		return post, nil
	}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: team}})
	guide := asCaller(pageOwner, CallerGuide)
	evaluation := baseStudioSystemEval()
	evaluation.Decisions, evaluation.ModelJSON = nil, ""
	flow := evaluation.Flows[0]
	flow.Title = "Review `@all` alerts & decide on rollback"
	first, finished := flow.Steps[0], flow.Steps[1]
	inspectLogs, inspectDeploy, refused := *finished, *finished, *finished
	inspectLogs.Key, inspectLogs.Summary, inspectLogs.IsOutcome = "read_logs", "Read recent errors", false
	inspectDeploy.Key, inspectDeploy.Summary, inspectDeploy.IsOutcome = "read_deploy", "Check the latest deployment", false
	finished.After = []string{inspectLogs.Key, inspectDeploy.Key}
	refused.Key, refused.Summary, refused.BranchLabel = "approval_expired", "Ask for another approval", new("Approval expired")
	flow.Steps = []*genhighbay.StudioFlowStep{first, &inspectLogs, &inspectDeploy, finished, &refused}
	flow.Branches = []*genhighbay.StudioFlowBranch{{Label: *refused.BranchLabel, StepKeys: []string{refused.Key}}}
	flow.Examples = []*genhighbay.StudioFlowExample{{
		Key: "roll_back", Title: "Responder approves the rollback", Input: "Errors rose after the deploy.",
		Expect: "The team sees the rollback complete.", VerificationKind: "deterministic",
		StepValues: map[string]string{inspectLogs.Key: "The error rate doubled."},
	}}
	// The saved evaluation groups steps that can run together. The page reads
	// those groups and the alternate path without constructing another graph.
	tick := func(index int, branch, example *string, steps ...*genhighbay.StudioFlowStep) *genhighbay.TraceTick {
		value := &genhighbay.TraceTick{FlowKey: flow.Key, TickIndex: index, BranchLabel: branch, ExampleKey: example}
		for _, step := range steps {
			value.Steps = append(value.Steps, &genhighbay.TraceStepCue{StepKey: step.Key, C4EdgeKeys: []string{}})
		}
		return value
	}
	caseKey := &flow.Examples[0].Key
	evaluation.TraceTicks = []*genhighbay.TraceTick{
		tick(0, nil, caseKey, first), tick(1, nil, caseKey, &inspectLogs, &inspectDeploy), tick(2, nil, caseKey, finished),
		tick(0, refused.BranchLabel, nil, first), tick(1, refused.BranchLabel, nil, &refused),
	}
	authored := map[string]string{
		"design/stories/incidents.go":    "package stories // walk\n",
		"docs/design/boundary/report.md": "# System boundary\n\nThe responder decides whether to roll back.",
		"docs/design/index.md":           "# Rollback design\n\nThe first step checks the latest deployment.",
	}
	op := seedStudioAuthoredRefreshOp(t, cp, pageOwner, strings.Repeat("a", 32), "walk", evaluation, authored)
	card, err := proposeWithBriefFixture(t, cp, guide, "Check two signals before rolling back.", &genhighbay.ProposeChangePayload{
		ChangeID:         "walk-rollback",
		StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	ps := startPageServer(t, cp)
	ps.act("answer-walk", func() {
		team.mu.Lock()
		defer team.mu.Unlock()
		for _, item := range []struct {
			words   string
			replyTo *int
		}{
			{"The incident owner can renew the approval.", new(2)},
			{"The report keeps the original expiry time.", new(1)},
			{"The next team meeting is on Thursday.", nil},
		} {
			reply := fixtureTeamMessage(item.words)
			reply.Seq = len(team.conversation.Messages) + 1
			reply.ID = fmt.Sprintf("%s:%d", fixtureTeamChannel, reply.Seq)
			reply.SentAtMs = int64(reply.Seq)
			reply.Sender, reply.SenderRole, reply.ReplyTo = "architect", "guide", item.replyTo
			team.conversation.Messages = append(team.conversation.Messages, reply)
		}
	})
	ps.act("revise-walk", func() {
		nextEvaluation, nextFlow := *evaluation, *flow
		nextFlow.Title = "Review the current deployment"
		nextEvaluation.Flows = []*genhighbay.StudioFlow{&nextFlow}
		nextOp := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("b", 32), "revised-walk", &nextEvaluation)
		_, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
			RevisionNote:     "Rename the flow after reviewing the deployment.",
			StoryRefreshOpID: &nextOp, Analysis: studioCP1RevisionAnalysis(card.Examples),
		})
		assert.NoError(t, err)
	})
	runPageScript(t, ps, map[string]any{
		"change": card.ChangeID, "revision": card.RequestRevision,
		"subject": flow.Title + " · " + *refused.BranchLabel, "channel": fixtureTeamChannel,
	}, `
const page = await openPage(origin, { link: input.link, search: "?change=" + input.change + "&revision=" + input.revision });
const button = (text) => page.$$("main button").find((entry) => entry.textContent.trim().startsWith(text));
const walk = await until(() => page.$$("main a").find((entry) => entry.textContent.trim().startsWith("Walk the design")),
  "the proposal did not offer the walk");
walk.click();
await until(() => page.text(".walk-case").includes("The team sees the rollback complete."), "the walk omitted the selected case outcome");
const parallel = await until(() => page.$('ul[aria-label="Steps that run in parallel"]'), "the walk serialized simultaneous steps");
expect(parallel.children.length === 2 && parallel.textContent.includes("Read recent errors") &&
  parallel.textContent.includes("Check the latest deployment"), "the parallel group displayed the wrong steps");
expect(page.text("main").includes("After both preceding steps"), "the join omitted its dependencies");
button("Approval expired").click();
await until(() => page.text("main").includes("Ask for another approval"), "the branch without an example did not open");
expect(!page.text("main").includes("Read recent errors"), "the branch displayed steps from the example path");
const search = page.win.location.search;
const query = new page.win.URLSearchParams(search);
expect(query.get("revision") === input.revision && query.get("branch") === "Approval expired", "the walk lost its exact address");
expect(page.sent("POST", "/changes/confirm").length === 0, "reading the walk agreed to a proposal");
const boundaryLink = page.$$("main a[data-proposal-link]").find(link => link.textContent.trim() === "System boundary");
expect(boundaryLink?.dataset.proposalLink === "true", "System boundary did not offer a return to the exact branch");
const scrollRoot = page.win.document.scrollingElement ?? page.win.document.documentElement;
scrollRoot.scrollTop = 185;
boundaryLink.click();
await until(() => page.text("main").includes("The responder decides whether to roll back."), "Walk did not open the System boundary");
expect(page.$$("main a[data-proposal-link]").filter(link => link.textContent.trim() === "Design doc").length === 1,
  "the boundary should offer one Design doc link");
const doc = page.$$("main a[data-proposal-link]").find(link => link.textContent.trim() === "Design doc");
doc.click();
await until(() => page.$('main[data-view="inspect"][data-section="document"]'), "the saved Design doc did not open");
page.win.history.back();
await until(() => page.win.document.activeElement?.textContent.trim() === "Design doc",
  "Back from Design doc did not return focus to its launching link");
page.win.history.back();
await until(() => page.win.document.activeElement?.textContent.trim() === "System boundary",
  "Back from System boundary did not return focus to its launching link");
expect(page.win.location.search === search && scrollRoot.scrollTop === 185,
  "Back did not restore the branch address and reading position");
const storage = page.win.localStorage;
const returnLink = page.$$("main a[data-proposal-link]").find(link => link.textContent.trim() === "Design doc");
scrollRoot.scrollTop = 238;
returnLink.click();
await until(() => page.$('main[data-view="inspect"][data-section="document"]'), "the Walk Design doc did not open");
const updates = "GET /change-updates";
await control(origin, "hold", { key: updates });
const reopened = await openPage(origin, { search, storage });
await until(() => reopened.text("main").includes("Ask for another approval"), "reloading lost the selected alternate branch");
const ask = () => reopened.$$("main button").find((entry) => entry.textContent === "Ask the Architect");
(await until(ask, "the saved branch did not offer a question")).click();
const textarea = await until(() => reopened.$(".proposal-feedback textarea"), "the branch question did not open");
const firstQuestion = "Which expiry time does the report show?";
reopened.type(textarea, firstQuestion);
reopened.$(".proposal-feedback button[type=submit]").click();
await until(() => reopened.text(".proposal-feedback").includes(firstQuestion), "the first question did not appear on the branch");
(await until(ask, "the first question hid the question opener")).click();
const nextQuestion = await until(() => reopened.$(".proposal-feedback textarea"), "the second question did not open");
const words = "Show who may renew this approval.\n".repeat(100).slice(0, 3000);
reopened.type(nextQuestion, words);
const questionHelp = reopened.text(".proposal-feedback .row-request-help");
expect(questionHelp.includes("“Approval expired” branch") && !questionHelp.includes(input.subject),
  "the question should identify the branch without repeating the flow title");
await control(origin, "wait-held", { key: updates });
await control(origin, "act", { key: "revise-walk" });
const send = reopened.$(".proposal-feedback button[type=submit]");
expect(!send.disabled, "the stale browser already saw the newer proposal");
send.click();
await until(() => reopened.$$(".proposal-feedback button").filter((button) =>
  button.textContent.trim() === "View question in Project channel").length === 2,
  "the second question on the original revision was not sent");
const posted = reopened.sent("POST", "/team/messages");
expect(posted.length === 2 && posted[0].body.text === firstQuestion &&
  posted[1].body.to === "guide" && posted[1].body.text === words,
  "the questions did not send the exact person's words once each to the Architect");
const note = posted[1].body.context;
expect(note.type === "design_note" && note.value.quotation === input.subject,
  "the question lost the original branch subject after another proposal was saved");
const reference = new reopened.win.URL(note.value.reference.slice("Design in view: ".length), origin).searchParams;
expect(reference.get("revision") === input.revision && reference.get("version") === "saved" &&
  reference.get("branch") === query.get("branch") && reference.get("flow") === query.get("flow"),
  "the question did not keep the reviewed revision and exact branch");
expect(reopened.sent("POST", "/changes/" + input.change + "/design-change-requests").length === 0,
  "asking a question submitted a change request");
await control(origin, "act", { key: "answer-walk" });
await control(origin, "release", { key: updates });
const savedAddress = new reopened.win.URLSearchParams(search);
savedAddress.set("version", "saved");
page.win.history.back();
await until(() => page.win.document.activeElement?.textContent.trim() === "Design doc",
  "Back after a revision did not restore the original Walk link");
const returnedAddress = new page.win.URLSearchParams(page.win.location.search);
returnedAddress.sort();
savedAddress.sort();
expect(returnedAddress.toString() === savedAddress.toString(), "Back did not pin the earlier branch address");
expect(scrollRoot.scrollTop === 238, "Back did not restore the earlier branch scroll");
expect(page.text("main").includes("Ask for another approval") &&
  page.text(".workspace-earlier-action") === "Earlier version Go to latest" &&
  !page.$("main [data-primary-action]"), "Back did not reopen the read-only earlier Walk");
page.close();
const questionStorage = reopened.win.localStorage;
reopened.close();
const earlier = await openPage(origin, { search: "?" + reference.toString(), storage: questionStorage });
await until(() => earlier.text("main").includes("Ask for another approval"), "the earlier link did not keep its branch");
expect(earlier.text(".workspace-earlier-action") === "Earlier version Go to latest" &&
  !earlier.$("main [data-primary-action]"),
  "an earlier Walk must remain read-only");
const savedBoundary = earlier.$$("main a[data-proposal-link]").find(link => link.textContent.trim() === "System boundary");
expect(new earlier.win.URL(savedBoundary.href).searchParams.get("revision") === input.revision,
  "System boundary on an earlier Walk must keep the saved revision");
await until(() => earlier.text(".proposal-feedback").includes("The incident owner can renew the approval."),
  "reopening the exact branch lost the Architect's reply");
const threadLinks = earlier.$$(".proposal-feedback button").filter((button) =>
  button.textContent.trim() === "View question in Project channel");
expect(threadLinks.length === 2, "both questions should link to their original posts");
const firstThread = threadLinks[0].closest(".row-request").textContent;
const secondThread = threadLinks[1].closest(".row-request").textContent;
expect(firstThread.includes(firstQuestion) && firstThread.includes("The report keeps the original expiry time.") &&
  !firstThread.includes("The incident owner can renew the approval."), "the first question showed the wrong thread");
expect(secondThread.includes("Show who may renew this approval.") && secondThread.includes("The incident owner can renew the approval.") &&
  !secondThread.includes("The report keeps the original expiry time."), "the second question showed the wrong thread");
expect(!earlier.text(".proposal-feedback").includes("The next team meeting is on Thursday."),
  "an unthreaded message appeared beside the question");
threadLinks[1].focus();
threadLinks[1].click();
await until(() => earlier.win.document.activeElement?.id === "channel-message-" + input.channel + ":2",
  "the question link did not focus the exact original post in Project channel");
await until(() => earlier.text(".workspace-channel").includes("The next team meeting is on Thursday."),
  "Project channel did not show the conversation around that post");
earlier.$(".dp-close").click();
await until(() => earlier.win.document.activeElement === threadLinks[1],
  "closing Project channel did not restore focus to the question that opened it");
expect(!earlier.$$(".proposal-feedback button").some((entry) => entry.textContent === "Request a change"),
  "the earlier proposal let the reader submit a change to that revision");
earlier.close();
const live = await openPage(origin, { search, storage });
await until(() => live.text("main").includes("Review the current deployment"), "ordinary Walk navigation did not follow the latest proposal");
const liveAddress = new live.win.URLSearchParams(live.win.location.search);
expect(liveAddress.get("revision") !== input.revision && !liveAddress.has("version"),
  "a live Walk link was incorrectly pinned to the earlier proposal");
live.close();
`)
}

// TestViewsPageReviewsEmbeddedFiles opens the saved proposal and checks that
// the same revision and asset previews are shown after reopening its review.
func TestViewsPageReviewsEmbeddedFiles(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(pageOwner, CallerGuide)
	files := map[string]string{
		"go.mod": "module example.com/studio\n",
		"design/stories/orders.go": `package stories

import "embed"

//go:embed policy.md lookup.data rules.yaml templates/*.txt
var assets embed.FS
`,
	}
	assets := t.TempDir()
	assetFiles := map[string]string{
		"design/stories/policy.md":   "Show the order number.\n",
		"design/stories/lookup.data": "\x00\xff",
		"design/stories/rules.yaml":  "policy:\n  include_order_number: true\n",
	}
	for index := range 13 {
		assetFiles[fmt.Sprintf("design/stories/templates/reply-%02d.txt", index+1)] = "Include the order number.\n"
	}
	writeWorkspaceFiles(t, assets, assetFiles)
	root, err := os.OpenRoot(assets)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, root.Close()) })
	source := designeval.SourceFromRoot(root)
	names, err := designeval.EmbeddedDesignPaths(t.Context(), files, source, "design")
	require.NoError(t, err)
	prepared, err := cp.cards.prepareDesignTree(t.Context(), files, "design", embeddedDesignInputs{names: names, source: source})
	require.NoError(t, err)
	op := seedStudioAuthoredRefreshOp(t, cp, pageOwner, strings.Repeat("e", 32), "embed", baseStudioSystemEval(), files)
	ws, dev, ino := cp.currentWorkspaceTarget()
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes[storyRefreshKey{owner: pageOwner, workspaceDir: ws, workspaceDev: dev, workspaceIno: ino}].prepared = prepared
	cp.storyRefreshMu.Unlock()
	card, err := proposeWithBriefFixture(t, cp, guide, "Show the order number.", &genhighbay.ProposeChangePayload{
		ChangeID: "order-number", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	ps := startPageServer(t, cp)
	runPageScript(t, ps, map[string]any{"change": card.ChangeID, "revision": card.RequestRevision}, `
const page = await openPage(origin, { link: input.link, search: "?change=" + input.change + "&revision=" + input.revision });
const review = await until(() => page.$$('nav[aria-label="Design studio"] a').find((entry) => entry.textContent.trim() === "Before and after"), "the first proposal did not offer the Before and after tab");
review.click();
await until(() => page.text("main").includes("design/stories/policy.md"), "Before and after did not list the Markdown file");
expect(page.$('nav[aria-label="Design studio"] [aria-current="page"]')?.textContent.trim() === "Before and after", "the review tab was not selected");
const files = page.$$(".change-card");
expect(files.some((entry) => entry.textContent.includes("Show the order number.")), "the Markdown preview was missing");
const yaml = files.find((entry) => entry.textContent.includes("design/stories/rules.yaml"));
expect(yaml?.querySelector("pre")?.textContent.includes("\n  include_order_number: true"), "the YAML preview lost its indentation");
expect(files.length === 16, "the review did not show all of the embedded files");
const binary = files.find((entry) => entry.textContent.includes("design/stories/lookup.data"));
expect(binary !== undefined && binary.textContent.includes("2 bytes") && !binary.querySelector(".change-card-body"), "the binary file should only show metadata");
const reopened = await openPage(origin, { search: page.win.location.search, storage: page.win.localStorage });
await until(() => reopened.text("main").includes("design/stories/policy.md"), "reloading lost the asset review");
expect(new reopened.win.URLSearchParams(reopened.win.location.search).get("revision") === input.revision, "the asset review reopened on the wrong revision");
reopened.close();
page.close();
`)
}

// TestViewsPageReadsExactContracts keeps the agreed operation address usable
// while the next proposal is stale and a separate brief has no evaluation.
func TestViewsPageReadsExactContracts(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	guide, user := asCaller(pageOwner, CallerGuide), asCaller(pageOwner, CallerUser)
	pending := mustPropose(t, cp, guide, "draft", "Draft a follow-up", refundAnalysis("Draft a follow-up"))

	evaluation := baseStudioSystemEval()
	evaluation.Decisions = nil
	service := evaluation.ServiceContracts[0]
	service.Title, service.DocFile = "Intake", new("docs/design/intake.md")
	service.Methods = []*genhighbay.StudioMethod{
		{
			Name: "Ingest", Kind: "http", ExposureKey: "http/Ingest", DocSymbol: "intake.Ingest",
			Access: []*genhighbay.StudioContractAccess{}, Callers: []*genhighbay.StudioMethodCaller{}, Errors: []*genhighbay.StudioContractError{},
			Wire: &genhighbay.StudioMethodWire{Routes: []*genhighbay.StudioMethodRoute{{Verb: "POST", Path: "/incidents"}},
				RequestFields: []*genhighbay.StudioWireField{}, Responses: []*genhighbay.StudioWireResponse{}},
		},
		{
			Name: "Ingest", Kind: "grpc", ExposureKey: "grpc/Ingest", DocSymbol: "intake.Ingest",
			Access: []*genhighbay.StudioContractAccess{}, Callers: []*genhighbay.StudioMethodCaller{}, Errors: []*genhighbay.StudioContractError{},
			Wire: &genhighbay.StudioMethodWire{ProtocolMethod: new("IncidentIntake/Ingest"),
				RequestFields: []*genhighbay.StudioWireField{}, Responses: []*genhighbay.StudioWireResponse{{
					Code: new(0), Fields: []*genhighbay.StudioWireField{},
				}}},
		},
	}
	authored := map[string]string{
		"design/stories/incidents.go": "package stories // agreed\n",
		"docs/design/intake.md":       "## Purpose\n\nCollect incident reports.\n\n## Failed reports\n\nReject a report without an incident ID.",
	}
	op := seedStudioAuthoredRefreshOp(t, cp, pageOwner, strings.Repeat("a", 32), "agreed", evaluation, authored)
	first, err := proposeWithBriefFixture(t, cp, guide, "Record incidents.", &genhighbay.ProposeChangePayload{
		ChangeID: "incident", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	agreed, err := confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision,
		Answers: map[string]string{}, Examples: first.Examples, WaiveSkeptic: true,
	})
	require.NoError(t, err)
	updated := baseStudioSystemEval()
	updated.Decisions = nil
	updated.Flows[0].Steps[0].Summary = "Priority alert webhook arrives."
	updatedService, grpcMethod := *service, *service.Methods[1]
	wire := *grpcMethod.Wire
	wire.ProtocolMethod = new("IncidentIntake/IngestPriority")
	grpcMethod.Wire = &wire
	updatedService.Methods = []*genhighbay.StudioMethod{service.Methods[0], &grpcMethod}
	updated.ServiceContracts[0] = &updatedService
	authored["design/stories/incidents.go"] = "package stories // pending\n"
	newOp := seedStudioAuthoredRefreshOp(t, cp, pageOwner, strings.Repeat("b", 32), "pending", updated, authored)
	revision := studioCP1RevisionAnalysis(agreed.Examples)
	revision.Summary = "Record severe incidents"
	newer, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
		RevisionNote: revision.Summary, Analysis: revision, StoryRefreshOpID: &newOp,
	}))
	require.NoError(t, err)
	require.NotNil(t, newer.ProposedRevision)
	const refreshFailure = "The committed gen/highbay_imports.json is invalid. Restore it from generated output or regenerate the project's code, commit the result, and check the design again."
	seedFailedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("c", 32), studioRefreshError, refreshFailure)
	snapshot, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &agreed.ChangeID, RequestRevision: &agreed.RequestRevision,
	})
	require.NoError(t, err)
	require.Equal(t, "confirmed", snapshot.SubjectKind)
	require.Len(t, snapshot.ServiceContracts[0].Methods, 2)
	ps := startPageServer(t, runningDesignPageFixture{ControlPlane: cp, change: agreed})
	ps.act("request-while-refresh-failed", func() {
		_, err := cp.SubmitDesignChangeRequest(user, &genhighbay.SubmitDesignChangeRequestPayload{
			ChangeID: agreed.ChangeID, RequestRevision: newer.ProposedRevision.RequestRevision, IdempotencyKey: "clarify-severe-incidents",
			Subject: &genhighbay.DesignChangeSubject{Target: genhighbay.NewDesignChangeTargetScope(&genhighbay.DesignChangeScope{})},
			Text:    "Clarify which incident reports need priority.",
		})
		assert.NoError(t, err)
	})
	runPageScript(t, ps, map[string]any{
		"change": agreed.ChangeID, "agreed": agreed.RequestRevision, "newer": newer.ProposedRevision.RequestRevision,
		"draft": pending.ChangeID, "draftRevision": pending.RequestRevision, "refreshFailure": refreshFailure,
	}, `
const base = "?change=" + input.change + "&revision=";
const page = await openPage(origin, { link: input.link });
const build = await until(() => page.$$('section[aria-label="In the build"] a').find((link) => link.textContent.trim() === "Open build"),
  "the project did not link to the active build");
expect(build.search === "?change=" + input.change, "the single-agreement build lost its short address");
build.click();
const included = await until(() => page.$('.build-membership a'), "the build did not link to its saved agreement");
const agreement = new page.win.URLSearchParams(included.search);
expect(agreement.get("change") === input.change && agreement.get("revision") === input.agreed,
  "the build rail linked to a different agreement");
expect(!page.$$('main a').some((link) => link.textContent.trim() === "Read the update"),
  "the build offered an update whose design check failed");
const waiting = await openPage(origin, { search: base + input.newer, storage: page.win.localStorage });
const checkLink = () => waiting.$$("main button").find((button) => button.textContent.trim() === "View design checks");
const checks = await until(checkLink,
  "the waiting proposal did not offer its design checks");
checks.click();
await until(() => waiting.text("[data-detail-pane]").includes(input.refreshFailure), "Agreement did not explain the failed refresh");
expect(!waiting.text("[data-detail-pane]").includes("doesn't compile"), "Agreement mislabelled the refresh as a compile error");
waiting.$('button[aria-label="Close Design checks"]').click();
await control(origin, "act", { key: "request-while-refresh-failed" });
await until(() => waiting.text("main").includes("History · 1 pending"), "the request did not remain pending during the failed check");
expect(!waiting.$('main[data-ready-walk="true"]'), "the pending request opened the preview while the failed check needed action");
expect(checkLink(), "the pending request hid the failed check");
checkLink().click();
await until(() => waiting.text("[data-detail-pane]").includes(input.refreshFailure), "the pending request replaced the failed-check explanation");
waiting.$('button[aria-label="Close Design checks"]').click();
const previous = await until(() => waiting.$$("main button").find((button) => button.textContent.trim() === "Read agreed design"),
  "the waiting proposal did not offer its agreement");
previous.click();
await until(() => waiting.win.location.search === base + input.agreed + "&version=saved", "the waiting proposal opened a different agreement");
waiting.close();
const agreedContracts = await openPage(origin, { search: base + input.agreed + "&version=saved&view=contracts&service=intake", storage: page.win.localStorage });
await until(() => agreedContracts.$('main[data-section="contracts"]') || agreedContracts.$('main [role="alert"]'), "the page did not resolve the agreement");
expect(agreedContracts.$('main[data-section="contracts"]'), "the agreement did not open: " + agreedContracts.text("main"));
expect(agreedContracts.text("main").includes("Earlier version · Go to latest"), "the saved agreement did not show its history context");
const grpc = await until(() => agreedContracts.$$("main a").find((entry) => {
  const label = entry.querySelector(".ct-row-name");
  return (label ? label.textContent : entry.textContent).trim() === "Ingest · gRPC";
}),
  "the earlier agreement lost its gRPC exposure while a proposal waited");
grpc.click();
await until(() => agreedContracts.text("main").includes("IncidentIntake/Ingest"), "the gRPC operation did not open");
expect(agreedContracts.text("main").includes("OK (0)"), "the gRPC result did not label its status");
expect(!agreedContracts.text("main").includes("POST /incidents") && !agreedContracts.text("main").includes("IngestPriority"),
  "gRPC displayed the HTTP wire mapping or the newer revision");
const search = agreedContracts.win.location.search;
const query = new agreedContracts.win.URLSearchParams(search);
expect(query.get("revision") === input.agreed && query.get("version") === "saved" &&
  query.get("exposure") === "grpc/Ingest", "the contract link lost its agreement or transport");
const reopened = await openPage(origin, { search, storage: page.win.localStorage });
await until(() => reopened.text("main").includes("IncidentIntake/Ingest"), "the exact contract did not reopen");
const doc = reopened.$$("main a").find((entry) => entry.textContent.trim() === "Read in Design doc");
doc.click();
const section = await until(() => reopened.$$("main a").find((entry) => entry.textContent.trim() === "Failed reports"),
  "the addressed design document did not expose its sections");
section.click();
await until(() => reopened.win.document.activeElement.id === "design-section-failed-reports", "the section link did not focus its heading");
expect(reopened.win.location.search.includes("revision=" + input.agreed), "the document section lost its agreement");
const format = (label) => reopened.$$(".doc-mode a").find((entry) => entry.textContent === label);
format("Markdown").click();
await until(() => reopened.win.document.activeElement.id === "design-section-failed-reports" &&
  reopened.win.document.activeElement.closest("pre"), "Markdown did not keep the focused section");
format("Document").click();
await until(() => reopened.win.document.activeElement.id === "design-section-failed-reports" &&
  reopened.win.document.activeElement.matches("h2, h3"), "the section was lost when returning to the rendered document");
const passage = reopened.$$("article p").find((paragraph) => paragraph.textContent === "Reject a report without an incident ID.");
const selection = reopened.win.getSelection();
const range = reopened.win.document.createRange();
range.selectNodeContents(passage);
selection.removeAllRanges();
selection.addRange(range);
reopened.win.document.dispatchEvent(new reopened.win.Event("selectionchange"));
const ask = await until(() => reopened.$$("article button").find((button) => button.textContent === "Ask Architect"),
  "selecting a document passage did not offer an Architect question");
ask.click();
const question = await until(() => reopened.$('textarea[aria-label="Question"]'), "the question composer did not open");
reopened.type(question, "Where does the incident ID come from?");
reopened.$("button[form=workspace-design-note-form]").click();
await until(() => reopened.text("#highbay-workspace-status") === "Question sent to the Architect.", "the question was not sent");
const posted = reopened.sent("POST", "/team/messages");
expect(posted.length === 1, "the Architect question was posted more than once");
const message = posted[0].body;
expect(message.to === "guide" && message.text === "Where does the incident ID come from?",
  "the request text did not preserve exactly the person's question to the Architect");
expect(message.context?.type === "design_note" &&
  message.context.value.quotation === "Reject a report without an incident ID.", "the typed design note lost the selected passage");
const documentReference = message.context.value.reference;
expect(documentReference.startsWith("Design document: "), "the note did not identify a design document");
const documentURL = new reopened.win.URL(documentReference.slice("Design document: ".length), origin);
const documentQuery = documentURL.searchParams;
expect(documentURL.pathname === "/views" && documentQuery.get("change") === input.change &&
  documentQuery.get("revision") === input.agreed && documentQuery.get("version") === "saved" &&
  documentQuery.get("view") === "document" && documentQuery.get("file") === "docs/design/intake.md" &&
  documentQuery.get("section") === "failed-reports", "the question did not link the exact section in the saved document");
expect(reopened.win.location.search.includes("revision=" + input.agreed), "asking changed the addressed revision");
reopened.close();
agreedContracts.close();
const stale = await openPage(origin, { search: base + input.newer + "&view=contracts&service=intake&exposure=grpc%2FIngest", storage: page.win.localStorage });
await until(() => stale.text("main").includes("Showing the last evaluated design") &&
  stale.text("main").includes("IncidentIntake/IngestPriority"), "the stale draft hid its last evaluated contract");
expect(stale.text("main").includes(input.refreshFailure), "reopening the proposal lost the failed action");
expect(!stale.text("main").includes("doesn't compile"), "Studio mislabelled the refresh as a compile error");
stale.close();
const draft = await openPage(origin, { search: "?change=" + input.draft + "&revision=" + input.draftRevision + "&view=contracts", storage: page.win.localStorage });
await until(() => draft.text("main").includes("Contracts appear once Highbay has checked this design"), "a never-evaluated proposal did not say contracts follow the check");
expect(!draft.text("main").includes("This design has no service contracts"), "a never-evaluated proposal claimed there are no contracts");
draft.close();
page.close();
`)
}

// TestViewsPageKeepsDocumentEdits reads the editor's accepted words from the
// real Change Card and keeps generated text read-only in Markdown.
func TestViewsPageKeepsDocumentEdits(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(pageOwner, CallerGuide)
	evaluation := baseStudioSystemEval()
	const questionPrompt = "When should customers receive delivery updates?"
	evaluation.Decisions = []*genhighbay.StudioDecision{{
		Key:     "notify_delay",
		FlowKey: evaluation.Flows[0].Key,
		Prompt:  questionPrompt,
		Options: []*genhighbay.StudioDecisionOption{{
			Label: "After 15 minutes", NoStructuralChange: true, Commitment: new("Notify after 15 minutes."),
		}},
	}}
	const file = "docs/design/index.md"
	const generated = "<!-- highbay:generated services -->\nShipping service\n<!-- /highbay:generated -->\n"
	op := seedStudioAuthoredRefreshOp(t, cp, pageOwner, strings.Repeat("d", 32), "editable", evaluation, map[string]string{
		file: "## Delivery updates\n\nNotify the customer after 5 minutes.\n\n" + generated,
	})
	card, err := proposeWithBriefFixture(t, cp, guide, "Explain when a customer gets an update.", &genhighbay.ProposeChangePayload{
		ChangeID:         "delivery",
		StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	ps := startPageServer(t, cp)
	ps.act("open-question", func() {
		assigned, takeErr := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
		if !assert.NoError(t, takeErr) {
			return
		}
		applying, applyingOK := assigned.Work.AsApplying()
		if !assert.True(t, applyingOK) {
			return
		}
		_, reportErr := cp.ReportDesignUpdateAttention(guide, &genhighbay.ReportDesignUpdateAttentionPayload{
			ChangeID: card.ChangeID, UpdateID: applying.UpdateID, RequestRevision: applying.RequestRevision,
			Attention: genhighbay.NewReportedDesignUpdateObstacleOpenedQuestion(
				&genhighbay.ReportedDesignUpdateObstacleBranchOpenedQuestion{QuestionID: "notify_delay"},
			),
		})
		assert.NoError(t, reportErr)
	})
	runPageScript(t, ps, map[string]any{
		"change": card.ChangeID, "revision": card.RequestRevision, "file": file, "generated": generated, "prompt": questionPrompt,
	}, `
const route = "/changes/" + input.change + "/design-updates";
const search = "?" + new URLSearchParams({ change: input.change, revision: input.revision, view: "document", file: input.file });
const page = await openPage(origin, { link: input.link, search });
const pathCopy = () => page.$$("main button").find(button => button.textContent.trim() === "Copy path");
Object.defineProperty(page.win.navigator, "clipboard", { value: undefined, configurable: true });
const copy = await until(() => pathCopy(), "the design document did not offer its path");
copy.focus();
copy.click();
const recovery = await until(() => page.$("#highbay-workspace-editable-file[open]"), "missing clipboard did not open manual copy");
const pathField = recovery.querySelector("textarea");
const opened = page.sent("POST", "/changes/" + input.change + "/design-document/open")[0];
const exactPath = JSON.parse(opened.answer).editable_path;
expect(pathField?.readOnly && pathField.value === exactPath && recovery.textContent.includes("Clipboard access is unavailable"),
  "the person could not recover the exact editable file path");
expect(page.doc.activeElement === pathField && pathField.selectionStart === 0 && pathField.selectionEnd === exactPath.length,
  "opening manual copy did not select the exact path");
recovery.querySelector('button[aria-label="Close Copy file path"]').click();
await until(() => page.doc.activeElement === pathCopy(), "closing manual copy did not return focus to Copy path");
expect(page.sent("POST", "/team/messages").length === 0, "recovering a path sent a project message");
let rejectPath;
Object.defineProperty(page.win.navigator, "clipboard", { configurable: true, value: {
  writeText: () => new Promise((_, reject) => { rejectPath = reject; }),
}});
pathCopy().click();
await until(() => rejectPath, "the deferred clipboard request did not start");
const overview = page.$$("main a").find(link => link.textContent.trim() === "Overview");
overview.click();
await until(() => !pathCopy(), "the proposal overview did not replace the document");
rejectPath(new page.win.DOMException("Clipboard unavailable", "NotAllowedError"));
await new Promise(resolve => setTimeout(resolve, 0));
expect(!page.$("#highbay-workspace-editable-file[open]"), "a late refusal opened path recovery on the proposal overview");
page.win.history.back();
await until(() => pathCopy(), "the document did not reopen after returning from Overview");
const earlierRefusal = rejectPath;
pathCopy().focus();
pathCopy().click();
await until(() => rejectPath !== earlierRefusal, "copying the path again did not start");
const edit = await until(() => page.$('article button[aria-label="Edit paragraph"]'), "the authored paragraph did not open for editing");
edit.click();
const editor = await until(() => page.$('textarea[aria-label="Edit paragraph"]'), "the paragraph editor did not open");
editor.focus();
rejectPath(new page.win.DOMException("Clipboard unavailable", "NotAllowedError"));
await until(() => page.text(".document-update-feedback [role=alert]").includes("Couldn't copy the file path."),
  "the refused copy did not explain the failure on the same page");
expect(!page.$("#highbay-workspace-editable-file[open]") && page.doc.activeElement === editor,
  "a late refusal interrupted editing the same document");
page.type(editor, "Notify the customer after 10 minutes.");
await until(() => page.text("main").includes("History · 1 pending"), "the first accepted update did not appear");
const first = page.sent("POST", route)[0].body;
expect(first.base.from.kind === "revision" && first.base.from.request_revision === input.revision &&
  first.markdown.includes(input.generated), "the first save changed its revision or generated words");
page.type(editor, "Notify the customer after 15 minutes.");
await until(() => page.text("main").includes("History · 2 pending"), "the second accepted update did not appear");
const later = page.sent("POST", route)[1].body;
expect(later.base.from.kind === "update" && later.base.from.update_id && first.idempotency_key !== later.idempotency_key &&
  later.markdown.includes("15 minutes"), "the second save did not build on the accepted edit");
const reopened = await openPage(origin, { search: search + "&format=markdown", storage: page.win.localStorage });
await until(() => reopened.$('textarea[aria-label="Authored Markdown"]')?.value.includes("15 minutes"),
  "reopening did not read the accepted words");
expect(reopened.text(".document-source pre").includes("Shipping service") &&
  !reopened.$('textarea[aria-label="Authored Markdown"]').value.includes("Shipping service"), "the generated block became editable");
reopened.$$("main button").find((button) => button.textContent === "History · 2 pending").click();
const cancel = await until(() => reopened.$$(".dp button").filter((button) => button.textContent === "Cancel update").at(-1),
  "a pending edit could not be cancelled");
cancel.click();
await until(() => reopened.text(".dp").includes("Cancelled") && reopened.text("main").includes("History · 1 pending"),
  "the cancelled edit did not appear in history");
await control(origin, "act", { key: "open-question" });
await until(() => reopened.text(".dp").includes("Question opened: " + input.prompt) &&
  reopened.text(".dp").includes("Answer →"),
  "the opened-question design update did not render its server-owned prompt");
reopened.$('.dp button[aria-label="Back to your request"]').click();
await until(() => reopened.$(".dp") === null, "the design update history stayed open");
const words = await until(() => reopened.$('textarea[aria-label="Authored Markdown"]'), "the editable text did not reopen");
words.focus();
reopened.type(words, "These words belong to the old link.\n");
const newLink = input.link + "-editor";
reopened.win.history.replaceState(null, "", reopened.win.location.pathname + reopened.win.location.search + "#link=" + newLink);
reopened.win.dispatchEvent(new reopened.win.Event("hashchange"));
words.blur();
const save = await until(() => reopened.sent("POST", "/project/browser-session").some(({ body, status }) =>
  body.link === newLink && status === 201) && reopened.$$("main button").find(button => button.textContent === "Save edits" && !button.disabled),
  "the replacement link did not let the author save the pending edit");
expect(reopened.$('textarea[aria-label="Authored Markdown"]').value.trim() === "These words belong to the old link.",
  "the link changed the pending edit to " + reopened.$('textarea[aria-label="Authored Markdown"]').value);
expect(reopened.sent("POST", route).length === 0, "the link or focus change sent the pending edit");
save.click();
await until(() => reopened.sent("POST", route).length === 1, "Save edits did not send the paused document");
expect(reopened.sent("POST", route)[0].body.markdown.includes("These words belong to the old link."), "Save edits sent different words");
reopened.close();
page.close();
`)
}

// TestViewsPageRetriesAppliedDesignUpdateRead keeps the history pane open
// when the newer proposal's snapshot read fails and follows the saved
// edit on retry.
func TestViewsPageRetriesAppliedDesignUpdateRead(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	user := asCaller(pageOwner, CallerUser)
	guide := asCaller(pageOwner, CallerGuide)
	files, evaluation, _, module := studioTwoServiceDesign(t)
	const path = "docs/design/index.md"
	const initial = "## Delivery updates\n\nNotify the customer after 5 minutes.\n"
	const edited = "## Delivery updates\n\nNotify the customer after 10 minutes.\n"
	files["go.mod"], files["go.sum"], files[path] = module, studioBuildSeed.goSum, initial
	op := seedStudioAuthoredRefreshOp(t, cp, pageOwner, strings.Repeat("d", 32), "before-edit",
		evaluation, files)
	card, err := proposeWithBriefFixture(t, cp, guide, "Explain when a customer gets an update.", &genhighbay.ProposeChangePayload{
		ChangeID: "delivery", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	update, err := cp.SubmitDesignUpdate(user, &genhighbay.SubmitDesignUpdatePayload{
		ChangeID: card.ChangeID, Base: designRevisionBase(card.RequestRevision),
		Path: path, Markdown: edited, IdempotencyKey: "delivery-wording",
	})
	require.NoError(t, err)
	ps := startPageServer(t, cp)
	ps.act("apply-edit", func() {
		taken, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
		if !assert.NoError(t, err) {
			return
		}
		applying, ok := taken.Work.AsApplying()
		if !assert.True(t, ok) || !assert.Equal(t, update.UpdateID, applying.UpdateID) {
			return
		}
		files[path] = edited
		refreshed := seedStudioAuthoredRefreshOp(t, cp, pageOwner, strings.Repeat("e", 32), "after-edit",
			evaluation, files)
		bindSeededRefreshToAssignment(t, cp, guide, card.ChangeID, applying.UpdateID, applying.RequestRevision, refreshed)
		_, err = cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: card.ChangeID, RequestRevision: applying.RequestRevision, Prompt: card.Prompt,
			RevisionNote: "Clarify the notification timing.", StoryRefreshOpID: &refreshed,
			DesignUpdateID: &applying.UpdateID, Analysis: studioCP1RevisionAnalysis(card.Examples),
		})
		assert.NoError(t, err)
	})
	runPageScript(t, ps, map[string]any{
		"change": card.ChangeID, "revision": card.RequestRevision, "file": path,
		"update": update.UpdateID, "edited": edited,
	}, `
const search = "?" + new URLSearchParams({ change: input.change, revision: input.revision, view: "document", file: input.file });
const page = await openPage(origin, { link: input.link, search });
const history = () => page.$$("main button").find((button) => button.textContent.startsWith("History"));
await until(() => history(), "the current design did not offer its edit history");
await page.projectOption("Project channel");
const draft = await until(() => page.$(".workspace-channel textarea"), "the channel composer did not open");
const words = "Notify only after the customer has opted in.";
page.type(draft, words);
history().click();
const card = () => page.$("#design-update-" + input.update)?.closest("article");
const read = await until(() => card()?.querySelector('button[aria-expanded="false"]'), "the pending edit did not offer its saved text");
expect(card().textContent.includes("Pending"), "the saved edit did not show its pending disposition");
read.click();
const text = await until(() => card()?.querySelector("pre"), "the saved Markdown did not open");
text.focus();
const wait = "GET /change-updates";
const snapshot = "GET /studio/snapshot";
await control(origin, "hold", { key: wait });
await control(origin, "wait-held", { key: wait });
await control(origin, "reply", { key: snapshot, status: 503 });
await control(origin, "act", { key: "apply-edit" });
await control(origin, "release", { key: wait });
const path = "/changes/" + input.change;
const applied = await until(() => page.sent("GET", path).filter(({ status }) => status === 200).flatMap(({ answer }) =>
  JSON.parse(answer).card.design_updates.items).find(({ update_id, status }) => update_id === input.update && status.state === "applied"),
  "the browser did not read the server's applied edit");
await until(() => page.sent("GET", "/studio/snapshot").some(({ status }) => status === 503), "the snapshot read did not fail");
await until(() => card()?.textContent.includes("Applied · Wording only"), "the open history pane stayed pending after the one failed read");
expect(page.$(".dp") !== null && page.doc.activeElement === text && card().querySelector("pre") === text &&
  text.textContent === input.edited, "the pane lost the expanded text or its focus as the edit moved into history");
const historyPane = () => card()?.closest(".dp");
expect(historyPane()?.textContent.includes("Earlier") && history()?.textContent === "History", "the pane and its button count disagree");
expect(new URLSearchParams(page.win.location.search).get("revision") === applied.status.request_revision,
  "the pane updated before the live proposal was read");
expect(page.$(".workspace-channel textarea")?.value === words && page.sent("POST", "/team/messages").length === 0,
  "the retry changed or sent the draft");
historyPane().querySelector('button[aria-label="Back to your request"]').click();
await until(() => !historyPane(), "the history pane did not close");
expect(page.$(".workspace-channel textarea")?.value === words, "closing History lost the Project channel draft");
history().click();
await until(() => historyPane() && card()?.textContent.includes("Applied · Wording only"),
  "the applied edit did not appear when reopening the same pane");
page.close();
`)
}

// TestViewsPageKeepsWorkspaceLiveAfterDesignFault shows the saved design's
// error while unrelated changes still reach the owner's workspace.
func TestViewsPageKeepsWorkspaceLiveAfterDesignFault(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(pageOwner, CallerGuide)
	first := mustPropose(t, cp, guide, "refunds", "Cap refunds", refundAnalysis("Cap refunds"))
	ps := startPageServer(t, cp)
	ps.act("ask", func() {
		_, err := cp.AskPerson(guide, &genhighbay.AskPersonPayload{
			Subject:  &genhighbay.PersonQuestionSubject{Subject: genhighbay.NewQuestionSubjectProject(&genhighbay.ProjectSubject{})},
			Question: "Should reminders include the due date?",
		})
		assert.NoError(t, err)
	})
	runPageScript(t, ps, map[string]any{
		"change": first.ChangeID, "revision": first.RequestRevision,
	}, `
const message = "Could not read the saved design.";
const fault = { key: "GET /studio/snapshot", status: 500,
  body: { name: "fault", id: "x", message, temporary: false, timeout: false, fault: true } };
await control(origin, "reply", fault);
await control(origin, "reply", fault);
const search = "?" + new URLSearchParams({ change: input.change, revision: input.revision });
const page = await openPage(origin, { link: input.link, search });
// A server fault is not advice for the person: the page announces its heading
// and keeps the server's output behind Technical details.
const summary = "Could not read the design for this request.";
const showsFault = () => page.text("main [role=alert] h1") === summary &&
  page.text("main [role=alert]") === summary && page.text("main .technical-details pre") === message;
await until(showsFault, "the design fault did not appear on the selected request");
const announcement = page.$("main [role=alert]");
const needsYouCount = () => Number((page.text("#highbay-team-toggle").match(/Needs you (\d+)/)?.[1] ?? ""));
const previousCount = needsYouCount();
await control(origin, "act", { key: "ask" });
await until(() => needsYouCount() === previousCount + 1, "the design fault stopped a new question from reaching Needs you");
expect(page.sent("GET", "/studio/snapshot").filter(({ status }) => status === 500).length === 2 &&
  showsFault(), "the workspace only updated after the saved design stopped failing");
expect(page.$("main [role=alert]") === announcement, "the second failure announced the same summary again");
page.close();
`)
}

// runningDesignPageFixture supplies the active build's saved revision. The
// project rows and every design read still use the actual Change Card.
type runningDesignPageFixture struct {
	*ControlPlane
	change *genhighbay.ChangeCard
}

func (fixture runningDesignPageFixture) GetWorkspace(ctx context.Context) (*genhighbay.WorkspaceOverview, error) {
	overview, err := fixture.ControlPlane.GetWorkspace(ctx)
	if err != nil {
		return nil, err
	}
	overview.OpenBuild = &genhighbay.WorkspaceOpenBuild{
		ChangeID: fixture.change.ChangeID, RequestRevision: fixture.change.RequestRevision,
		StartedAt: time.Unix(0, 0).UTC().Format(time.RFC3339),
	}
	overview.OpenBuild.TargetProgress, overview.AgreementSummaries = viewsBuildTargetFixture(
		fixture.change.ChangeID, fixture.change.RequestRevision, fixture.change.Summary, "main",
	)
	return overview, nil
}

// layoutPageFixture supplies a Model view without running the design compiler.
// The real control plane still owns Git and layout persistence.
type layoutPageFixture struct{ *ControlPlane }

func (fixture layoutPageFixture) GetStudioSnapshot(
	ctx context.Context, payload *genhighbay.GetStudioSnapshotPayload,
) (*genhighbay.StudioSnapshot, error) {
	snapshot, err := fixture.ControlPlane.GetStudioSnapshot(ctx, payload)
	if err != nil {
		return nil, err
	}
	snapshot.ServicesViews = []*genhighbay.StudioModelView{{ViewKey: "containers"}}
	return snapshot, nil
}

// TestViewsPageRetriesLayoutWrite reopens an unsaved layout draft after the real
// Git merge-in-progress refusal and writes diagram/layout.json once it ends.
func TestViewsPageRetriesLayoutWrite(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	readme := filepath.Join(workspace, "README.md")
	require.NoError(t, os.WriteFile(readme, []byte("# Layout fixture\n"), 0o600))
	ensureBuildFixtureRepository(t, workspace)
	head := strings.TrimSpace(productionBuildGit(t, workspace, "rev-parse", "HEAD"))
	mergeHead := filepath.Join(workspace, ".git", "MERGE_HEAD")
	require.NoError(t, os.WriteFile(mergeHead, []byte(head+"\n"), 0o600))
	cp := pageControlPlane(t, Options{WorkspaceDir: workspace, Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	ps := startPageServer(t, layoutPageFixture{cp})
	ps.act("finish-merge", func() {
		assert.NoError(t, os.Remove(mergeHead))
	})
	runPageScript(t, ps, map[string]any{"head": head}, `
const search = "?view=architecture";
const key = "highbay." + input.draftScope + ".diagram-layout-v2:" + JSON.stringify([input.head, "containers", "unsaved-1"]);
const draft = JSON.stringify({ baseDigest: "", layout: '{"intake":{"x":140,"y":280}}', changedAt: 1 });
const page = await openPage(origin, { link: input.link, search, storage: {
  length: 1, key: () => key, getItem: () => draft,
} });
const save = async (tab) => await until(() => tab.$$("main button").find((entry) => entry.textContent.trim() === "Save layout"),
  "the diagram's pending arrangement was unavailable");
expect(page.sent("POST", "/studio/layout/current").length === 0, "opening architecture wrote the layout");
(await save(page)).click();
await until(() => page.text('[role="alert"]').includes("The layout was not saved: a merge, rebase or other Git operation is in progress"), "the working_copy_busy refusal was not shown");
expect(page.sent("POST", "/studio/layout/current").length === 1, "the first save did not call save_current_design_layout");
expect(page.win.localStorage.getItem(key) === draft, "the refusal did not keep the browser draft");
const reopened = await openPage(origin, { search, storage: page.win.localStorage });
await control(origin, "act", { key: "finish-merge" });
(await save(reopened)).click();
await until(() => reopened.text("#highbay-workspace-status").includes("Saved diagram/layout.json."), "the retry did not finish");
expect(reopened.sent("POST", "/studio/layout/current").length === 1, "retry did not write the layout");
await until(() => reopened.win.localStorage.getItem(key) === null, "the saved arrangement stayed in the browser as unsaved");
reopened.close();
page.close();
`)
	value, err := os.ReadFile(filepath.Join(workspace, "diagram", "layout.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"containers":{"intake":{"x":140,"y":280}}}`, string(value))
}

// TestViewsPageDesignDocsAndContractsDetails exercises Design Doc navigation
// (including non-service docs, generated blocks, @symbol chips, and soft-wrapped
// paragraph edits) and Contracts details (named type resolution, context-preserving
// type panel, container_key client links, Pulse streams/pools, and empty search).
func TestViewsPageDesignDocsAndContractsDetails(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(pageOwner, CallerGuide)
	evaluation := baseStudioSystemEval()
	evaluation.Decisions = nil

	summaryTypeKey := "intake.summary_v1"
	topicTypeKey := "incident_events.OpenedPayload"
	jobTypeKey := "diag_jobs.DiffPayload"

	intake := evaluation.ServiceContracts[0]
	intake.ServiceKey = "intake"
	intake.ContainerKey = new("intake_edge")
	intake.Title = "Incident Intake"
	intake.DocFile = new("docs/design/intake.md")
	intake.Transports = []string{"http", "grpc"}
	intake.Publishes = []*genhighbay.StudioFlowStreamEvent{{StreamKey: "incident_events", Topic: "incident.opened"}}
	intake.Dispatches = []*genhighbay.StudioFlowPoolJob{{PoolKey: "diag_jobs", JobType: "diff_deploy"}}
	intake.Types = []*genhighbay.StudioContractType{{
		TypeKey: summaryTypeKey,
		Name:    "IncidentSummary",
		Value: &genhighbay.StudioContractValue{
			Type: "object",
			Fields: []*genhighbay.StudioContractField{{
				Name: "id", Required: true,
				Value: &genhighbay.StudioContractValue{Type: "string", Description: new("Canonical incident identifier.")},
			}},
		},
	}}
	intake.Methods = []*genhighbay.StudioMethod{
		{
			Name: "Ingest", Kind: "http", ExposureKey: "http/Ingest", DocSymbol: "intake.Ingest",
			Description: new("Receives alert webhooks."),
			Result:      &genhighbay.StudioContractValue{Type: "named", TypeKey: new(summaryTypeKey)},
			Access:      []*genhighbay.StudioContractAccess{}, Callers: []*genhighbay.StudioMethodCaller{}, Errors: []*genhighbay.StudioContractError{},
			Wire: &genhighbay.StudioMethodWire{
				Routes:        []*genhighbay.StudioMethodRoute{{Verb: "POST", Path: "/v1/alerts"}},
				RequestFields: []*genhighbay.StudioWireField{}, Responses: []*genhighbay.StudioWireResponse{},
			},
		},
		{
			Name: "Ingest", Kind: "grpc", ExposureKey: "grpc/Ingest", DocSymbol: "intake.Ingest",
			Description: new("gRPC alert ingestion."),
			Access:      []*genhighbay.StudioContractAccess{}, Callers: []*genhighbay.StudioMethodCaller{}, Errors: []*genhighbay.StudioContractError{},
			Wire: &genhighbay.StudioMethodWire{
				ProtocolMethod: new("IncidentIntake/Ingest"),
				RequestFields:  []*genhighbay.StudioWireField{}, Responses: []*genhighbay.StudioWireResponse{},
			},
		},
		{
			Name: "Timeline", Kind: "http_sse", ExposureKey: "http_sse/Timeline", DocSymbol: "intake.Timeline",
			Description: new("Streams live incident updates."),
			Access:      []*genhighbay.StudioContractAccess{}, Callers: []*genhighbay.StudioMethodCaller{}, Errors: []*genhighbay.StudioContractError{},
			Wire: &genhighbay.StudioMethodWire{
				Routes:        []*genhighbay.StudioMethodRoute{{Verb: "GET", Path: "/v1/timeline"}},
				RequestFields: []*genhighbay.StudioWireField{}, Responses: []*genhighbay.StudioWireResponse{},
			},
		},
	}

	commander := &genhighbay.StudioServiceContract{
		ServiceKey:  "commander",
		Title:       "Incident Commander",
		Description: new("Coordinates automated triage."),
		Transports:  []string{"grpc"},
		AreaKeys:    []string{},
		OwnedState:  []string{},
		Methods:     []*genhighbay.StudioMethod{},
		Types:       []*genhighbay.StudioContractType{},
		Agents:      []*genhighbay.AgentPolicy{},
		AgentTools:  []*genhighbay.ToolContract{},
		Publishes:   []*genhighbay.StudioFlowStreamEvent{},
		Subscribes:  []*genhighbay.StudioFlowStreamEvent{{StreamKey: "incident_events", Topic: "incident.opened"}},
		Dispatches:  []*genhighbay.StudioFlowPoolJob{},
		Processes:   []*genhighbay.StudioFlowPoolJob{{PoolKey: "diag_jobs", JobType: "diff_deploy"}},
		Clients: []*genhighbay.StudioClientPackage{
			{
				CallerService: "commander",
				PackageName:   "intakecli",
				TargetKey:     "intake_edge",
				Kind:          "http",
				Operations:    []string{"Ingest"},
				DocSymbol:     "commander.intakecli",
			},
			{
				CallerService: "commander",
				PackageName:   "pager",
				TargetKey:     "external_pager",
				Kind:          "http",
				Operations:    []string{"Notify"},
				DocSymbol:     "commander.pager",
			},
		},
	}
	evaluation.ServiceContracts = []*genhighbay.StudioServiceContract{intake, commander}
	evaluation.PulseStreams = []*genhighbay.StudioPulseStream{{
		Key: "incident_events", MaxLen: 1000, Description: new("Durable incident lifecycle events."),
		Topics: map[string]*genhighbay.StudioPulsePayload{
			"incident.opened": {TypeName: "OpenedPayload", TypeKey: new(topicTypeKey), Description: new("Emitted on new incident.")},
		},
		Types: []*genhighbay.StudioContractType{{
			TypeKey: topicTypeKey, Name: "OpenedPayload",
			Value: &genhighbay.StudioContractValue{Type: "object", Fields: []*genhighbay.StudioContractField{}},
		}},
	}}
	evaluation.PulsePools = []*genhighbay.StudioPulsePool{{
		Key: "diag_jobs", MaxQueuedJobs: 50, Description: new("Diagnostic correlation worker pool."),
		Jobs: map[string]*genhighbay.StudioPulsePayload{
			"diff_deploy": {TypeName: "DiffPayload", TypeKey: new(jobTypeKey), Description: new("Diffs recent deploys.")},
		},
		Types: []*genhighbay.StudioContractType{{
			TypeKey: jobTypeKey, Name: "DiffPayload",
			Value: &genhighbay.StudioContractValue{Type: "object", Fields: []*genhighbay.StudioContractField{}},
		}},
	}}

	authored := map[string]string{
		"docs/design/index.md": strings.Join([]string{
			"# System Design",
			"",
			"Wrapped overview line",
			"continues cleanly with @service:intake, @method:intake.Timeline, @method:intake.Ingest,",
			"@event:incident_events.incident.opened, @client:commander.intakecli, and @client:commander.pager.",
			"",
			"<!-- highbay:generated assumptions -->",
			"## Assumptions",
			"",
			"- Generated assumption line.",
			"<!-- /highbay:generated -->",
			"",
			"## Accepted alerts",
			"## Missing payload",
			"## Caller permissions",
			"## Event delivery",
			"## Retries",
			"## Timeouts",
			"## Intake safeguards",
			"## Audit record",
		}, "\n") + "\n",
		"docs/design/flows.md":          "# Flows\n\nCustom flow architecture prose.\n",
		"docs/design/intake.md":         "# Incident Intake\n\nOwns alert deduplication.\n",
		"docs/design/decisions/gate.md": "# Gate ADR\n\nRequire responder sign-off.\n",
	}
	op := seedStudioAuthoredRefreshOp(t, cp, pageOwner, strings.Repeat("e", 32), "docs-contracts", evaluation, authored)
	card, err := proposeWithBriefFixture(t, cp, guide, "Verify docs and contracts UX.", &genhighbay.ProposeChangePayload{
		ChangeID: "docs-contracts", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	ps := startPageServer(t, cp)

	runPageScript(t, ps, map[string]any{"change": card.ChangeID, "revision": card.RequestRevision}, `
const docSearch = "?" + new URLSearchParams({ change: input.change, revision: input.revision, view: "document" });
const page = await openPage(origin, { link: input.link, search: docSearch });

// 1. Sidebar retains non-service docs (flows.md) alongside Services and Decision log.
await until(() => page.$(".doc-nav"), "the design document rail did not render");
const navText = page.text(".doc-nav");
expect(navText.includes("Flows") && navText.includes("Incident Intake") && navText.includes("Gate"),
  "the design doc rail hid flows.md, services, or decision log: " + navText);

// 2. Generated block renders in .doc-derived; soft-wrapped paragraph joins without <br>.
expect(page.text(".doc-derived").includes("Generated assumption line."), "the generated block did not render in .doc-derived");
const firstPara = page.$("article p");
expect(!firstPara.querySelector("br"), "soft-wrapped document prose inserted a hard <br>");

// 3. @symbol chips resolve accurately: single-exposure method -> exposure; multi-exposure -> service; dotted event -> stream topic; client -> container_key target.
const chips = page.$$("article .doc-chip a");
const byText = (label) => chips.find((el) => el.textContent.trim() === label);
const timelineChip = byText("intake.Timeline");
const ingestChip = byText("intake.Ingest");
const eventChip = byText("incident_events.incident.opened");
const clientChip = byText("commander.intakecli");
expect(timelineChip && ingestChip && eventChip && clientChip, "expected all @symbol chips to render");
expect(timelineChip.search.includes("exposure=http_sse%2FTimeline"), "single-exposure @method chip lost its exposure: " + timelineChip.search);
expect(ingestChip.search.includes("service=intake") && !ingestChip.search.includes("exposure="),
  "multi-exposure @method chip guessed a transport instead of opening service overview: " + ingestChip.search);
expect(eventChip.search.includes("service=stream%3Aincident_events") && eventChip.search.includes("exposure=incident.opened"),
  "dotted @event chip lost its stream/topic address: " + eventChip.search);
expect(clientChip.search.includes("service=intake"), "renamed container_key @client chip did not resolve to intake: " + clientChip.search);
expect(!byText("commander.pager"), "unresolved external @client chip must stay unlinked instead of linking to the caller service");
expect(page.text("article").includes("commander.pager"), "unresolved external @client chip must still display its label");
const outline = page.$('input[aria-label="Filter section headings"]');
expect(outline, "a long document did not offer a heading filter");
page.type(outline, "safeguards");
await until(() => page.$$(".doc-outline-links a").map((entry) => entry.textContent).join() === "Intake safeguards",
  "the heading filter did not narrow the outline");

// 4. Contracts view resolves "named" type -> IncidentSummary and preserves method context when opening the type panel.
const contractsSearch = "?" + new URLSearchParams({
  change: input.change, revision: input.revision, view: "contracts", service: "intake", exposure: "http/Ingest",
});
const ct = await openPage(origin, { search: contractsSearch, storage: page.win.localStorage });
await until(() => ct.text(".ct-pane").includes("IncidentSummary"), "named return type did not resolve to IncidentSummary");
expect(!ct.text(".ct-pane").includes("\nnamed\n") && !ct.text(".ct-pane").includes("Returns\nnamed"),
  "Contracts still displayed placeholder 'named' type");
const typeLink = ct.$$(".ct-pane a").find((el) => el.textContent.trim() === "IncidentSummary");
expect(typeLink, "IncidentSummary link missing");
typeLink.click();
await until(() => ct.$(".ct-type-panel"), "clicking IncidentSummary did not open the inline type panel");
expect(ct.text(".ct-pane").includes("POST /v1/alerts") && ct.text(".ct-type-panel").includes("Canonical incident identifier."),
  "opening the type panel lost the enclosing method view");
ct.$$(".ct-type-panel a").find((el) => el.textContent.trim() === "Close type").click();
await until(() => !ct.$(".ct-type-panel"), "Close type did not dismiss the type panel");
expect(ct.text(".ct-pane").includes("POST /v1/alerts"), "closing the type panel left the method view");

// 5. Search filters dotted Pulse topics and empty search preserves the open pane.
const filter = ct.$('.ct-rail input[type="search"]');
ct.type(filter, "incident.opened");
await until(() => ct.text(".ct-rail").includes("incident.opened") && !ct.text(".ct-rail").includes("diag_jobs"),
  "dotted topic search did not filter the contracts rail");
ct.type(filter, "nonexistent-xyz-contract");
await until(() => ct.text(".ct-rail").includes("No matching service"), "empty search message missing");
expect(ct.text(".ct-pane").includes("POST /v1/alerts"), "empty search wiped the open contract pane");
ct.type(filter, "Timeline");
const chooseMethod = await until(() => ct.$('.ct-pick [aria-label="Method"]'), "the phone did not show matching methods");
chooseMethod.focus();
chooseMethod.dispatchEvent(new ct.win.KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
const timeline = await until(() => ct.$$('[role="option"]').find((entry) => entry.textContent.includes("Timeline")),
  "the filtered phone method picker did not open");
expect(!ct.$$('[role="option"]').some((entry) => entry.textContent.includes("Ingest")),
  "the phone method picker ignored the same filter used by the rail");
timeline.focus();
timeline.dispatchEvent(new ct.win.KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
await until(() => ct.win.location.search.includes("exposure=http_sse%2FTimeline"), "the phone picker lost the exact exposure");
const ask = await until(() => ct.$$(".ct-doc button").find((entry) => entry.textContent === "Ask Architect"),
  "the contract did not offer an exact Architect question");
ask.click();
const question = await until(() => ct.$('#workspace-design-note[open] textarea'), "the contract question did not open");
const operationQuotation = ct.text('#workspace-design-note blockquote');
expect(operationQuotation.includes("Timeline"), "the question lost the selected operation");
ct.type(question, "Can a caller resume this stream?");
ct.$("#workspace-design-note-close").click();
await until(() => !ct.$("#workspace-design-note[open]"), "the question did not close");
expect(ct.sent("POST", "/team/messages").length === 0, "closing a draft sent the question");
ask.click();
const reopenedQuestion = await until(() => ct.$('#workspace-design-note[open] textarea'), "the question did not reopen");
expect(reopenedQuestion.value === "Can a caller resume this stream?", "the question draft was discarded");
ct.$("button[form=workspace-design-note-form]").click();
await until(() => ct.text("#highbay-workspace-status") === "Question sent to the Architect.", "the question was not sent");
const postedQuestions = ct.sent("POST", "/team/messages");
expect(postedQuestions.length === 1, "the Architect question was posted more than once");
const sentQuestion = postedQuestions[0].body;
expect(sentQuestion.to === "guide" && sentQuestion.text === "Can a caller resume this stream?",
  "the request text did not preserve exactly the person's question to the Architect");
expect(sentQuestion.context?.type === "design_note" && sentQuestion.context.value.quotation === operationQuotation,
  "the typed design note lost the operation shown in the question");
const contractReference = sentQuestion.context.value.reference;
expect(contractReference.startsWith("Contract: "), "the note did not identify a contract");
const contractURL = new ct.win.URL(contractReference.slice("Contract: ".length), origin);
const contractQuery = contractURL.searchParams;
expect(contractURL.pathname === "/views" && contractQuery.get("change") === input.change &&
  contractQuery.get("revision") === input.revision && contractQuery.get("version") === "saved" &&
  contractQuery.get("view") === "contracts" && contractQuery.get("service") === "intake" &&
  contractQuery.get("exposure") === "http_sse/Timeline", "the question did not link the exact evaluated contract");

// 6. Clients it uses links container_key ("intake_edge") to service "intake".
const cmdr = await openPage(origin, {
  search: "?" + new URLSearchParams({ change: input.change, revision: input.revision, view: "contracts", service: "commander" }),
  storage: page.win.localStorage,
});
await until(() => cmdr.text(".ct-pane").includes("Clients it uses"), "commander clients section missing");
const clientTarget = cmdr.$$(".ct-clients a").find((el) => el.textContent.trim() === "Incident Intake contract");
expect(clientTarget && clientTarget.search.includes("service=intake"), "the named client target did not link to intake");
expect(clientTarget.parentElement.textContent.includes("Goa service intake"), "the client row hid the service ID");
clientTarget.click();
await until(() => cmdr.text(".ct-view h2").includes("Incident Intake"), "the client link did not open Incident Intake's contract");
cmdr.close();
ct.close();
const edit = page.$('article button[aria-label="Edit paragraph"]');
edit.click();
const editor = await until(() => page.$('textarea[aria-label="Edit paragraph"]'), "the paragraph editor did not open");
const applyFormat = async (word, label, expected) => {
  const start = editor.value.indexOf(word);
  editor.focus();
  editor.setSelectionRange(start, start + word.length);
  editor.dispatchEvent(new page.win.MouseEvent("mouseup", { bubbles: true }));
  const action = await until(() => page.$$('[aria-label="Format selected text"] button').find((entry) => entry.textContent === label),
    "the selected text did not offer " + label);
  action.click();
  await until(() => editor.value.includes(expected), label + " did not format the selected text");
};
await applyFormat("Wrapped ", "Bold", "**Wrapped** ");
await applyFormat("overview", "Code", "\x60overview\x60");
await applyFormat("cleanly", "Link", "[cleanly](https://)");
page.close();
`)
}
