// This file tests the verified change view against the saved review record.
package controlplane

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// earlyReviewPageFixture supplies a passed verification to the views test.
// The page reads the review record from the actual saved agreement.
type earlyReviewPageFixture struct {
	*ControlPlane
	build buildFile
}

// GetWorkspace adds this test's passed build through the normal Verdict projection.
func (fixture earlyReviewPageFixture) GetWorkspace(ctx context.Context) (*genhighbay.WorkspaceOverview, error) {
	overview, err := fixture.ControlPlane.GetWorkspace(ctx)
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
	target.LatestRun = &genhighbay.VerificationRunSummary{
		RunID: "passed-build", State: "passed", InputsCurrent: true, AcceptedAt: open.StartedAt,
	}
	addWorkspaceBuild(overview, record.card.Summary, open, &projectChanges{held: view, target: target})
	overview.AgreementSummaries = summaries
	if proposal := record.latest().card; proposal.RequestRevision != record.card.RequestRevision {
		for _, item := range overview.Waiting {
			if verdict, ok := item.Request.AsVerdict(); ok && verdict.RunID == "passed-build" {
				verdict.WaitingEnhancement = &genhighbay.WorkspaceProposal{
					ChangeID: record.card.ChangeID, RequestRevision: proposal.RequestRevision, Summary: proposal.Summary,
				}
			}
		}
	}
	return overview, nil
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
	return pageVerification(payload.RunID, progress.Target.ID, agreements, true), nil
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
				analysis.Summary = "Explain where the rollback approval is checked."
				next, err := cp.ReviseChange(asCaller(pageOwner, CallerGuide), &genhighbay.ReviseChangePayload{
					ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
					RevisionNote: analysis.Summary, Analysis: analysis, StoryRefreshOpID: &op,
				})
				require.NoError(t, err)
				require.NotNil(t, next.ProposedRevision)
				nextRevision = next.ProposedRevision.RequestRevision
			}
			ps := startPageServer(t, earlyReviewPageFixture{
				ControlPlane: cp,
				build: buildFile{
					ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision,
					StartedAt: time.Now().UTC(), Number: 1,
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
			runPageScript(t, ps, map[string]any{
				"change": agreed.ChangeID, "want": check.want, "nextRevision": nextRevision, "agreedRevision": agreed.RequestRevision,
				"agreedSummary": agreed.Summary, "nextReady": check.name == "dissent",
			}, `
const page = await openPage(origin, { link: input.link });
const review = () => page.$('section[aria-labelledby="review-after-agreement-title"]');
const pending = "The independent review has yet to report on the design you agreed to.";
const address = "/views?change=" + input.change + "&verdict=passed-build";
await until(() => page.$('main a[href="' + address + '"]'), "the project did not link to the passing run");
const requests = await until(() => page.$('a[href="/views?view=needs-you"]'), "the workspace did not open");
requests.click();
const verdict = await until(() => page.$('.workspace-waiting a[href="' + address + '"]'), "the verdict was not listed");
verdict.click();
await until(() => review()?.textContent.includes(pending), "the verdict did not show the pending review");
expect(page.text("main h1") === "1 test passed", "the verdict did not show the verification result");
expect(page.text('.workspace-journey [aria-current="step"]') === "Validate", "the workspace did not mark the Validate stage");
await control(origin, "act", { key: "file-late-review" });
await until(() => review()?.textContent.includes(input.want), "the open verdict did not show the submitted review");
expect(!review().textContent.includes(pending), "the old pending message remained");
if (input.nextRevision) {
  const next = page.$$("main a").find((link) => link.textContent.trim() === "Read the update");
  const query = new page.win.URLSearchParams(next?.search);
  expect(query.get("change") === input.change && query.get("revision") === input.nextRevision,
    "the review must link to the exact waiting proposal");
  next.click();
  await until(() => page.text("main h1") === "Explain where the rollback approval is checked." &&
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
}
page.close();
`)
		})
	}
}
