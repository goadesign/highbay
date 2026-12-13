// This file binds approval to the saved target and run the project owner chose.
package controlplane

import (
	"errors"
	"fmt"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// approvalTarget selects the exact published target of a passing run. An
// earlier target is eligible only if all of its agreements still form a
// prefix of the newest accepted target. The caller holds c.mu.
func (c *ControlPlane) approvalTarget(
	owner string, state projectBuilds, run verifyrun.Run,
) (publishedBuildTarget, error) {
	build := state.Current
	req := run.Request
	if req.StoryContext.State != verifyrun.StoryRecorded {
		return publishedBuildTarget{}, genhighbay.MakeUnprocessable(errors.New("This run has no saved target evidence. Verify the current target before approving."))
	}
	if build == nil || build.Number != req.StoryContext.BuildNumber ||
		!build.StartedAt.Equal(req.StoryContext.BuildStartedAt) || req.AcceptedAt.Before(build.StartedAt) {
		return publishedBuildTarget{}, genhighbay.MakeConflict(errors.New("This run's build is closed. Its evidence remains available."))
	}
	active, err := c.activeBuildFound(*build, true)
	if err != nil {
		return publishedBuildTarget{}, err
	}
	if !active || !c.usableBuild(*build) {
		return publishedBuildTarget{}, genhighbay.MakeConflict(errors.New("This run's build no longer accepts approval."))
	}
	at := slices.IndexFunc(build.Targets, func(target publishedBuildTarget) bool {
		return target.ID == req.StoryContext.TargetID
	})
	if at < 0 {
		return publishedBuildTarget{}, genhighbay.MakeConflict(errors.New("The run has no published build target. Review the current build."))
	}
	target := build.Targets[at]
	last := target.Agreements[len(target.Agreements)-1]
	if req.ChangeID != last.ChangeID || req.Plan.RequestRevision != last.RequestRevision {
		return publishedBuildTarget{}, genhighbay.MakeUnprocessable(errors.New("The run does not identify the agreement that supplied the target's design."))
	}
	newest := build.newestAcceptedTarget()
	if len(target.Agreements) > len(newest.Agreements) ||
		!slices.Equal(target.Agreements, newest.Agreements[:len(target.Agreements)]) {
		return publishedBuildTarget{}, genhighbay.MakeConflict(errors.New("The target's agreements were replaced or set aside. Review the current build."))
	}
	if !slices.EqualFunc(target.Agreements, req.StoryContext.Agreements, func(a buildAgreement, b verifyrun.AgreementEvidence) bool {
		return a.ChangeID == b.ChangeID && a.RequestRevision == b.RequestRevision
	}) {
		return publishedBuildTarget{}, genhighbay.MakeUnprocessable(errors.New("The run did not verify the exact agreements of this target."))
	}
	if run.State.Kind != verifyrun.StateCompleted || !run.State.Report.Passed {
		return publishedBuildTarget{}, genhighbay.MakeUnprocessable(errors.New("The selected verification run did not pass."))
	}
	latest, found, err := verifyrun.LatestTargetRequest(c.runsDir, owner, target.ID)
	if err != nil {
		// A damaged newer run for this target may have superseded the
		// selected passed run, so approval refuses rather than falling
		// back to the older readable run.
		return publishedBuildTarget{}, &studioRunReadError{err: err, message: fmt.Sprintf(
			"Change %q cannot be approved yet because a newer saved verification run could not be read. Run verification again for this change (Check again in its Evidence & runs view, or verify_change), then review the new run before approving.",
			last.ChangeID,
		)}
	}
	if !found || latest.RunID != req.RunID {
		return publishedBuildTarget{}, genhighbay.MakeConflict(errors.New("A newer verification was accepted for this target. Review that run before approving."))
	}
	if target.ID == newest.ID && (build.TargetSetup.State != "ready" ||
		(build.StudioBuild && (build.AssembledCommit != req.Plan.CandidateCommit || req.StoryContext.BaseGeneration == nil ||
			*req.StoryContext.BaseGeneration != build.BaseGeneration ||
			(!build.TestWriterOnly && !allSlicesCheckedAt(*build))))) {
		return publishedBuildTarget{}, genhighbay.MakeConflict(errors.New("This run did not check the current assembled candidate. Verify the current candidate before approving."))
	}
	if err := c.checkApprovalTestBinding(*build, target, target.ID == newest.ID, req.Plan); err != nil {
		return publishedBuildTarget{}, err
	}
	_, blocking, err := c.targetWaitingProposals(state, target.buildTarget)
	if err != nil {
		return publishedBuildTarget{}, err
	}
	if blocking != nil {
		return publishedBuildTarget{}, genhighbay.MakeConflict(fmt.Errorf(
			"%q has a waiting fix for a confirmed defect in this result. Adopt the fix or set it aside before approving.",
			blocking.Summary,
		))
	}
	return target, nil
}

// checkApprovalTestBinding compares the run with the evaluator settings or
// the written tests accepted for its target. An eligible earlier target keeps
// the written-test commit recorded before that target changed.
func (c *ControlPlane) checkApprovalTestBinding(build buildFile, target publishedBuildTarget, current bool, plan verify.Plan) error {
	switch verifier := c.verifier.(type) {
	case storedVerification:
		selected := verifier.cfg.Plan
		if plan.SuiteCommit != selected.SuiteCommit {
			return refuseStaleApprovalSuite(
				build.StudioBuild, verify.TestsEvaluator, plan.SuiteCommit, selected.SuiteCommit, plan.RequestRevision,
			)
		}
		if plan.Tests != verify.TestsEvaluator || plan.SuiteRepo != selected.SuiteRepo ||
			plan.SuiteModule != selected.SuiteModule || plan.SuiteCommand != selected.SuiteCommand {
			return genhighbay.MakeUnprocessable(errors.New("The saved verification used a different evaluator. Verify again with the configured tests."))
		}
	case writtenTestVerification:
		if plan.Tests != verify.TestsWritten {
			return genhighbay.MakeUnprocessable(errors.New("The saved verification did not run the written tests. Verify again with the tests accepted for this target."))
		}
		if target.UsesExistingSuite {
			if plan.SuiteCommit != target.BaseCommit || plan.BaseCommit != target.BaseCommit {
				return genhighbay.MakeUnprocessable(errors.New("The saved verification ran a different suite. Verify again with the committed tests for this target."))
			}
			return nil
		}
		if current {
			if build.TestWriter.State != testsAccepted {
				return refuseApprovalTestsNotAccepted(build.TestWriter)
			}
			if plan.SuiteCommit != build.TestWriter.Commit {
				return refuseStaleApprovalSuite(
					build.StudioBuild, verify.TestsWritten, plan.SuiteCommit, build.TestWriter.Commit, plan.RequestRevision,
				)
			}
			if build.StudioBuild && plan.BaseCommit != build.testsBaseCommit() {
				return genhighbay.MakeUnprocessable(errors.New("The tests were accepted for another generated base. Verify the current target again."))
			}
		}
	default:
		return genhighbay.MakeNotImplemented(errVerificationUnavailable)
	}
	return nil
}

// refuseStaleApprovalSuite names the current tests and how verification starts
// when the run selected for approval or its report names an older suite.
func refuseStaleApprovalSuite(
	studio bool, source verify.TestsSource, reportCommit, currentCommit, revision string,
) error {
	var current string
	if source == verify.TestsEvaluator {
		current = fmt.Sprintf("This project's configured suite is at %s.", currentCommit)
	} else {
		current = fmt.Sprintf("The tests accepted for revision %s are at %s.", revision, currentCommit)
	}
	step := "Ask the Builder to verify again. Approve that run once it passes."
	if studio {
		step = "Highbay starts verification when the current build is ready. Approve that run once it passes."
	}
	return genhighbay.MakeUnprocessable(fmt.Errorf(
		"The verification used tests at %s. %s %s", reportCommit, current, step,
	))
}

// targetWaitingProposals reads exact waiting replacements beside the accepted
// agreements. Deferring a proposal does not defer a defect on the target.
func (c *ControlPlane) targetWaitingProposals(
	state projectBuilds, target buildTarget,
) (enhancement, blocking *genhighbay.WorkspaceProposal, err error) {
	for _, agreement := range target.Agreements {
		record, ok, err := c.cards.load(agreement.ChangeID)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			return nil, nil, fmt.Errorf("read agreement %q for target %q: change is missing", agreement.ChangeID, target.ID)
		}
		revision, ok, err := record.revisionAt(agreement.RequestRevision)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			return nil, nil, fmt.Errorf("read agreement %q for target %q: revision is missing", agreement.ChangeID, target.ID)
		}
		waiting := record.latest().card
		if waiting.RequestRevision == agreement.RequestRevision ||
			slices.Contains(state.SetAside, buildAgreement{
				ChangeID: agreement.ChangeID, RequestRevision: waiting.RequestRevision,
			}) {
			continue
		}
		proposal := &genhighbay.WorkspaceProposal{
			ChangeID: agreement.ChangeID, RequestRevision: waiting.RequestRevision, Summary: waiting.Summary,
		}
		findings := revision.skepticFindings
		if record.agreedRevision() == agreement.RequestRevision {
			findings = slices.Concat(findings, record.earlyAgreementReview.Findings)
		}
		if slices.ContainsFunc(findings, func(finding *genhighbay.SkepticFinding) bool {
			return !finding.StaleTarget && openDefect(finding)
		}) {
			if blocking == nil {
				blocking = proposal
			}
		} else if enhancement == nil {
			enhancement = proposal
		}
	}
	return enhancement, blocking, nil
}
