// This file tests the user's one final action: approve a passed result and
// merge it into the branch the page showed.
package controlplane

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// TestApproveAndMerge covers the three outcomes the page distinguishes: both
// steps done, an approval refusal that saves nothing, and a merge refusal that
// leaves the saved approval for the page to retry with merge_change.
func TestApproveAndMerge(t *testing.T) {
	t.Parallel()
	t.Run("approves the passed result, then merges it", func(t *testing.T) {
		f := newUnapprovedMergeFixture(t)
		report := f.writeReport(t, passingReport)

		result, err := testApproveMerge(t, f.cp, f.ctx, f.approveAndMerge(report.Digest))
		require.NoError(t, err)
		assert.Equal(t, f.branch, result.Branch)
		assert.Equal(t, productionBuildGit(t, f.repo, "rev-parse", "HEAD"), result.HeadCommit)
		assert.FileExists(t, filepath.Join(f.repo, "candidate.txt"))
		assert.Equal(t, report.Digest, f.savedApprovalDigest(t), "the approval of this exact report is saved")
		assert.Equal(t, []BuildIdentity{f.identity()}, f.team.stopped)

		_, err = f.cp.SetAsideChange(f.ctx, &genhighbay.SetAsideChangePayload{
			Agreement: &genhighbay.BuildAgreement{
				ChangeID: f.payload.ChangeID, RequestRevision: f.payload.RequestRevision,
			},
			From: genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
		})
		assertRefusalSays(t, err, "conflict", "This request revision has already merged.")
		workspace, err := f.cp.GetWorkspace(f.ctx)
		require.NoError(t, err)
		assert.Empty(t, workspace.SetAsideAgreements)
		require.Len(t, workspace.Merged, 1)
		assert.Equal(t, f.payload.RequestRevision, workspace.Merged[0].RequestRevision)
	})

	t.Run("an approval refusal saves and merges nothing", func(t *testing.T) {
		f := newUnapprovedMergeFixture(t)
		report := f.writeReport(t, failingReport)

		result, err := testApproveMerge(t, f.cp, f.ctx, f.approveAndMerge(report.Digest))
		requireMergeRefusal(t, err, "unprocessable", "")
		assert.Nil(t, result)
		assert.Empty(t, f.savedApprovalDigest(t))
		assert.Equal(t, f.build.Base, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
		assert.Empty(t, f.team.stopped)
	})

	t.Run("a refused merge keeps the approval for a retry", func(t *testing.T) {
		f := newUnapprovedMergeFixture(t)
		report := f.writeReport(t, passingReport)
		productionBuildGit(t, f.repo, "switch", "-c", "other")

		result, err := testApproveMerge(t, f.cp, f.ctx, f.approveAndMerge(report.Digest))
		requireMergeRefusal(t, err, "branch_changed", `The project is on branch "other"`)
		assert.Nil(t, result)
		assert.Equal(t, report.Digest, f.savedApprovalDigest(t), "the approval survives the blocked merge")
		assert.Equal(t, f.build.Base, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
		assert.Empty(t, f.team.stopped)

		productionBuildGit(t, f.repo, "switch", f.branch)
		f.payload.ReportDigest = report.Digest
		retried, err := testApplyMerge(t, f.cp, f.ctx, &f.payload)
		require.NoError(t, err, "merge_change retries the saved approval")
		assert.Equal(t, f.branch, retried.Branch)
		assert.Equal(t, []BuildIdentity{f.identity()}, f.team.stopped)
	})
	t.Run("an identical report cannot approve the earlier run", func(t *testing.T) {
		f := newUnapprovedMergeFixture(t)
		report := f.writeReport(t, passingReport)
		earlier := f.payload
		newer := writeTargetVerificationFixture(t, f.cp, f.build, report)
		refused, err := f.cp.ApproveMerge(f.ctx, approvalFromMerge(&earlier))
		requireMergeRefusal(t, err, "conflict", "A newer verification was accepted")
		assert.Nil(t, refused)
		assert.Empty(t, f.savedApprovalDigest(t))

		earlier.RunID = newer.RunID
		card, err := f.cp.ApproveMerge(f.ctx, approvalFromMerge(&earlier))
		require.NoError(t, err)
		require.NotNil(t, card.Approval)
		assert.Equal(t, newer.RunID, card.Approval.RunID)
	})

	t.Run("a later target does not inherit an earlier target's passed run", func(t *testing.T) {
		f := newUnapprovedMergeFixture(t)
		f.writeReport(t, passingReport)
		earlier := f.payload

		next := f.build.Targets[0]
		id, err := newStudioAttemptID()
		require.NoError(t, err)
		next.ID, next.Cause = id, buildTargetDependencies
		f.build.Targets = append(f.build.Targets, next)
		f.build.AttemptID = id
		f.cp.mu.Lock()
		err = f.cp.cards.saveOpenBuild(f.build)
		f.cp.mu.Unlock()
		require.NoError(t, err)
		f.writeReport(t, failingReport)

		wrong := earlier
		wrong.TargetID = f.payload.TargetID
		_, err = f.cp.ApproveMerge(f.ctx, approvalFromMerge(&wrong))
		requireMergeRefusal(t, err, "unprocessable", "The run does not match the selected target")
		history, err := f.cp.ListTargetVerifications(f.ctx, &genhighbay.ListTargetVerificationsPayload{
			TargetID: f.payload.TargetID,
		})
		require.NoError(t, err)
		require.Len(t, history.Runs, 3)
		require.NotNil(t, history.MergeablePreviousTarget)
		assert.Equal(t, earlier.RunID, history.MergeablePreviousTarget.RunID)
		assert.Equal(t, earlier.TargetID, history.MergeablePreviousTarget.Target.ID)

		review, err := f.cp.PrepareMergeReview(f.ctx, &genhighbay.PrepareMergeReviewPayload{RunID: earlier.RunID})
		require.NoError(t, err)
		result, err := f.cp.ApproveAndMerge(f.ctx, &genhighbay.ApproveAndMergePayload{
			ChangeID: earlier.ChangeID, RunID: earlier.RunID, ReviewID: review.ID,
		})
		require.NoError(t, err)
		assert.Equal(t, earlier.TargetID, result.TargetID)
		assert.Equal(t, earlier.RunID, result.RunID)
	})

	t.Run("a late pass from an ineligible target is evidence only", func(t *testing.T) {
		f := newUnapprovedMergeFixture(t)
		first := orderedAgreementFixture(t, f.cp, "refund-basics")
		last := f.build.Targets[0].Agreements[0]
		f.build.Targets[0].Agreements = []buildAgreement{first, last}
		saveProjectTargetFixture(t, f.cp, projectBuilds{Current: &f.build})
		f.writeReport(t, passingReport)
		late := f.payload
		runDir := filepath.Join(f.cp.runsDir, late.RunID)
		resultFile := filepath.Join(runDir, "result.json")
		completesLater := filepath.Join(runDir, "late-result.json")
		require.NoError(t, os.Rename(resultFile, completesLater))

		replacement, err := newStudioAttemptID()
		require.NoError(t, err)
		firstRevision := loadMetadataRecord(t, f.cp, first.ChangeID)
		f.build.PendingTargets = []buildTargetTransition{{
			PredecessorID: string(late.TargetID),
			buildTarget: buildTarget{
				ID: replacement, Cause: buildTargetSetAside, Agreements: []buildAgreement{first},
				ProjectCommit: f.build.Base, DesignCommit: firstRevision.designCommit, ProjectBranch: f.branch,
			},
		}}
		f.build.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_base"}
		saveProjectTargetFixture(t, f.cp, projectBuilds{Current: &f.build, SetAside: []buildAgreement{last}})
		require.NoError(t, os.Rename(completesLater, resultFile))

		read, err := f.cp.ReviewVerification(f.ctx, &genhighbay.ReviewVerificationPayload{RunID: late.RunID})
		require.NoError(t, err)
		assert.Equal(t, late.TargetID, read.TargetID)
		require.Len(t, read.Agreements, 2)
		blocked, ok := read.Review.Approval.AsBlocked()
		require.True(t, ok)
		assert.Contains(t, blocked.Reason, "agreements were replaced or set aside")
		_, err = f.cp.ApproveMerge(f.ctx, approvalFromMerge(&late))
		requireMergeRefusal(t, err, "conflict", "agreements were replaced or set aside")
		assert.Empty(t, f.savedApprovalDigest(t))
	})

	t.Run("deferring a fix keeps the verified target blocked", func(t *testing.T) {
		f := newUnapprovedMergeFixture(t)
		f.writeReport(t, passingReport)
		record := loadMetadataRecord(t, f.cp, f.payload.ChangeID)
		draft := record.latest()
		card := *draft.card
		card.Status = StatusNeedsConfirmation
		card.Summary = `Show the "Refund accepted" receipt`
		card.ConfirmedBy = nil
		card.Approval = nil
		revision, err := computeCanonicalRevision(&card, record.owner, draft.designCommit)
		require.NoError(t, err)
		card.RequestRevision, draft.card = revision, &card
		record.proposed = &draft
		record.skepticFindings = []*genhighbay.SkepticFinding{
			{
				ID: "refund-confirmation", TargetKey: "refund", Kind: "defect", Title: "Refund confirmation can be lost",
				SkepticView:      "The owner cannot see an accepted refund after reconnecting.",
				ReviewedRevision: f.payload.RequestRevision, Rechecks: []*genhighbay.SkepticRecheck{},
			},
			{
				ID: "refund-total", TargetKey: "refund", Kind: "defect", Title: "The refund total can include a duplicate",
				SkepticView:      "The history counts a retried refund twice.",
				ReviewedRevision: f.payload.RequestRevision, Rechecks: []*genhighbay.SkepticRecheck{},
			},
		}
		draft.skepticFindings = cloneSkepticFindings(record.skepticFindings)
		saveMetadataRecord(t, f.cp, record)
		completeFixtureDefectRechecks(t, f.cp, card.ChangeID, "refund-total")

		// Editing only the summary preserves the review inputs and the pass.
		record = loadMetadataRecord(t, f.cp, card.ChangeID)
		reviewed := *record.proposed
		reworded := reviewed
		summary := *reviewed.card
		summary.Summary = `Show the "Refund accepted" receipt in history`
		revision, err = computeCanonicalRevision(&summary, record.owner, reworded.designCommit)
		require.NoError(t, err)
		require.NotEqual(t, reviewed.card.RequestRevision, revision)
		summary.RequestRevision = revision
		reworded.card = &summary
		reused, err := f.cp.cards.sameSkepticInputs(f.ctx, reviewed, reworded)
		require.NoError(t, err)
		require.True(t, reused)
		record.proposed = &reworded
		record.rememberDesign(reviewed)
		saveMetadataRecord(t, f.cp, record)

		err = f.cp.DeferProposal(f.ctx, &genhighbay.ChangeRevision{
			ChangeID: f.payload.ChangeID, RequestRevision: revision,
		})
		require.NoError(t, err)
		_, err = f.cp.ApproveMerge(f.ctx, approvalFromMerge(&f.payload))
		requireMergeRefusal(t, err, "conflict",
			`A confirmed defect blocks approval of this result. The required fix is “Show the "Refund accepted" receipt in history”.`)
		assert.Empty(t, f.savedApprovalDigest(t))

		_, err = f.cp.DeclineRevision(f.ctx, &genhighbay.DeclineRevisionPayload{
			ChangeID: f.payload.ChangeID, RequestRevision: revision,
		})
		require.NoError(t, err)
		approved, err := f.cp.ApproveMerge(f.ctx, approvalFromMerge(&f.payload))
		require.NoError(t, err)
		require.NotNil(t, approved.Approval)
		assert.Equal(t, f.payload.RunID, approved.Approval.RunID)
	})

	t.Run("an agreed enhancement waiting outside the build keeps the earlier result eligible", func(t *testing.T) {
		f := newUnapprovedStudioMergeFixture(t)
		report := f.writeReport(t, passingReport)

		proposed := proposeRevision(t, f.cp, f.payload.ChangeID, f.payload.RequestRevision, "Show the refund in the account history")
		require.NotNil(t, proposed.ProposedRevision)
		enhancement := adoptProposal(t, f.cp, f.payload.ChangeID, proposed.ProposedRevision)
		require.NotEqual(t, f.payload.RequestRevision, enhancement.RequestRevision)
		workspace, err := f.cp.GetWorkspace(f.ctx)
		require.NoError(t, err)
		var verdict *genhighbay.WorkspaceVerdict
		for _, pending := range workspace.Waiting {
			if item, ok := pending.Request.AsVerdict(); ok {
				verdict = item
				break
			}
		}
		require.NotNil(t, verdict)
		assert.Equal(t, f.payload.TargetID, verdict.TargetID)
		assert.Equal(t, f.payload.RunID, verdict.RunID)
		require.NotNil(t, verdict.WaitingEnhancement)
		assert.Equal(t, enhancement.RequestRevision, verdict.WaitingEnhancement.RequestRevision)

		selected := &genhighbay.ReviewVerificationPayload{RunID: f.payload.RunID}
		before, err := f.cp.ReviewVerification(f.ctx, selected)
		require.NoError(t, err)
		assert.Equal(t, genhighbay.RunApprovalObservationKindAvailable, before.Review.Approval.Kind())
		approved, err := f.cp.ApproveMerge(f.ctx, approvalFromMerge(&f.payload))
		require.NoError(t, err)
		require.NotNil(t, approved.Approval)
		assert.Equal(t, f.payload.RunID, approved.Approval.RunID)
		assert.Equal(t, f.payload.RequestRevision, approved.RequestRevision)

		reread, err := f.cp.ReviewVerification(f.ctx, selected)
		require.NoError(t, err)
		assert.Equal(t, genhighbay.RunApprovalObservationKindRecorded, reread.Review.Approval.Kind())
		landing, err := testApplyMerge(t, f.cp, f.ctx, &f.payload)
		require.NoError(t, err)
		assert.Equal(t, f.payload.RunID, landing.RunID)
		require.Len(t, landing.MergedAgreements, 1)
		assert.Equal(t, f.payload.RequestRevision, landing.MergedAgreements[0].RequestRevision)
		assert.Equal(t, report.Digest, approved.Approval.ReportDigest)
		current := mustGetChange(t, f.cp, f.ctx, f.payload.ChangeID)
		assert.Equal(t, enhancement.RequestRevision, current.RequestRevision)
		assert.Nil(t, current.Approval)
		require.NotNil(t, current.LastMerge)
		assert.Equal(t, f.payload.RequestRevision, current.LastMerge.RequestRevision)
		assert.Equal(t, approved.Approval, current.LandedApproval)
	})

	t.Run("a resumed request can hold a required fix outside the verified build", func(t *testing.T) {
		f, included, older, fix := waitingFixMergeFixture(t)
		const reason = "A confirmed defect blocks approval of this result. " +
			"The required fix is “Keep every accepted refund in account history”."
		overview, err := f.cp.GetWorkspace(f.ctx)
		require.NoError(t, err)
		require.NotNil(t, overview.WaitingAgreementDetails)
		assert.Equal(t, older, overview.WaitingAgreementDetails.OrderBlocker)
		assert.Equal(t, []*genhighbay.BuildAgreement{fix}, overview.WaitingAgreementDetails.ApprovalBlockers)
		assert.Equal(t, []*genhighbay.BuildAgreement{older, fix}, overview.WaitingAgreements)
		assert.Empty(t, overview.ReadyAgreements)

		review, err := f.cp.ReviewVerification(f.ctx, &genhighbay.ReviewVerificationPayload{RunID: f.payload.RunID})
		require.NoError(t, err)
		blocked, ok := review.Review.Approval.AsBlocked()
		require.True(t, ok)
		assert.Equal(t, reason, blocked.Reason)
		_, err = f.cp.ApproveMerge(f.ctx, approvalFromMerge(&f.payload))
		requireMergeRefusal(t, err, "conflict", reason)

		_, err = f.cp.AddToBuild(f.ctx, &genhighbay.AddToBuildPayload{
			Agreements: []*genhighbay.BuildAgreement{fix},
			Base: genhighbay.NewActiveBuildStateCurrentTarget(
				&genhighbay.ActiveBuildStateBranchCurrentTarget{TargetID: f.payload.TargetID},
			),
		})
		requireMergeRefusal(t, err, "conflict", "choose their first changes in order")
		// setAside sets a waiting agreement aside and reads the workspace after it.
		setAside := func(agreement *genhighbay.BuildAgreement) (*genhighbay.WorkspaceOverview, error) {
			if _, err := f.cp.SetAsideChange(f.ctx, &genhighbay.SetAsideChangePayload{
				Agreement: agreement, From: genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
			}); err != nil {
				return nil, err
			}
			return f.cp.GetWorkspace(f.ctx)
		}
		_, err = setAside(included)
		var changed *genhighbay.BuildTargetChanged
		require.ErrorAs(t, err, &changed)
		assert.Equal(t, f.payload.TargetID, changed.Target.ID)
		ready, err := setAside(older)
		require.NoError(t, err)
		assert.Equal(t, []*genhighbay.BuildAgreement{fix}, ready.ReadyAgreements)
		_, err = f.cp.ApproveMerge(f.ctx, approvalFromMerge(&f.payload))
		requireMergeRefusal(t, err, "conflict", reason)

		err = f.cp.RestoreSetAsideChange(f.ctx, older)
		require.NoError(t, err)
		later, err := setAside(fix)
		require.NoError(t, err)
		assert.Equal(t, []*genhighbay.BuildAgreement{older}, later.WaitingAgreements)
		assert.Empty(t, later.ReadyAgreements)
		require.NotNil(t, later.OpenBuild)
		assert.Equal(t, f.payload.TargetID, later.OpenBuild.TargetProgress.Target.ID)
		assert.Equal(t, []*genhighbay.BuildAgreement{included}, later.OpenBuild.TargetProgress.Target.Agreements)
		review, err = f.cp.ReviewVerification(f.ctx, &genhighbay.ReviewVerificationPayload{RunID: f.payload.RunID})
		require.NoError(t, err)
		assert.Equal(t, genhighbay.RunApprovalObservationKindAvailable, review.Review.Approval.Kind())
		assert.Empty(t, f.savedApprovalDigest(t))

		err = f.cp.RestoreSetAsideChange(f.ctx, fix)
		require.NoError(t, err)
		restored, err := f.cp.GetWorkspace(f.ctx)
		require.NoError(t, err)
		require.NotNil(t, restored.WaitingAgreementDetails)
		assert.Equal(t, []*genhighbay.BuildAgreement{fix}, restored.WaitingAgreementDetails.ApprovalBlockers)
		_, err = f.cp.ApproveMerge(f.ctx, approvalFromMerge(&f.payload))
		requireMergeRefusal(t, err, "conflict", reason)
		_, err = setAside(fix)
		require.NoError(t, err)

		completed, ok := review.State.AsCompleted()
		require.True(t, ok)
		_, err = testApproveMerge(t, f.cp, f.ctx, f.approveAndMerge(completed.Report.ReportDigest))
		require.NoError(t, err)
		landed, err := f.cp.GetWorkspace(f.ctx)
		require.NoError(t, err)
		assert.Contains(t, landed.WaitingAgreements, older, "landing the verified revision keeps unrelated waiting work")
		assert.Equal(t, []*genhighbay.BuildAgreement{fix}, landed.SetAsideAgreements)
	})

	t.Run("approval survives a moved tip and the exact landing reopens", func(t *testing.T) {
		f := newUnapprovedMergeFixture(t)
		require.NoError(t, os.MkdirAll(filepath.Join(f.repo, "docs", "design"), 0o755))
		f.write(t, "docs/design/index.md", "# Design\n\nThis paragraph was authored in the project.\n")
		productionBuildGit(t, f.repo, "add", "docs/design/index.md")
		productionBuildGit(t, f.repo, "commit", "-m", "Record project design")
		f.payload.ExpectedHeadCommit = productionBuildGit(t, f.repo, "rev-parse", "HEAD")
		report := f.writeReport(t, passingReport)

		f.write(t, "maintainer.txt", "An independent edit.\n")
		productionBuildGit(t, f.repo, "add", "maintainer.txt")
		productionBuildGit(t, f.repo, "commit", "-m", "Keep the maintainer edit")
		moved := productionBuildGit(t, f.repo, "rev-parse", "HEAD")
		result, err := testApproveMerge(t, f.cp, f.ctx, f.approveAndMerge(report.Digest))
		requireMergeRefusal(t, err, "branch_changed", moved)
		assert.Nil(t, result)
		assert.Equal(t, report.Digest, f.savedApprovalDigest(t))
		assert.Equal(t, moved, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
		assert.NoFileExists(t, filepath.Join(f.repo, "candidate.txt"))

		f.payload.ExpectedHeadCommit = moved
		result, err = testApplyMerge(t, f.cp, f.ctx, &f.payload)
		require.NoError(t, err)
		assert.Equal(t, f.payload.RunID, result.RunID)
		assert.Equal(t, f.payload.TargetID, result.TargetID)
		require.NotNil(t, result.DesignDocPath)
		assert.Equal(t, "docs/design/index.md", *result.DesignDocPath)
		doc := productionBuildGit(t, f.repo, "show", result.HeadCommit+":docs/design/index.md")
		assert.Contains(t, doc, "This paragraph was authored in the project.")
		assert.Contains(t, doc, "## Review and verification")
		assert.Contains(t, doc, f.payload.CandidateCommit[:7])
		assert.Contains(t, doc, moved[:7])
		assert.FileExists(t, filepath.Join(f.repo, "candidate.txt"))
		assert.FileExists(t, filepath.Join(f.repo, "maintainer.txt"))

		reopened, err := f.cp.ListTargetVerifications(f.ctx, &genhighbay.ListTargetVerificationsPayload{
			TargetID: f.payload.TargetID,
		})
		require.NoError(t, err)
		assert.Equal(t, result, reopened.MergedBranch)
		project, err := f.cp.GetWorkspace(f.ctx)
		require.NoError(t, err)
		require.Len(t, project.Merged, 1)
		assert.Equal(t, f.payload.RunID, project.Merged[0].RunID)
		assert.Equal(t, f.payload.RequestRevision, project.Merged[0].RequestRevision)
		require.NotNil(t, project.Merged[0].Landing)
		assert.Equal(t, result.HeadCommit, project.Merged[0].Landing.HeadCommit)
		build, err := f.cp.GetBuild(f.ctx, &genhighbay.GetBuildPayload{ChangeID: f.payload.ChangeID})
		require.NoError(t, err)
		landed, ok := build.Build.AsMerged()
		require.True(t, ok, "a completed build remains readable after its workers and open record retire")
		assert.Equal(t, project.Merged[0], landed)
		changes, err := f.cp.ListChanges(f.ctx)
		require.NoError(t, err)
		require.Len(t, changes.Changes, 1)
		assert.Equal(t, landed, changes.Changes[0].LastMerge)
		card := mustGetChange(t, f.cp, f.ctx, f.payload.ChangeID)
		assert.Equal(t, landed, card.LastMerge)
		require.NotNil(t, card.LandedApproval)
		assert.Equal(t, report.Digest, card.LandedApproval.ReportDigest)
		status, err := f.cp.ProjectStatus(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "merged", status.Stage)

		_, err = f.cp.ApproveMerge(f.ctx, approvalFromMerge(&f.payload))
		requireMergeRefusal(t, err, "conflict", "build is closed")
		productionBuildGit(t, f.repo, "switch", "--quiet", "-c", "another-branch", moved)
		anotherBranch := f.payload
		anotherBranch.TargetBranch, anotherBranch.ExpectedHeadCommit = "another-branch", moved
		_, err = testApplyMerge(t, f.cp, f.ctx, &anotherBranch)
		requireMergeRefusal(t, err, "not_approved", "no current approval for the open build")
		assert.Equal(t, moved, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
	})
}

// TestMergeEvidencePaths preserves the routes discussed in test evidence
// while removing paths tied to the machine that ran the merge.
func TestMergeEvidencePaths(t *testing.T) {
	t.Parallel()
	paths := mergeEvidencePaths("/Volumes/Work/Refund service", "/Users/alice")
	for _, tc := range []struct {
		name, sentence, want string
	}{
		{"route", "POST /orders/refunds rejects an excess refund.", "POST /orders/refunds rejects an excess refund."},
		{"path parameter", "GET /v1/shipments/{id} returns the shipment.", "GET /v1/shipments/{id} returns the shipment."},
		{"workspace", "Checked /Volumes/Work/Refund service/config.yaml.", "Checked [local path omitted]"},
		{"home", "Read `/Users/alice/.cache/result.json`.", "Read `[local path omitted]`."},
		{"home shorthand", "Read `~/captures/current.json`.", "Read `[local path omitted]`."},
		{"file URL", "Open (file:///test/run.json) for diagnostics.", "Open ([local path omitted]) for diagnostics."},
		{"HTTP URL", "Called https://example.test/v1/orders.", "Called https://example.test/v1/orders."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, paths.ReplaceAllString(tc.sentence, "${1}[local path omitted]"))
		})
	}
}

// TestOpenBuildMergedInGit checks that an observed merge appears in the live
// build and workspace before a recorded landing exists for the card.
func TestOpenBuildMergedInGit(t *testing.T) {
	t.Parallel()
	f := newUnapprovedMergeFixture(t)
	f.writeReport(t, passingReport)
	// firstUseEnded reads whether this project, which Highbay did not
	// initialize, has left first use.
	firstUseEnded := func() bool {
		t.Helper()
		f.cp.mu.RLock()
		defer f.cp.mu.RUnlock()
		ended, err := f.cp.firstUseEnded(f.ctx)
		require.NoError(t, err)
		return ended
	}
	assert.False(t, firstUseEnded(), "a passed build has not landed")
	productionBuildGit(t, f.repo, "merge", "--ff-only", f.payload.CandidateCommit)
	assert.True(t, firstUseEnded(), "the merge Git shows ends first use before Highbay records it")

	_, err := f.cp.SetAsideChange(f.ctx, &genhighbay.SetAsideChangePayload{
		Agreement: &genhighbay.BuildAgreement{
			ChangeID: f.payload.ChangeID, RequestRevision: f.payload.RequestRevision,
		},
		From: genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
	})
	assertRefusalSays(t, err, "conflict", "This request revision has already merged.")

	build, err := f.cp.GetBuild(f.ctx, &genhighbay.GetBuildPayload{ChangeID: f.payload.ChangeID})
	require.NoError(t, err)
	open, ok := build.Build.AsStarted()
	require.True(t, ok)
	observed, ok := open.Taking.AsMerged()
	require.True(t, ok)
	assert.Equal(t, f.payload.RunID, observed.RunID)
	assert.Equal(t, f.payload.TargetID, observed.TargetID)

	project, err := f.cp.GetWorkspace(f.ctx)
	require.NoError(t, err)
	assert.Empty(t, project.SetAsideAgreements)
	require.Len(t, project.Merged, 1)
	assert.Equal(t, f.payload.RequestRevision, project.Merged[0].RequestRevision)
	assert.Equal(t, observed.RunID, project.Merged[0].RunID)
	assert.Nil(t, project.Merged[0].Landing)

	change := mustGetChange(t, f.cp, f.ctx, f.payload.ChangeID)
	assert.Nil(t, change.LastMerge)
	assert.Nil(t, change.LandedApproval)
	list, err := f.cp.ListChanges(f.ctx)
	require.NoError(t, err)
	require.Len(t, list.Changes, 1)
	assert.Nil(t, list.Changes[0].LastMerge)
}

// TestAddingAnUnrelatedAgreementKeepsTheLateDefectVisible confirms that a
// revision with an unrelated change remains optional, then includes and merges
// it. The merged design records the earlier review's still-open defect.
func TestAddingAnUnrelatedAgreementKeepsTheLateDefectVisible(t *testing.T) {
	t.Parallel()
	cfg := verificationConfig(t)
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.Team.Owner = "alice@example.com"
		opts.Verification = cfg
		if opts.BuildCacheDir == "" {
			opts.BuildCacheDir = realTempDir(t)
		}
	})
	const designPath = "docs/design/index.md"
	writeWorkspaceFiles(t, repo, map[string]string{designPath: "# Ping and expiry\n"})
	productionBuildGit(t, repo, "add", "--", designPath)
	productionBuildGit(t, repo, "commit", "-m", "Describe the project design")

	owner := cp.team.Owner
	user, guide, skeptic := asCaller(owner, CallerUser), asCaller(owner, CallerGuide), asCaller(owner, CallerSkeptic)
	first := confirmTwoServiceBuild(t, cp, repo, "chg")
	assignment, err := cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	firstReview, ok := assignment.Work.AsEarlyAgreementOwed()
	require.True(t, ok)
	require.Equal(t, first.ChangeID, firstReview.ChangeID)

	started := startTwoServicePredecessor(t, cp, user, first)
	initialTarget := started.Progress.Target.ID
	savePass := func(content string) verifyrun.Request {
		t.Helper()
		// Simulate passing slice checks. A successor can retain findings
		// even while a slice is still queued for a worker.
		saved := mustOpenBuildFile(t, cp)
		var changed bool
		for i := range saved.Slices {
			slice := &saved.Slices[i]
			if slice.openFindingCount() == 0 {
				continue
			}
			if slice.State == "needs_changes" {
				slice.State = "active"
			}
			slice.FindingCount = 0
			slice.Findings = nil
			slice.LatestCheckFailure = nil
			slice.RepairNoticeKind = ""
			changed = true
		}
		if changed {
			saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
		}
		build := assembleCheckedStudioFixture(t, cp, repo, content)
		report := passingReport(t, build.RequestRevision, build.AssembledCommit, reportSpec{
			SuiteID: "studiobuild_acceptance", SuiteCommit: cfg.Plan.SuiteCommit, Environment: "sim",
			Artifacts: map[string]string{"alpha": strings.Repeat("a", 64), "beta": strings.Repeat("b", 64)},
		})
		return writeTargetVerificationFixture(t, cp, build, report)
	}
	firstPass := savePass("Fixture output before the changed example.")
	require.Equal(t, string(initialTarget), firstPass.StoryContext.TargetID)

	files := studioTwoServiceModule(t)
	const stories = "design/stories/flows.go"
	const basicPing = "\t\tExample(\"basic_ping\""
	require.Contains(t, files[stories], basicPing)
	files[stories] = strings.Replace(files[stories], basicPing, "\t\tExample(\"another_ping\", \"A second ping succeeds\", func() {\n"+
		"\t\t\tInput(\"hello again\")\n\t\t\tExpect(\"Alpha recorded the second item\")\n"+
		"\t\t\tKind(\"deterministic\")\n\t\t})\n"+basicPing, 1)
	writeWorkspaceFiles(t, filepath.Join(repo, draftFolderName), files)
	refresh := mustRefreshStory(t, cp, guide)
	analysis := studioCP1RevisionAnalysis(first.Examples)
	analysis.Summary = "Record a second ping"
	analysis.Examples = append(analysis.Examples, &genhighbay.CP1RevisionAnalysisExample{
		Scenario: "A second ping succeeds", InputSummary: "hello again",
		ExpectedOutcome: "Alpha recorded the second item", VerificationKind: "deterministic",
	})
	revised, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision, Prompt: first.Prompt,
		RevisionNote: analysis.Summary, StoryRefreshOpID: refresh.OpID, Analysis: analysis,
	}))
	require.NoError(t, err)
	proposal := revised.ProposedRevision
	require.NotNil(t, proposal)
	secondReview := fixtureReviewID(t, cp, first.ChangeID, proposal.RequestRevision)
	require.NotEqual(t, firstReview.ReviewID, secondReview)
	second, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: first.ChangeID, RequestRevision: proposal.RequestRevision, Examples: proposal.Examples,
		Answers: map[string]string{}, WaiveSkeptic: true, WaiveReviewID: &secondReview,
	})
	require.NoError(t, err)
	actualSecond := &genhighbay.BuildAgreement{ChangeID: second.ChangeID, RequestRevision: second.RequestRevision}

	const defectTitle = "Beta accepts an expired request"
	outcome, err := cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID: firstReview.ChangeID, ReviewedRevision: firstReview.ProposalRevision, ReviewID: firstReview.ReviewID,
		Findings: []*genhighbay.ReportedSkepticFinding{{
			TargetKey: "beta", Kind: "defect", Title: defectTitle,
			SkepticView: "Beta processes the request without validating its expiry.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)
	secondOwed, ok := outcome.Work.AsEarlyAgreementOwed()
	require.True(t, ok)
	require.Equal(t, secondReview, secondOwed.ReviewID)
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.WaitingAgreementDetails)
	assert.Empty(t, workspace.WaitingAgreementDetails.ApprovalBlockers)
	require.Equal(t, []*genhighbay.BuildAgreement{actualSecond}, workspace.ReadyAgreements)
	before, err := cp.ReviewVerification(user, &genhighbay.ReviewVerificationPayload{RunID: firstPass.RunID})
	require.NoError(t, err)
	require.Equal(t, genhighbay.RunApprovalObservationKindAvailable, before.Review.Approval.Kind())
	require.Len(t, before.Review.IndependentReviews, 1)
	firstEvidence := before.Review.IndependentReviews[0]
	assert.Equal(t, first.RequestRevision, firstEvidence.Agreement.RequestRevision)
	require.NotNil(t, firstEvidence.ReviewAfterAgreement)
	assert.Equal(t, firstReview.ProposalRevision, firstEvidence.ReviewAfterAgreement.ProposalRevision)
	assert.True(t, firstEvidence.ReviewAfterAgreement.Reported)
	require.Len(t, firstEvidence.ReviewAfterAgreement.LateFindings, 1)
	originalFinding := firstEvidence.ReviewAfterAgreement.LateFindings[0]
	assert.Equal(t, defectTitle, originalFinding.Title)
	assert.Empty(t, firstEvidence.FollowupDefects, "the original receipt already shows the finding")

	changed, err := cp.AddToBuild(user, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{actualSecond},
		Base:       genhighbay.NewActiveBuildStateCurrentTarget(&genhighbay.ActiveBuildStateBranchCurrentTarget{TargetID: initialTarget}),
	})
	require.NoError(t, err)
	require.NotEqual(t, initialTarget, changed.Target.ID)
	require.Equal(t, []*genhighbay.BuildAgreement{actualSecond}, changed.Target.Agreements)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		view, err := cp.GetWorkspace(user)
		if !assert.NoError(c, err) || !assert.NotNil(c, view.OpenBuild) {
			return
		}
		assert.Equal(c, changed.Target, view.OpenBuild.TargetProgress.Target)
		assert.Equal(c, genhighbay.BuildSetupStateKindReady, view.OpenBuild.TargetProgress.Setup.Progress.Kind())
	}, time.Minute, 100*time.Millisecond)
	secondPass := savePass("Fixture output after changing only the Alpha example.")
	require.Equal(t, string(changed.Target.ID), secondPass.StoryContext.TargetID)
	require.Equal(t, second.RequestRevision, secondPass.Plan.RequestRevision)

	after, err := cp.ReviewVerification(user, &genhighbay.ReviewVerificationPayload{RunID: secondPass.RunID})
	require.NoError(t, err)
	if blocked, ok := after.Review.Approval.AsBlocked(); ok {
		t.Fatalf("unexpected blocker for the successor's passing run: %s", blocked.Reason)
	}
	require.Equal(t, genhighbay.RunApprovalObservationKindAvailable, after.Review.Approval.Kind())
	require.Len(t, after.Review.IndependentReviews, 1)
	secondEvidence := after.Review.IndependentReviews[0]
	assert.Equal(t, second.ChangeID, secondEvidence.Agreement.ChangeID)
	assert.Equal(t, second.RequestRevision, secondEvidence.Agreement.RequestRevision)
	require.NotNil(t, secondEvidence.ReviewAfterAgreement)
	assert.Equal(t, proposal.RequestRevision, secondEvidence.ReviewAfterAgreement.ProposalRevision)
	assert.False(t, secondEvidence.ReviewAfterAgreement.Reported)
	assert.Empty(t, secondEvidence.ReviewAfterAgreement.LateFindings)
	require.Len(t, secondEvidence.FollowupDefects, 1)
	followup := secondEvidence.FollowupDefects[0]
	assert.Equal(t, originalFinding.ID, followup.ID)
	assert.Equal(t, defectTitle, followup.Title)
	assert.Equal(t, firstReview.ProposalRevision, followup.ReviewedRevision)
	review, err := cp.PrepareMergeReview(user, &genhighbay.PrepareMergeReviewPayload{RunID: secondPass.RunID})
	require.NoError(t, err)
	landed, err := cp.ApproveAndMerge(user, &genhighbay.ApproveAndMergePayload{
		ChangeID: second.ChangeID, RunID: secondPass.RunID, ReviewID: review.ID,
	})
	require.NoError(t, err)
	require.Len(t, landed.MergedAgreements, 1)
	require.Equal(t, second.RequestRevision, landed.MergedAgreements[0].RequestRevision)
	require.NotNil(t, landed.DesignDocPath)
	doc := productionBuildGit(t, repo, "show", landed.HeadCommit+":"+*landed.DesignDocPath)
	assert.Contains(t, doc, "#### Unresolved design defects")
	assert.Contains(t, doc, defectTitle)
	assert.Contains(t, doc, "(Reported on proposal `"+firstReview.ProposalRevision[:8]+"`.)")
}

// TestWaitingFixesBeforeApproval checks that each agreed required fix is
// visible, while approval still points to the first unresolved fix.
func TestWaitingFixesBeforeApproval(t *testing.T) {
	t.Parallel()
	f := newUnapprovedStudioMergeFixture(t)
	earlier := orderedAgreementFixture(t, f.cp, "refund-receipt")
	later := buildAgreement{ChangeID: f.payload.ChangeID, RequestRevision: f.payload.RequestRevision}
	f.build.Targets[0].Agreements = []buildAgreement{earlier, later}
	saveProjectTargetFixture(t, f.cp, projectBuilds{Current: &f.build})
	f.writeReport(t, passingReport)

	proposeFix := func(agreement buildAgreement, summary string) *genhighbay.ProposedRevision {
		t.Helper()
		markRequiredFix(t, f.cp, agreement.reference())
		change := proposeRevision(t, f.cp, agreement.ChangeID, agreement.RequestRevision, summary)
		require.NotNil(t, change.ProposedRevision)
		completeFixtureDefectRechecks(t, f.cp, agreement.ChangeID)
		return change.ProposedRevision
	}
	first := proposeFix(earlier, "Keep the refund receipt")
	second := proposeFix(later, "Keep the account history entry")
	secondAgreed := adoptProposal(t, f.cp, later.ChangeID, second)
	firstRef := &genhighbay.BuildAgreement{ChangeID: earlier.ChangeID, RequestRevision: first.RequestRevision}
	secondRef := &genhighbay.BuildAgreement{ChangeID: later.ChangeID, RequestRevision: secondAgreed.RequestRevision}
	readWaiting := func(refs ...*genhighbay.BuildAgreement) *genhighbay.WorkspaceOverview {
		t.Helper()
		view, err := f.cp.GetWorkspace(f.ctx)
		require.NoError(t, err)
		require.NotNil(t, view.WaitingAgreementDetails)
		assert.Equal(t, refs, view.WaitingAgreementDetails.ApprovalBlockers)
		for _, attention := range view.Waiting {
			if verdict, ok := attention.Request.AsVerdict(); ok && verdict.TargetID == f.payload.TargetID {
				require.NotNil(t, verdict.BlockingDefectProposal)
				assert.Equal(t, firstRef.RequestRevision, verdict.BlockingDefectProposal.RequestRevision)
				return view
			}
		}
		t.Fatal("the passing build has no verdict request")
		return nil
	}

	readWaiting(secondRef)
	firstAgreed := adoptProposal(t, f.cp, earlier.ChangeID, first)
	firstRef.RequestRevision = firstAgreed.RequestRevision
	before := readWaiting(firstRef, secondRef)
	_, err := f.cp.SetAsideChange(f.ctx, &genhighbay.SetAsideChangePayload{
		Agreement: &genhighbay.BuildAgreement{ChangeID: later.ChangeID, RequestRevision: second.RequestRevision},
		From:      genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
	})
	requireMergeRefusal(t, err, "conflict", "The named revision is no longer an agreement")
	_, err = f.cp.SetAsideChange(f.ctx, &genhighbay.SetAsideChangePayload{
		Agreement: secondRef, From: genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
	})
	require.NoError(t, err)
	after := readWaiting(firstRef)
	require.NotNil(t, after.WaitingAgreementDetails)
	assert.Equal(t, []*genhighbay.BuildAgreement{firstRef}, after.WaitingAgreementDetails.ApprovalBlockers)
	assert.NotEqual(t, before.Version, after.Version)
	assert.Equal(t, []*genhighbay.BuildAgreement{secondRef}, after.SetAsideAgreements)
	_, err = f.cp.ApproveMerge(f.ctx, approvalFromMerge(&f.payload))
	requireMergeRefusal(t, err, "conflict", first.Summary)
	assert.Empty(t, f.savedApprovalDigest(t))
}

// TestChangeListNamesTheMergeTarget checks that the list shows the branch an
// open build would merge into, and that a branch switch changes its version
// so the page never offers a stale target.
func TestChangeListNamesTheMergeTarget(t *testing.T) {
	t.Parallel()
	f := newMergeFixture(t, "evaluator", "")
	list, err := f.cp.ListChanges(f.ctx)
	require.NoError(t, err)
	require.NotNil(t, list.TargetBranch)
	assert.Equal(t, f.branch, *list.TargetBranch)

	productionBuildGit(t, f.repo, "switch", "--detach")
	detached, err := f.cp.ListChanges(f.ctx)
	require.NoError(t, err)
	assert.Nil(t, detached.TargetBranch, "a detached HEAD has no merge target")
	assert.NotEqual(t, list.Version, detached.Version)

	productionBuildGit(t, f.repo, "switch", "-c", "other")
	switched, err := f.cp.ListChanges(f.ctx)
	require.NoError(t, err)
	require.NotNil(t, switched.TargetBranch)
	assert.Equal(t, "other", *switched.TargetBranch)
	assert.NotEqual(t, list.Version, switched.Version)
}

// newUnapprovedMergeFixture is a merge fixture whose open build has a
// candidate but no saved approval yet, with tests from the evaluator.
func newUnapprovedMergeFixture(t *testing.T) *mergeFixture {
	t.Helper()
	f := newMergeFixture(t, "evaluator", "")
	record := loadMetadataRecord(t, f.cp, f.payload.ChangeID)
	record.card.Approval = nil
	saveMetadataRecord(t, f.cp, record)
	return f
}

// newUnapprovedStudioMergeFixture selects an assembled, checked candidate
// from the open Studio build without running its service checks.
func newUnapprovedStudioMergeFixture(t *testing.T) *mergeFixture {
	t.Helper()
	f := newUnapprovedMergeFixture(t)
	f.build.Answers = nonNilSlice(f.build.Answers)
	f.build.Examples = nonNilSlice(f.build.Examples)
	f.build.PreservedBehaviors = nonNilSlice(f.build.PreservedBehaviors)
	f.build.BaseCommits = map[int]string{0: f.build.Base}
	f.build.AssembledCommit = f.payload.CandidateCommit
	f.build.WorkerSlots = []savedBuilderWorkerSlot{{Slot: 1, Handle: "builder-1"}}
	now := time.Now().UTC()
	f.build.Slices = []sliceAssignment{{
		ServiceKey: "orders", State: "checked", WorkerSlot: 1, WorkerHandle: "builder-1",
		SliceCommit: f.payload.CandidateCommit, TreeDigest: strings.Repeat("a", 40),
		ProofDigest: strings.Repeat("b", 64), LastCheckAt: &now, Read: true,
	}}
	saveProjectTargetFixture(t, f.cp, projectBuilds{Current: &f.build})
	return f
}

// waitingFixMergeFixture restores an older agreement in front of a required
// fix after the earlier revision passed its checks in the current build.
func waitingFixMergeFixture(
	t *testing.T,
) (fixture *mergeFixture, included, older, fix *genhighbay.BuildAgreement) {
	t.Helper()
	f := newUnapprovedStudioMergeFixture(t)
	f.writeReport(t, passingReport)
	included = &genhighbay.BuildAgreement{ChangeID: f.payload.ChangeID, RequestRevision: f.payload.RequestRevision}
	const olderID, olderTitle = "older-refund-notice", "Send a receipt after each refund"
	saveProposedCardFixture(t, f.cp, f.cp.team.Owner, olderID, olderTitle, refundAnalysis(olderTitle))
	proposal := attachBuildSnapshot(t, f.cp, olderID)
	agreed, err := f.cp.ConfirmIntent(f.ctx, &genhighbay.ConfirmIntentPayload{
		ChangeID: olderID, RequestRevision: proposal.RequestRevision,
		Answers: map[string]string{}, Examples: proposal.Examples,
	})
	require.NoError(t, err)
	older = &genhighbay.BuildAgreement{ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision}
	markRequiredFix(t, f.cp, included)
	_, err = f.cp.SetAsideChange(f.ctx, &genhighbay.SetAsideChangePayload{
		Agreement: older, From: genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
	})
	require.NoError(t, err)
	proposed := proposeRevision(t, f.cp, included.ChangeID, included.RequestRevision, "Keep every accepted refund in account history")
	require.NotNil(t, proposed.ProposedRevision)
	completeFixtureDefectRechecks(t, f.cp, included.ChangeID)
	fixed := adoptProposal(t, f.cp, included.ChangeID, proposed.ProposedRevision)
	fix = &genhighbay.BuildAgreement{ChangeID: fixed.ChangeID, RequestRevision: fixed.RequestRevision}

	// The legacy fixture has zero draft sequences. Record the earlier drafting
	// order so restoring the older agreement puts it back ahead of the fix.
	fixRecord := loadMetadataRecord(t, f.cp, fix.ChangeID)
	fixRecord.draftSeq = loadMetadataRecord(t, f.cp, older.ChangeID).agreementOrder() + 1
	saveMetadataRecord(t, f.cp, fixRecord)
	err = f.cp.RestoreSetAsideChange(f.ctx, older)
	require.NoError(t, err)
	return f, included, older, fix
}

// markRequiredFix saves a confirmed defect on an agreement the person made
// without waiting for the Skeptic, as that review's late report does. Agreeing
// to a later revision must keep the defect with the agreement it was found in.
func markRequiredFix(t *testing.T, cp *ControlPlane, agreement *genhighbay.BuildAgreement) {
	t.Helper()
	record := loadMetadataRecord(t, cp, agreement.ChangeID)
	pass := newSkepticPass(record.draftSeq)
	record.setProposalReview(skepticStatusWaivedWhileRunning, pass)
	record.earlyAgreementReview = savedEarlyAgreementReview{
		ReviewID:         pass.ReviewID,
		ProposalRevision: agreement.RequestRevision,
		AgreedRevision:   agreement.RequestRevision,
		DraftSeq:         pass.DraftSeq,
		ReportDigest:     strings.Repeat("a", 64),
		Findings: []*genhighbay.SkepticFinding{{
			ID: "refund-confirmation", TargetKey: "refund", Kind: "defect",
			Title: "Refund confirmation can be lost", ReviewedRevision: agreement.RequestRevision,
			SkepticView: "The account history can lose an accepted refund.", Rechecks: []*genhighbay.SkepticRecheck{},
		}},
	}
	saveMetadataRecord(t, cp, record)
}

// completeFixtureDefectRechecks saves the reviewed proposal that placement
// fixtures need to model a waiting repair. Studio review tests exercise report
// admission through the real Skeptic assignment.
func completeFixtureDefectRechecks(
	t *testing.T, cp *ControlPlane, changeID string, failed ...string,
) {
	t.Helper()
	record := loadMetadataRecord(t, cp, changeID)
	proposal := record.proposed
	require.NotNil(t, proposal)
	pass := newSkepticPass(proposal.draftSeq)
	report := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: changeID, ReviewedRevision: proposal.card.RequestRevision, ReviewID: genhighbay.ReviewID(pass.ReviewID),
		Findings: []*genhighbay.ReportedSkepticFinding{},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
	for _, finding := range proposal.skepticFindings {
		if finding.Kind != "defect" {
			continue
		}
		require.Empty(t, finding.Rechecks)
		outcome := genhighbay.SkepticRecheckOutcome("passed")
		observation := "The revised design records each accepted refund."
		if slices.Contains(failed, finding.ID) {
			outcome, observation = "failed", "The same error remains in the proposed design."
		}
		report.Rechecks = append(report.Rechecks, &genhighbay.ReportedSkepticRecheck{
			FindingID: finding.ID, Outcome: outcome, Observation: observation,
		})
		finding.Rechecks = []*genhighbay.SkepticRecheck{{
			ReviewedRevision: report.ReviewedRevision, ReviewID: new(report.ReviewID),
			Outcome: outcome, Observation: observation,
		}}
	}
	require.NotEmpty(t, report.Rechecks)
	digest, err := skepticReviewDigest(report)
	require.NoError(t, err)
	pass.ReportDigest = digest
	record.setProposalReview(skepticStatusReviewed, pass)
	saveMetadataRecord(t, cp, record)
}

// writeReport stores a report for the fixture's candidate and revision where
// the verifier keeps reports, and returns it.
func (f *mergeFixture) writeReport(
	t *testing.T, assemble func(*testing.T, string, string, reportSpec) verify.Report,
) verify.Report {
	t.Helper()
	report := assemble(t, f.payload.RequestRevision, f.payload.CandidateCommit, reportSpec{
		SuiteID: "orders_acceptance", SuiteCommit: f.suite, Environment: "sim", Artifacts: map[string]string{"orders": "d1"},
	})
	require.NoError(t, os.MkdirAll(f.reportDir, 0o700))
	run := writeTargetVerificationFixture(t, f.cp, f.build, report)
	f.payload.TargetID = genhighbay.BuildTargetID(run.StoryContext.TargetID)
	f.payload.RunID = run.RunID
	f.payload.ReportDigest = report.Digest
	return report
}

// approveAndMerge names the fixture's result, the report and the branch the
// page showed.
func (f *mergeFixture) approveAndMerge(digest string) *mergeSelection {
	return &mergeSelection{
		ChangeID: f.payload.ChangeID, RequestRevision: f.payload.RequestRevision,
		CandidateCommit: f.payload.CandidateCommit, ReportDigest: digest, TargetBranch: f.branch,
		TargetID: f.payload.TargetID, RunID: f.payload.RunID, ExpectedHeadCommit: f.payload.ExpectedHeadCommit,
	}
}

// savedApprovalDigest reads the report digest of the card's saved approval,
// or "" when none is saved.
func (f *mergeFixture) savedApprovalDigest(t *testing.T) string {
	t.Helper()
	record := loadMetadataRecord(t, f.cp, f.payload.ChangeID)
	if record.card.Approval == nil {
		return ""
	}
	return record.card.Approval.ReportDigest
}
