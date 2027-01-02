// This file tests that an agreed change stays in force until the user adopts
// a revision: a revision of a confirmed change waits beside it as a proposal,
// the agreed revision keeps working for every operation that names an exact
// revision, the user adopts by confirming the proposal or declines it, and
// the card file is checked for both revisions on load.
package controlplane

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genmcpadapter "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// agreedOwner owns every change these tests save.
const agreedOwner = "alice@example.com"

var (
	// agreedUser is the user's session acting for agreedOwner.
	agreedUser = WithPrincipal(context.Background(), Principal{ID: agreedOwner, CallerID: "user-1", Kind: CallerUser})
	// agreedGuide is the guide acting for agreedOwner.
	agreedGuide = WithPrincipal(context.Background(), Principal{ID: agreedOwner, CallerID: "guide", Kind: CallerGuide})
	// agreedBuilder is the builder acting for agreedOwner.
	agreedBuilder = WithPrincipal(context.Background(), Principal{ID: agreedOwner, CallerID: "builder", Kind: CallerBuilder})
	// agreedTestWriter is the test writer acting for agreedOwner.
	agreedTestWriter = WithPrincipal(context.Background(), Principal{ID: agreedOwner, CallerID: "tests", Kind: CallerTestWriter})
)

// TestARevisionOfAnAgreedChangeWaitsAndTheAgreedRevisionStaysInForce
// revises a confirmed and approved change and checks that the agreed
// revision is still read, previewed (its revision check passes and preview
// checks the saved architecture), verified and approved at its revision
// while the proposal waits, with its confirmation, approval, Story and source
// untouched on disk. After the user adopts the proposal, the open
// build keeps its own revision: its Builder still previews, verifies and
// starts it, and the page shows the run at that revision. Once the build holds
// the newer revision, the earlier candidate and approval are refused.
func TestARevisionOfAnAgreedChangeWaitsAndTheAgreedRevisionStaysInForce(t *testing.T) {
	t.Parallel()
	spec := agreedReportSpec()
	target := &pageTarget{artifacts: spec.Artifacts}
	cp := newControlPlane(t, buildFixtureOptions(t, Options{Verification: verificationConfig(t), ResolvePromotionTarget: target.resolve}))
	proposed := saveProposedCardFixture(t, cp, agreedOwner, "chg", "Refunds up to $50 are instant.",
		refundAnalysis("Refunds up to $50 are instant."))
	proposed = attachBuildSnapshot(t, cp, "chg")
	agreed, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: proposed.RequestRevision,
		Answers: map[string]string{}, Examples: proposed.Examples,
	})
	require.NoError(t, err)
	saveStoredBuildFixture(t, cp, agreed)
	commit := commitBuilderCandidateFixture(t, cp, agreed)
	report := passingReport(t, agreed.RequestRevision, commit, spec)
	target.update(func(p *pageTarget) { p.report = report })
	payload := approveTargetFixture(t, cp, report)
	approved, err := cp.ApproveMerge(agreedUser, payload)
	require.NoError(t, err)
	require.NotNil(t, approved.Approval)
	before := savedSections(t, cp, "chg")

	revised := proposeRevision(t, cp, "chg", agreed.RequestRevision, "Refunds up to $60 are instant.")
	assert.Equal(t, StatusConfirmed, revised.Status, "the agreed revision stays in force")
	assert.Equal(t, agreed.RequestRevision, revised.RequestRevision)
	require.NotNil(t, revised.ConfirmedBy)
	require.NotNil(t, revised.Approval, "the agreed revision keeps its approval")
	require.NotNil(t, revised.ProposedRevision)
	proposal := revised.ProposedRevision
	assert.NotEqual(t, agreed.RequestRevision, proposal.RequestRevision)
	assert.Equal(t, "Refunds up to $60 are instant.", proposal.Summary)
	after := savedSections(t, cp, "chg")
	for _, section := range []string{"card", "owner", "design_commit", "stories"} {
		assert.JSONEq(t, string(before[section]), string(after[section]), "the agreed revision's %s changed on disk", section)
	}

	read := mustGetChange(t, cp, agreedBuilder, "chg")
	assert.Equal(t, agreed.RequestRevision, read.RequestRevision, "the agreed revision is read")
	require.NotNil(t, read.ProposedRevision)
	assert.Equal(t, proposal.RequestRevision, read.ProposedRevision.RequestRevision, "reading returns the proposal beside it")

	_, err = cp.PreviewArchitecture(agreedGuide, &genhighbay.PreviewArchitecturePayload{ChangeID: "chg", RequestRevision: agreed.RequestRevision})
	assertServiceError(t, err, "unprocessable")
	assert.ErrorContains(t, err, "design must declare at least one Goa API or Service container", "preview accepted the agreed revision and applied its saved Story-only architecture checks")

	reapproved, err := cp.ApproveMerge(agreedUser, payload)
	require.NoError(t, err, "the agreed revision is still approvable")
	require.NotNil(t, reapproved.Approval)
	require.NotNil(t, reapproved.ProposedRevision, "approving keeps the proposal waiting")

	run, err := cp.VerifyChange(agreedBuilder, &genhighbay.VerifyChangePayload{ChangeID: "chg", CandidateCommit: commit})
	require.NoError(t, err, "verification of the agreed revision is accepted")
	assert.Equal(t, agreed.RequestRevision, run.RequestRevision)

	current := adoptProposal(t, cp, "chg", proposal)
	require.NotEqual(t, agreed.RequestRevision, current.RequestRevision)
	_, err = cp.PreviewArchitecture(agreedBuilder, &genhighbay.PreviewArchitecturePayload{ChangeID: "chg", RequestRevision: agreed.RequestRevision})
	assertServiceError(t, err, "unprocessable")
	assert.ErrorContains(t, err, "design must declare at least one Goa API or Service container", "preview still opens the build's revision")
	builder, ok := PrincipalFromContext(agreedBuilder)
	require.True(t, ok)
	plan, _, err := cp.livePlan(agreedBuilder, builder, "chg", commit, livePlanKey{})
	require.NoError(t, err)
	assert.Equal(t, agreed.RequestRevision, plan.RequestRevision, "a live start runs the build's revision")
	started, err := cp.VerifyChange(agreedBuilder, &genhighbay.VerifyChangePayload{ChangeID: "chg", CandidateCommit: commit})
	require.NoError(t, err, "the Builder verifies its build after a newer agreement")
	assert.Equal(t, agreed.RequestRevision, started.RequestRevision)
	assertRunKeepsRevision(t, cp, started.RunID, agreed, spec)

	// The build now holds the newer revision. Its Builder still has the earlier
	// candidate from the assignment it read before.
	runs, _, err := verifyrun.List(cp.runsDir, agreedOwner, "chg")
	require.NoError(t, err)
	saveStoredBuildFixture(t, cp, current)
	_, err = cp.VerifyChange(agreedBuilder, &genhighbay.VerifyChangePayload{ChangeID: "chg", CandidateCommit: commit})
	assertServiceError(t, err, "conflict")
	assignment, _ := readBuilderFixture(t, cp, current)
	require.NotNil(t, assignment.ImplementationDir)
	writeWorkspaceFiles(t, assignment.WorkingFolder, map[string]string{
		filepath.Join(*assignment.ImplementationDir, "builder_work.txt"): "Implement the newer agreement.\n",
	})
	updated := commitAllForLayoutTest(t, assignment.WorkingFolder)
	saveAssembledCandidateFixture(t, cp, updated)
	_, err = cp.VerifyChange(agreedBuilder, &genhighbay.VerifyChangePayload{ChangeID: "chg", CandidateCommit: commit})
	assertRefusalSays(t, err, "conflict", "does not match this Studio build's assembled candidate commit "+updated)
	kept, _, err := verifyrun.List(cp.runsDir, agreedOwner, "chg")
	require.NoError(t, err)
	assert.Len(t, kept, len(runs), "a refused verification starts nothing")
	_, err = cp.ApproveMerge(agreedUser, payload)
	assertServiceError(t, err, "conflict")
}

// assertRunKeepsRevision completes the saved run with a passing report of its
// own plan and checks that the Builder's read and the result on the user's page
// both name the agreed revision the run's build was started from.
func assertRunKeepsRevision(
	t *testing.T, cp *ControlPlane, runID string, agreed *genhighbay.ChangeCard, spec reportSpec,
) {
	t.Helper()
	// The fixture's supervisor exits at once. Its run reads as running until then.
	require.Eventually(t, func() bool {
		inUse, err := verifyrun.RunsInUse(cp.runsDir)
		return err == nil && !inUse
	}, time.Minute, 10*time.Millisecond)
	req, _, err := verifyrun.Read(cp.runsDir, runID)
	require.NoError(t, err)
	spec.SuiteCommit = req.Plan.SuiteCommit
	report := passingReport(t, req.Plan.RequestRevision, req.Plan.CandidateCommit, spec)
	assert.Equal(t, agreed.RequestRevision, report.Binding.RequestRevision)
	writeStudioRunOnDisk(t, cp.runsDir, req.Plan.ReportDir, verifyrun.Run{
		Request: req, State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: report},
	})
	read, err := cp.GetVerification(agreedBuilder, &genhighbay.GetVerificationPayload{RunID: runID})
	require.NoError(t, err)
	assert.Equal(t, agreed.RequestRevision, read.RequestRevision)
	assert.True(t, read.InputsCurrent, "the run is for the open build")
	page, err := cp.ReviewVerification(agreedUser, &genhighbay.ReviewVerificationPayload{RunID: runID})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.VerificationRunStateKindCompleted, page.State.Kind())
	assert.Equal(t, agreed.RequestRevision, page.RequestRevision)
	require.NotEmpty(t, page.Agreements)
	last := page.Agreements[len(page.Agreements)-1]
	assert.Equal(t, agreed.RequestRevision, last.RequestRevision)
	assert.Equal(t, agreed.Summary, last.Summary)
}

// TestAProposalIsReplacedByTheNextRevisionAndAStaleOneIsRefused revises a
// waiting proposal, which replaces it, and refuses a revision naming the
// agreed revision or a replaced proposal without changing the file.
func TestAProposalIsReplacedByTheNextRevisionAndAStaleOneIsRefused(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	agreed := agreeChange(t, cp, "chg")
	first := proposeRevision(t, cp, "chg", agreed.RequestRevision, "Refunds up to $60 are instant.").ProposedRevision
	payload := revisionPayload("chg", first.RequestRevision, "Refunds up to $70 are instant.", first.Examples[0].ID)
	payload.Analysis.PreservedBehaviors = agreed.PreservedBehaviors
	result, err := cp.ReviseChange(agreedGuide, payload)
	require.NoError(t, err)
	opened, ok := result.Design.AsOpened()
	require.True(t, ok)
	second := opened.Card
	assert.Equal(t, agreed.RequestRevision, second.RequestRevision)
	require.NotNil(t, second.ProposedRevision)
	assert.Equal(t, &second.ProposedRevision.RequestRevision, opened.Overview.RequestRevision)
	assert.NotEqual(t, first.RequestRevision, second.ProposedRevision.RequestRevision, "the second revision replaced the first proposal")
	assert.Equal(t, "Refunds up to $70 are instant.", second.ProposedRevision.Summary)

	saved := savedFile(t, cp, "chg")
	for _, stale := range []string{agreed.RequestRevision, first.RequestRevision} {
		_, err := cp.ReviseChange(agreedGuide, revisionPayload("chg", stale, "Refunds up to $80 are instant.", "check_01"))
		assertServiceError(t, err, "conflict")
		assert.Equal(t, saved, savedFile(t, cp, "chg"), "a stale revision changed the file")
	}
	_, err = cp.ReviseChange(agreedGuide, revisionPayload("chg", agreed.RequestRevision, "Refunds up to $80 are instant.", "check_01"))
	assert.ErrorContains(t, err, "revise it by naming its request_revision", "naming the agreed revision explains that the proposal waits")
}

// TestOpenSavedDesignReportsWhichReadToRetry interrupts each read after
// saving. The Architect can recover the exact proposal without another save.
func TestOpenSavedDesignReportsWhichReadToRetry(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	agreed := agreeChange(t, cp, "chg")
	proposal := proposeRevision(t, cp, "chg", agreed.RequestRevision, "Refunds up to $60 are instant.")
	revision := proposal.ProposedRevision.RequestRevision
	record := loadChange(t, cp, "chg")

	// The saved card is already in hand, but opening its overview rereads it.
	file := cp.cards.path("chg")
	require.NoError(t, os.Rename(file, file+".offline"))
	result := cp.openSavedDesign(agreedGuide, record)
	partial, ok := result.Design.AsCardOnly()
	require.True(t, ok)
	assert.Equal(t, revision, partial.Card.ProposedRevision.RequestRevision)
	require.NoError(t, os.Rename(file+".offline", file))
	input := partial.GetStudioSnapshot
	overview, err := cp.GetDesignOverview(agreedGuide, &genhighbay.GetDesignOverviewPayload{
		ChangeID: &input.ChangeID, RequestRevision: &input.RequestRevision,
	})
	require.NoError(t, err)
	assert.Equal(t, &revision, overview.RequestRevision)

	// An unreadable comparison also prevents returning the card itself.
	record.designCommit = "invalid"
	result = cp.openSavedDesign(agreedGuide, record)
	recovery, ok := result.Design.AsSavedOnly()
	require.True(t, ok)
	assert.Equal(t, revision, recovery.RequestRevision)
	detail, err := cp.GetChange(agreedGuide, recovery.GetChange)
	require.NoError(t, err)
	assert.Equal(t, revision, detail.Card.ProposedRevision.RequestRevision)
}

// TestAdoptingNeedsEveryAnswer adopts a proposal that asks a question. A
// missing answer refuses the adoption and changes nothing; the answered
// proposal is the revision in force and keeps its answer.
func TestAdoptingNeedsEveryAnswer(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	agreed := mustPropose(t, cp, agreedGuide, "chg", "Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant."))
	agreed, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: agreed.RequestRevision, Answers: map[string]string{}, Examples: agreed.Examples,
	})
	require.NoError(t, err)
	proposal := proposeRevision(t, cp, "chg", agreed.RequestRevision, "Refunds up to $60 are instant.").ProposedRevision
	require.Len(t, proposal.Ambiguities, 1)

	saved := savedFile(t, cp, "chg")
	_, err = cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: proposal.RequestRevision, Answers: map[string]string{}, Examples: proposal.Examples,
	})
	assertServiceError(t, err, "unprocessable")
	assert.Equal(t, saved, savedFile(t, cp, "chg"), "an adoption missing an answer changed the file")

	adopted := adoptProposal(t, cp, "chg", proposal)
	assert.Equal(t, map[string]string{proposal.Ambiguities[0].ID: "with_tax"}, adopted.Answers)
}

// TestAdoptingMakesTheProposalTheRevisionInForce adopts a proposal of an
// approved change: the proposal, confirmed by the user, is the revision in
// force under a new request_revision, the slot is empty, and no approval
// carries over.
func TestAdoptingMakesTheProposalTheRevisionInForce(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, buildFixtureOptions(t, Options{Verification: verificationConfig(t)}))
	saveStoredCardBuildFixture(t, cp, &genhighbay.PromotionApproval{
		ApprovedBy: agreedOwner, CandidateCommit: strings.Repeat("c", 40),
		SuiteID: "orders", SuiteCommit: strings.Repeat("b", 40), Environment: "sim",
		Artifacts: map[string]string{"orders": strings.Repeat("e", 64)},
	})
	agreed := mustGetChange(t, cp, agreedUser, "chg")
	proposal := proposeRevision(t, cp, "chg", agreed.RequestRevision, "Refunds up to $60 are instant.").ProposedRevision

	adopted := adoptProposal(t, cp, "chg", proposal)
	assert.Equal(t, StatusConfirmed, adopted.Status)
	assert.Equal(t, "Refunds up to $60 are instant.", adopted.Summary)
	require.NotNil(t, adopted.ConfirmedBy)
	assert.Equal(t, agreedOwner, *adopted.ConfirmedBy, "the user's session confirmed it")
	assert.NotEqual(t, agreed.RequestRevision, adopted.RequestRevision)
	assert.NotEqual(t, proposal.RequestRevision, adopted.RequestRevision, "confirming mints the confirmed revision")
	assert.Nil(t, adopted.Approval)
	assert.Nil(t, adopted.UnverifiedApproval)
	assert.Nil(t, adopted.ProposedRevision)
	stored, ok, err := cp.cards.load("chg")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Nil(t, stored.proposed, "adopting empties the proposal slot")
	assert.Nil(t, stored.card.Approval, "no approval carries over")
}

// TestDecliningRestoresTheAgreedChangeExactly declines a proposal: the saved
// card retains the earlier agreement and archives the declined design. A
// second decline or one naming the agreed revision is refused.
func TestDecliningRestoresTheAgreedChangeExactly(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, buildFixtureOptions(t, Options{Verification: verificationConfig(t)}))
	saveStoredCardBuildFixture(t, cp, &genhighbay.PromotionApproval{
		ApprovedBy: agreedOwner, CandidateCommit: strings.Repeat("c", 40),
		SuiteID: "orders", SuiteCommit: strings.Repeat("b", 40), Environment: "sim",
		Artifacts: map[string]string{"orders": strings.Repeat("e", 64)},
	})
	before := savedSections(t, cp, "chg")
	agreed := mustGetChange(t, cp, agreedUser, "chg")
	proposal := proposeRevision(t, cp, "chg", agreed.RequestRevision, "Refunds up to $60 are instant.").ProposedRevision

	declined, err := cp.DeclineRevision(agreedUser, &genhighbay.DeclineRevisionPayload{ChangeID: "chg", RequestRevision: proposal.RequestRevision})
	require.NoError(t, err)
	assert.Equal(t, agreed.RequestRevision, declined.RequestRevision)
	assert.Nil(t, declined.ProposedRevision)
	assert.NotNil(t, declined.Approval, "the agreed revision keeps its approval")
	after := savedSections(t, cp, "chg")
	var history map[string]savedHistoricalDesign
	require.NoError(t, json.Unmarshal(after["design_history"], &history))
	require.Contains(t, history, proposal.RequestRevision)
	assert.Equal(t, proposal.RequestRevision, history[proposal.RequestRevision].Revision.Card.RequestRevision)
	delete(after, "design_history")
	delete(before, "saved_at")
	delete(after, "saved_at")
	assert.Equal(t, before, after, "declining did not restore the earlier saved change")

	saved := savedFile(t, cp, "chg")
	for _, rev := range []string{proposal.RequestRevision, agreed.RequestRevision} {
		_, err = cp.DeclineRevision(agreedUser, &genhighbay.DeclineRevisionPayload{ChangeID: "chg", RequestRevision: rev})
		assertServiceError(t, err, "conflict")
	}
	assert.Equal(t, saved, savedFile(t, cp, "chg"), "a refused decline changed the file")
}

// TestRefiningTheAgreedRevisionWhileAProposalWaitsIsRefused confirms the
// agreed revision with a changed example while a proposal waits: the request
// is refused with a message naming Adopt and Decline, and the file is
// unchanged.
func TestRefiningTheAgreedRevisionWhileAProposalWaitsIsRefused(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	agreed := agreeChange(t, cp, "chg")
	proposeRevision(t, cp, "chg", agreed.RequestRevision, "Refunds up to $60 are instant.")
	saved := savedFile(t, cp, "chg")
	refined := *agreed.Examples[0]
	refined.ExpectedOutcome = "Instant store credit within a minute"
	_, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: agreed.RequestRevision, Answers: agreed.Answers, Examples: []*genhighbay.AcceptanceExample{&refined},
	})
	assertServiceError(t, err, "conflict")
	assert.ErrorContains(t, err, "Adopt")
	assert.ErrorContains(t, err, "Decline")
	assert.Equal(t, saved, savedFile(t, cp, "chg"), "a refused refinement changed the file")
}

// TestOnlyTheUserMayDeclineAProposal sends decline_revision over HTTP as the
// guide and the builder, which are refused without changing the file, and
// then as the user, which declines.
func TestOnlyTheUserMayDeclineAProposal(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	agreed := agreeChange(t, cp, "chg")
	proposal := proposeRevision(t, cp, "chg", agreed.RequestRevision, "Refunds up to $60 are instant.").ProposedRevision
	srv := httptest.NewServer(NewHTTPHandler(cp, fixtureCredentials(map[string]Principal{
		"user":    {ID: agreedOwner, CallerID: "user-1", Kind: CallerUser},
		"guide":   {ID: agreedOwner, CallerID: "guide", Kind: CallerGuide},
		"builder": {ID: agreedOwner, CallerID: "builder", Kind: CallerBuilder},
	})))
	t.Cleanup(srv.Close)
	body := `{"change_id":"chg","request_revision":"` + proposal.RequestRevision + `"}`
	saved := savedFile(t, cp, "chg")
	for _, token := range []string{"guide", "builder"} {
		status, _ := postJSON(t, srv.URL+"/changes/decline", token, body)
		assert.Equal(t, http.StatusForbidden, status, "%s declined a proposal", token)
		assert.Equal(t, saved, savedFile(t, cp, "chg"), "a refused decline by %s changed the file", token)
	}
	for _, malformed := range []string{
		`{"change_id":"","request_revision":"` + proposal.RequestRevision + `"}`,
		`{"change_id":"chg","request_revision":"not-a-revision"}`,
		`{"change_id":"chg","request_revision":""}`,
	} {
		status, answer := postJSON(t, srv.URL+"/changes/decline", "user", malformed)
		assert.Equal(t, http.StatusBadRequest, status, "a malformed decline was not refused by the generated validation: %s", answer)
		assert.Equal(t, saved, savedFile(t, cp, "chg"), "a malformed decline changed the file")
	}
	status, answer := postJSON(t, srv.URL+"/changes/decline", "user", body)
	require.Equal(t, http.StatusOK, status, answer)
	stored, ok, err := cp.cards.load("chg")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Nil(t, stored.proposed)
}

// TestRevisingAChangeNeverConfirmedStillReplacesIt revises an unconfirmed
// change: the new revision replaces it and no proposal is kept.
func TestRevisingAChangeNeverConfirmedStillReplacesIt(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	proposed := mustPropose(t, cp, agreedGuide, "chg", "Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant.", refundTaxQuestion()))
	revised := proposeRevision(t, cp, "chg", proposed.RequestRevision, "Refunds up to $60 are instant.")
	assert.Equal(t, StatusNeedsConfirmation, revised.Status)
	assert.NotEqual(t, proposed.RequestRevision, revised.RequestRevision)
	assert.Equal(t, "Refunds up to $60 are instant.", revised.Summary)
	assert.Nil(t, revised.ProposedRevision)
	stored, ok, err := cp.cards.load("chg")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Nil(t, stored.proposed)
	assert.Equal(t, revised.RequestRevision, stored.card.RequestRevision)
}

// TestTheChangeListNamesAWaitingProposal lists a change before, while and
// after a proposal waits: the item names the proposal's revision only while
// it waits, and the version moves at each step.
func TestTheChangeListNamesAWaitingProposal(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	agreed := agreeChange(t, cp, "chg")
	list := func() *genhighbay.ChangeList {
		out, err := cp.ListChanges(agreedUser)
		require.NoError(t, err)
		require.Len(t, out.Changes, 1)
		return out
	}
	before := list()
	assert.Nil(t, before.Changes[0].ProposedRevision)
	proposal := proposeRevision(t, cp, "chg", agreed.RequestRevision, "Refunds up to $60 are instant.").ProposedRevision
	waiting := list()
	require.NotNil(t, waiting.Changes[0].ProposedRevision)
	assert.Equal(t, proposal.RequestRevision, *waiting.Changes[0].ProposedRevision)
	assert.Equal(t, agreed.RequestRevision, waiting.Changes[0].RequestRevision, "the item names the revision in force")
	assert.Equal(t, StatusConfirmed, waiting.Changes[0].Status)
	assert.NotEqual(t, before.Version, waiting.Version)
	_, err := cp.DeclineRevision(agreedUser, &genhighbay.DeclineRevisionPayload{ChangeID: "chg", RequestRevision: proposal.RequestRevision})
	require.NoError(t, err)
	declined := list()
	assert.Nil(t, declined.Changes[0].ProposedRevision)
	assert.NotEqual(t, waiting.Version, declined.Version)
}

// TestACardFileWithAProposalIsCheckedOnLoad saves a change with a proposal
// and alters its file: a proposal beside an unconfirmed revision, a proposal
// whose content no longer matches its request_revision, a proposal carrying
// an approval, and a proposal of another change are each refused.
func TestACardFileWithAProposalIsCheckedOnLoad(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	agreed := agreeChange(t, cp, "chg")
	proposeRevision(t, cp, "chg", agreed.RequestRevision, "Refunds up to $60 are instant.")
	valid := savedFile(t, cp, "chg")
	unconfirmed := mustPropose(t, newControlPlane(t, Options{}), agreedGuide, "chg", "Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant.", refundTaxQuestion()))
	cases := []struct {
		name  string
		alter func(file map[string]any)
		want  string
	}{
		{
			name: "proposal beside an unconfirmed revision",
			alter: func(file map[string]any) {
				card := file["card"].(map[string]any)
				card["Status"] = StatusNeedsConfirmation
				card["Answers"] = map[string]any{}
				card["ConfirmedBy"] = nil
				card["RequestRevision"] = unconfirmed.RequestRevision
			},
			want: "beside an unconfirmed one",
		},
		{
			name:  "proposal that does not match its revision",
			alter: func(file map[string]any) { proposedCard(file)["Summary"] = "Refunds up to $90 are instant." },
			want:  "does not match its request_revision",
		},
		{
			name: "proposal with an approval",
			alter: func(file map[string]any) {
				proposedCard(file)["Approval"] = map[string]any{
					"ApprovedBy": agreedOwner, "ReportDigest": strings.Repeat("d", 64), "CandidateCommit": strings.Repeat("c", 40),
					"SuiteID": "orders", "SuiteCommit": strings.Repeat("b", 40), "Environment": "sim",
					"Artifacts": map[string]any{"orders": strings.Repeat("e", 64)}, "ScenarioCount": 1,
				}
			},
			want: "not awaiting confirmation",
		},
		{
			name:  "proposal of another change",
			alter: func(file map[string]any) { proposedCard(file)["ChangeID"] = "other" },
			want:  "proposed revision of another change",
		},
	}
	_, err := cp.GetChange(agreedUser, &genhighbay.GetChangePayload{ChangeID: "chg"})
	require.NoError(t, err, "the unaltered file loads")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var file map[string]any
			require.NoError(t, json.Unmarshal([]byte(valid), &file))
			tc.alter(file)
			raw, err := json.Marshal(file)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(cp.cards.path("chg"), raw, 0o600))
			_, err = cp.GetChange(agreedUser, &genhighbay.GetChangePayload{ChangeID: "chg"})
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

// TestAProposalKeepsItsOwnStoryAndDesignSource proposes, beside an agreed
// change with one Story and design source, a revision evaluated from other
// design files with another Story. The proposal carries its own pair and
// names the changed design file; a second revision over it without a new
// evaluation keeps that pair; a proposal whose saved design source was
// altered is refused on load; and adopting it makes its Story and design
// source the change's.
func TestAProposalKeepsItsOwnStoryAndDesignSource(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	writeWorkspaceFiles(t, ws, validWorkspaceStub("package design\n"))
	cp := newControlPlane(t, Options{WorkspaceDir: ws})
	agreedOp := seedStoryRefreshForTest(t, cp, agreedOwner, storyRefreshStateSucceeded, sampleAdoptedStories(), "")
	proposeWithStory(t, cp, agreedGuide, "chg", agreedOp)
	makeAgreeable(t, cp, "chg", "instant-refund")
	proposed := mustGetChange(t, cp, agreedUser, "chg")
	agreed, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: proposed.RequestRevision, Answers: map[string]string{}, Examples: proposed.Examples,
	})
	require.NoError(t, err)

	writeWorkspaceFiles(t, filepath.Join(ws, draftFolderName), map[string]string{"design/design.go": "package design // exchanges\n"})
	draftOp := seedStoryRefreshForTest(t, cp, agreedOwner, storyRefreshStateSucceeded, pageStories(), "")
	first := revisionPayload("chg", agreed.RequestRevision, "Refunds up to $60 are instant.", agreed.Examples[0].ID)
	first.StoryRefreshOpID = &draftOp
	revised, err := testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, first))
	require.NoError(t, err)
	require.NotNil(t, revised.ProposedRevision)
	assert.Equal(t, flowKeys(storySummaryItems(sampleAdoptedStories())), flowKeys(revised.Stories), "the agreed revision keeps its Story")
	assert.Equal(t, flowKeys(storySummaryItems(pageStories())), flowKeys(revised.ProposedRevision.Stories), "the proposal carries its own Story")
	assert.Equal(t, []string{"design/design.go"}, revised.ProposedRevision.ChangedDesignFiles)
	stored := loadChange(t, cp, "chg")
	assert.NotContains(t, authoredDesignFixture(t, cp, stored.designCommit)["design/design.go"], "exchanges", "the agreed revision keeps its design source")
	assert.Contains(t, authoredDesignFixture(t, cp, stored.proposed.designCommit)["design/design.go"], "exchanges", "the proposal records its own design source")

	second, err := testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, revisionPayload("chg", revised.ProposedRevision.RequestRevision, "Refunds up to $70 are instant.", agreed.Examples[0].ID)))
	require.NoError(t, err)
	require.NotNil(t, second.ProposedRevision)
	assert.Equal(t, flowKeys(storySummaryItems(pageStories())), flowKeys(second.ProposedRevision.Stories), "revising the proposal keeps its Story")
	assert.Equal(t, []string{"design/design.go"}, second.ProposedRevision.ChangedDesignFiles)
	stored = loadChange(t, cp, "chg")
	assert.Contains(t, authoredDesignFixture(t, cp, stored.proposed.designCommit)["design/design.go"], "exchanges", "revising the proposal keeps its design source")
	assert.Equal(t, pageStories(), stored.proposed.stories)

	valid := savedFile(t, cp, "chg")
	var file map[string]any
	require.NoError(t, json.Unmarshal([]byte(valid), &file))
	file["proposed"].(map[string]any)["design_commit"] = saveDesignFixture(t, cp, map[string]string{
		"design/design.go": "package design // altered\n",
	})
	altered, err := json.Marshal(file)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(cp.cards.path("chg"), altered, 0o600))
	_, err = cp.GetChange(agreedUser, &genhighbay.GetChangePayload{ChangeID: "chg"})
	assert.ErrorContains(t, err, "does not match its request_revision", "a proposal whose design source was altered is refused")
	require.NoError(t, os.WriteFile(cp.cards.path("chg"), []byte(valid), 0o600))

	makeAgreeable(t, cp, "chg", "exchange")
	adopted := adoptProposal(t, cp, "chg", second.ProposedRevision)
	assert.Equal(t, flowKeys(storySummaryItems(pageStories())), flowKeys(adopted.Stories), "the adopted revision has the proposal's Story")
	stored = loadChange(t, cp, "chg")
	assert.Contains(t, authoredDesignFixture(t, cp, stored.designCommit)["design/design.go"], "exchanges", "the adopted revision has the proposal's design source")
	assert.Equal(t, pageStories(), stored.stories)
}

// TestChangedDesignPathsNamesAddedRemovedAndChangedFiles compares the agreed
// revision's saved design source with a proposal's: a file only the proposal
// has, a file only the agreed revision has, and a file whose content differs
// are each named once, in path order; identical source trees name none.
func TestChangedDesignPathsNamesAddedRemovedAndChangedFiles(t *testing.T) {
	t.Parallel()
	store, err := openCardStore(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, store.close()) })
	cp := &ControlPlane{cards: store}
	cases := []struct {
		name             string
		agreed, proposed string
		want             []string
	}{
		{name: "no design files", want: []string{}},
		{
			name:     "same files",
			agreed:   `{"design/design.go":"package design\n"}`,
			proposed: `{"design/design.go":"package design\n"}`,
			want:     []string{},
		},
		{
			name:     "changed file",
			agreed:   `{"design/design.go":"package design\n"}`,
			proposed: `{"design/design.go":"package design // exchanges\n"}`,
			want:     []string{"design/design.go"},
		},
		{
			name:     "added file",
			agreed:   `{"design/design.go":"package design\n"}`,
			proposed: `{"design/design.go":"package design\n","design/exchanges.go":"package design\n"}`,
			want:     []string{"design/exchanges.go"},
		},
		{
			name:     "removed file",
			agreed:   `{"design/design.go":"package design\n","design/refunds.go":"package design\n"}`,
			proposed: `{"design/design.go":"package design\n"}`,
			want:     []string{"design/refunds.go"},
		},
		{
			name:   "every file removed",
			agreed: `{"design/design.go":"package design\n"}`,
			want:   []string{"design/design.go"},
		},
		{
			name:     "removed, added and changed files",
			agreed:   `{"design/a.go":"package design\n","design/c.go":"package design\n"}`,
			proposed: `{"design/b.go":"package design\n","design/c.go":"package design // exchanges\n"}`,
			want:     []string{"design/a.go", "design/b.go", "design/c.go"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := saveDesignFixture(t, cp, decodeFixtureDesign(t, tc.agreed, ""))
			after := saveDesignFixture(t, cp, decodeFixtureDesign(t, tc.proposed, ""))
			got, err := store.changedDesignPaths(t.Context(), before, after)
			assert.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestDecliningNamesTheProposalTheUserSaw declines a proposal that the
// guide has since replaced: the request is refused and changes nothing, and
// declining the waiting proposal works.
func TestDecliningNamesTheProposalTheUserSaw(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	agreed := agreeChange(t, cp, "chg")
	seen := proposeRevision(t, cp, "chg", agreed.RequestRevision, "Refunds up to $60 are instant.").ProposedRevision
	waiting := proposeRevision(t, cp, "chg", seen.RequestRevision, "Refunds up to $70 are instant.").ProposedRevision
	saved := savedFile(t, cp, "chg")
	_, err := cp.DeclineRevision(agreedUser, &genhighbay.DeclineRevisionPayload{ChangeID: "chg", RequestRevision: seen.RequestRevision})
	assertServiceError(t, err, "conflict")
	assert.Equal(t, saved, savedFile(t, cp, "chg"), "declining a replaced proposal changed the file")
	declined, err := cp.DeclineRevision(agreedUser, &genhighbay.DeclineRevisionPayload{ChangeID: "chg", RequestRevision: waiting.RequestRevision})
	require.NoError(t, err)
	assert.Nil(t, declined.ProposedRevision)
}

// TestAProposalThatIsNotAwaitingConfirmationIsRefusedOnLoad saves a change
// whose proposal matches its own request_revision but carries answers, a
// confirmation, the confirmed status alone, or all three, and checks each is
// refused on load.
func TestAProposalThatIsNotAwaitingConfirmationIsRefusedOnLoad(t *testing.T) {
	t.Parallel()
	confirmedBy := agreedOwner
	cases := []struct {
		name  string
		alter func(card *genhighbay.ChangeCard)
	}{
		{name: "answered", alter: func(card *genhighbay.ChangeCard) {
			card.Answers = map[string]string{"chg-ambiguity-01": "with_tax"}
		}},
		{name: "confirmed by someone", alter: func(card *genhighbay.ChangeCard) { card.ConfirmedBy = &confirmedBy }},
		{name: "confirmed status alone", alter: func(card *genhighbay.ChangeCard) { card.Status = StatusConfirmed }},
		{name: "confirmed with answers and a confirmation", alter: func(card *genhighbay.ChangeCard) {
			card.Status = StatusConfirmed
			card.Answers = map[string]string{"chg-ambiguity-01": "with_tax"}
			card.ConfirmedBy = &confirmedBy
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cp := newControlPlane(t, Options{})
			agreed := agreeChange(t, cp, "chg")
			proposeRevision(t, cp, "chg", agreed.RequestRevision, "Refunds up to $60 are instant.")
			record := loadChange(t, cp, "chg")
			proposal := *record.proposed.card
			tc.alter(&proposal)
			rev, err := computeCanonicalRevision(&proposal, record.owner, record.proposed.designCommit)
			require.NoError(t, err)
			proposal.RequestRevision = rev
			record.proposed = &storedRevision{card: &proposal, designCommit: record.proposed.designCommit, stories: record.proposed.stories}
			require.NoError(t, cp.cards.save(record))
			_, err = cp.GetChange(agreedUser, &genhighbay.GetChangePayload{ChangeID: "chg"})
			assert.ErrorContains(t, err, "not awaiting confirmation")
		})
	}
}

// TestAWaitingProposalsDesignFilesBlockInitialization proposes a change in a
// workspace without design files, confirms it, adds design files, and
// proposes a revision that records them: init_project's check then counts
// the proposal's files although the revision in force has none.
func TestAWaitingProposalsDesignFilesBlockInitialization(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	agreeChange(t, cp, "chg")
	blocked, err := cp.cards.hasWorkspaceCardsWithFiles()
	require.NoError(t, err)
	require.False(t, blocked, "a change made before any design file does not block initialization")
	// Retain the storage compatibility contract for a proposal produced before
	// refresh adoption became required, without reproducing its obsolete scan.
	stored := loadChange(t, cp, "chg")
	proposed := *stored.card
	proposed.Status, proposed.ConfirmedBy, proposed.Approval = StatusNeedsConfirmation, nil, nil
	proposed.Answers = map[string]string{}
	proposed.Prompt, proposed.Summary = "Refunds up to $60 are instant.", "Refunds up to $60 are instant."
	architecture, source, madeFrom := metadataFixture(t, cp, "b")
	proposed.RequestRevision, err = computeCanonicalRevision(&proposed, stored.owner, source)
	require.NoError(t, err)
	stored.proposed = &storedRevision{
		card: &proposed, designCommit: source, architecture: architecture,
		systemEval: evaluationFixture(), madeFrom: madeFrom,
	}
	saveMetadataRecord(t, cp, stored)
	require.Empty(t, stored.designCommit)
	require.NotEmpty(t, stored.proposed.designCommit)
	blocked, err = cp.cards.hasWorkspaceCardsWithFiles()
	require.NoError(t, err)
	assert.True(t, blocked, "a waiting legacy proposal's design files block initialization")
}

// TestBuildsFollowTheAgreedRevision builds an agreed change while the guide's
// proposal with another Story waits beside it: the proposal's revision cannot
// be built, the agreed revision can, and the test writer's assignment holds
// the agreed Story. Declining the proposal leaves the build in force on the
// build read and on both roles' assignments; adopting a later proposal makes
// it no longer in force on all three.
func TestBuildsFollowTheAgreedRevision(t *testing.T) {
	t.Parallel()
	workspace, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.Team.Owner = agreedOwner
	})
	agreed := confirmTwoServiceBuild(t, cp, workspace, "chg")
	readDraftForTest(t, cp)
	files := studioTwoServiceFiles()
	const story = "design/stories/flows.go"
	files[story] = strings.Replace(files[story], `Flow("ping_flow"`, `Flow("ping_followup"`, 1)
	writeWorkspaceFiles(t, filepath.Join(workspace, draftFolderName), files)
	refresh := mustRefreshStory(t, cp, agreedGuide)
	propose := func(rev string) *genhighbay.ProposedRevision {
		t.Helper()
		payload := revisionPayload("chg", rev, "Add the follow-up ping flow.", agreed.Examples[0].ID)
		payload.StoryRefreshOpID = refresh.OpID
		revised, err := testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, payload))
		require.NoError(t, err)
		require.NotNil(t, revised.ProposedRevision)
		return revised.ProposedRevision
	}
	proposal := propose(agreed.RequestRevision)

	_, err := addSingleAgreement(cp, agreedUser, &genhighbay.BuildAgreement{
		ChangeID: agreed.ChangeID, RequestRevision: proposal.RequestRevision,
	})
	assertServiceError(t, err, "conflict")
	started, err := addSingleAgreement(cp, agreedUser, &genhighbay.BuildAgreement{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision,
	})
	require.NoError(t, err, "a waiting proposal leaves the agreed revision buildable")
	assert.Equal(t, agreed.RequestRevision, started.Build.RequestRevision)
	assert.True(t, started.Build.InForce)
	tests, err := getTestWriterMaterial(cp, agreedTestWriter)
	require.NoError(t, err)
	assert.Equal(t, []string{"ping_flow"}, flowKeys(tests.Stories), "the build holds the agreed Story")

	inForce := func() map[string]bool {
		t.Helper()
		build := mustStartedBuild(t, cp, agreedUser, "chg")
		builder, err := getBuilderMaterial(cp, agreedBuilder)
		require.NoError(t, err)
		tests, err := getTestWriterMaterial(cp, agreedTestWriter)
		require.NoError(t, err)
		return map[string]bool{"build": build.InForce, "builder": builder.InForce, "test writer": tests.InForce}
	}
	all := func(want bool) map[string]bool {
		return map[string]bool{"build": want, "builder": want, "test writer": want}
	}
	assert.Equal(t, all(true), inForce(), "a waiting proposal leaves the build in force")

	_, err = cp.DeclineRevision(agreedUser, &genhighbay.DeclineRevisionPayload{ChangeID: "chg", RequestRevision: proposal.RequestRevision})
	require.NoError(t, err)
	assert.Equal(t, all(true), inForce(), "declining leaves the build in force")

	later := propose(agreed.RequestRevision)
	status := derefStr(later.SkepticStatus)
	_, err = confirmStudioFixture(t, cp, agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: agreed.ChangeID, RequestRevision: later.RequestRevision,
		Answers: map[string]string{}, Examples: later.Examples,
		WaiveSkeptic: status == skepticStatusPending || status == skepticStatusRunning,
	})
	require.NoError(t, err)
	assert.Equal(t, all(false), inForce(), "adopting makes the earlier build no longer in force")
}

// TestRevisionDescriptionsSayTheAgreedChangeStaysInForce checks the
// model-visible descriptions of revise_change and confirm_intent: revising
// does not replace or clear an agreed change, the agreed revision stays in
// force until the user adopts or declines, each operation names its one
// caller (the guide revises, the user confirms), and list_changes names a
// waiting proposal's revision.
func TestRevisionDescriptionsSayTheAgreedChangeStaysInForce(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	tools, err := genmcpadapter.NewMCPAdapter(genhighbay.NewEndpoints(cp), nil).ToolsList(t.Context(), &genmcpadapter.ToolsListPayload{})
	require.NoError(t, err)
	descriptions := map[string]string{}
	for _, tool := range tools.Tools {
		require.NotNil(t, tool.Description)
		descriptions[tool.Name] = *tool.Description
	}
	assert.Contains(t, descriptions["revise_change"], "stays in force")
	assert.Contains(t, descriptions["decline_revision"], "stays in force")
	assert.Contains(t, descriptions["confirm_intent"], "adopt")
	assert.NotContains(t, descriptions["confirm_intent"], "call revise_change", "the user's tool tells its caller to revise, which only the guide does")
	assert.Contains(t, descriptions["confirm_intent"], "goes to the guide")
	assert.Contains(t, descriptions["list_changes"], "proposed_revision (the request_revision of a revision proposed beside a confirmed card", "the change list's tool does not name a waiting proposal")
	openAPI, err := os.ReadFile("../../gen/http/openapi3.json")
	require.NoError(t, err)
	assert.Contains(t, string(openAPI), "Only the guide revises a change; only the user confirms or adopts a revision")
	assert.Contains(t, string(openAPI), "Only the user's browser session calls it, from the views page; the guide revises with revise_change and never confirms.")
	for _, stale := range []string{"answers, confirmed_by and any approval are cleared", "dropped when confirm_intent or revise_change mints"} {
		assert.NotContains(t, string(openAPI), stale, "the contract still says a revision clears an agreed change")
		for name, text := range descriptions {
			assert.NotContains(t, text, stale, "%s still says a revision clears an agreed change", name)
		}
	}
}

// agreeChange proposes changeID with one question and confirms it as the
// user, returning the confirmed card.
// agreeChange confirms a legacy stored-card consumer fixture, without claiming
// the public proposal producer read or evaluated a workspace.
func agreeChange(t *testing.T, cp *ControlPlane, changeID string) *genhighbay.ChangeCard {
	t.Helper()
	proposed := saveProposedCardFixture(t, cp, agreedOwner, changeID, "Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant.", refundTaxQuestion()))
	confirmed, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: changeID, RequestRevision: proposed.RequestRevision,
		Answers: map[string]string{changeID + "-ambiguity-01": "with_tax"}, Examples: proposed.Examples,
	})
	require.NoError(t, err)
	require.Equal(t, StatusConfirmed, confirmed.Status)
	return confirmed
}

// proposeRevision revises changeID as the guide, naming rev, with summary,
// keeping the first example of the revision rev names and the agreed preserved
// behaviors; it returns the change. A change without a design gets one open
// question. A design's revision finishes another flow, so the owner can agree.
func proposeRevision(t *testing.T, cp *ControlPlane, changeID, rev, summary string) *genhighbay.ChangeCard {
	t.Helper()
	change := mustGetChange(t, cp, agreedGuide, changeID)
	examples := change.Examples
	questions := change.Ambiguities
	if change.ProposedRevision != nil && change.ProposedRevision.RequestRevision == rev {
		examples = change.ProposedRevision.Examples
		questions = change.ProposedRevision.Ambiguities
	}
	payload := revisionPayload(changeID, rev, summary, examples[0].ID)
	payload.Analysis.PreservedBehaviors = change.PreservedBehaviors
	hasDesign := loadMetadataRecord(t, cp, changeID).latest().systemEval != nil
	if len(questions) == 0 && !hasDesign {
		payload.Analysis.QuestionEdits = append(payload.Analysis.QuestionEdits, addQuestionEdit(refundTaxQuestion()))
	}
	revised, err := testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, payload))
	require.NoError(t, err)
	if hasDesign {
		makeAgreeable(t, cp, changeID, "refund-"+rev[:8])
		revised = mustGetChange(t, cp, agreedGuide, changeID)
	}
	return revised
}

// revisionPayload is a revision of changeID naming rev with summary. It
// retains the questions and the example named by kept.
func revisionPayload(changeID, rev, summary, kept string) *genhighbay.ReviseChangePayload {
	return &genhighbay.ReviseChangePayload{
		ChangeID: changeID, RequestRevision: rev, Prompt: summary,
		RevisionNote: "Revise the change.",
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary:       summary,
			QuestionEdits: []*genhighbay.AmbiguityEdit{},
			Examples: []*genhighbay.CP1RevisionAnalysisExample{{
				PriorID: &kept, Scenario: "Refund at the limit", InputSummary: "Order total $50.00",
				ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
			}},
			RemovedExampleIds:  []string{},
			PreservedBehaviors: []string{},
		},
	}
}

// agreeToExample agrees to a later revision of card that changes what its
// first example expects. It returns the change with that revision in force.
func agreeToExample(t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard, outcome string) *genhighbay.ChangeCard {
	t.Helper()
	payload := revisionPayload(card.ChangeID, card.RequestRevision, card.Summary, card.Examples[0].ID)
	payload.Analysis.Examples[0].ExpectedOutcome = outcome
	payload.Analysis.PreservedBehaviors = card.PreservedBehaviors
	_, err := cp.ReviseChange(agreedGuide, payload)
	require.NoError(t, err)
	makeAgreeable(t, cp, card.ChangeID, "refund-"+card.RequestRevision[:8])
	adopted := adoptProposal(t, cp, card.ChangeID, mustGetChange(t, cp, agreedUser, card.ChangeID).ProposedRevision)
	require.NotEqual(t, card.RequestRevision, adopted.RequestRevision)
	return adopted
}

// adoptProposal accepts the earlier answers, examples and preserved behaviors
// the proposal drops or changes, then confirms it with each saved answer. It
// chooses the first option for questions that do not have a saved answer.
func adoptProposal(t *testing.T, cp *ControlPlane, changeID string, proposal *genhighbay.ProposedRevision) *genhighbay.ChangeCard {
	t.Helper()
	current := acceptAllObligations(t, cp, agreedUser, changeID).ProposedRevision
	require.NotNil(t, current)
	require.Equal(t, proposal.RequestRevision, current.RequestRevision)
	answers := make(map[string]string, len(current.Ambiguities))
	for _, question := range current.Ambiguities {
		answer, recorded := current.DraftAnswers[question.ID]
		if !recorded {
			answer = question.Options[0]
		}
		answers[question.ID] = answer
	}
	adopted, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: changeID, RequestRevision: current.RequestRevision,
		Answers: answers, Examples: current.Examples,
	})
	require.NoError(t, err)
	return adopted
}

// refundTaxQuestion is the open question these tests' changes ask.
func refundTaxQuestion() *genhighbay.CP1AnalysisAmbiguity {
	return &genhighbay.CP1AnalysisAmbiguity{Question: "Does the limit include tax?", Options: []string{"with_tax", "without_tax"}}
}

// agreedReportSpec is the report specification these tests assemble.
func agreedReportSpec() reportSpec {
	return reportSpec{
		SuiteID: "orders_acceptance", SuiteCommit: strings.Repeat("b", 40),
		Environment: "sim", Artifacts: map[string]string{"orders": strings.Repeat("a", 64)},
	}
}

// savedFile returns changeID's saved card file.
func savedFile(t *testing.T, cp *ControlPlane, changeID string) string {
	t.Helper()
	raw, err := os.ReadFile(cp.cards.path(changeID))
	require.NoError(t, err)
	return string(raw)
}

// savedSections returns the top-level sections of changeID's saved file.
func savedSections(t *testing.T, cp *ControlPlane, changeID string) map[string]json.RawMessage {
	t.Helper()
	var sections map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(savedFile(t, cp, changeID)), &sections))
	return sections
}

// proposedCard returns the proposed revision's card inside a decoded file.
func proposedCard(file map[string]any) map[string]any {
	return file["proposed"].(map[string]any)["card"].(map[string]any)
}

// loadChange returns changeID's saved change, failing when it is not saved.
func loadChange(t *testing.T, cp *ControlPlane, changeID string) storedChangeCard {
	t.Helper()
	record, ok, err := cp.cards.load(changeID)
	require.NoError(t, err)
	require.True(t, ok)
	return record
}

// flowKeys lists the flow keys of stories in order.
func flowKeys(stories []*genhighbay.StorySummary) []string {
	keys := []string{}
	for _, story := range stories {
		for _, flow := range story.Flows {
			keys = append(keys, flow.Key)
		}
	}
	return keys
}

// proposeWithStory saves a change whose Story is the succeeded evaluation op.
func proposeWithStory(t *testing.T, cp *ControlPlane, guide context.Context, changeID, op string) {
	t.Helper()
	_, err := proposeWithBriefFixture(t, cp, guide, "Route refunds to a manager.", &genhighbay.ProposeChangePayload{
		ChangeID:         changeID,
		Analysis:         refundAnalysis("Route refunds to a manager."),
		StoryRefreshOpID: &op,
	})
	require.NoError(t, err)
}

// pageStories is sampleAdoptedStories with a third draft flow that has no
// start or outcome, and enough long steps to scroll.
func pageStories() []designeval.StorySummary {
	stories := sampleAdoptedStories()
	steps := make([]designeval.StoryStep, 0, 9)
	for i := range 9 {
		steps = append(steps, designeval.StoryStep{
			Key:      "partial-" + string(rune('a'+i)),
			ActorKey: "manager",
			Summary:  "Manager checks part " + string(rune('A'+i)) + " " + strings.Repeat("of-a-very-long-unbroken-receipt-identifier-", 4),
			Kind:     "step",
		})
	}
	stories[0].Flows = append(stories[0].Flows, designeval.StoryFlow{
		Key:   "partial-refund",
		Title: "Partial refund",
		Steps: steps,
	})
	return stories
}
