// This file drives landing a change from the Studio on the served views
// page: the evidence of the passed build, Approve & Merge, Merge into the
// branch, and the approval owner and run binaries it honors.
package controlplane

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// TestViewsPageApprovesAndMergesPassedResult verifies the inline Verification
// results and single "Approve & Merge into <branch>" flow, plus merge-retry
// recovery when approval succeeds before a Git merge refusal.
func TestViewsPageApprovesAndMergesPassedResult(t *testing.T) {
	spec := reportSpec{
		SuiteID:     "orders_acceptance",
		SuiteCommit: strings.Repeat("2", 40),
		Environment: "sim",
		Artifacts:   map[string]string{"orders": strings.Repeat("a", 64)},
	}
	user := WithPrincipal(context.Background(), Principal{ID: pageOwner, CallerID: pageUserID, Kind: CallerUser})

	t.Run("approves and merges in one action", func(t *testing.T) {
		target := &pageTarget{artifacts: spec.Artifacts}
		cp := pageControlPlane(t, buildFixtureOptions(t, Options{ResolvePromotionTarget: target.resolve}))
		_, err := cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: true})
		require.NoError(t, err)
		proposed := saveProposedCardFixture(t, cp, pageOwner, "chg-approve-merge", "Route refunds to a manager.", refundAnalysis("Route refunds to a manager."))
		proposed = attachBuildSnapshot(t, cp, proposed.ChangeID)
		confirmed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
			ChangeID:        proposed.ChangeID,
			RequestRevision: proposed.RequestRevision,
			Answers:         map[string]string{},
			Examples:        proposed.Examples,
		})
		require.NoError(t, err)
		saveStoredBuildFixture(t, cp, confirmed)
		cp.mu.RLock()
		savedBuild, found, err := cp.cards.loadOpenBuild()
		cp.mu.RUnlock()
		require.NoError(t, err)
		require.True(t, found)
		commit := commitBuilderCandidateFixture(t, cp, confirmed)
		writeListedRunAt(t, cp.runsDir, pageOwner, confirmed, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", savedBuild.StartedAt.Add(time.Second), true, commit)
		runOut, err := cp.GetVerification(user, &genhighbay.GetVerificationPayload{RunID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
		require.NoError(t, err)
		completed, ok := runOut.State.AsCompleted()
		require.True(t, ok)
		reportRaw, err := os.ReadFile(filepath.Join(cp.runsDir, "reports", completed.Report.ReportDigest+".json"))
		require.NoError(t, err)
		var loadedReport verify.Report
		require.NoError(t, json.Unmarshal(reportRaw, &loadedReport))
		target.update(func(p *pageTarget) { p.report = loadedReport })
		ps := startPageServer(t, cp)
		runPageScript(t, ps, map[string]any{
			"digest":    loadedReport.Digest,
			"revision":  confirmed.RequestRevision,
			"candidate": commit,
		}, viewsPageScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(
  () => page.$("#highbay-approve-and-merge") && !page.$("#highbay-approve-and-merge").disabled,
  "passed build did not enable Approve & Merge"
);
expect(
  page.text("#highbay-verification-card").includes("2 passed") &&
    page.text("#highbay-verification-card").includes("holdout-1"),
  "inline verification card did not render scenario results"
);
const btnText = page.text("#highbay-approve-and-merge");
expect(btnText.startsWith("Approve & Merge into "), "button omitted target branch: " + btnText);
const targetBranch = btnText.replace("Approve & Merge into ", "").trim();
checkControl(page, page.$("#highbay-approve-and-merge"), "Approve & Merge button");

await control(origin, "hold", { key: "POST /changes/chg-approve-merge/approve-and-merge" });
page.$("#highbay-approve-and-merge").click();
await until(
  () =>
    page.$("#highbay-approve-and-merge")?.disabled &&
    page.text("#highbay-approve-and-merge").includes("Approving & merging"),
  "Approve & Merge showed no busy state"
);
const sent = page.sent("POST", "/changes/chg-approve-merge/approve-and-merge");
expect(
  sent.length === 1 &&
    JSON.stringify(sent[0].body) ===
      JSON.stringify({
        request_revision: input.revision,
        candidate_commit: input.candidate,
        report_digest: input.digest,
        target_branch: targetBranch,
      }),
  "approve_and_merge payload mismatch: " + JSON.stringify(sent)
);
await control(origin, "release", { key: "POST /changes/chg-approve-merge/approve-and-merge" });
await until(
  () => page.text("#highbay-results-merge-section").includes("Merged"),
  "Change Workspace did not transition to Merged"
);
const stored = await readCard("chg-approve-merge");
expect(
  stored.approval &&
    stored.approval.approved_by === input.owner &&
    stored.approval.report_digest === input.digest,
  "saved Change Card did not record approval"
);
page.close();
`)
	})

	t.Run("recovers with Merge into branch when Git refuses after approval", func(t *testing.T) {
		target := &pageTarget{artifacts: spec.Artifacts}
		cp := pageControlPlane(t, buildFixtureOptions(t, Options{ResolvePromotionTarget: target.resolve}))
		_, err := cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: true})
		require.NoError(t, err)
		proposed := saveProposedCardFixture(t, cp, pageOwner, "chg-merge-retry", "Route refunds to a manager.", refundAnalysis("Route refunds to a manager."))
		proposed = attachBuildSnapshot(t, cp, proposed.ChangeID)
		confirmed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
			ChangeID:        proposed.ChangeID,
			RequestRevision: proposed.RequestRevision,
			Answers:         map[string]string{},
			Examples:        proposed.Examples,
		})
		require.NoError(t, err)
		saveStoredBuildFixture(t, cp, confirmed)
		cp.mu.RLock()
		savedBuild, found, err := cp.cards.loadOpenBuild()
		cp.mu.RUnlock()
		require.NoError(t, err)
		require.True(t, found)
		commit := commitBuilderCandidateFixture(t, cp, confirmed)
		writeListedRunAt(t, cp.runsDir, pageOwner, confirmed, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", savedBuild.StartedAt.Add(time.Second), true, commit)
		runOut, err := cp.GetVerification(user, &genhighbay.GetVerificationPayload{RunID: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"})
		require.NoError(t, err)
		completed, ok := runOut.State.AsCompleted()
		require.True(t, ok)
		reportRaw, err := os.ReadFile(filepath.Join(cp.runsDir, "reports", completed.Report.ReportDigest+".json"))
		require.NoError(t, err)
		var loadedReport verify.Report
		require.NoError(t, json.Unmarshal(reportRaw, &loadedReport))
		target.update(func(p *pageTarget) { p.report = loadedReport })
		wsDir, _, _ := cp.currentWorkspaceTarget()
		origMod, err := os.ReadFile(filepath.Join(wsDir, "go.mod"))
		require.NoError(t, err)
		ps := startPageServer(t, cp)
		ps.act("dirty-repo", func() {
			require.NoError(t, os.WriteFile(filepath.Join(wsDir, "go.mod"), append([]byte(nil), append(origMod, []byte("\n// dirty\n")...)...), 0o600))
		})
		ps.act("clean-repo", func() {
			require.NoError(t, os.WriteFile(filepath.Join(wsDir, "go.mod"), origMod, 0o600))
		})
		runPageScript(t, ps, nil, viewsPageScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(
  () => page.$("#highbay-approve-and-merge") && !page.$("#highbay-approve-and-merge").disabled,
  "Approve & Merge did not enable"
);
const initialVersion = JSON.parse(page.sent("GET", "/changes")[0].answer).version;
await control(origin, "act", { key: "dirty-repo" });
page.$("#highbay-approve-and-merge").click();
await until(
  () => page.sent("POST", "/changes/chg-merge-retry/approve-and-merge").some((r) => r.status !== undefined),
  "approve_and_merge request did not finish"
);
await until(
  () => page.$("#highbay-merge-error") && page.$("#highbay-merge-change"),
  "refused merge after approval did not switch button to Merge into <branch>: " + JSON.stringify(page.sent("POST", "/changes/chg-merge-retry/approve-and-merge"))
);
expect(
  page.text("#highbay-merge-bar").includes("Approved · Ready to merge"),
  "merge bar did not preserve approval after Git refusal: " + page.text("#highbay-merge-bar")
);

// F17b (recorded approval): holding or failing a re-read of review_verification
// must not leave Merge into <branch> enabled on cached recorded approval.
// Let the post-approval wait_for_changes + list/build/review refreshes settle
// completely before arming the hold + 503 reply so the reopen owns the single
// review_verification read.
const recordedReviewPath = "/verifications/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb/review";
await until(() => {
  const changesReqs = page.sent("GET", "/changes");
  const latestChanges = changesReqs[changesReqs.length - 1];
  const latestVersion =
    latestChanges && latestChanges.answer ? JSON.parse(latestChanges.answer).version : "";
  const parkedOnLatest = page
    .sent("GET", "/change-updates")
    .some(
      (r) =>
        r.status === undefined &&
        new URLSearchParams(r.search).get("since") === latestVersion
    );
  return (
    page.$("#highbay-nav-changes") &&
    page.$("#highbay-merge-change") &&
    !page.$("#highbay-merge-change").disabled &&
    latestVersion !== "" &&
    latestVersion !== initialVersion &&
    parkedOnLatest &&
    changesReqs.every((r) => r.status !== undefined) &&
    page.sent("GET", "/changes/chg-merge-retry").every((r) => r.status !== undefined) &&
    page.sent("GET", "/changes/chg-merge-retry/build").every((r) => r.status !== undefined) &&
    page.sent("GET", "/changes/chg-merge-retry/verifications").every((r) => r.status !== undefined) &&
    page.sent("GET", recordedReviewPath).every((r) => r.status !== undefined)
  );
}, "post-approval background review refresh did not settle");
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-open-change-chg-merge-retry"), "Board did not show card");
const reviewCountBeforeOpen = page.sent("GET", recordedReviewPath).length;
await control(origin, "hold", { key: "GET " + recordedReviewPath });
await control(origin, "reply", {
  key: "GET " + recordedReviewPath,
  status: 503,
  body: { name: "unavailable", id: "rev-503", message: "Promotion target temporarily unreachable.", temporary: true, timeout: false, fault: false },
});
page.$("#highbay-open-change-chg-merge-retry").click();
await until(
  () =>
    page.sent("GET", recordedReviewPath).length > reviewCountBeforeOpen &&
    page.sent("GET", recordedReviewPath).some((r) => r.status === undefined) &&
    !page.$("#highbay-merge-change") &&
    (!page.$("#highbay-approve-and-merge") || page.$("#highbay-approve-and-merge").disabled),
  "in-flight review_verification refresh left Merge enabled on cached recorded review"
);
await control(origin, "release", { key: "GET " + recordedReviewPath });
await until(
  () => page.$("#highbay-review-read-error") && !page.$("#highbay-merge-change") && (!page.$("#highbay-approve-and-merge") || page.$("#highbay-approve-and-merge").disabled),
  "failed review_verification refresh left Merge enabled on cached recorded review"
);
Array.from(page.$$("#highbay-review-read-error button")).find((b) => b.textContent.trim() === "Retry").click();
await until(
  () => page.$("#highbay-merge-change") && !page.$("#highbay-merge-change").disabled,
  "Retry after failed review_verification refresh did not restore Merge into <branch>"
);

await control(origin, "act", { key: "clean-repo" });
await until(
  () => page.$("#highbay-merge-change") && !page.$("#highbay-merge-change").disabled,
  "Merge into <branch> did not settle after cleaning repo"
);
page.$("#highbay-merge-change").click();
await until(
  () => page.sent("POST", "/changes/chg-merge-retry/merge").some((r) => r.status === 200),
  "Merge retry did not call merge_change cleanly"
);
page.close();
`)
	})
}

// TestViewsPageHonorsApprovalOwnerAndRunBinaries verifies that:
//  1. When the verification-review owner reports approval.state="blocked" (e.g.
//     changed published promotion binaries), Approve & Merge stays disabled and
//     surfaces the owner's reason alongside Binaries built by this run.
//  2. When a newer failed run exists alongside the passed build's run_id,
//     selecting the newer run updates Binaries built by this run to the selected
//     run while Approve & Merge stays bound to passedBuild.run_id.
//  3. Build again… opens a blocking confirmation modal before restarting a build.
func TestViewsPageHonorsApprovalOwnerAndRunBinaries(t *testing.T) {
	t.Parallel()
	spec := reportSpec{
		SuiteID:     "orders_acceptance",
		SuiteCommit: strings.Repeat("2", 40),
		Environment: "sim",
		Artifacts:   map[string]string{"orders": strings.Repeat("a", 64)},
	}
	user := WithPrincipal(context.Background(), Principal{ID: pageOwner, CallerID: pageUserID, Kind: CallerUser})

	target := &pageTarget{artifacts: spec.Artifacts}
	cp := pageControlPlane(t, buildFixtureOptions(t, Options{ResolvePromotionTarget: target.resolve}))
	_, err := cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: true})
	require.NoError(t, err)
	proposed := saveProposedCardFixture(t, cp, pageOwner, "chg-owner-approval", "Route refunds to a manager.", refundAnalysis("Route refunds to a manager."))
	proposed = attachBuildSnapshot(t, cp, proposed.ChangeID)
	confirmed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID:        proposed.ChangeID,
		RequestRevision: proposed.RequestRevision,
		Answers:         map[string]string{},
		Examples:        proposed.Examples,
	})
	require.NoError(t, err)
	saveStoredBuildFixture(t, cp, confirmed)
	cp.mu.RLock()
	savedBuild, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)

	commit := commitBuilderCandidateFixture(t, cp, confirmed)
	earlierWrittenRunID := strings.Repeat("9", 32)
	passedRunID := strings.Repeat("a", 32)
	failedRunID := strings.Repeat("b", 32)
	writeListedRunAt(t, cp.runsDir, pageOwner, confirmed, earlierWrittenRunID, savedBuild.StartedAt.Add(500*time.Millisecond), true, commit)
	setListedRunSource(t, cp.runsDir, earlierWrittenRunID, verify.TestsWritten)
	editVerificationRequest(t, cp.runsDir, earlierWrittenRunID, func(req *verifyrun.Request) {
		req.StoryContext = verifyrun.StoryContext{
			State:          verifyrun.StoryRecorded,
			BuildNumber:    1,
			BuildStartedAt: savedBuild.StartedAt,
			Stories: []designeval.StorySummary{{
				Name: "Voucher orders",
				Flows: []designeval.StoryFlow{{
					Key:      "voucher",
					Title:    "Apply voucher",
					Complete: true,
					Steps: []designeval.StoryStep{
						{Key: "start", Summary: "Enter voucher", Kind: "start"},
						{Key: "end", Summary: "Discount applied", Kind: "outcome"},
					},
				}},
			}},
			TestCoverage: &verifyrun.TestCoverageSnapshot{
				Report:  1,
				Answers: []*genhighbay.ConfirmedAnswer{},
				Examples: []*genhighbay.ExampleItem{{
					ID:               "ex_voucher_01",
					Scenario:         "Original voucher example",
					InputSummary:     "$40 cart with SAVE10",
					ExpectedOutcome:  "$30 total charged",
					VerificationKind: "deterministic",
				}},
				CoverageStatements: []*genhighbay.TestCoverageStatement{{
					Scenario:    "ApplyVoucher",
					QuestionIds: []genhighbay.TestCoverageReference{},
					ExampleIds:  []genhighbay.TestCoverageReference{"ex_voucher_01"},
					Explanation: "Verifies the original voucher discount.",
				}},
			},
		}
	})
	writeListedRunAt(t, cp.runsDir, pageOwner, confirmed, passedRunID, savedBuild.StartedAt.Add(time.Second), true, commit)
	writeListedRunAt(t, cp.runsDir, pageOwner, confirmed, failedRunID, savedBuild.StartedAt.Add(2*time.Second), false, commit)

	runOut, err := cp.GetVerification(user, &genhighbay.GetVerificationPayload{RunID: passedRunID})
	require.NoError(t, err)
	completed, ok := runOut.State.AsCompleted()
	require.True(t, ok)
	require.NotNil(t, runOut.CandidateBinariesDir)
	passedBinariesDir := *runOut.CandidateBinariesDir

	failedOut, err := cp.GetVerification(user, &genhighbay.GetVerificationPayload{RunID: failedRunID})
	require.NoError(t, err)
	require.NotNil(t, failedOut.CandidateBinariesDir)
	failedBinariesDir := *failedOut.CandidateBinariesDir

	reportRaw, err := os.ReadFile(filepath.Join(cp.runsDir, "reports", completed.Report.ReportDigest+".json"))
	require.NoError(t, err)
	var loadedReport verify.Report
	require.NoError(t, json.Unmarshal(reportRaw, &loadedReport))

	// Initially mismatch the published artifact digest so review_verification blocks approval.
	target.update(func(p *pageTarget) {
		p.report = loadedReport
		p.artifacts = map[string]string{"orders": strings.Repeat("b", 64)}
	})

	ps := startPageServer(t, cp)
	ps.act("publish-matching-binaries", func() {
		target.update(func(p *pageTarget) {
			p.artifacts = map[string]string{"orders": strings.Repeat("a", 64)}
		})
	})
	ps.act("mismatch-binaries", func() {
		target.update(func(p *pageTarget) {
			p.artifacts = map[string]string{"orders": strings.Repeat("f", 64)}
		})
	})

	runPageScript(t, ps, map[string]any{
		"earlierWrittenRunID": earlierWrittenRunID,
		"passedRunID":         passedRunID,
		"failedRunID":         failedRunID,
		"passedBinariesDir":   passedBinariesDir,
		"failedBinariesDir":   failedBinariesDir,
		"passedDigest":        loadedReport.Digest,
		"candidate":           commit,
		"startedAt":           savedBuild.StartedAt.UTC().Format(time.RFC3339Nano),
	}, viewsPageScriptHelpers+`
const page = await openPage(origin, { link: input.link });
const passedReviewPath = "/verifications/" + input.passedRunID + "/review";
await until(
  () =>
    page.sent("GET", passedReviewPath).some((r) => r.status === 200) &&
    page.$("#highbay-verification-card") &&
    page.$("#highbay-approve-blocked") &&
    page.$("#highbay-merge-bar"),
  "page did not load passedBuild's owner review alongside the newer failed run"
);
const ownerReview = JSON.parse(page.sent("GET", passedReviewPath).find((r) => r.status === 200).answer);
expect(
  ownerReview.review.approval.state === "blocked" && ownerReview.review.approval.reason,
  "promotion discrepancy did not block approval: " + JSON.stringify(ownerReview.review.approval)
);
const approveBtn = page.$("#highbay-approve-and-merge");
expect(
  !approveBtn || approveBtn.disabled,
  "Approve & Merge stayed enabled after owner blocked it: " + ownerReview.review.approval.reason
);
expect(
  page.text("#highbay-merge-bar").includes(ownerReview.review.approval.reason) &&
    page.text("#highbay-merge-bar").includes(input.passedBinariesDir),
  "blocked merge bar omitted owner reason or passed run's binary folder"
);

// Latest run (failedRunID) is selected in Verification results by default; switching
// runs updates #highbay-run-binaries-dir to match the selected run.
expect(
  page.text("#highbay-run-binaries-dir").includes(input.failedBinariesDir),
  "Verification results did not show the selected latest run's binary folder"
);
const runSelect = page.$('select[aria-label="Verification run"]');
expect(runSelect, "run selector was not rendered for multiple runs");
runSelect.value = input.passedRunID;
runSelect.dispatchEvent(new page.win.Event("change", { bubbles: true }));
await until(
  () => page.text("#highbay-run-binaries-dir").includes(input.passedBinariesDir),
  "switching selected run did not update Binaries built by this run"
);
expect(
  !page.text("#highbay-verification-card").includes("not isolated from the builder") &&
    page.text("#highbay-run-details").includes("Evaluator commit"),
  "evaluator run showed written_tests notice or wrong commit label"
);

// F20: Selecting an earlier written_tests run discloses its written_tests notice,
// Accepted tests commit, and frozen Tester coverage statements independent of today's plan.
runSelect.value = input.earlierWrittenRunID;
runSelect.dispatchEvent(new page.win.Event("change", { bubbles: true }));
await until(
  () =>
    page.text("#highbay-verification-card").includes("not isolated from the builder") &&
    page.text("#highbay-verification-card").includes("Accepted tests commit") &&
    page.text("#highbay-verification-card").includes("Original voucher example") &&
    page.text("#highbay-verification-card").includes("Verifies the original voucher discount."),
  "earlier written_tests run did not disclose its notice, Accepted tests commit, and frozen coverage statement: " +
    page.text("#highbay-verification-card")
);

// Switch back to the failed run and verify Approve & Merge still targets passedRunID once unblocked.
runSelect.value = input.failedRunID;
runSelect.dispatchEvent(new page.win.Event("change", { bubbles: true }));
await until(
  () => Array.from(page.$$("#highbay-merge-bar button")).some((b) => b.textContent.includes("Recheck approval")),
  "blocked merge bar did not offer Recheck approval"
);
await control(origin, "act", { key: "publish-matching-binaries" });
Array.from(page.$$("#highbay-merge-bar button"))
  .find((b) => b.textContent.includes("Recheck approval"))
  ?.click();
await until(
  () => page.$("#highbay-approve-and-merge") && !page.$("#highbay-approve-and-merge").disabled,
  "Approve & Merge did not enable after promotion binaries matched and Recheck approval ran"
);

// F17b (available approval): holding or failing a re-read of review_verification
// while available is cached must disable Approve & Merge while keeping evidence visible.
await control(origin, "hold", { key: "GET " + passedReviewPath });
await control(origin, "reply", {
  key: "GET " + passedReviewPath,
  status: 503,
  body: { name: "unavailable", id: "rev-503", message: "Promotion target temporarily unreachable.", temporary: true, timeout: false, fault: false },
});
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-open-change-chg-owner-approval"), "Board did not show card");
page.$("#highbay-open-change-chg-owner-approval").click();
await until(
  () => page.$("#highbay-approve-and-merge") && page.$("#highbay-approve-and-merge").disabled,
  "in-flight review_verification refresh left Approve & Merge enabled on cached available review"
);
expect(
  page.$("#highbay-verification-card") && page.text("#highbay-run-binaries-dir").includes(input.failedBinariesDir),
  "in-flight review refresh hid existing verification report or run binaries"
);
await control(origin, "release", { key: "GET " + passedReviewPath });
await until(
  () => page.$("#highbay-review-read-error") && page.$("#highbay-approve-and-merge").disabled,
  "failed review_verification refresh left Approve & Merge enabled on cached available review"
);
Array.from(page.$$("#highbay-review-read-error button")).find((b) => b.textContent.trim() === "Retry").click();
await until(
  () => page.$("#highbay-approve-and-merge") && !page.$("#highbay-approve-and-merge").disabled,
  "Retry did not re-enable Approve & Merge after refresh recovered"
);

// Healthy pending reads pause Approve & Merge with "Checking approval requirements…"
// (HOW_IT_WORKS.md:592-596, #150/#151) — never a false "Reconnecting" outage message —
// and failed reads point to their Retry button before re-enabling merge.
await control(origin, "hold", { key: "GET /changes/chg-owner-approval" });
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-open-change-chg-owner-approval"), "Board did not show card before routine card read check");
page.$("#highbay-open-change-chg-owner-approval").click();
await until(
  () => page.requests.some((r) => r.method === "GET" && r.path === "/changes/chg-owner-approval" && r.status === undefined),
  "routine GET /changes/chg-owner-approval did not start"
);
expect(
  page.$("#highbay-approve-and-merge") &&
    page.$("#highbay-approve-and-merge").disabled &&
    page.text("#highbay-merge-bar").includes("Checking approval requirements…") &&
    !page.text("#highbay-merge-bar").includes("Reconnecting"),
  "pending healthy get_change did not pause merge behind 'Checking approval requirements…': " +
    page.text("#highbay-merge-bar")
);
await control(origin, "release", { key: "GET /changes/chg-owner-approval" });
await until(
  () =>
    !page.requests.some((r) => r.method === "GET" && r.path === "/changes/chg-owner-approval" && r.status === undefined) &&
    page.$("#highbay-approve-and-merge") &&
    !page.$("#highbay-approve-and-merge").disabled,
  "released GET /changes/chg-owner-approval did not re-enable Approve & Merge"
);

await control(origin, "reply", {
  key: "GET /changes/chg-owner-approval",
  status: 503,
  body: { name: "unavailable", id: "card-503", message: "Saved change card temporarily unreadable.", temporary: true, timeout: false, fault: false },
});
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-open-change-chg-owner-approval"), "Board did not show card before failed card read check");
page.$("#highbay-open-change-chg-owner-approval").click();
await until(
  () =>
    page.$("#highbay-change-open-error") &&
    page.$("#highbay-approve-and-merge") &&
    page.$("#highbay-approve-and-merge").disabled &&
    page.text("#highbay-merge-bar").includes("Use Retry on the error above before merging.") &&
    !page.text("#highbay-merge-bar").includes("Reconnecting"),
  "failed healthy get_change did not pause merge pointing to Retry without false Reconnecting"
);
page.$("#highbay-retry-card-read").click();
await until(
  () => !page.$("#highbay-change-open-error") && page.$("#highbay-approve-and-merge") && !page.$("#highbay-approve-and-merge").disabled,
  "Retry on #highbay-change-open-error did not restore Approve & Merge"
);

// F17c: A wait_for_changes outage (503 on GET /change-updates) must immediately
// disable Approve & Merge while keeping evidence visible; when same-version wait
// recovers after published binaries changed, review_verification re-runs and blocks.
await control(origin, "act", { key: "mismatch-binaries" });
const listsBeforeOutage = page.sent("GET", "/changes").length;
await control(origin, "reply", {
  key: "GET /change-updates",
  status: 503,
  body: { name: "unavailable", id: "wait-503", message: "The update channel is temporarily unavailable.", temporary: true, timeout: false, fault: false },
});
await until(
  () =>
    page.sent("GET", "/change-updates").some((r) => r.status === 503) &&
    page.status().includes("Reconnecting") &&
    page.$("#highbay-approve-and-merge") &&
    page.$("#highbay-approve-and-merge").disabled,
  "wait_for_changes 503 outage left Approve & Merge enabled on cached eligibility"
);
expect(
  !!page.$("#highbay-verification-card"),
  "wait_for_changes outage hid saved verification report"
);
await until(
  () =>
    page.status() === "This page is up to date with the Highbay server again." &&
    page.$("#highbay-approve-blocked") &&
    page.$("#highbay-approve-and-merge").disabled,
  "same-version wait recovery did not re-verify promotion binaries and surface blocked approval",
  15000
);
expect(
  page.sent("GET", "/changes").length === listsBeforeOutage,
  "same-version wait recovery issued an unnecessary GET /changes"
);
await control(origin, "act", { key: "publish-matching-binaries" });
Array.from(page.$$("#highbay-merge-bar button"))
  .find((b) => b.textContent.includes("Recheck approval"))
  .click();
await until(
  () => page.$("#highbay-approve-and-merge") && !page.$("#highbay-approve-and-merge").disabled,
  "Recheck approval did not restore Approve & Merge after wait outage"
);

// #153: An in-flight ReviewVerification captured with "available" before a
// wait_for_changes outage must not satisfy same-version outage recovery or
// re-enable Approve & Merge after binaries changed on disk.
await control(origin, "answer-later", { key: "GET " + passedReviewPath });
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-open-change-chg-owner-approval"), "Board did not show card before pre-outage review race");
page.$("#highbay-open-change-chg-owner-approval").click();
await until(
  () => page.requests.some((r) => r.method === "GET" && r.path === passedReviewPath && r.status === undefined),
  "pre-outage review_verification did not start"
);
await sleep(40);
await control(origin, "act", { key: "mismatch-binaries" });
const outageCountBefore = page.sent("GET", "/change-updates").filter((r) => r.status === 503).length;
await control(origin, "reply", {
  key: "GET /change-updates",
  status: 503,
  body: { name: "unavailable", id: "wait-503-race", message: "The update channel is temporarily unavailable.", temporary: true, timeout: false, fault: false },
});
await until(
  () => page.sent("GET", "/change-updates").filter((r) => r.status === 503).length > outageCountBefore,
  "second wait_for_changes 503 did not fire"
);
await until(
  () => page.status() === "This page is up to date with the Highbay server again.",
  "wait_for_changes did not recover while pre-outage review remained held",
  15000
);
expect(
  page.$("#highbay-approve-and-merge") && page.$("#highbay-approve-and-merge").disabled,
  "Approve & Merge enabled while pre-outage review remained held across outage recovery"
);
await control(origin, "release", { key: "GET " + passedReviewPath });
await until(
  () =>
    !page.requests.some((r) => r.method === "GET" && r.path === passedReviewPath && r.status === undefined) &&
    page.$("#highbay-approve-blocked") &&
    page.$("#highbay-approve-and-merge") &&
    page.$("#highbay-approve-and-merge").disabled,
  "releasing pre-outage available review re-enabled Approve & Merge instead of fetching post-outage blocked verdict"
);
await control(origin, "act", { key: "publish-matching-binaries" });
Array.from(page.$$("#highbay-merge-bar button"))
  .find((b) => b.textContent.includes("Recheck approval"))
  .click();
await until(
  () => page.$("#highbay-approve-and-merge") && !page.$("#highbay-approve-and-merge").disabled,
  "Recheck approval did not restore Approve & Merge after pre-outage review race"
);

// #158/#160: If the post-outage ReviewVerification refresh itself fails (503),
// stale pre-outage evidence must keep Approve & Merge disabled while leaving
// Retry enabled and showing "Use Retry on the error above before merging."
// rather than claiming a check is still running.
const outageCountBefore503Review = page.sent("GET", "/change-updates").filter((r) => r.status === 503).length;
await control(origin, "reply", {
  key: "GET " + passedReviewPath,
  status: 503,
  body: { name: "unavailable", id: "rev-post-outage-503", message: "Promotion target temporarily unreachable after reconnect.", temporary: true, timeout: false, fault: false },
});
await control(origin, "reply", {
  key: "GET /change-updates",
  status: 503,
  body: { name: "unavailable", id: "wait-503-then-rev-503", message: "The update channel is temporarily unavailable.", temporary: true, timeout: false, fault: false },
});
await until(
  () =>
    page.sent("GET", "/change-updates").filter((r) => r.status === 503).length > outageCountBefore503Review &&
    page.$("#highbay-review-read-error"),
  "post-outage failed review_verification did not render #highbay-review-read-error",
  15000
);
const postOutageRetryBtn = Array.from(page.$$("#highbay-review-read-error button")).find((b) => b.textContent.trim() === "Retry");
expect(
  postOutageRetryBtn &&
    !postOutageRetryBtn.disabled &&
    page.$("#highbay-approve-and-merge") &&
    page.$("#highbay-approve-and-merge").disabled &&
    page.text("#highbay-merge-bar").includes("Use Retry on the error above before merging.") &&
    !page.text("#highbay-merge-bar").includes("Checking approval requirements…"),
  "post-outage failed review disabled Retry or claimed check was still running: " +
    page.text("#highbay-merge-bar")
);
postOutageRetryBtn.click();
await until(
  () => !page.$("#highbay-review-read-error") && page.$("#highbay-approve-and-merge") && !page.$("#highbay-approve-and-merge").disabled,
  "Retry on post-outage failed review did not restore Approve & Merge"
);

// Verify Build again… opens its confirmation modal, sends replaces on a passed build (F10b),
// and preserves the action refusal across reloads and wait_for_changes wakes until dismissed.
expect(page.$("#highbay-rebuild-change"), "started build did not offer Build again…");
page.$("#highbay-rebuild-change").click();
await until(
  () => page.$("#highbay-rebuild-dialog")?.hasAttribute("open") && page.$("#highbay-confirm-rebuild"),
  "Build again… did not open confirmation dialog"
);
const staleRebuildMsg = "This build changed since you chose to build again. Review the current build and try again.";
await control(origin, "reply", {
  key: "POST /changes/chg-owner-approval/build",
  status: 409,
  body: { name: "conflict", id: "stale-rebuild", message: staleRebuildMsg, temporary: false, timeout: false, fault: false },
});
const buildsBeforeRebuild = page.sent("GET", "/changes/chg-owner-approval/build").length;
page.$("#highbay-confirm-rebuild").click();
await until(
  () => page.sent("POST", "/changes/chg-owner-approval/build").length === 1,
  "confirming Build again… on passed build did not call start_build"
);
const rebuildReq = page.sent("POST", "/changes/chg-owner-approval/build")[0];
expect(
  rebuildReq.body.replaces &&
    rebuildReq.body.replaces.change_id === "chg-owner-approval" &&
    rebuildReq.body.replaces.started_at === input.startedAt,
  "Build again… on passed build omitted replaces: " + JSON.stringify(rebuildReq.body)
);
await until(
  () => page.sent("GET", "/changes/chg-owner-approval/build").length > buildsBeforeRebuild,
  "stale rebuild conflict did not reload get_build"
);
await sleep(1500);
expect(
  page.text("#highbay-build-error").includes(staleRebuildMsg),
  "refused Build again… error was wiped by subsequent build/list reloads: " + page.text("#highbay-build-error")
);
page.$("#highbay-dismiss-build-error").click();
await until(
  () => !page.$("#highbay-build-error"),
  "Dismiss did not clear build action error"
);

// Approve & Merge sends passedRunID's report_digest even while failedRunID is selected in the viewer.
await control(origin, "reply", {
  key: "POST /changes/chg-owner-approval/approve-and-merge",
  status: 200,
  body: {
    change_id: "chg-owner-approval",
    request_revision: ownerReview.request_revision,
    candidate_commit: input.candidate,
    report_digest: input.passedDigest,
    target_branch: "main",
    merged_commit: input.candidate,
  },
});
page.$("#highbay-approve-and-merge").click();
await until(
  () => page.sent("POST", "/changes/chg-owner-approval/approve-and-merge").length === 1,
  "clicking Approve & Merge did not submit approve_and_merge"
);
const mergedReq = page.sent("POST", "/changes/chg-owner-approval/approve-and-merge")[0];
expect(
  mergedReq.body.report_digest === input.passedDigest,
  "Approve & Merge sent wrong report_digest while viewing another run: " + JSON.stringify(mergedReq.body)
);
page.close();
`)
}
