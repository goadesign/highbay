// This file tests the verified change view against the saved review record.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// earlyReviewPageFixture supplies a passed verification to the views test.
// The page reads the review record from the actual saved agreement.
type earlyReviewPageFixture struct {
	*ControlPlane
	build      buildFile
	acceptedAt string
}

// GetWorkspace adds this test's passed build through the normal Verdict projection.
func (fixture earlyReviewPageFixture) GetWorkspace(ctx context.Context, _ *genhighbay.GetWorkspacePayload) (*genhighbay.WorkspaceOverview, error) {
	overview, err := fixture.ControlPlane.GetWorkspace(ctx, nil)
	if err != nil {
		return nil, err
	}
	principal, _ := PrincipalFromContext(ctx)
	fixture.mu.RLock()
	record, err := fixture.ownedCard(principal, fixture.build.ChangeID)
	fixture.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	held := heldBuild{file: fixture.build, record: record, inForce: buildInForce(fixture.build, record)}
	view, err := startedBuild(held, genhighbay.NewBuildDispositionPassed(&genhighbay.BuildPassed{RunID: "passed-build"}))
	if err != nil {
		return nil, err
	}
	open := &genhighbay.OpenBuildSummary{
		ChangeID: record.card.ChangeID, RequestRevision: view.RequestRevision, StartedAt: view.StartedAt,
	}
	target, summaries := viewsBuildTargetFixture(open.ChangeID, open.RequestRevision, record.card.Summary, "main")
	setFixtureVerification(target, genhighbay.VerificationAttempt{
		RunID: "passed-build", State: "passed", InputsCurrent: true, AcceptedAt: fixture.acceptedAt,
	})
	enhancement, fixes, err := fixture.waitingUpdates()
	if err != nil {
		return nil, err
	}
	addWorkspaceBuild(overview, record.card.Summary, open, &projectChanges{
		held: view, target: target, waitingEnhancement: enhancement, requiredFixes: fixes,
	})
	overview.AgreementSummaries = summaries
	return overview, nil
}

// waitingUpdates uses the same decision as the workspace and approval reads
// for the agreement verified by the fixture's passing run.
func (fixture earlyReviewPageFixture) waitingUpdates() (
	enhancement *genhighbay.WorkspaceProposal, fixes []*genhighbay.WorkspaceProposal, err error,
) {
	fixture.mu.RLock()
	defer fixture.mu.RUnlock()
	return fixture.targetWaitingProposals(projectBuilds{}, buildTarget{Agreements: []buildAgreement{{
		ChangeID: fixture.build.ChangeID, RequestRevision: fixture.build.RequestRevision,
	}}})
}

// ReviewVerification opens the exact passed run for this test's saved agreement.
func (fixture earlyReviewPageFixture) ReviewVerification(
	ctx context.Context, payload *genhighbay.ReviewVerificationPayload,
) (*genhighbay.VerificationReviewResult, error) {
	if payload.RunID != "passed-build" {
		return nil, genhighbay.MakeNotFound(errors.New("The selected run does not exist."))
	}
	card, err := fixture.ControlPlane.GetChange(ctx, &genhighbay.GetChangePayload{ChangeID: fixture.build.ChangeID})
	if err != nil {
		return nil, err
	}
	progress, agreements := viewsBuildTargetFixture(card.ChangeID, fixture.build.RequestRevision, card.Summary, "main")
	result := pageVerification(payload.RunID, progress.Target.ID, agreements, true)
	result.AcceptedAt = fixture.acceptedAt
	_, fixes, err := fixture.waitingUpdates()
	if err != nil {
		return nil, err
	}
	if len(fixes) > 0 {
		result.Review.Approval = genhighbay.NewRunApprovalObservationBlocked(&genhighbay.RunApprovalBlocked{
			Reason: fmt.Sprintf("A confirmed defect blocks approval of this result. The required fix is “%s”.", fixes[0].Summary),
		})
	}
	return result, nil
}

// ListTargetVerifications includes the saved passed run addressed by Verdict.
func (fixture earlyReviewPageFixture) ListTargetVerifications(
	ctx context.Context, payload *genhighbay.ListTargetVerificationsPayload,
) (*genhighbay.BuildVerificationList, error) {
	if payload.TargetID != genhighbay.BuildTargetID(strings.Repeat("a", 32)) {
		return nil, genhighbay.MakeNotFound(errors.New("The selected build does not exist."))
	}
	run, err := fixture.ReviewVerification(ctx, &genhighbay.ReviewVerificationPayload{RunID: "passed-build"})
	if err != nil {
		return nil, err
	}
	return &genhighbay.BuildVerificationList{
		CurrentTargetID: &run.TargetID, Runs: []*genhighbay.VerificationRun{pageRunSummary(run)},
		UnreadableRuns: []*genhighbay.UnreadableRun{},
	}, nil
}

// failedCurrentVerificationFixture supplies an active build whose current run
// failed on the same candidate commit as an earlier passed run.
type failedCurrentVerificationFixture struct {
	*ControlPlane
	build buildFile
}

// GetWorkspace projects the open build with a current failed latest verification run.
func (fixture failedCurrentVerificationFixture) GetWorkspace(
	ctx context.Context, _ *genhighbay.GetWorkspacePayload,
) (*genhighbay.WorkspaceOverview, error) {
	overview, err := fixture.ControlPlane.GetWorkspace(ctx, nil)
	if err != nil {
		return nil, err
	}
	principal, _ := PrincipalFromContext(ctx)
	fixture.mu.RLock()
	record, err := fixture.ownedCard(principal, fixture.build.ChangeID)
	fixture.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	held := heldBuild{file: fixture.build, record: record, inForce: buildInForce(fixture.build, record)}
	view, err := startedBuild(held, genhighbay.NewBuildDispositionBuilding(&genhighbay.BuildBuilding{}))
	if err != nil {
		return nil, err
	}
	open := &genhighbay.OpenBuildSummary{
		ChangeID: record.card.ChangeID, RequestRevision: view.RequestRevision, StartedAt: view.StartedAt,
	}
	target, summaries := viewsBuildTargetFixture(open.ChangeID, open.RequestRevision, record.card.Summary, "main")
	setFixtureVerification(target, genhighbay.VerificationAttempt{RunID: "failed-build", State: "failed", InputsCurrent: true, AcceptedAt: open.StartedAt})
	checked, total := 1, 1
	addWorkspaceBuild(overview, record.card.Summary, open, &projectChanges{held: view, target: target})
	overview.OpenBuild.CheckedSlices, overview.OpenBuild.TotalSlices = &checked, &total
	overview.AgreementSummaries = summaries
	return overview, nil
}

// ReviewVerification returns either the current failed run or the earlier passed run on the same commit.
func (fixture failedCurrentVerificationFixture) ReviewVerification(
	ctx context.Context, payload *genhighbay.ReviewVerificationPayload,
) (*genhighbay.VerificationReviewResult, error) {
	if payload.RunID != "failed-build" && payload.RunID != "passed-build" {
		return nil, genhighbay.MakeNotFound(errors.New("The selected run does not exist."))
	}
	card, err := fixture.ControlPlane.GetChange(ctx, &genhighbay.GetChangePayload{ChangeID: fixture.build.ChangeID})
	if err != nil {
		return nil, err
	}
	progress, agreements := viewsBuildTargetFixture(card.ChangeID, fixture.build.RequestRevision, card.Summary, "main")
	passed := payload.RunID == "passed-build"
	result := pageVerification(payload.RunID, progress.Target.ID, agreements, passed)
	result.InputsCurrent = payload.RunID == "failed-build"
	return result, nil
}

// ListTargetVerifications lists the current failed run first and the earlier passed run second.
func (fixture failedCurrentVerificationFixture) ListTargetVerifications(
	ctx context.Context, payload *genhighbay.ListTargetVerificationsPayload,
) (*genhighbay.BuildVerificationList, error) {
	if payload.TargetID != genhighbay.BuildTargetID(strings.Repeat("a", 32)) {
		return nil, genhighbay.MakeNotFound(errors.New("The selected build does not exist."))
	}
	failedRun, err := fixture.ReviewVerification(ctx, &genhighbay.ReviewVerificationPayload{RunID: "failed-build"})
	if err != nil {
		return nil, err
	}
	passedRun, err := fixture.ReviewVerification(ctx, &genhighbay.ReviewVerificationPayload{RunID: "passed-build"})
	if err != nil {
		return nil, err
	}
	return &genhighbay.BuildVerificationList{
		CurrentTargetID: &failedRun.TargetID,
		Runs: []*genhighbay.VerificationRun{
			pageRunSummary(failedRun),
			pageRunSummary(passedRun),
		},
		UnreadableRuns: []*genhighbay.UnreadableRun{},
	}, nil
}

// TestViewsPageShowsReviewAfterAgreement reads the same verdict before and
// after the Skeptic reports, including a completed review with no findings.
func TestViewsPageShowsReviewAfterAgreement(t *testing.T) {
	t.Parallel()
	for _, check := range []struct {
		name     string
		findings []*genhighbay.ReportedSkepticFinding
		want     string
	}{
		{name: "empty", want: "The independent review finished after you agreed and reported no issues."},
		{
			name: "finding",
			findings: []*genhighbay.ReportedSkepticFinding{{
				TargetKey: "commander", Kind: "defect", Title: "Approval can expire while rollback is queued",
				SkepticView: "The receiver checks expiry on receipt and then queues the command.",
			}},
			want: "The receiver checks expiry on receipt and then queues the command.",
		},
		{
			name: "dissent",
			findings: []*genhighbay.ReportedSkepticFinding{{
				TargetKey: "commander", Kind: "dissent", Title: "Approval history would be easier to audit in one place",
				SkepticView: "The design works, but a single history would make approvals easier to trace.",
			}},
			want: "The design works, but a single history would make approvals easier to trace.",
		},
	} {
		t.Run(check.name, func(t *testing.T) {
			cp, proposal, agreed := agreementBeforeReviewFixture(t, pageOwner)
			var nextRevision string
			nextTitle := "Explain where the rollback approval is checked"
			if check.name == "finding" {
				nextTitle = "Run queued rollbacks before their approval expires"
			}
			if len(check.findings) > 0 {
				design := baseStudioSystemEval()
				design.Decisions = nil
				design.Flows[0].Examples = []*genhighbay.StudioFlowExample{{
					Key:              "approval_current",
					Title:            "Approval is current when rollback runs",
					Input:            "An approved rollback reaches the front of the queue before the approval expires.",
					Expect:           "The rollback executes.",
					VerificationKind: "deterministic",
					StepValues: map[string]string{
						"rollback_executed": "The queue releases the rollback three minutes before approval expires.",
					},
				}}
				op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("b", 32), "approval-current", design)
				analysis := studioCP1RevisionAnalysis(agreed.Examples)
				analysis.Summary = nextTitle
				next, err := cp.ReviseChange(asCaller(pageOwner, CallerGuide), &genhighbay.ReviseChangePayload{
					ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
					RevisionNote: analysis.Summary, Analysis: analysis, StoryRefreshOpID: &op,
				})
				require.NoError(t, err)
				require.NotNil(t, next.ProposedRevision)
				nextRevision = next.ProposedRevision.RequestRevision
			}
			buildStarted := time.Date(2026, time.December, 21, 16, 30, 0, 0, time.UTC)
			ps := startPageServer(t, earlyReviewPageFixture{
				ControlPlane: cp,
				acceptedAt:   buildStarted.Add(12 * time.Minute).Format(time.RFC3339),
				build: buildFile{
					ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision,
					StartedAt: buildStarted, Number: 1,
				},
			})
			skeptic := asCaller(pageOwner, CallerSkeptic)
			ps.act("file-late-review", func() {
				_, err := cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
					ChangeID: proposal.ChangeID, ReviewedRevision: proposal.RequestRevision,
					Findings: nonNilSlice(check.findings), Rechecks: []*genhighbay.ReportedSkepticRecheck{},
				})
				assert.NoError(t, err)
			})
			ps.act("keep-update", func() {
				_, err := cp.DeferProposal(asCaller(pageOwner, CallerUser), &genhighbay.ChangeRevision{
					ChangeID: agreed.ChangeID, RequestRevision: nextRevision,
				})
				assert.NoError(t, err)
			})
			runPageScript(t, ps, map[string]any{
				"change": agreed.ChangeID, "want": check.want, "nextRevision": nextRevision, "agreedRevision": agreed.RequestRevision,
				"agreedSummary": agreed.Summary, "nextTitle": nextTitle,
				"nextReady": check.name == "dissent", "requiredFix": check.name == "finding",
			}, `
let page = await openPage(origin, { link: input.link });
const review = () => page.$('section[aria-labelledby="review-after-agreement-title"]');
const pending = "The independent review has yet to report on the design you agreed to.";
const address = "/views?change=" + input.change + "&verdict=passed-build";
await until(() => page.$('main a[href="' + address + '"]'), "the project did not link to the passing run");
const requests = await until(() => page.$('#highbay-needs-you-toggle'), "the workspace did not open");
requests.click();
const verdict = await until(() => page.$('#highbay-needs-you-tray a[href="' + address + '"]'), "the verdict was not listed");
expect(verdict.textContent.includes("Review result"), "Needs you did not name the action for the passing run");
verdict.click();
await until(() => review()?.textContent.includes(pending), "the verdict did not show the pending review");
expect(page.text("main h1") === "1 scenario passed", "the verdict did not show the verification result");
expect(page.text('.workspace-journey [aria-current="step"]') === "Validate", "the workspace did not mark the Validate stage");
await control(origin, "act", { key: "file-late-review" });
await until(() => review()?.textContent.includes(input.want), "the open verdict did not show the submitted review");
expect(!review().textContent.includes(pending), "the old pending message remained");
if (input.nextRevision) {
  const nextAction = input.requiredFix ? "Review required fix" : "Read the update";
  const next = await until(() => page.$$("main a").find((link) => link.textContent.trim() === nextAction),
    "Validate did not name the action for its waiting proposal");
  const query = new page.win.URLSearchParams(next?.search);
  expect(query.get("change") === input.change && query.get("revision") === input.nextRevision,
    "the review must link to the exact waiting proposal");
  next.click();
  await until(() => page.text("main h1") === input.nextTitle &&
    review() === null && page.win.location.search === next.search, "the addressed proposal did not open from the verdict");
  page.win.history.back();
  await until(() => review()?.textContent.includes(input.want), "back did not recover the same verdict");
}
const original = page.$('main a[href="/views?change=' + input.change + '&revision=' + input.agreedRevision + '&version=saved"]');
expect(original?.textContent.trim() === input.agreedSummary, "the verified result lost the link to the agreement");
original.click();
await until(() => page.text("main h1") === input.agreedSummary && page.$(".brief-original"), "the old agreement did not reopen");
page.win.history.back();
await until(() => review()?.textContent.includes(input.want), "back did not recover the verification result");
page.win.history.pushState(null, "", "/views?change=" + input.change + "&verdict=another-run");
page.win.dispatchEvent(new page.win.PopStateEvent("popstate"));
await until(() => page.text("main h1") === "The result could not be opened", "an old verdict address opened a different run");
expect(review() === null, "the old verdict showed evidence from the other run");
page.win.history.pushState(null, "", "/views?change=" + input.change);
page.win.dispatchEvent(new page.win.PopStateEvent("popstate"));
await until(() => page.$('main[data-view="build"]') && page.text("main h1") === "Verification passed",
  "the short address did not open the single-agreement build");
const result = page.$('main a[href="' + address + '"]');
expect(result?.textContent.trim() === "Review result", "the build lost the exact passing verdict");
if (input.nextRevision) {
  const update = page.$('main a[href="/views?change=' + input.change + '&revision=' + input.nextRevision + '"]');
  expect(input.nextReady ? update?.textContent.trim() === "Read the update" : update === null,
    "the build did not match the waiting proposal's readiness");
  await control(origin, "act", { key: "keep-update" });
  page.close();
  page = await openPage(origin, { link: input.link + "-deferred", search: address.slice("/views".length) });
  if (input.requiredFix) {
    const updateAfterDeferral = await until(() => review()?.textContent.includes(input.want) && page.$(".verification-update"),
      "the saved result did not reopen with its required fix after deferral");
    const fix = updateAfterDeferral?.querySelector("a");
    expect(fix?.textContent.trim() === "Review required fix" && fix?.search === "?change=" + input.change + "&revision=" + input.nextRevision,
      "Validate did not keep the exact required fix reachable after deferral");
    const expectedReason = 'A confirmed defect blocks approval of this result. The required fix is “' + input.nextTitle + '”.';
    const approvalReasons = page.$$('main [role="status"]').filter(item =>
      item.textContent.includes("A confirmed defect blocks approval of this result."));
    expect(approvalReasons.length === 1 && updateAfterDeferral.contains(approvalReasons[0]) &&
      approvalReasons[0].textContent === expectedReason &&
      updateAfterDeferral.querySelectorAll("a").length === 1,
      "Validate did not show the approval refusal once beside its exact recovery link");
    expect(page.text("main h1") === "1 scenario passed" &&
      !page.$$("main button").some(button => button.textContent.trim() === "Approve and merge"),
      "The required fix lost the passing result or enabled approval");
    fix.click();
    await until(() => page.text("main h1") === input.nextTitle,
      "the required fix did not reopen from Validate after deferral");
  } else {
    await until(() => review()?.textContent.includes(input.want) && page.$(".verification-update") === null,
      "Validate still prompted to read the optional update after deferral");
  }
}
page.close();
`)
		})
	}
}

// TestViewsPageExplainsMissingVerification opens a missing run and checks that
// the verification recovery view explains the failure and offers a retry.
func TestViewsPageExplainsMissingVerification(t *testing.T) {
	t.Parallel()
	ps := startPageServer(t, pageControlPlane(t, Options{}))
	runPageScript(t, ps, map[string]any{"run": verifyrun.NewRunID()}, `
const search = "?change=refunds&verdict=" + input.run;
const page = await openPage(origin, { link: input.link, search });
await until(() => page.text("main h1") === "The result could not be opened",
  "the missing run did not open the verification recovery view");
const path = "/verifications/" + input.run + "/review";
const failure = page.requests.find((request) => request.path.endsWith(path));
expect(failure?.status === 404 && JSON.parse(failure.answer).name === "not_found",
  "the server did not return the declared missing-run error");
expect(page.text("main [role=alert]") === "Highbay could not find this verification result.",
  "the recovery view did not explain the missing result");
const retry = page.$$("main button").find((button) => button.textContent === "Retry");
expect(retry && !retry.disabled, "the missing result had no recovery action");
const reads = page.requests.filter((request) => request.path.endsWith(path)).length;
retry.click();
await until(() => page.requests.filter((request) => request.path.endsWith(path)).length > reads,
  "Retry did not reopen the same result");
page.close();
`)
}

// TestViewsPageReopensCurrentDesignDuringBuild recovers from a missing
// version without leaving the request's Design stage for its open build.
func TestViewsPageReopensCurrentDesignDuringBuild(t *testing.T) {
	t.Parallel()
	cp, _, agreed := agreementBeforeReviewFixture(t, pageOwner)
	ps := startPageServer(t, failedCurrentVerificationFixture{
		ControlPlane: cp,
		build: buildFile{
			ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision,
			StartedAt: time.Now().UTC(), Number: 1,
		},
	})
	runPageScript(t, ps, map[string]any{
		"change": agreed.ChangeID, "revision": agreed.RequestRevision, "summary": agreed.Summary,
	}, `
const search = "?change=" + input.change + "&revision=missing-version&version=saved";
const page = await openPage(origin, { link: input.link, search });
await until(() => page.text("main h1") === "Could not read the design for this request.",
  "the missing saved version did not open the recovery view");
const current = page.$$("main button").find((button) => button.textContent === "Open the agreed design");
expect(current && !current.disabled, "the current design action was missing");
current.click();
const target = new URLSearchParams(page.win.location.search);
expect(target.get("change") === input.change && target.get("revision") === input.revision,
  "the recovery action opened the request without its current design version");
await until(() => page.text("main h1") === input.summary &&
  page.text('.workspace-journey [aria-current="step"]') === "Design", "the current design did not open");
page.close();
`)
}

// TestViewsPageFailedCurrentVerificationShowsTruthfulLabels proves that a
// current failing verification surfaces "Verification failed" on Build and
// stops earlier-run evidence from promising "Approve and merge" on Validate.
func TestViewsPageFailedCurrentVerificationShowsTruthfulLabels(t *testing.T) {
	t.Parallel()
	cp, _, agreed := agreementBeforeReviewFixture(t, pageOwner)
	ps := startPageServer(t, failedCurrentVerificationFixture{
		ControlPlane: cp,
		build: buildFile{
			ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision,
			StartedAt: time.Now().UTC(), Number: 1,
		},
	})
	runPageScript(t, ps, map[string]any{"change": agreed.ChangeID}, `
const page = await openPage(origin, { link: input.link });
await until(() => page.$(".project-build-progress") !== null, "Project page did not show the active build");
expect(page.text(".project-build-progress") === "Verification failed",
  "Project page In the build progress must report Verification failed, got: " + page.text(".project-build-progress"));
const openBuild = page.$$("main a").find((link) => link.textContent.includes("Open build"));
expect(openBuild !== undefined, "Project page lost the Open build link");
openBuild.click();
await until(() => page.$('main[data-view="build"]') && page.text("main h1") === "Verification failed",
  "Build did not report Verification failed when the current verification run failed, got: " + page.text("main h1"));
const reviewLink = page.$$("main a").find((link) => link.textContent.trim() === "Review result");
expect(reviewLink !== undefined, "Build lost the Review result link for the failed run");
reviewLink.click();
await until(() => page.$('main[data-view="verdict"]') && page.text("main h1") === "1 scenario failed",
  "Review result did not open the failed verification result");
expect(!page.$$("main button").some((btn) => btn.textContent.includes("Approve and merge")),
  "a failed verdict must not expose Approve and merge");
const evidenceTab = page.$$(".verdict-tabs a").find((link) => link.textContent.trim() === "Evidence & runs");
expect(evidenceTab !== undefined, "the failed result lost its evidence tab");
evidenceTab.click();
await until(() => page.$('main[data-view="verdict"] .verification-evidence'), "evidence tab did not open");
page.win.history.pushState(null, "", "/views?change=" + input.change + "&verdict=failed-build&tab=evidence&run=passed-build");
page.win.dispatchEvent(new page.win.PopStateEvent("popstate"));
await until(() => page.$(".verdict-current-banner") !== null, "earlier passed run banner did not appear");
const banner = page.text(".verdict-current-banner");
expect(banner.includes("Earlier verification run — the current check on this build did not pass."),
  "earlier-run banner did not truthfully report that the current check failed: " + banner);
expect(!banner.includes("Approve and merge"),
  "earlier-run banner falsely promised Approve and merge while the current check failed: " + banner);
const openCurrent = page.$(".verdict-current-banner a");
expect(openCurrent !== null, "earlier-run banner lost Open current result link");
openCurrent.click();
await until(() => page.$('main[data-view="verdict"]') && page.text("main h1") === "1 scenario failed",
  "Open current result did not return to the current failed verdict");
page.close();
`)
}
