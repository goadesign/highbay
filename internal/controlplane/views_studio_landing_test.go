// This file drives landing a change from the Studio on the served views
// page: the evidence of the passed build, Approve & Merge, Merge into the
// branch, and the approval owner and run binaries it honors.
package controlplane

import (
	"context"
	"encoding/json"
	"fmt"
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

// studioLandingScriptHelpers defines the JavaScript the landing tests share:
// the bar's button and the evidence sheet's land button for a change, the
// page's refusal of a read, and waiting until no read but the wait for
// changes runs.
const studioLandingScriptHelpers = `
function bar(page, changeId) {
  return page.$('.studio[data-subject="' + changeId + '"] .studio-primary');
}
function land(page) {
  return page.$(".studio-evidence .studio-evidence-land");
}
function readRefusal(page) {
  return page.$$(".studio-page-lines [role=alert]").find((el) => el.textContent.includes("could not be read"));
}
async function settled(page) {
  await until(
    () => page.requests.every((r) => r.path === "/change-updates" || r.status !== undefined || r.aborted),
    "the page's reads did not settle"
  );
}
`

// matchStoredTests records that runID ran the tests the stored verification
// settings select now, as every run the server accepts under those settings
// does, so that the run's inputs are current.
func matchStoredTests(t *testing.T, cp *ControlPlane, runID string) {
	t.Helper()
	stored, ok := cp.verifier.(storedVerification)
	require.True(t, ok, "the control plane does not verify with stored settings")
	editVerificationRequest(t, cp.runsDir, runID, func(req *verifyrun.Request) {
		req.Plan.SuiteRepo = stored.cfg.Plan.SuiteRepo
		req.Plan.SuiteCommit = stored.cfg.Plan.SuiteCommit
		req.Plan.SuiteModule = stored.cfg.Plan.SuiteModule
		req.Plan.SuiteCommand = stored.cfg.Plan.SuiteCommand
	})
}

// touchChangeList changes the list's version by recording a new evaluation
// of the owner's draft, as the Architect's next draft would, so that the page
// reads what it shows again. Each call records a distinct evaluation.
func touchChangeList(t *testing.T, cp *ControlPlane, counter *int) {
	t.Helper()
	*counter++
	seedStudioRefreshOp(t, cp, pageOwner, fmt.Sprintf("%032x", *counter), fmt.Sprintf("touch-%d", *counter), baseStudioSystemEval())
}

// TestViewsPageApprovesAndMergesPassedResult verifies landing a passed build
// from the Studio: the bar's Approve & Merge opens the evidence, whose single
// "Approve and merge into <branch>" sends the passed run's report; and, when
// Git refuses the merge after the approval is recorded, Merge into the branch
// lands it once the folder is clean. While the page reads the review again,
// Merge waits; when that read fails, the Studio offers no landing until Retry
// reads it.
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
		matchStoredTests(t, cp, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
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
		}, viewsPageScriptHelpers+studioLandingScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(() => bar(page, "chg-approve-merge")?.textContent === "Approve & Merge…", "passed build did not offer Approve & Merge");
bar(page, "chg-approve-merge").click();
await until(() => land(page) && !land(page).disabled, "the evidence did not offer to approve and merge the passed build");
expect(
  page.text(".studio-evidence").includes("holdout-1"),
  "the evidence did not show the scenario results: " + page.text(".studio-evidence")
);
const landText = land(page).textContent;
expect(landText.startsWith("Approve and merge into "), "the land button omitted the target branch: " + landText);
const targetBranch = landText.replace("Approve and merge into ", "").trim();
checkControl(page, land(page), "Approve and merge button");

await control(origin, "hold", { key: "POST /changes/chg-approve-merge/approve-and-merge" });
land(page).click();
await until(
  () => land(page)?.disabled && page.text(".studio-evidence").includes("Approving and merging…"),
  "Approve and merge showed no busy state"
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
await until(() => page.text(".studio-bar").includes("✓ Merged"), "the Studio did not show the change merged");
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
		matchStoredTests(t, cp, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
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
		touches := 0
		ps.act("touch", func() { touchChangeList(t, cp, &touches) })
		runPageScript(t, ps, nil, viewsPageScriptHelpers+studioLandingScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(() => bar(page, "chg-merge-retry")?.textContent === "Approve & Merge…", "Approve & Merge was not offered");
await control(origin, "act", { key: "dirty-repo" });
bar(page, "chg-merge-retry").click();
await until(() => land(page) && !land(page).disabled, "the evidence did not offer to approve and merge");
land(page).click();
await until(
  () => page.sent("POST", "/changes/chg-merge-retry/approve-and-merge").some((r) => r.status !== undefined),
  "approve_and_merge request did not finish"
);
await until(
  () =>
    bar(page, "chg-merge-retry")?.textContent === "Merge…" &&
    page.text(".studio-bar").includes("Approved · not merged yet") &&
    land(page)?.textContent.startsWith("Merge into ") &&
    page.$(".studio-evidence .studio-drawer-failure"),
  "a merge refused after approval did not keep the approval, say why, and offer Merge into the branch: " +
    JSON.stringify(page.sent("POST", "/changes/chg-merge-retry/approve-and-merge"))
);

// F17b (recorded approval): while the page reads the review of the passed
// run again, Merge waits; when that read fails, the Studio offers no landing
// until Retry reads it.
const reviewPath = "/verifications/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb/review";
await settled(page);
await control(origin, "hold", { key: "GET " + reviewPath });
await control(origin, "reply", {
  key: "GET " + reviewPath,
  status: 503,
  body: { name: "unavailable", id: "rev-503", message: "Promotion target temporarily unreachable.", temporary: true, timeout: false, fault: false },
});
await control(origin, "act", { key: "touch" });
await until(
  () =>
    page.sent("GET", reviewPath).some((r) => r.status === undefined) &&
    land(page)?.disabled &&
    page.$(".studio-evidence-checking"),
  "an in-flight read of the review left Merge enabled on the review read before"
);
await control(origin, "release", { key: "GET " + reviewPath });
await until(
  () =>
    readRefusal(page)?.textContent.includes("Promotion target temporarily unreachable.") &&
    !land(page) &&
    !bar(page, "chg-merge-retry"),
  "a failed read of the review left Merge offered on the review read before"
);
readRefusal(page).querySelector("button").click();
await until(() => land(page) && !land(page).disabled, "Retry after the failed read did not offer Merge into the branch again");

await control(origin, "act", { key: "clean-repo" });
land(page).click();
await until(
  () => page.sent("POST", "/changes/chg-merge-retry/merge").some((r) => r.status === 200),
  "Merge retry did not call merge_change cleanly"
);
page.close();
`)
	})
}

// TestViewsPageHonorsApprovalOwnerAndRunBinaries verifies, in the Studio's
// evidence sheet, that:
//  1. When the verification-review owner blocks approval (changed published
//     promotion binaries), nothing lands and the sheet says the owner's
//     reason beside the passed run's binaries; Check again lands once the
//     binaries match.
//  2. Choosing a run shows its binaries, and an earlier written-tests run its
//     notice, tests commit and frozen coverage statements (F20), while
//     landing stays bound to the passed build's run.
//  3. While a read of the change or its review runs, landing waits ("Checking
//     the approval again…", never "Reconnecting"); while a read failed or the
//     page cannot follow the server, nothing lands until Retry or the
//     reconnection reads it again, and a review read from before an outage is
//     never used after it (F17b, F17c, #153, #158/#160).
//  4. Restart build… asks first, replaces the passed build, and keeps its
//     refusal across the reads that follow.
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
	matchStoredTests(t, cp, passedRunID)
	matchStoredTests(t, cp, failedRunID)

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
	touches := 0
	ps.act("touch", func() { touchChangeList(t, cp, &touches) })

	runPageScript(t, ps, map[string]any{
		"earlierWrittenRunID": earlierWrittenRunID,
		"passedRunID":         passedRunID,
		"failedRunID":         failedRunID,
		"passedBinariesDir":   passedBinariesDir,
		"failedBinariesDir":   failedBinariesDir,
		"passedDigest":        loadedReport.Digest,
		"candidate":           commit,
		"startedAt":           savedBuild.StartedAt.UTC().Format(time.RFC3339Nano),
	}, viewsPageScriptHelpers+studioLandingScriptHelpers+`
const page = await openPage(origin, { link: input.link });
const passedReviewPath = "/verifications/" + input.passedRunID + "/review";
const unavailable = (id, message) => ({ name: "unavailable", id, message, temporary: true, timeout: false, fault: false });
const evidence = () => page.text(".studio-evidence");
const runButton = (id) => page.$('.studio-evidence-run[data-run-id="' + id + '"]');
const reviewReading = () =>
  page.requests.some((r) => r.method === "GET" && r.path === passedReviewPath && r.status === undefined && !r.aborted);

// 1. The owner blocks approval: nothing lands, and the sheet says why beside
//    the passed run's binaries.
await until(
  () => page.sent("GET", passedReviewPath).some((r) => r.status === 200) && bar(page, "chg-owner-approval")?.textContent === "Approve & Merge…",
  "page did not load the passed build's owner review"
);
const ownerReview = JSON.parse(page.sent("GET", passedReviewPath).find((r) => r.status === 200).answer);
expect(
  ownerReview.review.approval.state === "blocked" && ownerReview.review.approval.reason,
  "promotion discrepancy did not block approval: " + JSON.stringify(ownerReview.review.approval)
);
bar(page, "chg-owner-approval").click();
await until(() => page.$(".studio-evidence"), "the evidence did not open");
expect(!land(page), "landing was offered after the owner blocked it: " + ownerReview.review.approval.reason);
expect(
  page.text(".studio-evidence-action").includes(ownerReview.review.approval.reason) && evidence().includes(input.passedBinariesDir),
  "the evidence omitted the owner's reason or the passed run's binaries folder: " + evidence()
);

// 2. Choosing a run shows its binaries; the passed evaluator run names the
//    evaluator's suite without a written-tests notice; an earlier
//    written-tests run shows its notice, tests commit and frozen coverage.
await until(() => runButton(input.failedRunID) && runButton(input.earlierWrittenRunID), "the evidence did not list the runs");
runButton(input.failedRunID).click();
await until(() => evidence().includes(input.failedBinariesDir), "choosing a run did not show its binaries folder");
runButton(input.passedRunID).click();
await until(
  () => evidence().includes(input.passedBinariesDir) && evidence().includes("The evaluator suite at") && !page.$(".studio-evidence .studio-evidence-notice"),
  "the passed evaluator run showed a written-tests notice or the wrong tests"
);
// A review of the chosen run that cannot be read says why, with Retry.
await control(origin, "reply", {
  key: "GET /verifications/" + input.earlierWrittenRunID + "/review",
  status: 503,
  body: unavailable("run-review-503", "The run's review is temporarily unreadable."),
});
runButton(input.earlierWrittenRunID).click();
await until(
  () => page.text(".studio-evidence-read-failure").includes("The run's review is temporarily unreadable."),
  "a review of the chosen run that could not be read was not said"
);
page.$(".studio-evidence-read-failure button").click();
await until(
  () =>
    page.$(".studio-evidence .studio-evidence-notice") &&
    evidence().includes("The written tests at") &&
    evidence().includes("Verifies the original voucher discount."),
  "an earlier written-tests run did not show its notice, tests commit and frozen coverage: " + evidence()
);
expect(
  page.sent("GET", "/verifications/" + input.earlierWrittenRunID + "/review").length === 2,
  "the chosen run's review was not read once, then once more on Retry"
);
runButton(input.failedRunID).click();
await until(() => page.$(".studio-evidence-refresh"), "the evidence did not offer Check again for a blocked approval");
await control(origin, "act", { key: "publish-matching-binaries" });
page.$(".studio-evidence-refresh").click();
await until(() => land(page) && !land(page).disabled, "landing was not offered once the binaries matched and the approval was checked again");
expect(page.$(".studio-evidence-bound"), "the evidence did not say landing applies to the passed build's run");

// 3a. F17b (available approval): while the review is read again, landing
//     waits and the evidence stays; a failed read offers no landing until
//     Retry reads it.
await settled(page);
await control(origin, "hold", { key: "GET " + passedReviewPath });
await control(origin, "reply", { key: "GET " + passedReviewPath, status: 503, body: unavailable("rev-503", "Promotion target temporarily unreachable.") });
await control(origin, "act", { key: "touch" });
await until(
  () => reviewReading() && land(page)?.disabled && page.$(".studio-evidence-checking"),
  "an in-flight read of the review left landing enabled on the review read before"
);
expect(evidence().includes(input.failedBinariesDir), "reading the review again hid the evidence on screen");
await control(origin, "release", { key: "GET " + passedReviewPath });
await until(
  () => readRefusal(page)?.textContent.includes("Promotion target temporarily unreachable.") && !land(page) && page.$(".studio-evidence"),
  "a failed read of the review left landing offered on the review read before"
);
readRefusal(page).querySelector("button").click();
await until(() => land(page) && !land(page).disabled, "Retry did not offer landing again once the review was read");

// 3b. A healthy pending read of the card makes landing wait, never saying
//     the page reconnects; a failed one offers no landing until Retry.
await settled(page);
await control(origin, "hold", { key: "GET /changes/chg-owner-approval" });
await control(origin, "act", { key: "touch" });
await until(
  () =>
    page.requests.some((r) => r.method === "GET" && r.path === "/changes/chg-owner-approval" && r.status === undefined) &&
    land(page)?.disabled &&
    page.$(".studio-evidence-checking"),
  "a pending read of the card did not make landing wait"
);
expect(!page.status().includes("Reconnecting"), "a pending read of the card said the page reconnects");
await control(origin, "release", { key: "GET /changes/chg-owner-approval" });
await until(() => land(page) && !land(page).disabled, "the released read of the card did not offer landing again");
await settled(page);
await control(origin, "reply", { key: "GET /changes/chg-owner-approval", status: 503, body: unavailable("card-503", "Saved change card temporarily unreadable.") });
await control(origin, "act", { key: "touch" });
await until(
  () => readRefusal(page)?.textContent.includes("Saved change card temporarily unreadable.") && !land(page),
  "a failed read of the card left landing offered"
);
expect(!page.status().includes("Reconnecting"), "a failed read of the card said the page reconnects");
readRefusal(page).querySelector("button").click();
await until(() => !readRefusal(page) && land(page) && !land(page).disabled, "Retry after the failed card read did not offer landing again");

// 3c. F17c: a wait outage offers no landing while the evidence stays; the
//     recovery reads the review again without reading the list, and says
//     the approval is blocked once the binaries changed.
await control(origin, "act", { key: "mismatch-binaries" });
const listsBeforeOutage = page.sent("GET", "/changes").length;
const retryAfterMismatch = page.holdTimeout(5000);
await control(origin, "reply", { key: "GET /change-updates", status: 503, body: unavailable("wait-503", "The update channel is temporarily unavailable.") });
await until(
  () => page.sent("GET", "/change-updates").some((r) => r.status === 503) && page.status().includes("Reconnecting") && !land(page),
  "a wait outage left landing offered on what the page read before"
);
expect(evidence().includes(input.failedBinariesDir), "the wait outage hid the evidence on screen");
await retryAfterMismatch();
await until(
  () => page.status() === "This page is up to date with the Highbay server again." && !land(page) && page.$(".studio-evidence-refresh"),
  "the recovery did not read the review again and say the approval is blocked"
);
expect(page.sent("GET", "/changes").length === listsBeforeOutage, "same-version wait recovery issued an unnecessary GET /changes");
await control(origin, "act", { key: "publish-matching-binaries" });
page.$(".studio-evidence-refresh").click();
await until(() => land(page) && !land(page).disabled, "Check again did not offer landing after the wait outage");

// 3d. #153: a review read before an outage is never used after it.
await settled(page);
const reviewsBeforeHold = page.sent("GET", passedReviewPath).length;
await control(origin, "answer-later", { key: "GET " + passedReviewPath });
await control(origin, "act", { key: "touch" });
await control(origin, "wait-held", { key: "GET " + passedReviewPath });
const heldReview = await until(
  () => page.sent("GET", passedReviewPath).slice(reviewsBeforeHold).find((r) => r.status === undefined && !r.aborted),
  "the server held no pending review from before the outage"
);
await control(origin, "act", { key: "mismatch-binaries" });
const outagesBefore = page.sent("GET", "/change-updates").filter((r) => r.status === 503).length;
const retryWithHeldReview = page.holdTimeout(5000);
await control(origin, "reply", { key: "GET /change-updates", status: 503, body: unavailable("wait-503-race", "The update channel is temporarily unavailable.") });
await until(
  () => page.sent("GET", "/change-updates").filter((r) => r.status === 503).length > outagesBefore &&
    page.status().includes("Reconnecting"),
  "the second wait outage did not happen"
);
await retryWithHeldReview();
await until(
  () => page.status() === "This page is up to date with the Highbay server again.",
  "the wait did not recover while the review read before the outage was held"
);
expect(!land(page) || land(page).disabled, "landing was offered while the review read before the outage was held");
await control(origin, "release", { key: "GET " + passedReviewPath });
await until(
  () => !reviewReading() && !land(page) && page.$(".studio-evidence-refresh"),
  "the review read before the outage offered landing instead of the blocked review read after it"
);
expect(heldReview.aborted, "the page did not stop the review read it started before the outage");
await control(origin, "act", { key: "publish-matching-binaries" });
page.$(".studio-evidence-refresh").click();
await until(() => land(page) && !land(page).disabled, "Check again did not offer landing after the review race");

// 3e. #158/#160: a review read that fails after an outage offers no landing
//     and Retry, without claiming a check still runs.
await settled(page);
const outageCount = () => page.sent("GET", "/change-updates").filter((r) => r.status === 503).length;
const outagesBeforeFailedReview = outageCount();
const retryBeforeRefusal = page.holdTimeout(5000);
await control(origin, "reply", { key: "GET /change-updates", status: 503, body: unavailable("wait-503-then-rev-503", "The update channel is temporarily unavailable.") });
await until(
  () => outageCount() === outagesBeforeFailedReview + 1 && page.status().includes("Reconnecting"),
  "the wait outage before the failed review did not happen"
);
// A second failed update proves the retry delay grows to ten seconds.
await control(origin, "reply", { key: "GET /change-updates", status: 503, body: unavailable("wait-retry-503", "The first reconnect attempt also failed.") });
const retryAfterBackoff = page.holdTimeout(10000);
await retryBeforeRefusal();
await until(
  () => outageCount() === outagesBeforeFailedReview + 2 && page.status().includes("Reconnecting"),
  "the first reconnect attempt did not fail"
);
await settled(page);
await control(origin, "reply", { key: "GET " + passedReviewPath, status: 503, body: unavailable("rev-post-outage-503", "Promotion target temporarily unreachable after reconnect.") });
await retryAfterBackoff();
await until(
  () => page.status() === "This page is up to date with the Highbay server again." &&
    readRefusal(page)?.textContent.includes("after reconnect"),
  "a review read that failed after the outage was not said with Retry"
);
expect(!land(page) && !page.$(".studio-evidence-checking"), "a failed review read after the outage offered landing or claimed a check still runs");
readRefusal(page).querySelector("button").click();
await until(() => !readRefusal(page) && land(page) && !land(page).disabled, "Retry after the failed review read did not offer landing again");

// 4. Restart build… asks first, replaces the passed build, and keeps its
//    refusal across the reads that follow.
await until(() => page.$(".studio-restart-ask"), "the passed build did not offer Restart build…");
page.$(".studio-restart-ask").click();
await until(() => page.$(".studio-restart-send"), "Restart build… did not ask to confirm");
const staleRebuildMsg = "This build changed since you chose to build again. Review the current build and try again.";
await control(origin, "reply", {
  key: "POST /changes/chg-owner-approval/build",
  status: 409,
  body: { name: "conflict", id: "stale-rebuild", message: staleRebuildMsg, temporary: false, timeout: false, fault: false },
});
page.$(".studio-restart-send").click();
await until(() => page.sent("POST", "/changes/chg-owner-approval/build").length === 1, "confirming Restart build did not call start_build");
const rebuildReq = page.sent("POST", "/changes/chg-owner-approval/build")[0];
expect(
  rebuildReq.body.replaces && rebuildReq.body.replaces.change_id === "chg-owner-approval" && rebuildReq.body.replaces.started_at === input.startedAt,
  "Restart build on the passed build omitted replaces: " + JSON.stringify(rebuildReq.body)
);
await until(() => page.text(".studio-restart-build").includes(staleRebuildMsg), "the refusal of Restart build was not said");
const buildsBeforeTouch = page.sent("GET", "/changes/chg-owner-approval/build").length;
await control(origin, "act", { key: "touch" });
await until(() => page.sent("GET", "/changes/chg-owner-approval/build").length > buildsBeforeTouch, "the page did not read the build again");
await settled(page);
expect(page.text(".studio-restart-build").includes(staleRebuildMsg), "the refusal of Restart build was wiped by the next read");

// Landing sends the passed run's report digest while another run is shown.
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
await until(() => land(page) && !land(page).disabled && page.$(".studio-evidence-bound"), "landing was not offered beside another run");
land(page).click();
await until(
  () => page.sent("POST", "/changes/chg-owner-approval/approve-and-merge").length === 1,
  "landing did not submit approve_and_merge"
);
const mergedReq = page.sent("POST", "/changes/chg-owner-approval/approve-and-merge")[0];
expect(
  mergedReq.body.report_digest === input.passedDigest,
  "landing sent the wrong report_digest while another run was shown: " + JSON.stringify(mergedReq.body)
);
page.close();
`)
}
