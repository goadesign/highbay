// This file implements Checkpoint 1 (CP1) Change Card revision (`revise_change`).

package controlplane

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// ReviseChange saves the next revision of an existing Checkpoint 1 Change
// Card from the caller's revised feature request and analysis, bound to the
// latest revision: the proposed revision when one waits beside a confirmed
// card, otherwise the card itself. Only the card's owner may revise it. It
// first checks p against the design's rules with the generated
// genhighbay.ValidateReviseChangePayloadValue, so a Go caller gets the same
// structural checks the HTTP and MCP decoders apply. It then checks the rules
// that span fields: every example of the revised revision is kept
// (examples[].prior_id) or dropped (removed_example_ids) exactly once, and
// question edits name an existing ID at most once. Edited questions keep
// their ID. Kept examples keep their IDs, new
// examples get the lowest unused check_NN ID, and the revision is built in
// needs_confirmation status with no answers, confirmed_by or approval. When
// story_refresh_op_id is given, the revision adopts the evaluated Stories and
// design/*.go snapshot from that succeeded refresh_story operation; when it
// is omitted on a revision with saved snapshot metadata, the whole snapshot
// carries over, including when it declares no Stories. Older revisions with
// Stories keep their Stories and design source together. Without a saved
// design source, an initialized Go module requires a succeeded refresh_story
// before revision; a folder without go.mod can still hold intent alone.
//
// A card that was never confirmed is replaced by the new revision. Beside a
// confirmed card the new revision is saved as the proposal, replacing any
// earlier one, and the confirmed revision stays in force with its answers,
// confirmation, approval, Stories and design source, until the user adopts
// the proposal (ConfirmIntent) or declines it (DeclineRevision). The change
// is saved only if its latest revision is still the caller's
// request_revision; a payload that breaks a rule, a blank change_id,
// request_revision or prompt, an invalid or stale story_refresh_op_id, or an
// unknown or unsuccessful refresh is unprocessable and leaves the change as it
// was. The result is the change as GetChange returns it.
func (c *ControlPlane) ReviseChange(
	ctx context.Context,
	p *genhighbay.ReviseChangePayload,
) (*genhighbay.ChangeCard, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if err := genhighbay.ValidateReviseChangePayloadValue(p); err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	if strings.TrimSpace(p.ChangeID) == "" ||
		strings.TrimSpace(p.RequestRevision) == "" ||
		strings.TrimSpace(p.Prompt) == "" ||
		strings.TrimSpace(p.RevisionNote) == "" {
		return nil, genhighbay.MakeUnprocessable(errors.New("change_id, request_revision, prompt, and revision_note are required"))
	}

	// Phase 1: read the latest saved revision. A supplied operation replaces
	// its entire snapshot; omission preserves it without reading any design.
	c.mu.RLock()
	record, exists, err := c.cards.load(p.ChangeID)
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", p.ChangeID))
	}
	if record.owner != principal.ID {
		return nil, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of change_id %q", principal.ID, p.ChangeID))
	}
	latest := record.latest()
	if err := checkLatestRevision(record, p.RequestRevision); err != nil {
		return nil, err
	}
	if err := record.checkArchitectureRepairRevision(p.StoryRefreshOpID); err != nil {
		return nil, err
	}
	var brief briefRecord
	if p.StoryRefreshOpID != nil {
		// A new draft at first use needs this request's own Start on the
		// current commit; a revision without one keeps its saved design.
		brief, _, err = c.lookupOwnedBrief(principal.ID, p.ChangeID)
		if err != nil {
			return nil, err
		}
		reading, err := c.readWorkspaceAdoption(ctx)
		if err != nil {
			return nil, err
		}
		if err := c.requireOwnStart(brief, reading); err != nil {
			return nil, err
		}
	}
	applying, err := designUpdateForRevision(record, p)
	if err != nil {
		return nil, err
	}
	snapshot := refreshedSnapshot{
		designDeps:   latest.designDeps,
		stories:      cloneStorySummaries(latest.stories),
		architecture: latest.architecture,
		systemEval:   latest.systemEval,
		madeFrom:     latest.madeFrom,
	}
	var prepared, preparedBaseline preparedDesignCommit
	if p.StoryRefreshOpID != nil {
		var target assignedStoryTarget
		refreshTool := "refresh_story"
		if brief.ArchitectureRepairFor != "" {
			target = drawingReviewRefreshTarget(brief.ChangeID)
			refreshTool = "refresh_drawing_review"
		}
		if applying != nil && designUpdateApplyWith(record, *applying, brief.ArchitectureRepairFor != "") == designUpdateAssignedRefresh {
			target = designUpdateRefreshTarget{changeID: p.ChangeID, updateID: applying.Item.UpdateID, revision: p.RequestRevision}
			refreshTool = "refresh_design_update"
		}
		snapshot, err = c.adoptStoryRefreshFrom(principal, *p.StoryRefreshOpID, target)
		if err != nil {
			return nil, err
		}
		if applying != nil && applying.Item.Input.Kind() == genhighbay.DesignUpdateEditKindChangeRequest {
			if err := c.requireChangedDesignRequestSource(ctx, latest.designCommit, snapshot); err != nil {
				return nil, err
			}
		}
		if applying != nil {
			if refresh, ok := applying.Item.Input.AsProjectRefresh(); ok &&
				(snapshot.assignment == nil || snapshot.madeFrom.reviewedProjectCommit() != string(refresh.Source.ProjectCommit)) {
				return nil, genhighbay.MakeConflict(errors.New("refresh the assigned source on the selected project commit before proposing the result"))
			}
		}
		if applying != nil && snapshot.systemEval != nil {
			if err := record.requireFinalizedDraftSelections(*applying, snapshot.systemEval.Decisions, refreshTool); err != nil {
				return nil, err
			}
		}
		prepared = snapshot.prepared
		if prepared.commit == "" {
			prepared, err = c.cards.prepareDesignCommit(ctx, snapshot.files, snapshot.entryDir)
			if err != nil {
				return nil, err
			}
		}
	} else if latest.designCommit == "" {
		if err := c.requireRefreshForModule(); err != nil {
			return nil, err
		}
	}
	ctx, span := c.tracer("highbay/controlplane").Start(
		ctx,
		"highbay.controlplane.revise_change",
		trace.WithAttributes(attribute.String("highbay.change_id", p.ChangeID)),
	)
	defer span.End()

	var updateResult *checkedDesignUpdate
	if applying != nil && !cardOnlyDesignUpdate(applying.Item.Input.Kind()) {
		updateResult, err = c.checkDesignUpdateResult(ctx, record, latest, *applying, snapshot)
		if err != nil {
			if fault, stopped := unconfirmedStopFault(span, err, "Design update"); stopped {
				return nil, fault
			}
			return nil, err
		}
		if applying.Item.Input.Kind() == genhighbay.DesignUpdateEditKindChangeRequest {
			updateResult.Refresh = snapshot.assignment
		}
	}

	// Phase 2: build the revision. The examples and questions checked here
	// are the ones the caller's request_revision names; Phase 3 saves only
	// while that is still the latest revision, so they are still its examples
	// and questions then.
	carries, err := record.storyQuestionCarries(latest, snapshot.systemEval, p.Analysis.QuestionEdits, applying)
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf("invalid analysis: %w", err))
	}
	ambiguities, examples, preserved, err := revisedCardContent(latest.card, record.card, record.answers, p.Analysis, snapshot.systemEval != nil)
	if err != nil {
		span.SetAttributes(attribute.String("highbay.public_summary", cp1RejectedAnalysisSummary(true)))
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf("invalid analysis: %w", err))
	}
	// Every revision enters needs_confirmation so the user explicitly reviews
	// and confirms the revised summary, decisions, and examples before it
	// reaches downstream checkpoints.
	// The revision keeps its own copy of the note rather than pointing into
	// the caller's payload.
	note := p.RevisionNote
	revised := &genhighbay.ChangeCard{
		ChangeID:           p.ChangeID,
		Status:             StatusNeedsConfirmation,
		Prompt:             p.Prompt,
		RevisionNote:       &note,
		Summary:            p.Analysis.Summary,
		Ambiguities:        ambiguities,
		QuestionCarries:    carries,
		Examples:           examples,
		PreservedBehaviors: preserved,
		Stories:            storySummaryItemsOrNil(snapshot.stories),
		BasedOn:            revisionReferences(precedingChangeRevisions(snapshot.revisions, p.ChangeID)),
	}
	if applying != nil {
		if applying.Item.Input.Kind() == genhighbay.DesignUpdateEditKindResolveQuestionAnswer {
			response, _ := applying.Item.Input.AsResolveQuestionAnswer()
			if snapshot.systemEval != nil && response.Response.Kind() != genhighbay.QuestionAnswerResponseKindRemove {
				carry := carriedQuestion(carries, response.Previous.QuestionID)
				if carry == nil {
					if response.Response.Kind() == genhighbay.QuestionAnswerResponseKindKeep {
						return nil, genhighbay.MakeUnprocessable(errors.New("refresh the Story and name the Decision option that carries the earlier answer"))
					}
					return nil, genhighbay.MakeUnprocessable(errors.New("refresh the Story and name the Decision option that implements the chosen answer"))
				}
			}
			updateResult, err = record.checkQuestionAnswerResponse(*applying, revised)
			if err != nil {
				return nil, err
			}
		} else if applying.Item.Input.Kind() == genhighbay.DesignUpdateEditKindResolveExampleReview {
			updateResult, err = record.checkExampleReviewResponse(*applying, revised)
			if err != nil {
				return nil, err
			}
		} else if applying.Item.Input.Kind() == genhighbay.DesignUpdateEditKindResolvePreservedReview {
			updateResult, err = record.checkPreservedReviewResponse(*applying, revised)
			if err != nil {
				return nil, err
			}
		}
	}
	baselineCommit := latest.baselineCommit
	baselineDesign, baselineEval := latest.baselineDesignCommit, latest.baselineEval
	dependencyReview := latest.dependencyReview
	if baselineCommit == "" && baselineEval != nil && latest.madeFrom != nil {
		baselineCommit = latest.madeFrom.projectCommit()
	}
	if p.StoryRefreshOpID != nil {
		dependencyReview = nil
		if snapshot.systemEval != nil && snapshot.madeFrom != nil {
			_, manifests := splitAuthoredAndManifests(snapshot.files, snapshot.entryDir)
			dependencyReview, err = compareProposalDependencies(
				ctx, c.currentWorkspaceDir(), snapshot.madeFrom, manifests,
			)
			if err != nil {
				return nil, genhighbay.MakeUnprocessable(err)
			}
		}
		target, err := c.proposalArchitectureTarget(ctx, brief, snapshot, latest.architectureReview)
		if err != nil {
			return nil, err
		}
		snapshot.architectureTarget = target
		var originalRules *importguard.ServiceSourceLayout
		previousArchitecture := latest.architectureReview
		// A completed original plan keeps its package rules for this
		// commit. An explicit refresh may recover an incomplete original plan.
		needsOriginalRules := target != nil && (previousArchitecture == nil || previousArchitecture.OriginalRules == nil)
		switch {
		case snapshot.systemEval == nil || snapshot.madeFrom == nil || snapshot.madeFrom.projectCommit() == "":
			baselineCommit, baselineDesign, baselineEval = "", "", nil
		case snapshot.madeFrom.projectCommit() != baselineCommit || needsOriginalRules:
			baselineCommit = snapshot.madeFrom.projectCommit()
			baselineDesign = ""
			previousArchitecture = nil
			baselineEval, preparedBaseline, originalRules, err = c.evaluateProjectCommitBaseline(
				ctx, baselineCommit, target != nil,
			)
			if err != nil {
				span.RecordError(err)
				span.SetStatus(codes.Error, "evaluate baseline commit for cp1 revision")
				return nil, err
			}
		}
		snapshot.preparedArchitecture, err = c.prepareProposalArchitecture(
			ctx, target, baselineEval, originalRules, previousArchitecture, snapshot,
		)
		if err != nil {
			return nil, err
		}
	}

	// Phase 3: save under the write lock only if no other request changed the
	// change since Phase 1.
	next := storedRevision{
		card:                 revised,
		designCommit:         latest.designCommit,
		designDeps:           snapshot.designDeps,
		dependencyReview:     dependencyReview,
		stories:              snapshot.stories,
		architecture:         snapshot.architecture,
		systemEval:           snapshot.systemEval,
		madeFrom:             snapshot.madeFrom,
		baselineCommit:       baselineCommit,
		baselineDesignCommit: baselineDesign,
		baselineEval:         baselineEval,
	}
	if p.StoryRefreshOpID != nil && next.madeFrom != nil {
		comparison := next
		comparison.designCommit = prepared.commit
		if preparedBaseline.commit != "" {
			comparison.baselineDesignCommit = preparedBaseline.commit
		}
		reconciled, err := c.verifiesReconciledAgreement(ctx, record, comparison)
		if err != nil {
			return nil, fmt.Errorf("verify the earlier agreements in the evaluated project source: %w", err)
		}
		next.madeFrom.ReconcilesAgreement = ""
		if reconciled {
			next.madeFrom.ReconcilesAgreement = record.agreedRevision()
		}
	}
	if brief.ArchitectureRepairFor == "" && snapshot.madeFrom.reviewedProjectCommit() == "" &&
		updateResult != nil && updateResult.Refresh != nil {
		if err := c.finishPriorDraftRequest(ctx); err != nil {
			return nil, err
		}
	}
	if p.StoryRefreshOpID != nil {
		c.mu.RLock()
		work, err := c.cards.classifyArchitectureBrief(brief, record)
		c.mu.RUnlock()
		if err != nil {
			return nil, err
		}
		snapshot.permission, err = c.readProposalPermission(
			ctx, brief, work, revised.BasedOn, snapshot, adoptsSelectedProgram(brief, snapshot.systemEval),
		)
		if err != nil {
			if applying != nil {
				if refresh, ok := applying.Item.Input.AsProjectRefresh(); ok {
					return nil, c.proposalRefreshPublishError(ctx, refresh.Source.ProjectCommit, err)
				}
			}
			return nil, err
		}
	}
	saved, err := c.saveRevision(ctx, span, principal, p, next, snapshot, prepared, preparedBaseline, updateResult)
	if err != nil {
		return nil, err
	}
	if updated, ok := c.startSkepticReview(ctx, principal.ID, saved.latest().pendingSkepticLaunch()); ok {
		return updated, nil
	}
	return c.changeResult(ctx, saved)
}

// DeclineRevision removes the revision the guide proposed beside a confirmed
// card, which p.RequestRevision must name. It first checks p against the
// design's rules with the generated genhighbay.ValidateDeclineRevisionPayloadValue,
// so a Go caller gets the checks the HTTP and MCP decoders apply. The
// confirmed revision in force stays exactly as it was. Only the card's owner reaches this; the operation
// table lets only the user's session call it. The result is the change as
// GetChange returns it.
func (c *ControlPlane) DeclineRevision(
	ctx context.Context,
	p *genhighbay.DeclineRevisionPayload,
) (*genhighbay.ChangeCard, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if err := genhighbay.ValidateDeclineRevisionPayloadValue(p); err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	record, err := c.declineRevision(ctx, principal, p)
	if err != nil {
		return nil, err
	}
	return c.changeResult(ctx, record)
}

// latest returns the revision a new revision is made from: the proposal
// when one waits, otherwise the revision in force.
func (r storedChangeCard) latest() storedRevision {
	if r.proposed != nil {
		return *r.proposed
	}
	return r.revisionInForce()
}

// revisionInForce returns the complete saved revision without a waiting proposal.
func (r storedChangeCard) revisionInForce() storedRevision {
	return storedRevision{
		card:                 r.card,
		designCommit:         r.designCommit,
		designDeps:           r.designDeps,
		dependencyReview:     r.dependencyReview,
		stories:              r.stories,
		architecture:         r.architecture,
		architectureDigest:   r.architectureDigest,
		systemEval:           r.systemEval,
		evaluation:           r.evaluation,
		madeFrom:             r.madeFrom,
		baselineCommit:       r.baselineCommit,
		baselineDesignCommit: r.baselineDesignCommit,
		baselineEval:         r.baselineEval,
		baselineEvaluation:   r.baselineEvaluation,
		architectureReview:   r.architectureReview,
		skepticStatus:        r.skepticStatus,
		skepticPass:          r.skepticPass,
		skepticFindings:      r.skepticFindings,
		decisionAnswers:      r.decisionAnswers,
		pendingOptionChecks:  maps.Clone(r.pendingOptionChecks),
		verifiedTransitions:  r.verifiedTransitions,
		draftSeq:             r.draftSeq,
		agreedLayoutJSON:     r.agreedLayoutJSON,
	}
}

// agreedRevision returns the revision the user agreed, which is the revision
// in force: the card's revision once the user confirmed it, and still that
// revision while a proposal waits beside it; "" while the change awaits its
// first confirmation. A proposal never becomes in force until the user adopts
// it. add_to_build accepts only this revision, get_build and every assignment
// read report in_force against it, and confirm_intent and revise_change use
// it to recognize the agreed revision while a proposal waits.
func (r storedChangeCard) agreedRevision() string {
	if r.card.Status != StatusConfirmed {
		return ""
	}
	return r.card.RequestRevision
}

// checkLatestRevision refuses a revision request that does not name record's
// latest revision. Naming the revision in force while a proposal waits gets a
// message saying the proposal must be revised instead.
func checkLatestRevision(record storedChangeCard, requestRevision string) error {
	latest := record.latest().card.RequestRevision
	switch {
	case requestRevision == latest:
		return nil
	case record.proposed != nil && requestRevision == record.agreedRevision():
		return genhighbay.MakeConflict(fmt.Errorf(
			"change_id %q has a proposed revision %q waiting beside the confirmed revision; read it with get_change and revise it by naming its request_revision",
			record.card.ChangeID,
			latest,
		))
	default:
		return genhighbay.MakeConflict(fmt.Errorf(
			"request_revision mismatch for %q: got %q, want %q",
			record.card.ChangeID,
			requestRevision,
			latest,
		))
	}
}

// saveRevision saves next under c.mu as the latest revision of p.ChangeID,
// provided that is still the revision p names: it replaces a card that was
// never confirmed, or becomes the proposal beside a confirmed card. It
// returns the saved change.
func (c *ControlPlane) saveRevision(
	ctx context.Context,
	span trace.Span,
	principal Principal,
	p *genhighbay.ReviseChangePayload,
	next storedRevision,
	snapshot refreshedSnapshot,
	prepared, preparedBaseline preparedDesignCommit,
	updateResult *checkedDesignUpdate,
) (storedChangeCard, error) {
	if p.StoryRefreshOpID != nil && next.madeFrom != nil {
		c.workspaceMu.RLock()
		defer c.workspaceMu.RUnlock()
		c.draftMu.Lock()
		defer c.draftMu.Unlock()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	current, exists, err := c.cards.load(p.ChangeID)
	if err != nil {
		span.SetAttributes(attribute.String("highbay.public_summary", cp1SafeFaultSummary(true, cp1FaultStorageRead)))
		span.RecordError(err)
		span.SetStatus(codes.Error, "load cp1 change card")
		return storedChangeCard{}, err
	}
	if !exists {
		span.SetAttributes(attribute.String("highbay.public_summary", "Change Card was not found; check change_id or call propose_change."))
		return storedChangeCard{}, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", p.ChangeID))
	}
	if current.owner != principal.ID {
		span.SetAttributes(attribute.String("highbay.public_summary", "Caller does not own this Change Card (this request did not modify the Change Card)."))
		return storedChangeCard{}, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of change_id %q", principal.ID, p.ChangeID))
	}
	if err := checkLatestRevision(current, p.RequestRevision); err != nil {
		span.SetAttributes(attribute.String("highbay.public_summary", "Change Card request_revision changed concurrently (this request did not modify the Change Card); call get_change and retry revise_change."))
		return storedChangeCard{}, err
	}
	brief, _, err := c.cards.loadBrief(p.ChangeID)
	if err != nil {
		return storedChangeCard{}, err
	}
	work, err := c.cards.classifyArchitectureBrief(brief, current)
	if err != nil {
		return storedChangeCard{}, err
	}
	if work.state == architectureBriefClosed {
		return storedChangeCard{}, work.requireOpen()
	}
	if work.state == architectureBriefRepair {
		if err := work.checkCheckout(ctx, brief); err != nil {
			return storedChangeCard{}, err
		}
	}
	if err := current.checkArchitectureRepairRevision(p.StoryRefreshOpID); err != nil {
		return storedChangeCard{}, err
	}
	if repair := current.activeArchitectureRepair(); repair != nil {
		target := current.latest().architectureReview.Target
		target.Commit = repair.Refresh.Commit
		if snapshot.madeFrom == nil || snapshot.madeFrom.projectCommit() != string(target.Commit) ||
			snapshot.preparedArchitecture == nil || snapshot.architectureTarget == nil ||
			!c.sameAdoptionTarget(target, *snapshot.architectureTarget) {
			return storedChangeCard{}, genhighbay.MakeConflict(errors.New("Refresh the feature's architecture on the authorized commit before revising this proposal."))
		}
		if err := work.checkCheckout(ctx, brief); err != nil {
			return storedChangeCard{}, err
		}
	}
	applying, err := designUpdateForRevision(current, p)
	if err != nil {
		return storedChangeCard{}, err
	}
	if snapshot.assignment != nil {
		if err := c.verifyAssignedStoryRefresh(ctx, snapshot.assignment); err != nil {
			return storedChangeCard{}, err
		}
	}
	if applying != nil {
		if !sameDesignUpdatePreparation(&updateResult.Assignment, applying) {
			return storedChangeCard{}, genhighbay.MakeConflict(errors.New("the Design update changed while checking its result; take the current assignment again"))
		}
		if response, ok := applying.Item.Input.AsResolveQuestionAnswer(); ok && !current.questionAnswerResponseCurrent(response) {
			return storedChangeCard{}, genhighbay.MakeConflict(errors.New("the earlier answer changed while you were applying this update"))
		}
		if response, ok := applying.Item.Input.AsResolveExampleReview(); ok && !current.exampleReviewCurrent(response) {
			return storedChangeCard{}, genhighbay.MakeConflict(errors.New("the earlier example changed while you were applying this update"))
		}
		if response, ok := applying.Item.Input.AsResolvePreservedReview(); ok && !current.preservedReviewCurrent(response) {
			return storedChangeCard{}, genhighbay.MakeConflict(errors.New("the earlier preserved behavior changed while you were applying this update"))
		}
	}
	if p.StoryRefreshOpID == nil {
		// Metadata stays outside request_revision. Another refresh may have
		// saved a newer module/history with the same hash after Phase 1, so
		// omission preserves the complete latest group read under this lock.
		latest := current.latest()
		next.designCommit, next.designDeps, next.stories = latest.designCommit, latest.designDeps, latest.stories
		next.dependencyReview = latest.dependencyReview
		next.architecture, next.systemEval, next.madeFrom = latest.architecture, latest.systemEval, latest.madeFrom
		next.architectureDigest, next.evaluation = latest.architectureDigest, latest.evaluation
		next.baselineCommit, next.baselineDesignCommit, next.baselineEval = latest.baselineCommit, latest.baselineDesignCommit, latest.baselineEval
		next.baselineEvaluation = latest.baselineEvaluation
		next.architectureReview = latest.architectureReview
		next.card.Stories = storySummaryItemsOrNil(next.stories)
		next.card.BasedOn = revisionReferences(changeRevisions(latest.card.BasedOn))
	} else {
		authored, _ := splitAuthoredAndManifests(snapshot.files, snapshot.entryDir)
		if err := c.checkRevisedProposalBrief(work, principal.ID, p.ChangeID, next.card.BasedOn, snapshot, authored); err != nil {
			return storedChangeCard{}, err
		}
		if err := c.architectureTargetStillApplies(
			ctx, p.ChangeID, snapshot.architectureTarget, current.latest().architectureReview, snapshot.pendingImports,
		); err != nil {
			return storedChangeCard{}, err
		}
		next.architectureReview, err = c.cards.saveProposalArchitecture(snapshot.preparedArchitecture)
		if err != nil {
			return storedChangeCard{}, err
		}
		previous := current.latest()
		if previous.architectureReview != nil && previous.architectureReview.Kept && next.architectureReview != nil {
			nextChoice := next.architectureReview.revisionIdentity(next.baselineCommit)
			if nextChoice != nil {
				nextChoice.Kept = true
				priorChoice := previous.architectureReview.revisionIdentity(previous.baselineCommit)
				next.architectureReview.Kept = reflect.DeepEqual(priorChoice, nextChoice) &&
					c.sameAdoptionTarget(previous.architectureReview.Target, next.architectureReview.Target)
			}
		}
	}
	priorRev := current.latest()
	if current.card.Status == StatusConfirmed && current.proposed == nil {
		priorRev.skepticFindings = uniqueSkepticFindings(slices.Concat(
			current.agreementSkepticFindings(priorRev), current.deferredSkepticFindings,
		))
	}
	revisedFrom := priorRev.card
	if err := checkRecordedAnswers(revisedFrom, current.answers, next.card.Ambiguities, next.card.QuestionCarries); err != nil {
		span.SetAttributes(attribute.String("highbay.public_summary", cp1RejectedAnalysisSummary(true)))
		return storedChangeCard{}, genhighbay.MakeUnprocessable(fmt.Errorf("invalid analysis: %w", err))
	}
	if err := validateSkepticFindingLinks(priorRev.skepticFindings, next.systemEval); err != nil {
		return storedChangeCard{}, genhighbay.MakeUnprocessable(err)
	}
	if p.StoryRefreshOpID != nil {
		next.designCommit = prepared.commit
		if preparedBaseline != (preparedDesignCommit{}) {
			next.baselineDesignCommit = preparedBaseline.commit
		}
		if work.state == architectureBriefRepair || snapshot.madeFrom.reviewedProjectCommit() != "" {
			err = c.recordIsolatedDesignSnapshot(ctx, next.baselineDesignCommit, snapshot)
		} else {
			err = c.recordRefreshedSnapshot(span, snapshot)
		}
		if err != nil {
			return storedChangeCard{}, err
		}
		next.designCommit, err = c.cards.anchorDesignCommit(ctx, prepared)
		if err != nil {
			return storedChangeCard{}, err
		}
		if preparedBaseline != (preparedDesignCommit{}) {
			next.baselineDesignCommit, err = c.cards.anchorDesignCommit(ctx, preparedBaseline)
			if err != nil {
				return storedChangeCard{}, err
			}
		}
	}
	rev, err := computeCanonicalRevisionWithEvidence(
		next.card, principal.ID, next.designCommit, next.designDeps, next.stories, nil, next.dependencyReview,
		next.architectureReview.revisionIdentity(next.baselineCommit), next.madeFrom,
	)
	if err != nil {
		span.SetAttributes(attribute.String("highbay.public_summary", cp1SafeFaultSummary(true, cp1FaultRevision)))
		span.RecordError(err)
		span.SetStatus(codes.Error, "compute revised cp1 card revision")
		return storedChangeCard{}, err
	}
	next.card.RequestRevision = rev
	var appliedAnswers map[string]bool
	var restoredAnswer *genhighbay.DecisionAnswerState
	if applying != nil {
		appliedAnswers = make(map[string]bool)
		if response, removal := applying.Item.Input.AsResolveRemoval(); removal && response.Action == "keep" {
			// The checked update restored this exact commitment. Record it
			// on the result even when the design reuses an earlier digest.
			decision := findDecision(next.systemEval.Decisions, response.DecisionKey)
			option := optionWithCommitment(decision, response.Previous.Commitment)
			base, _ := applying.Item.Base.From.AsRevision()
			restoredAnswer = &genhighbay.DecisionAnswerState{
				DecisionKey: decision.Key, Answer: option.Label, Commitment: option.Commitment,
				SeenRevision: base.RequestRevision, VerifiedAtRevision: &rev, Status: decisionStatusConfirmed,
			}
		}
		for accepted := range answersForUpdate(*applying) {
			answer, check, err := current.designAnswerState(accepted)
			if err != nil {
				return storedChangeCard{}, err
			}
			setRevisionDecision(&priorRev, answer, check)
			appliedAnswers[answer.DecisionKey] = true
		}
		updateResult.Result.RequestRevision = rev
		applying.Item.Status = genhighbay.NewDesignUpdateStateApplied(&updateResult.Result)
		applying.ApprovedOverlap, applying.LegacyResolveAgainst = nil, ""
	}
	revTargets := cloneRevisionTargets(current.revisionTargets)
	var revOrder []string
	if next.systemEval != nil {
		next.draftSeq = c.nextDraftSeqLocked()
		revOrder = recordRevisionOrder(current.revisionOrder, next.card.RequestRevision)
	} else if len(current.revisionOrder) > 0 {
		revOrder = recordRevisionOrder(current.revisionOrder, next.card.RequestRevision)
	}
	refreshed := p.StoryRefreshOpID != nil
	var optionDiagnostics []designeval.OptionDiagnostic
	if refreshed && next.systemEval != nil {
		optionDiagnostics, err = current.checkAppliedOptionBaselines(next)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "check applied Design options")
			return storedChangeCard{}, err
		}
	}
	applyRevisionStudioTransitions(priorRev, &next, refreshed, appliedAnswers, optionDiagnostics)
	if restoredAnswer != nil {
		setRevisionDecision(&next, restoredAnswer, nil)
	}
	carried := carriedAnswers(revisedFrom, current, next.card)
	if applying != nil {
		if response, ok := applying.Item.Input.AsResolveQuestionAnswer(); ok &&
			carriedQuestion(next.card.QuestionCarries, response.Previous.QuestionID) == nil {
			carried = recordAppliedQuestionAnswer(carried, rev, applying.Item.UpdateID, response)
		}
		if response, ok := applying.Item.Input.AsResolveExampleReview(); ok {
			carried = recordAppliedExampleReview(carried, rev, applying.Item.UpdateID, response, next.card)
		}
		if response, ok := applying.Item.Input.AsResolvePreservedReview(); ok {
			carried = recordAppliedPreservedReview(carried, rev, applying.Item.UpdateID, response, next.card)
		}
	}
	if next.systemEval != nil {
		reviewable, err := c.studioReviewable(ctx, current, next, current.card.Status == StatusConfirmed)
		if err != nil {
			return storedChangeCard{}, fmt.Errorf("determine required service specifications: %w", err)
		}
		c.applySkepticTransition(ctx, current.latest(), &next, reviewable)
		if reviewable {
			if revTargets == nil {
				revTargets = make(map[string]map[string]string, 1)
			}
			revTargets[next.card.RequestRevision] = allTargetFingerprints(next.systemEval)
		}
	}
	saved := storedChangeCard{
		card:                 next.card,
		owner:                principal.ID,
		store:                c.cards,
		designCommit:         next.designCommit,
		designDeps:           next.designDeps,
		dependencyReview:     next.dependencyReview,
		stories:              next.stories,
		architecture:         next.architecture,
		architectureDigest:   next.architectureDigest,
		systemEval:           next.systemEval,
		evaluation:           next.evaluation,
		madeFrom:             next.madeFrom,
		baselineCommit:       next.baselineCommit,
		baselineDesignCommit: next.baselineDesignCommit,
		baselineEval:         next.baselineEval,
		baselineEvaluation:   next.baselineEvaluation,
		architectureReview:   next.architectureReview,
		architectureRepairs:  current.architectureRepairs,
		skepticStatus:        next.skepticStatus,
		skepticPass:          next.skepticPass,
		skepticFindings:      next.skepticFindings,
		decisionAnswers:      next.decisionAnswers,
		pendingOptionChecks:  maps.Clone(next.pendingOptionChecks),
		verifiedTransitions:  next.verifiedTransitions,
		revisionTargets:      revTargets,
		revisionOrder:        revOrder,
		draftSeq:             next.draftSeq,
		diagramLayouts:       cloneRawMessageMap(current.diagramLayouts),
		designUpdates:        current.designUpdates,
		designHistory:        current.designHistory,
		editableDocuments:    current.editableDocuments,
		answers:              carried,
	}
	summary := "Revised Change Card (needs_confirmation)."
	if current.card.Status == StatusConfirmed {
		saved = current
		saved.proposed = &next
		saved.deferredSkepticFindings = nil
		saved.revisionTargets = revTargets
		saved.revisionOrder = revOrder
		saved.answers = carried
		summary = "Proposed a revision beside the confirmed Change Card (needs the user's adoption)."
	}
	saved.rememberDesign(current.latest())
	if work.state != architectureBriefRepair && snapshot.madeFrom.reviewedProjectCommit() == "" &&
		updateResult != nil && updateResult.Refresh != nil {
		if err := c.stageDraftRequest(p.ChangeID, applying.Item.UpdateID, rev); err != nil {
			return storedChangeCard{}, err
		}
	}
	if err := c.cards.save(saved); err != nil {
		span.SetAttributes(attribute.String("highbay.public_summary", cp1SafeFaultSummary(true, cp1FaultStorageSave)))
		span.RecordError(err)
		span.SetStatus(codes.Error, "save revised cp1 change card")
		return storedChangeCard{}, err
	}
	if applying != nil {
		c.retireDesignUpdateInputs(ctx, p.ChangeID, applying)
		if work.state == architectureBriefRepair && snapshot.assignment != nil {
			// The applied assignment is now the repair's writable source.
			c.retireDrawingReviewRefresh(p.ChangeID)
		}
		notifyAssignmentsChanged(c.cards.assignmentsChanged)
	}
	if work.state != architectureBriefRepair {
		c.suppressDraftDropNote(next.madeFrom)
	}
	span.SetAttributes(attribute.String("highbay.public_summary", summary))
	return saved, nil
}

// declineRevision removes the proposal p names from its change under c.mu
// and returns the saved change.
func (c *ControlPlane) declineRevision(
	ctx context.Context, principal Principal, p *genhighbay.DeclineRevisionPayload,
) (storedChangeCard, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	record, exists, err := c.cards.load(p.ChangeID)
	if err != nil {
		return storedChangeCard{}, err
	}
	if !exists {
		return storedChangeCard{}, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", p.ChangeID))
	}
	if record.owner != principal.ID {
		return storedChangeCard{}, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of change_id %q", principal.ID, p.ChangeID))
	}
	if record.proposed == nil {
		return storedChangeCard{}, genhighbay.MakeConflict(fmt.Errorf("change_id %q has no proposed revision to decline", p.ChangeID))
	}
	if record.proposed.card.RequestRevision != p.RequestRevision {
		return storedChangeCard{}, genhighbay.MakeConflict(fmt.Errorf(
			"request_revision %q is not the proposed revision of %q; its proposed revision is %q",
			p.RequestRevision,
			p.ChangeID,
			record.proposed.card.RequestRevision,
		))
	}
	declined := *record.proposed
	declinedRev := declined.card.RequestRevision
	agreed := record.revisionInForce()
	// An earlier defect can reach the agreed design through a waiting proposal.
	// Declining the proposal does not accept its recheck or erase the observation.
	recorded := slices.Concat(record.agreementSkepticFindings(agreed), record.deferredSkepticFindings)
	record.deferredSkepticFindings = append(record.deferredSkepticFindings,
		record.earlierReviewDefects(agreed, recorded, declined.skepticFindings)...)
	record.proposed = nil
	record.rememberDesign(declined)
	// The recorded answers and proposal-only revision tracking belonged to the declined proposal.
	record.answers = nil
	var retired []*savedDesignUpdate
	var withHistory []savedDesignUpdate
	nextUncopied := 0
	for i := range record.designUpdates {
		update := &record.designUpdates[i]
		if request, ok := update.Item.Input.AsChangeRequest(); ok {
			if update.Item.Status.Kind() != genhighbay.DesignUpdateStateKindApplying || update.AppliedFrom != declinedRev {
				continue
			}
			// The owner declined a revision, so retire its assignment and keep
			// the request on its original subject.
			attention, err := record.designChangeRequestAttention(record.revisionInForce(), request.Subject.Target)
			if err != nil {
				return storedChangeCard{}, err
			}
			previous := *update
			retired = append(retired, &previous)
			update.AppliedFrom = ""
			if attention == nil {
				update.returnToQueue()
			} else {
				update.Item.Status = genhighbay.NewDesignUpdateStateNeedsAttention(&genhighbay.DesignUpdateAttention{
					Attention: *attention,
				})
			}
			continue
		}
		kind := update.Item.Input.Kind()
		answerOnDeclined := kind == genhighbay.DesignUpdateEditKindAnswer &&
			(update.AppliedFrom == declinedRev || update.answersOn(declinedRev))
		if !cardOnlyDesignUpdate(kind) && !answerOnDeclined {
			continue
		}
		switch update.Item.Status.Kind() {
		case genhighbay.DesignUpdateStateKindPending, genhighbay.DesignUpdateStateKindApplying,
			genhighbay.DesignUpdateStateKindNeedsAttention:
			previous := *update
			if answerOnDeclined {
				if history := update.retireDeclinedAnswer(declinedRev, agreed); history != nil {
					// Group the retired words after their original receipt in
					// acceptance order. Existing update IDs keep their position.
					withHistory = append(withHistory, record.designUpdates[nextUncopied:i+1]...)
					withHistory = append(withHistory, *history)
					nextUncopied = i + 1
				}
			} else {
				update.Item.Status = genhighbay.NewDesignUpdateStateCancelled(&genhighbay.DesignUpdateCancelled{})
			}
			retired = append(retired, &previous)
		}
	}
	if nextUncopied != 0 {
		record.designUpdates = append(withHistory, record.designUpdates[nextUncopied:]...)
	}
	if declinedRev != record.card.RequestRevision && declinedRev != record.earlyAgreementReview.ProposalRevision {
		delete(record.revisionTargets, declinedRev)
		if len(record.revisionTargets) == 0 {
			record.revisionTargets = nil
		}
		pruned := make([]string, 0, len(record.revisionOrder))
		for _, r := range record.revisionOrder {
			if r != declinedRev {
				pruned = append(pruned, r)
			}
		}
		if len(pruned) == 0 {
			record.revisionOrder = nil
		} else {
			record.revisionOrder = pruned
		}
	}
	if err := c.cards.save(record); err != nil {
		return storedChangeCard{}, err
	}
	for _, update := range retired {
		c.retireDesignUpdateInputs(ctx, p.ChangeID, update)
	}
	if len(retired) != 0 {
		notifyAssignmentsChanged(c.cards.assignmentsChanged)
	}
	return record, nil
}

// changeResult returns record as GetChange reports it: the revision in force
// as currentCard reports it, with the proposed revision beside it when one
// waits. Callers must not hold c.mu, because currentCard may ask a slow
// promotion target.
func (c *ControlPlane) changeResult(ctx context.Context, record storedChangeCard) (*genhighbay.ChangeCard, error) {
	card, err := c.currentCard(ctx, record)
	if err != nil {
		return nil, err
	}
	out := *card
	if err := c.reportLatest(ctx, record, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// proposedRevisionItem is record's waiting proposal as a change result
// reports it, naming the design files it was made from that differ from the
// agreed revision's, or nil when no proposal waits.
func (c *ControlPlane) proposedRevisionItem(ctx context.Context, record storedChangeCard) (*genhighbay.ProposedRevision, error) {
	if record.proposed == nil {
		return nil, nil
	}
	changed, err := c.cards.changedDesignPaths(ctx, record.designCommit, record.proposed.designCommit)
	if err != nil {
		return nil, fmt.Errorf("change card %q: %w", record.card.ChangeID, err)
	}
	changed = slices.DeleteFunc(changed, func(name string) bool {
		return !authoredRevisionPath(name, record.madeFrom, record.proposed.madeFrom)
	})
	card := record.proposed.card
	draftAnswers, pendingAnswers := record.answers.views(card.Ambiguities)
	out := &genhighbay.ProposedRevision{
		EarlierAnswerReviews:    record.earlierAnswerReviews(),
		EarlierExampleReviews:   record.earlierExampleReviews(),
		EarlierPreservedReviews: record.earlierPreservedReviews(),
		QuestionCarries:         nonNilSlice(card.QuestionCarries),
		Prompt:                  card.Prompt,
		RevisionNote:            card.RevisionNote,
		Summary:                 card.Summary,
		Ambiguities:             card.Ambiguities,
		Examples:                card.Examples,
		PreservedBehaviors:      card.PreservedBehaviors,
		BasedOn:                 revisionReferences(changeRevisions(card.BasedOn)),
		Stories:                 card.Stories,
		RequestRevision:         card.RequestRevision,
		DraftAnswers:            draftAnswers,
		PendingAnswers:          pendingAnswers,
		ChangedDesignFiles:      changed,
	}
	if record.proposed.skepticStatus != "" {
		s := record.proposed.skepticStatus
		out.SkepticStatus = &s
	}
	if len(record.proposed.skepticFindings) > 0 || record.proposed.skepticStatus != "" {
		out.SkepticFindings = cloneSkepticFindings(record.skepticFindingsOnRevision(*record.proposed, record.proposed.skepticFindings))
		if out.SkepticFindings == nil {
			out.SkepticFindings = []*genhighbay.SkepticFinding{}
		}
	}
	return out, nil
}
