// This test checks concurrent owner retries and an arriving independent report.
package controlplane

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestReviewLaunchCannotReplaceAReport keeps two owed reviews in one project.
// A report can finish while the first launch is failing. Retrying the second
// review after that failure starts its own work, and a repeated click adds no start.
func TestReviewLaunchCannotReplaceAReport(t *testing.T) {
	const refused = "The coding agent could not start. Try again."
	launchFailure := genhighbay.MakeTeamUnavailable(errors.New(refused))
	team := &teamServiceFixture{ensureSkeptic: func(context.Context) error { return launchFailure }}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: team}})
	owner := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	publish := func(changeID, operationKey string) genhighbay.RetryDesignReviewPayload {
		t.Helper()
		evaluation := baseStudioSystemEval()
		evaluation.Decisions = nil
		op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat(operationKey, 32), changeID, evaluation)
		proposal, err := proposeWithBriefFixture(t, cp, guide, "Require approval for rollback.", &genhighbay.ProposeChangePayload{
			ChangeID: changeID, StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
		})
		require.NoError(t, err)
		snapshot, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &proposal.ChangeID})
		require.NoError(t, err)
		require.Equal(t, skepticStatusDidNotRun, snapshot.SkepticStatus)
		return genhighbay.RetryDesignReviewPayload{
			ChangeID: changeID, RequestRevision: proposal.RequestRevision, ReviewID: recoveryReviewID(t, snapshot.ReviewRecovery),
		}
	}
	first := publish("first-review", "a")
	second := publish("second-review", "b")
	require.NotEqual(t, first.ReviewID, second.ReviewID)
	oldest, err := cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	work, ok := oldest.Work.AsReviewOwed()
	require.True(t, ok)
	require.Equal(t, first.ReviewID, work.ReviewID)
	err = cp.DeferProposal(owner, &genhighbay.ChangeRevision{
		ChangeID: first.ChangeID, RequestRevision: work.ReviewedRevision,
	})
	require.NoError(t, err)
	kept, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Len(t, kept.Waiting, 1)
	retry, ok := kept.Waiting[0].Request.AsReviewRecovery()
	require.True(t, ok)
	require.Equal(t, second.ChangeID, retry.ChangeID)
	require.Len(t, kept.Designing, 2)
	firstRow := kept.Designing[1]
	require.Equal(t, first.ChangeID, firstRow.ChangeID)
	require.NotNil(t, firstRow.Deferral)
	require.False(t, firstRow.Deferral.AgreementReady, "the waiver does not make a kept proposal ready")
	require.Equal(t, first.ReviewID, recoveryReviewID(t, firstRow.ReviewRecovery))

	entered, finish := make(chan struct{}), make(chan struct{})
	attempts := 0
	team.mu.Lock()
	team.ensureSkeptic = func(ctx context.Context) error {
		attempts++
		if attempts > 1 {
			team.mu.Lock()
			team.snapshot.Roles = []*genhighbay.TeamRoleState{{
				Role: "skeptic", Handle: "skeptic-1", Availability: "running",
				State: "working", Attention: "none", Assignment: "unread",
			}}
			team.mu.Unlock()
			return nil
		}
		close(entered)
		select {
		case <-finish:
			return launchFailure
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	team.mu.Unlock()

	ctx, cancel := context.WithTimeout(owner, 10*time.Second)
	defer cancel()
	firstResult := make(chan error, 1)
	go func() { firstResult <- cp.RetryDesignReview(ctx, &first) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("the first retry did not start")
	}
	secondResult := make(chan error, 1)
	go func() { secondResult <- cp.RetryDesignReview(ctx, &second) }()

	// Submit a real fresh report while the first launch is unresolved.
	outcome, err := cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID: first.ChangeID, ReviewedRevision: work.ReviewedRevision, ReviewID: first.ReviewID,
		Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)
	next, ok := outcome.Work.AsReviewOwed()
	require.True(t, ok)
	require.Equal(t, second.ReviewID, next.ReviewID)
	close(finish)
	require.ErrorContains(t, <-firstResult, refused)
	require.NoError(t, <-secondResult)
	require.Equal(t, "conflict", goaErrorName(cp.RetryDesignReview(ctx, &second)))
	require.Equal(t, 2, attempts)

	accepted, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &first.ChangeID})
	require.NoError(t, err)
	require.Equal(t, skepticStatusReviewed, accepted.SkepticStatus)
	require.Nil(t, accepted.ReviewRecovery)
	require.Equal(t, "ready", accepted.Agreement.State)
	waiting, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &second.ChangeID})
	require.NoError(t, err)
	require.Equal(t, skepticStatusRunning, waiting.SkepticStatus)
	require.Nil(t, waiting.ReviewRecovery)
	require.Equal(t, &second.ReviewID, waiting.Agreement.ReviewID)
	afterReport, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Empty(t, afterReport.Waiting)
	require.Len(t, afterReport.Designing, 2)
	require.Equal(t, first.ChangeID, afterReport.Designing[1].ChangeID)
	require.NotNil(t, afterReport.Designing[1].Deferral)
	require.True(t, afterReport.Designing[1].Deferral.AgreementReady, "the accepted review makes the kept proposal ready")
}

// TestViewsPageRetriesAnInterruptedReview checks the owner’s recovery action
// after a reviewer starts, then ends without submitting the current report.
func TestViewsPageRetriesAnInterruptedReview(t *testing.T) {
	team := &teamServiceFixture{}
	setSkepticWithTerminal := func(
		availability genhighbay.RoleAvailability, state, attention string,
		delivery genhighbay.ReviewDelivery, hasTerminal, managed bool,
	) {
		team.mu.Lock()
		defer team.mu.Unlock()
		team.snapshot.Roles = []*genhighbay.TeamRoleState{{
			Role: "skeptic", Handle: "skeptic-1", Availability: availability,
			State: state, Attention: attention, Assignment: "unread",
			HasTerminal: hasTerminal, TerminalManaged: managed, ReviewDelivery: &delivery,
		}}
	}
	setSkeptic := func(availability genhighbay.RoleAvailability, state, attention string, delivery genhighbay.ReviewDelivery) {
		setSkepticWithTerminal(availability, state, attention, delivery, false, false)
	}
	attempts := 0
	team.ensureSkeptic = func(context.Context) error {
		attempts++
		setSkeptic("running", "working", "none", "subscribed")
		return nil
	}
	traces := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(traces))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: team}, TracerProvider: provider})
	owner := asCaller(pageOwner, CallerUser)
	guide := asCaller(pageOwner, CallerGuide)
	skeptic := asCaller(pageOwner, CallerSkeptic)
	const changeID = "interrupted-review"
	evaluation := baseStudioSystemEval()
	evaluation.Decisions = nil
	op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("a", 32), changeID, evaluation)
	proposal, err := proposeWithBriefFixture(t, cp, guide, "Require approval for rollback.", &genhighbay.ProposeChangePayload{
		ChangeID: changeID, StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	assignment, err := cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	work, ok := assignment.Work.AsReviewOwed()
	require.True(t, ok)
	retry := &genhighbay.RetryDesignReviewPayload{
		ChangeID: changeID, RequestRevision: proposal.RequestRevision, ReviewID: work.ReviewID,
	}
	request := &genhighbay.GetStudioSnapshotPayload{ChangeID: &proposal.ChangeID}

	// Missing Core or Chorus observation shows truthful uncertainty without
	// asking the owner to reconnect or offering a duplicate launch.
	for _, tc := range []struct {
		name         string
		availability genhighbay.RoleAvailability
		state        string
	}{
		{name: "Core observation lost", availability: "unknown", state: "unknown"},
		{name: "Chorus observation unavailable", availability: "running", state: "working"},
	} {
		setSkeptic(tc.availability, tc.state, "none", "unknown")
		workspace, err := cp.GetWorkspace(owner)
		require.NoError(t, err, tc.name)
		require.Len(t, workspace.Designing, 1)
		require.Nil(t, workspace.Designing[0].ReviewRecovery, tc.name)
		require.Empty(t, workspace.Waiting, tc.name)
		status, err := cp.ProjectStatus(owner)
		require.NoError(t, err, tc.name)
		require.Empty(t, status.Attention, tc.name)
		snap, err := cp.GetStudioSnapshot(owner, request)
		require.NoError(t, err, tc.name)
		require.Nil(t, snap.ReviewRecovery, tc.name)
		require.Equal(t, "conflict", goaErrorName(cp.RetryDesignReview(owner, retry)), tc.name)
		require.Equal(t, 1, attempts, tc.name)
	}

	// A managed first turn reporting working before joining Project channel
	// stays quiet across Overview, Work, Needs you, and ProjectStatus.
	setSkeptic("running", "working", "none", "joining")
	joiningWorkspace, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Nil(t, joiningWorkspace.Designing[0].ReviewRecovery)
	require.Empty(t, joiningWorkspace.Waiting)
	joiningStatus, err := cp.ProjectStatus(owner)
	require.NoError(t, err)
	require.Empty(t, joiningStatus.Attention)
	joiningSnap, err := cp.GetStudioSnapshot(owner, request)
	require.NoError(t, err)
	require.Nil(t, joiningSnap.ReviewRecovery)
	require.Equal(t, "conflict", goaErrorName(cp.RetryDesignReview(owner, retry)))
	require.Equal(t, 1, attempts)

	// A real needs_you prompt on the first turn is never hidden behind a
	// connection warning in Needs you or ProjectStatus.
	setSkepticWithTerminal("running", "needs_you", "permission", "joining", true, true)
	promptWorkspace, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Nil(t, promptWorkspace.Designing[0].ReviewRecovery)
	require.Len(t, promptWorkspace.Waiting, 1)
	agentReq, ok := promptWorkspace.Waiting[0].Request.AsAgent()
	require.True(t, ok)
	require.Equal(t, "permission", agentReq.Kind)
	promptStatus, err := cp.ProjectStatus(owner)
	require.NoError(t, err)
	require.Equal(t, "The Skeptic needs your attention.", promptStatus.Attention)

	// A terminal-less registered reviewer observed absent from Chorus asks to
	// check the current session, without offering a duplicate launch.
	setSkeptic("unknown", "unknown", "none", "unconfirmed")
	workspace, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Len(t, workspace.Designing, 1)
	require.NotNil(t, workspace.Designing[0].ReviewRecovery)
	require.Equal(t, genhighbay.ReviewRecoveryActionKindReconnect, workspace.Designing[0].ReviewRecovery.Action.Kind())
	require.Len(t, workspace.Waiting, 1)
	unresolved, ok := workspace.Waiting[0].Request.AsReviewRecovery()
	require.True(t, ok)
	require.Equal(t, proposal.RequestRevision, unresolved.RequestRevision)
	status, err := cp.ProjectStatus(owner)
	require.NoError(t, err)
	require.Equal(t, "Check the Skeptic’s connection from the proposal’s Overview.", status.Attention)
	require.Error(t, cp.RetryDesignReview(owner, retry))
	require.Equal(t, 1, attempts)

	// Core can start a process whose Chorus registration is still owned by
	// another session (or a later turn that never joined). The same exact
	// proposal needs connection help.
	setSkeptic("running", "working", "none", "unconfirmed")
	running, err := cp.GetStudioSnapshot(owner, request)
	require.NoError(t, err)
	require.NotNil(t, running.ReviewRecovery)
	require.Equal(t, genhighbay.ReviewRecoveryActionKindReconnect, running.ReviewRecovery.Action.Kind())
	require.Equal(t, "conflict", goaErrorName(cp.RetryDesignReview(owner, retry)))
	require.Equal(t, 1, attempts)

	// Delayed startup transitions cleanly from starting -> working (joining) ->
	// subscribed -> missing observation -> reconnect (managed writable terminal,
	// user-owned terminal, terminal-less session, and stale terminal end).
	setSkepticWithTerminal("running", "starting", "none", "joining", true, true)
	page := startPageServer(t, cp)
	page.act("working before join", func() { setSkepticWithTerminal("running", "working", "none", "joining", true, true) })
	page.act("joined channel", func() { setSkepticWithTerminal("running", "working", "none", "subscribed", true, true) })
	page.act("observation lost", func() { setSkeptic("unknown", "unknown", "none", "unknown") })
	page.act("connection unconfirmed managed", func() {
		team.mu.Lock()
		team.ticketErr = nil
		team.mu.Unlock()
		setSkepticWithTerminal("running", "unknown", "none", "unconfirmed", true, true)
	})
	page.act("connection unconfirmed attached", func() {
		setSkepticWithTerminal("connected", "waiting", "none", "unconfirmed", true, false)
	})
	page.act("connection unconfirmed no terminal", func() {
		setSkeptic("unknown", "unknown", "none", "unconfirmed")
	})
	page.act("terminal ended stale", func() {
		team.mu.Lock()
		team.ticketErr = genhighbay.MakeTerminalUnavailable(errors.New("The Skeptic has no live terminal."))
		team.startRole = func(context.Context, *genhighbay.StartTeamRolePayload) error {
			// Simulate another tab launching the Skeptic right before this click:
			// start_team_role refuses with 409 without killing the live reviewer.
			team.mu.Lock()
			team.ticketErr = nil
			team.mu.Unlock()
			setSkepticWithTerminal("running", "working", "none", "subscribed", true, true)
			return genhighbay.MakeConflict(errors.New("this agent is already running"))
		}
		team.mu.Unlock()
		setSkeptic("stopped", "ended", "none", "unconfirmed")
	})
	page.act("terminal ended conflict unknown", func() {
		team.mu.Lock()
		team.ticketErr = genhighbay.MakeTerminalUnavailable(errors.New("The Skeptic has no live terminal."))
		team.startRole = func(context.Context, *genhighbay.StartTeamRolePayload) error {
			setSkeptic("unknown", "unknown", "none", "unconfirmed")
			return genhighbay.MakeConflict(errors.New("Highbay cannot confirm that the Skeptic stopped. Reconnect the existing Skeptic to Project channel. If you know it exited and left an unused shell, close that terminal in Herdr and retry."))
		}
		team.mu.Unlock()
		setSkeptic("stopped", "ended", "none", "unconfirmed")
	})
	launchRead := make(chan struct{})
	page.act("terminal ended refused start", func() {
		team.mu.Lock()
		team.startRole = func(ctx context.Context, _ *genhighbay.StartTeamRolePayload) error {
			// The launch is refused only once the page has read it in progress.
			setSkeptic("unknown", "starting", "none", "unconfirmed")
			select {
			case <-launchRead:
			case <-ctx.Done():
				return ctx.Err()
			}
			setSkeptic("stopped", "ended", "none", "unconfirmed")
			return genhighbay.MakeUnavailable(errors.New("The terminal service refused the launch."))
		}
		team.mu.Unlock()
		setSkeptic("stopped", "ended", "none", "unconfirmed")
	})
	page.act("launch in progress read", func() { close(launchRead) })
	page.act("terminal vanished", func() {
		team.mu.Lock()
		team.snapshot.Roles = nil
		team.mu.Unlock()
	})
	const openRecovery = `
const search = "?change=" + input.change + "&revision=" + input.revision + "&focus=review-recovery";
const page = await openPage(origin, { link: input.link + "-" + input.fixture, search });
`
	input := map[string]any{"change": proposal.ChangeID, "revision": proposal.RequestRevision, "fixture": "reconnect"}
	runPageScript(t, page, input, openRecovery+`
await until(() => page.text("main").includes("Waiting for the Skeptic to join Project channel."),
  "process creation should show that the Skeptic still needs to join");
expect(!page.$("[data-review-recovery]"), "a Skeptic that is starting still has time to join");
await control(origin, "act", { key: "working before join" });
await until(() => page.text("main").includes("Waiting for the Skeptic to join Project channel."),
  "a managed first turn working before joining should keep showing the joining status");
expect(!page.$("[data-review-recovery]"), "delayed startup working before join must not trigger reconnect");
await control(origin, "act", { key: "joined channel" });
await until(() => page.text("main").includes("Waiting for the Skeptic.") &&
  !page.text("main").includes("Waiting for the Skeptic to join Project channel."),
  "subscribing to Project channel should transition to normal review waiting");
expect(!page.$("[data-review-recovery]"), "a subscribed reviewer must not offer recovery");
await control(origin, "act", { key: "observation lost" });
await until(() => page.text("main").includes("Highbay cannot check the Skeptic’s status right now."),
  "missing observation should show truthful uncertainty");
expect(!page.$("[data-review-recovery]"), "missing observation must not ask to reconnect or retry");

await control(origin, "act", { key: "connection unconfirmed managed" });
const openTerminalBtn = await until(() => page.$("[data-review-recovery] button"),
  "a managed live Skeptic terminal should offer Open Skeptic terminal");
const managedText = page.text("[data-review-recovery]");
expect(openTerminalBtn.textContent.trim() === "Open Skeptic terminal",
  "writable reconnect button should open the Skeptic terminal directly");
expect(managedText.includes("Open the Skeptic’s terminal and ask it to join Project channel and check for a design review."),
  "managed reconnect copy should give a direct plain-language request");
expect(page.$$("main button").some((button) => button.textContent.trim() === "Agree without the Skeptic’s review"),
  "managed reconnect must preserve Agree without the Skeptic’s review");
openTerminalBtn.focus();
openTerminalBtn.click();
await until(() => page.$('#highbay-agents[data-state="open"] #highbay-terminal-split-panel-skeptic'),
  "Open Skeptic terminal should open the Skeptic terminal panel");
const dockClose = await until(() => page.$("#highbay-dock-close"), "dock close button missing");
dockClose.focus();
dockClose.click();
await until(() => !page.$('#highbay-agents[data-state="open"]') && page.doc.activeElement === openTerminalBtn,
  "closing the Skeptic terminal should return focus to Open Skeptic terminal");

await control(origin, "act", { key: "connection unconfirmed attached" });
await until(() => page.text("[data-review-recovery]").includes("In the terminal where you started the Skeptic"),
  "user-owned reconnect should direct the owner to their original terminal");
expect(!page.$("[data-review-recovery] button"),
  "user-owned read-only terminal must not offer a write button in reconnect");
expect(page.$$("main button").some((button) => button.textContent.trim() === "Agree without the Skeptic’s review"),
  "user-owned reconnect must preserve Agree without the Skeptic’s review");

await control(origin, "act", { key: "connection unconfirmed no terminal" });
await until(() => page.text("[data-review-recovery]").includes("If the existing Skeptic session is still running"),
  "terminal-less reconnect should reference an existing session without assuming a terminal exists");
const noTerminalText = page.text("[data-review-recovery]");
expect(!noTerminalText.includes("terminal") && !noTerminalText.includes("Agents") && !noTerminalText.includes("reopen"),
  "terminal-less reconnect must not mention terminals, Agents, or reopening a stopped session");
expect(!page.$("[data-review-recovery] button"), "terminal-less reconnect must not offer a button");
expect(page.$$("main button").some((button) => button.textContent.trim() === "Agree without the Skeptic’s review"),
  "terminal-less reconnect must preserve Agree without the Skeptic’s review");

// Stale terminal: open the managed terminal, end it on the server, then prove
// Start Skeptic calls start_team_role (never restart_team_role) and recovers
// cleanly on both a 409 concurrent launch and a 409 unconfirmed stop.
await control(origin, "act", { key: "connection unconfirmed managed" });
const staleTrigger = await until(() => page.$("[data-review-recovery] button"),
  "managed reconnect button should return before stale-terminal transition");
staleTrigger.focus();
staleTrigger.click();
await until(() => page.$('#highbay-agents[data-state="open"] #highbay-terminal-split-panel-skeptic'),
  "managed terminal should open before ending");
await control(origin, "act", { key: "terminal ended stale" });
await until(() => page.$('#highbay-agents .highbay-terminal-empty[data-role="skeptic"]'),
  "ending a live terminal should switch the terminal pane to its stopped empty state");
await until(() => page.$("[data-review-recovery] button")?.textContent.trim() === "Retry review",
  "ending the Skeptic terminal should replace Open Skeptic terminal with Retry review");
const startBtn = await until(() => page.$$('#highbay-agents .highbay-terminal-empty button')
  .find((button) => button.textContent.trim() === "Start Skeptic"),
  "confirmed stopped Skeptic should offer Start Skeptic");
startBtn.click();
await until(() => page.$('#highbay-agents .highbay-terminal-pane[data-role="skeptic"]'),
  "409 already-running on Start Skeptic should refresh and reveal the live Skeptic terminal");
expect(!page.$('#highbay-agents .workspace-terminal-toolbar [role="alert"]'),
  "409 already-running must not leave a stale error banner on the live terminal");

// A 409 unconfirmed stop transitions to unknown status, removes Start Skeptic,
// and shows the actual failure without repeating the generic unavailable label.
await control(origin, "act", { key: "terminal ended conflict unknown" });
const startBtnUnknown = await until(() => page.$$('#highbay-agents .highbay-terminal-empty button')
  .find((button) => button.textContent.trim() === "Start Skeptic"),
  "confirmed stopped Skeptic should offer Start Skeptic before unconfirmed-stop test");
startBtnUnknown.click();
await until(() => (page.$('#highbay-agents .highbay-terminal-empty [role="alert"]')?.textContent ?? "")
  .includes("Highbay cannot confirm that the Skeptic stopped"),
  "409 unconfirmed stop must explain the conflict in the empty terminal body");
expect(!page.$$('#highbay-agents .highbay-terminal-empty button').some((b) => b.textContent.trim() === "Start Skeptic"),
  "unknown status after 409 must not offer Start Skeptic");
expect(!page.text('#highbay-agents .highbay-terminal-empty').includes("Status is currently unavailable for Skeptic."),
  "409 unconfirmed stop should not repeat the generic unavailable label above the concrete failure");

// A read of the launch in progress can reach the page after the launch was
// refused. It must not pass for a started Skeptic and take the reason away.
await control(origin, "act", { key: "terminal ended refused start" });
const startBtnRefused = await until(() => page.$$('#highbay-agents .highbay-terminal-empty button')
  .find((button) => button.textContent.trim() === "Start Skeptic" && !button.disabled),
  "confirmed stopped Skeptic should offer Start Skeptic before refused-launch test");
const refusedLaunch = () => (page.$('#highbay-agents .highbay-terminal-empty [role="alert"]')?.textContent ?? "")
  .includes("The terminal service refused the launch.");
const send = page.win.fetch;
let deliverLaunchRead;
page.win.fetch = async (path, init) => {
  const response = await send(path, init);
  if (deliverLaunchRead !== undefined || !String(path).endsWith("/workspace/overview")) return response;
  const answer = await response.text();
  if (JSON.parse(answer).team.roles[0]?.state === "starting") {
    await new Promise((resolve) => { deliverLaunchRead = resolve; });
  }
  return { ...response, text: async () => answer };
};
startBtnRefused.click();
await until(() => deliverLaunchRead, "the page should read the launch in progress");
await control(origin, "act", { key: "launch in progress read" });
await until(refusedLaunch, "a refused launch must give its reason in the empty terminal body");
deliverLaunchRead();
await control(origin, "act", { key: "connection unconfirmed no terminal" });
await until(() => !page.$$('#highbay-agents .highbay-terminal-empty button')
  .some((button) => button.textContent.trim() === "Start Skeptic"),
  "a later read should show that the Skeptic's status is unknown");
expect(refusedLaunch(), "a read from before the refusal must not take its reason away");

// True disappearance (role absent from GetWorkspace) returns the dock cleanly
// to Agents -> Activity with no fabricated stopped state or Start button.
await control(origin, "act", { key: "connection unconfirmed managed" });
await until(() => page.$('#highbay-agents .highbay-terminal-pane[data-role="skeptic"]'),
  "managed terminal should reopen before true-disappearance test");
const backLink = await until(() => page.$("#highbay-terminal-back"), "terminal back link missing");
backLink.focus();
await control(origin, "act", { key: "terminal vanished" });
await until(() => {
  const tab = page.$('#highbay-agents [role="tab"][aria-selected="true"]');
  return !page.$('#highbay-agents .workspace-terminal') &&
    !page.$('#highbay-agents .highbay-terminal-empty') &&
    tab !== null && page.doc.activeElement === tab;
}, "true disappearance should return cleanly to Agents -> Activity and focus the Activity tab");

const staleClose = page.$("#highbay-dock-close");
staleClose.focus();
staleClose.click();
await until(() => !page.$('#highbay-agents[data-state="open"]'), "stale terminal dock should close cleanly");
expect(page.doc.activeElement !== page.doc.body && page.doc.activeElement !== staleTrigger,
  "closing after a stale trigger unmounts must land focus on a live control");
page.close();
`)
	team.mu.Lock()
	sawSkepticTicket := slices.Contains(team.calls, "ticket:skeptic")
	sawStartSkeptic := slices.Contains(team.calls, "start-role:skeptic")
	sawRestartSkeptic := slices.Contains(team.calls, "restart:skeptic")
	team.ticketErr = nil
	team.startRole = nil
	team.mu.Unlock()
	require.True(t, sawSkepticTicket, "Open Skeptic terminal should request a skeptic terminal ticket")
	require.True(t, sawStartSkeptic, "TerminalPane Start Skeptic should call start_team_role")
	require.False(t, sawRestartSkeptic, "TerminalPane Start Skeptic must never call restart_team_role")

	// A saved launch result cannot stand in for a registered reviewer on reopen.
	team.mu.Lock()
	team.snapshot.Roles = nil
	team.mu.Unlock()
	reopened, err := cp.GetStudioSnapshot(owner, request)
	require.NoError(t, err)
	require.Equal(t, work.ReviewID, recoveryReviewID(t, reopened.ReviewRecovery))

	// A confirmed clean end offers recovery for this exact, still owed pass.
	setSkeptic("stopped", "ended", "none", "unconfirmed")
	workspace, err = cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Equal(t, work.ReviewID, recoveryReviewID(t, workspace.Designing[0].ReviewRecovery))
	require.Len(t, workspace.Waiting, 1)
	attention, ok := workspace.Waiting[0].Request.AsReviewRecovery()
	require.True(t, ok)
	require.Equal(t, proposal.RequestRevision, attention.RequestRevision)
	status, err = cp.ProjectStatus(owner)
	require.NoError(t, err)
	require.Equal(t, "Retry the design review from the proposal’s Overview.", status.Attention)
	snapshot, err := cp.GetStudioSnapshot(owner, request)
	require.NoError(t, err)
	require.Equal(t, skepticStatusRunning, snapshot.SkepticStatus, "the saved launch did start")
	require.Equal(t, work.ReviewID, recoveryReviewID(t, snapshot.ReviewRecovery))
	require.Equal(t, "skeptic_running", snapshot.Agreement.State)
	require.Equal(t, &work.ReviewID, snapshot.Agreement.ReviewID, "the same waiver remains available")
	input["fixture"] = "retry"
	runPageScript(t, page, input, openRecovery+`
await until(() => page.$("[data-review-recovery] button"), "the interrupted review did not offer Retry");
expect(!page.text("main").includes("Waiting for the Skeptic."), "the interrupted review still said it was waiting for the reviewer");
expect(page.$$("main button").some((button) => button.textContent.trim() === "Agree without the Skeptic’s review"),
  "the interrupted review lost its waiver");
page.close();
`)

	// An independent attachment can become available before the person clicks.
	setSkeptic("connected", "waiting", "none", "subscribed")
	require.Equal(t, "conflict", goaErrorName(cp.RetryDesignReview(owner, retry)))
	require.Equal(t, 1, attempts)
	setSkeptic("stopped", "ended", "none", "unconfirmed")
	stale := *retry
	stale.RequestRevision = "superseded"
	require.Equal(t, "conflict", goaErrorName(cp.RetryDesignReview(owner, &stale)))
	require.Equal(t, 1, attempts)

	start := team.ensureSkeptic
	refusal := genhighbay.MakeConflict(errors.New("The reviewer connection could not be confirmed."))
	for _, trial := range []struct {
		err    error
		name   string
		status codes.Code
		event  string
	}{
		{err: refusal, name: "conflict", status: codes.Unset, event: "skeptic.launch_refused"},
		{err: errors.Join(refusal, errors.New("saved review could not be read")), name: "team_unavailable",
			status: codes.Error, event: "exception"},
	} {
		team.mu.Lock()
		team.ensureSkeptic = func(context.Context) error { return trial.err }
		team.mu.Unlock()
		require.Equal(t, trial.name, goaErrorName(cp.RetryDesignReview(owner, retry)))
		var last sdktrace.ReadOnlySpan
		for _, span := range slices.Backward(traces.Ended()) {
			if span.Name() == "highbay.controlplane.retry_design_review" {
				last = span
				break
			}
		}
		require.NotNil(t, last)
		require.Equal(t, trial.status, last.Status().Code)
		require.NotEmpty(t, last.Events())
		require.Equal(t, trial.event, last.Events()[0].Name)
	}
	team.mu.Lock()
	team.ensureSkeptic = start
	team.mu.Unlock()
	require.NoError(t, cp.RetryDesignReview(owner, retry))
	require.Equal(t, 2, attempts)
	assignment, err = cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	owed, ok := assignment.Work.AsReviewOwed()
	require.True(t, ok)
	require.Equal(t, work, owed, "the retry serves the original pass and revision")
	snapshot, err = cp.GetStudioSnapshot(owner, request)
	require.NoError(t, err)
	require.Nil(t, snapshot.ReviewRecovery)
}

// recoveryReviewID checks that an incomplete proposal offers an exact retry.
func recoveryReviewID(t *testing.T, recovery *genhighbay.ReviewRecovery) genhighbay.ReviewID {
	t.Helper()
	require.NotNil(t, recovery)
	retry, ok := recovery.Action.AsRetry()
	require.True(t, ok)
	return retry.ReviewID
}
