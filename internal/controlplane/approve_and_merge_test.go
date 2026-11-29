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
	writeReportFile(t, f.reportDir, report)
	return report
}

// approveAndMerge names the fixture's result, the report and the branch the
// page showed.
func (f *mergeFixture) approveAndMerge(digest string) *genhighbay.ApproveAndMergePayload {
	return &genhighbay.ApproveAndMergePayload{
		ChangeID: f.payload.ChangeID, RequestRevision: f.payload.RequestRevision,
		CandidateCommit: f.payload.CandidateCommit, ReportDigest: digest, TargetBranch: f.branch,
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
