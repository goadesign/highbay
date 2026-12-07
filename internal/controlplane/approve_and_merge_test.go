// This file tests the user's one final action: approve a passed result and
// merge it into the branch the page showed.
package controlplane

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verify"
)

// TestApproveAndMerge covers the three outcomes the page distinguishes: both
// steps done, an approval refusal that saves nothing, and a merge refusal that
// leaves the saved approval for the page to retry with merge_change.
func TestApproveAndMerge(t *testing.T) {
	t.Parallel()
	t.Run("approves the passed result, then merges it", func(t *testing.T) {
		f := newUnapprovedMergeFixture(t)
		report := f.writeReport(t, passingReport)

		result, err := f.cp.ApproveAndMerge(f.ctx, f.approveAndMerge(report.Digest))
		require.NoError(t, err)
		assert.Equal(t, f.branch, result.Branch)
		assert.Equal(t, productionBuildGit(t, f.repo, "rev-parse", "HEAD"), result.HeadCommit)
		assert.FileExists(t, filepath.Join(f.repo, "candidate.txt"))
		assert.Equal(t, report.Digest, f.savedApprovalDigest(t), "the approval of this exact report is saved")
		assert.Equal(t, []BuildIdentity{f.identity()}, f.team.stopped)
	})

	t.Run("an approval refusal saves and merges nothing", func(t *testing.T) {
		f := newUnapprovedMergeFixture(t)
		report := f.writeReport(t, failingReport)

		result, err := f.cp.ApproveAndMerge(f.ctx, f.approveAndMerge(report.Digest))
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

		result, err := f.cp.ApproveAndMerge(f.ctx, f.approveAndMerge(report.Digest))
		requireMergeRefusal(t, err, "branch_changed", `The project is on branch "other"`)
		assert.Nil(t, result)
		assert.Equal(t, report.Digest, f.savedApprovalDigest(t), "the approval survives the blocked merge")
		assert.Equal(t, f.build.Base, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
		assert.Empty(t, f.team.stopped)

		productionBuildGit(t, f.repo, "switch", f.branch)
		f.payload.ReportDigest = report.Digest
		retried, err := f.cp.MergeChange(f.ctx, &f.payload)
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

		_, err = f.cp.ApproveMerge(f.ctx, approvalFromMerge(&earlier))
		require.NoError(t, err)
		result, err := f.cp.MergeChange(f.ctx, &earlier)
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
		f.build.TargetSetup = buildTargetSetup{State: "preparing"}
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
		card.Summary = "Fix the refund confirmation"
		card.ConfirmedBy = nil
		card.Approval = nil
		revision, err := computeCanonicalRevision(&card, record.owner, draft.designCommit)
		require.NoError(t, err)
		card.RequestRevision, draft.card = revision, &card
		record.proposed = &draft
		record.skepticFindings = []*genhighbay.SkepticFinding{{
			ID: "refund-confirmation", TargetKey: "refund", Kind: "defect", Title: "Refund confirmation can be lost",
			SkepticView:      "The owner cannot see an accepted refund after reconnecting.",
			ReviewedRevision: f.payload.RequestRevision, Rechecks: []*genhighbay.SkepticRecheck{},
		}}
		saveMetadataRecord(t, f.cp, record)

		_, err = f.cp.DeferProposal(f.ctx, &genhighbay.ChangeRevision{
			ChangeID: f.payload.ChangeID, RequestRevision: revision,
		})
		require.NoError(t, err)
		_, err = f.cp.ApproveMerge(f.ctx, approvalFromMerge(&f.payload))
		requireMergeRefusal(t, err, "conflict", "waiting fix for a confirmed defect")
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
		result, err := f.cp.ApproveAndMerge(f.ctx, f.approveAndMerge(report.Digest))
		requireMergeRefusal(t, err, "branch_changed", moved)
		assert.Nil(t, result)
		assert.Equal(t, report.Digest, f.savedApprovalDigest(t))
		assert.Equal(t, moved, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
		assert.NoFileExists(t, filepath.Join(f.repo, "candidate.txt"))

		f.payload.ExpectedHeadCommit = moved
		result, err = f.cp.MergeChange(f.ctx, &f.payload)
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
		require.NotNil(t, project.Merged[0].Landing)
		assert.Equal(t, result.HeadCommit, project.Merged[0].Landing.HeadCommit)
	})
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
	f.payload.TargetID = genhighbay.BuildTargetID(run.StoryContext.AttemptID)
	f.payload.RunID = run.RunID
	f.payload.ReportDigest = report.Digest
	return report
}

// approveAndMerge names the fixture's result, the report and the branch the
// page showed.
func (f *mergeFixture) approveAndMerge(digest string) *genhighbay.ApproveAndMergePayload {
	return &genhighbay.ApproveAndMergePayload{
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
