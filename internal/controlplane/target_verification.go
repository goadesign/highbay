// This file starts and reads verification of the project owner's build targets.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// agreementWorkflowInput is the exact confirmed revision and workflow read
// before a build uses an agreement. Only verification compares its flows.
type agreementWorkflowInput struct {
	// agreement identifies the exact Change Card revision being checked.
	agreement buildAgreement
	// revision includes the saved metadata for that agreement.
	revision storedRevision
	// previous is the first baseline or the preceding agreement's workflow.
	previous *evaluationWorkflow
	// workflow supplies the current agreement's saved flow evidence.
	workflow *evaluationWorkflow
}

// VerifyBuildTarget starts a new check of the target's assembled candidate.
// The owner names the target, and Highbay selects and records its exact inputs.
func (c *ControlPlane) VerifyBuildTarget(
	ctx context.Context, p *genhighbay.VerifyBuildTargetPayload,
) (*genhighbay.VerificationRun, error) {
	principal, authenticated := PrincipalFromContext(ctx)
	if !authenticated || principal.Kind != CallerUser || principal.ID != c.team.Owner {
		return nil, genhighbay.MakeForbidden(errors.New("only the project owner may verify a build target"))
	}
	if c.runsDir == "" {
		return nil, genhighbay.MakeNotImplemented(errVerificationUnavailable)
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.verify_build_target",
		trace.WithAttributes(attribute.String("highbay.target_id", string(p.TargetID))))
	defer span.End()
	workspace := c.currentWorkspaceDir()
	c.mu.RLock()
	saved, err := c.buildTargetForVerification(ctx, workspace, string(p.TargetID))
	c.mu.RUnlock()
	if err != nil {
		return nil, targetVerificationRefusal(span, err)
	}
	if saved.AssembledCommit == "" || (!saved.TestWriterOnly && !allSlicesCheckedAt(saved)) {
		return nil, genhighbay.MakeConflict(errors.New("Finish checking the build's services before starting verification."))
	}
	run, err := c.acceptVerificationRun(ctx, principal, saved, saved.AssembledCommit, span)
	if err != nil {
		if errors.Is(err, errStartupReviewNeeded) {
			return nil, genhighbay.MakeConflict(err)
		}
		return nil, targetVerificationRefusal(span, err)
	}
	return run, nil
}

// ListTargetVerifications lists the runs of the exact numbered build
// containing the requested target, even when a later target replaced it.
func (c *ControlPlane) ListTargetVerifications(
	ctx context.Context, p *genhighbay.ListTargetVerificationsPayload,
) (*genhighbay.BuildVerificationList, error) {
	principal, authenticated := PrincipalFromContext(ctx)
	if !authenticated || principal.Kind != CallerUser || principal.ID != c.team.Owner {
		return nil, genhighbay.MakeForbidden(errors.New("only the project owner may read a target's verification history"))
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.list_target_verifications",
		trace.WithAttributes(attribute.String("highbay.target_id", string(p.TargetID))))
	defer span.End()
	c.mu.RLock()
	builds, err := c.cards.loadProjectBuilds()
	c.mu.RUnlock()
	if err != nil {
		return nil, targetVerificationRefusal(span, err)
	}
	buildNumber, startedAt, current := targetVerificationBuild(builds, string(p.TargetID))
	if buildNumber == 0 {
		return nil, genhighbay.MakeNotFound(fmt.Errorf("unknown target %q", p.TargetID))
	}
	list := &genhighbay.BuildVerificationList{Runs: []*genhighbay.VerificationRun{}, UnreadableRuns: []*genhighbay.UnreadableRun{}}
	if current != nil {
		id := genhighbay.BuildTargetID(current.newestAcceptedTarget().ID)
		list.CurrentTargetID = &id
	}
	if c.runsDir == "" {
		return list, nil
	}
	runs, damaged, err := verifyrun.ListBuild(c.runsDir, principal.ID, buildNumber, startedAt)
	if err != nil {
		return nil, targetVerificationRefusal(span, err)
	}
	for _, d := range damaged {
		row := &genhighbay.UnreadableRun{RunID: d.RunID}
		if !d.AcceptedAt.IsZero() {
			acceptedAt := d.AcceptedAt.UTC().Format(time.RFC3339Nano)
			row.AcceptedAt = &acceptedAt
		}
		list.UnreadableRuns = append(list.UnreadableRuns, row)
		// The readable runs are listed; each damaged record stays off the
		// list, named in unreadable_runs, and recorded on this span.
		span.RecordError(d.Err)
	}
	if len(damaged) > 0 {
		span.SetStatus(codes.Error, "read verification runs")
	}
	// Read the same target evidence that approval uses. A damaged request
	// may name its target even when its build number cannot be recovered.
	_, _, err = verifyrun.LatestTargetRequest(c.runsDir, principal.ID, string(p.TargetID))
	switch {
	case errors.Is(err, verifyrun.ErrTargetLatestDamaged):
		list.UnreadableHoldsApproval = true
		span.RecordError(err)
		span.SetStatus(codes.Error, "read verification runs")
	case err != nil:
		return nil, targetVerificationRefusal(span, err)
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	var currentRecord storedChangeCard
	if current != nil {
		currentRecord, err = c.ownedCard(principal, current.ChangeID)
		if err != nil {
			return nil, targetVerificationRefusal(span, err)
		}
	}
	for _, run := range runs {
		inputsCurrent := current != nil && run.Request.ChangeID == current.ChangeID &&
			c.verificationInputsCurrent(currentRecord, *current, true, run.Request)
		list.Runs = append(list.Runs, statusResult(run.Request, run.State, inputsCurrent, nil))
		if current != nil && list.MergeablePreviousTarget == nil &&
			run.Request.StoryContext.TargetID != string(*list.CurrentTargetID) &&
			run.State.Kind == verifyrun.StateCompleted && run.State.Report.Passed {
			target, err := c.approvalTarget(principal.ID, builds, run)
			switch {
			case err == nil:
				list.MergeablePreviousTarget = &genhighbay.VerifiedBuildTarget{
					Target: buildTargetResult(&target.buildTarget), RunID: run.Request.RunID,
					CandidateCommit: run.Request.Plan.CandidateCommit, ReportDigest: run.State.Report.Digest,
				}
			case errors.Is(err, verifyrun.ErrTargetLatestDamaged):
				// A newer damaged run on an earlier target keeps that earlier
				// target unmergeable without hiding the current target's
				// history or an undamaged earlier prefix target.
				cause := err
				var runRead *studioRunReadError
				if errors.As(err, &runRead) {
					cause = runRead.err
				}
				span.RecordError(cause)
				span.SetStatus(codes.Error, "read verification runs")
			case !expectedRequestRefusal(err):
				return nil, targetVerificationRefusal(span, err)
			}
		}
	}
	for _, build := range builds.Finished {
		if build.Number != buildNumber || build.Merge == nil ||
			build.Merge.TargetID != string(p.TargetID) || build.Merge.Landing == nil {
			continue
		}
		for _, run := range runs {
			if run.Request.RunID == build.Merge.RunID {
				list.MergedBranch = mergedBranchResult(*build.Merge, run)
				return list, nil
			}
		}
		return nil, targetVerificationRefusal(span, errors.New("the run recorded by the merged build is missing"))
	}
	return list, nil
}

// buildTargetForVerification permits checking the same saved candidate when
// its latest evidence cannot be read. It still refuses a replaced target or
// one known to be closed. The caller holds the card lock.
func (c *ControlPlane) buildTargetForVerification(ctx context.Context, workspace, targetID string) (buildFile, error) {
	saved, _, err := c.buildAtTarget(ctx, workspace, targetID)
	if errors.Is(err, errBuildRunsUnreadable) {
		return saved, nil
	}
	return saved, err
}

// targetVerificationBuild finds the numbered build that accepted this target.
// Accepted setup transitions belong to their numbered build before publication.
func targetVerificationBuild(builds projectBuilds, targetID string) (int, time.Time, *buildFile) {
	if current := builds.Current; current != nil {
		match := func(target buildTarget) bool { return target.ID == targetID }
		for _, target := range current.Targets {
			if match(target.buildTarget) {
				return current.Number, current.StartedAt, current
			}
		}
		if base := current.PendingBaseGen; base != nil && base.Target != nil && match(*base.Target) {
			return current.Number, current.StartedAt, current
		}
		for _, target := range current.PendingTargets {
			if match(target.buildTarget) {
				return current.Number, current.StartedAt, current
			}
		}
	}
	for _, build := range builds.Finished {
		for _, target := range build.Targets {
			if target.ID == targetID {
				return build.Number, build.StartedAt, nil
			}
		}
	}
	return 0, time.Time{}, nil
}

// acceptedVerificationStory copies the exact agreed assertions, checked
// services, and changed flows from the target that the run actually uses.
// The card lock protects the agreement reads through request publication.
func (c *ControlPlane) acceptedVerificationStory(
	build buildFile, target *buildTarget, coverage *verifyrun.TestCoverageSnapshot,
) (verifyrun.StoryContext, error) {
	agreements, err := c.acceptedAgreementEvidence(target.Agreements)
	if err != nil {
		return verifyrun.StoryContext{}, err
	}
	story := verifyrun.StoryContext{
		State: verifyrun.StoryRecorded, BuildNumber: build.Number, BuildStartedAt: build.StartedAt,
		TargetID: target.ID, BaseGeneration: &build.BaseGeneration, Stories: build.Stories,
		TestCoverage: coverage, Agreements: agreements,
		CheckedServices: build.checkedServiceKeys(),
	}
	return story, nil
}

// checkedServiceKeys identifies the services whose slice checks cover the
// current generation of the candidate accepted for verification.
func (build buildFile) checkedServiceKeys() []string {
	var services []string
	for _, slice := range build.Slices {
		if slice.State == "checked" && slice.BaseGeneration == build.BaseGeneration {
			services = append(services, slice.ServiceKey)
		}
	}
	return services
}

// acceptedAgreementEvidence compares the first agreement to the project
// baseline and each later agreement to the preceding revision.
// The caller holds the card lock.
func (c *ControlPlane) acceptedAgreementEvidence(agreements []buildAgreement) ([]verifyrun.AgreementEvidence, error) {
	evidence := make([]verifyrun.AgreementEvidence, 0, len(agreements))
	for input, err := range c.agreementWorkflows(agreements, c.agreementMetadata) {
		if err != nil {
			return nil, err
		}
		evidence = append(evidence, verifyrun.AgreementEvidence{
			ChangeID: input.agreement.ChangeID, RequestRevision: input.agreement.RequestRevision,
			Summary: input.revision.card.Summary, FlowKeys: changedFinishedFlowKeys(input.previous, input.workflow),
		})
	}
	return evidence, nil
}

// agreementWorkflows opens the first baseline and each exact confirmed
// workflow. Callers resolve revisions from a card snapshot or under the card lock.
func (c *ControlPlane) agreementWorkflows(
	agreements []buildAgreement, read func(buildAgreement) (storedChangeCard, storedRevision, error),
) iter.Seq2[agreementWorkflowInput, error] {
	return func(yield func(agreementWorkflowInput, error) bool) {
		var previous *evaluationWorkflow
		for index, agreement := range agreements {
			record, revision, err := read(agreement)
			if err != nil {
				yield(agreementWorkflowInput{}, err)
				return
			}
			if index == 0 {
				previous, err = c.cards.agreementWorkflow(revision.baselineEval, revision.baselineEvaluation)
				if err != nil {
					yield(agreementWorkflowInput{}, err)
					return
				}
			}
			workflow, err := record.revisionWorkflow(revision)
			if err != nil {
				yield(agreementWorkflowInput{}, err)
				return
			}
			input := agreementWorkflowInput{
				agreement: agreement, revision: revision, previous: previous, workflow: workflow,
			}
			if !yield(input, nil) {
				return
			}
			previous = workflow
		}
	}
}

// agreementsChangeFinishedFlows derives whether a target needs tests for a
// new or changed flow from the same evidence verification records.
// The caller holds the card lock to read the admitted revisions together.
func (c *ControlPlane) agreementsChangeFinishedFlows(agreements []buildAgreement) (bool, error) {
	evidence, err := c.acceptedAgreementEvidence(agreements)
	if err != nil {
		return false, err
	}
	for _, agreement := range evidence {
		if len(agreement.FlowKeys) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// changedFinishedFlowKeys uses the agreement checks' structural and example
// comparisons. Removed flows follow added and edited flows in former design order.
func changedFinishedFlowKeys(before, after *evaluationWorkflow) []string {
	keys := []string{}
	if after == nil {
		return keys
	}
	previous := map[string]*genhighbay.StudioFlow{}
	if before != nil {
		for _, flow := range before.Flows {
			if flow != nil && flow.Complete {
				previous[flow.Key] = flow
			}
		}
	}
	for _, flow := range after.Flows {
		if flow == nil || !flow.Complete {
			continue
		}
		old := previous[flow.Key]
		if !sameFinishedFlowStructure(old, flow) || !sameFlowExamples(old.Examples, flow.Examples) {
			keys = append(keys, flow.Key)
		}
		delete(previous, flow.Key)
	}
	if before != nil {
		for _, flow := range before.Flows {
			if flow != nil && previous[flow.Key] != nil {
				keys = append(keys, flow.Key)
			}
		}
	}
	return keys
}

// runAgreementSummaries returns only the immutable named agreements in the run.
func runAgreementSummaries(agreements []verifyrun.AgreementEvidence) []*genhighbay.AgreedChangeSummary {
	result := make([]*genhighbay.AgreedChangeSummary, 0, len(agreements))
	for _, agreement := range agreements {
		result = append(result, &genhighbay.AgreedChangeSummary{
			ChangeID: agreement.ChangeID, RequestRevision: agreement.RequestRevision, Summary: agreement.Summary,
		})
	}
	return result
}

// runFlowAgreements groups the accepted agreements by flow in target order.
func runFlowAgreements(agreements []verifyrun.AgreementEvidence) ([]string, map[string][]*genhighbay.BuildAgreement) {
	keys := []string{}
	byFlow := map[string][]*genhighbay.BuildAgreement{}
	for _, agreement := range agreements {
		ref := &genhighbay.BuildAgreement{ChangeID: agreement.ChangeID, RequestRevision: agreement.RequestRevision}
		for _, key := range agreement.FlowKeys {
			if len(byFlow[key]) == 0 {
				keys = append(keys, key)
			}
			byFlow[key] = append(byFlow[key], ref)
		}
	}
	return keys, byFlow
}

// targetVerificationRefusal maps builder-only preflight errors into the
// owner's declared refusal and records storage and process failures on the span.
func targetVerificationRefusal(span trace.Span, err error) error {
	if fault, ok := err.(*goa.ServiceError); ok && fault.Fault {
		return fault
	}
	var refusal goa.GoaErrorNamer
	if errors.As(err, &refusal) {
		switch refusal.GoaErrorName() {
		case "not_found", "target_changed", "conflict", "not_implemented", "forbidden", "unavailable":
			return err
		case "no_build", "tests_not_accepted", "no_test_layout", "build_branch_mismatch", "design_changed_outside":
			return genhighbay.MakeConflict(err)
		}
	}
	span.RecordError(err)
	span.SetStatus(codes.Error, "read or accept target verification")
	return genhighbay.MakeUnavailable(errors.New("Highbay could not read or start verification for this build. Refresh the build before trying again."))
}
