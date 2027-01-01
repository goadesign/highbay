// This file saves new Change Cards from a feature request and its analysis.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// ProposeChange saves a new Checkpoint 1 (CP1) Change Card from the caller's
// feature request and analysis. It first checks p against the design's rules
// with the generated genhighbay.ValidateProposeChangePayloadValue, so a Go
// caller gets the same structural checks the HTTP and MCP decoders apply
// (required, non-blank and valid UTF-8 text, minimum counts, enums, no null
// list items); invalid UTF-8 matters because a change_id saved as U+FFFD
// could not be found again. It then checks the rule that spans fields (each
// ambiguity's options are distinct), numbers ambiguities
// <change_id>-ambiguity-NN and examples check_NN in list order, records the
// design source and optional Stories (when story_refresh_op_id is given, the
// design/*.go snapshot and evaluated Stories from that succeeded
// refresh_story operation; otherwise design/*.go
// from the bound workspace; else none), and binds the card to the
// authenticated principal. Every proposed card waits in needs_confirmation for the user, including a card without ambiguities. A change_id that
// already has a card is a conflict; a payload that breaks a rule, a blank
// change_id or prompt, an invalid or stale story_refresh_op_id, or an
// unreadable workspace design is unprocessable, and none saves anything.
// After saving, it returns the card and overview or the call to reopen them.
func (c *ControlPlane) ProposeChange(
	ctx context.Context, p *genhighbay.ProposeChangePayload,
) (*genhighbay.SavedDesign, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if err := genhighbay.ValidateProposeChangePayloadValue(p); err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	if strings.TrimSpace(p.ChangeID) == "" {
		return nil, genhighbay.MakeUnprocessable(errors.New("change_id is required"))
	}
	brief, found, err := c.lookupOwnedBrief(principal.ID, p.ChangeID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, genhighbay.MakeNotFound(errors.New("there is no saved brief for this change; call begin_change for a new request in this session"))
	}
	if err := c.requireProposalAdoption(ctx, brief); err != nil {
		return nil, err
	}
	if err := brief.checkProposalOutcomes(p.OutcomesRevision); err != nil {
		return nil, err
	}
	var source assignedStoryTarget
	if brief.ArchitectureRepairFor != "" {
		source = drawingReviewRefreshTarget(brief.ChangeID)
		if p.StoryRefreshOpID == nil {
			return nil, genhighbay.MakeUnprocessable(errors.New("call refresh_drawing_review and pass its succeeded op_id before proposing the drawing review"))
		}
	}
	var snapshot refreshedSnapshot
	if p.StoryRefreshOpID != nil {
		var err error
		snapshot, err = c.adoptStoryRefreshFrom(principal, *p.StoryRefreshOpID, source)
		if err != nil {
			return nil, err
		}
	} else if err := c.requireRefreshForModule(); err != nil {
		return nil, err
	}

	_, span := c.tracer("highbay/controlplane").Start(
		ctx,
		"highbay.controlplane.propose_change",
		trace.WithAttributes(attribute.String("highbay.change_id", p.ChangeID)),
	)
	defer span.End()

	ambiguities, examples, preserved, err := proposedCardContent(p.ChangeID, p.Analysis, snapshot.systemEval != nil)
	if err != nil {
		span.SetAttributes(attribute.String("highbay.public_summary", cp1RejectedAnalysisSummary(false)))
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf("invalid analysis: %w", err))
	}
	status := StatusNeedsConfirmation
	card := &genhighbay.ChangeCard{
		EarlierAnswerReviews:    []*genhighbay.EarlierAnswerReview{},
		EarlierExampleReviews:   []*genhighbay.EarlierExampleReview{},
		EarlierPreservedReviews: []*genhighbay.EarlierPreservedReview{},
		QuestionCarries:         []*genhighbay.QuestionCarry{},
		ChangeID:                p.ChangeID,
		Status:                  status,
		Prompt:                  brief.Brief,
		Summary:                 p.Analysis.Summary,
		Ambiguities:             ambiguities,
		Examples:                examples,
		PreservedBehaviors:      preserved,
		Stories:                 storySummaryItemsOrNil(snapshot.stories),
		BasedOn:                 revisionReferences(precedingChangeRevisions(snapshot.revisions, p.ChangeID)),
	}
	design := snapshot.prepared
	if p.StoryRefreshOpID != nil && design.commit == "" {
		design, err = c.cards.prepareDesignCommit(ctx, snapshot.files, snapshot.entryDir)
		if err != nil {
			return nil, err
		}
	}
	authored, manifests := splitAuthoredAndManifests(snapshot.files, snapshot.entryDir)
	var dependencyReview *savedDependencyReview
	if snapshot.systemEval != nil && snapshot.madeFrom != nil {
		dependencyReview, err = compareProposalDependencies(ctx, c.currentWorkspaceDir(), snapshot.madeFrom, manifests)
		if err != nil {
			return nil, genhighbay.MakeUnprocessable(err)
		}
	}

	var baselineCommit string
	var baselineDesign preparedDesignCommit
	var baselineEval *designeval.SystemEvaluation
	var originalRules *importguard.ServiceSourceLayout
	architectureTarget, err := c.proposalArchitectureTarget(ctx, brief, snapshot, nil)
	if err != nil {
		return nil, err
	}
	if snapshot.systemEval != nil && snapshot.madeFrom != nil && snapshot.madeFrom.projectCommit() != "" {
		baselineCommit = snapshot.madeFrom.projectCommit()
		var baseErr error
		baselineEval, baselineDesign, originalRules, baseErr = c.evaluateProjectCommitBaseline(
			ctx, baselineCommit, architectureTarget != nil,
		)
		if baseErr != nil {
			span.RecordError(baseErr)
			span.SetStatus(codes.Error, "evaluate baseline commit for cp1 change card")
			return nil, baseErr
		}
	}
	preparedArchitecture, err := c.prepareProposalArchitecture(
		ctx, architectureTarget, baselineEval, originalRules, nil, snapshot,
	)
	if err != nil {
		return nil, err
	}

	c.mu.RLock()
	work, err := c.cards.classifyArchitectureBrief(brief, storedChangeCard{})
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	snapshot.permission, err = c.readProposalPermission(ctx, brief, work, card.BasedOn, snapshot, true)
	if err != nil {
		return nil, err
	}

	unlockLocks := func() {
		c.mu.Unlock()
		if snapshot.madeFrom != nil {
			c.draftMu.Unlock()
		}
		if snapshot.assignment != nil {
			c.workspaceMu.RUnlock()
		}
	}
	if snapshot.assignment != nil {
		c.workspaceMu.RLock()
	}
	if snapshot.madeFrom != nil {
		c.draftMu.Lock()
	}
	c.mu.Lock()
	_, exists, err := c.cards.load(p.ChangeID)
	if err != nil {
		unlockLocks()
		span.SetAttributes(attribute.String("highbay.public_summary", cp1SafeFaultSummary(false, cp1FaultStorageRead)))
		span.RecordError(err)
		span.SetStatus(codes.Error, "load cp1 change card")
		return nil, err
	}
	if exists {
		unlockLocks()
		span.SetAttributes(attribute.String("highbay.public_summary", "This brief already has a Change Card. Read it with get_change and update it with revise_change."))
		return nil, genhighbay.MakeConflict(fmt.Errorf("change_id %q already exists", p.ChangeID))
	}
	if err := c.checkProposalBrief(ctx, brief, snapshot, authored, p.OutcomesRevision); err != nil {
		unlockLocks()
		return nil, err
	}
	if snapshot.assignment != nil {
		if err := c.verifyAssignedStoryRefresh(ctx, snapshot.assignment); err != nil {
			unlockLocks()
			return nil, err
		}
	}
	if err := c.architectureTargetStillApplies(ctx, p.ChangeID, architectureTarget, nil, snapshot.pendingImports); err != nil {
		unlockLocks()
		return nil, err
	}
	architectureReview, err := c.cards.saveProposalArchitecture(preparedArchitecture)
	if err != nil {
		unlockLocks()
		return nil, err
	}
	if snapshot.madeFrom != nil {
		var err error
		if source == nil {
			err = c.recordRefreshedSnapshot(span, snapshot)
		} else {
			err = c.recordIsolatedDesignSnapshot(ctx, baselineDesign.commit, snapshot)
		}
		if err != nil {
			unlockLocks()
			return nil, err
		}
	}
	designCommit, err := c.cards.anchorDesignCommit(ctx, design)
	if err != nil {
		unlockLocks()
		return nil, err
	}
	baselineDesignCommit, err := c.cards.anchorDesignCommit(ctx, baselineDesign)
	if err != nil {
		unlockLocks()
		return nil, err
	}
	var skepticStatus string
	var reviewable bool
	if snapshot.systemEval != nil {
		reviewable, err = c.studioReviewable(ctx, storedChangeCard{}, storedRevision{
			card: card, designCommit: designCommit, systemEval: snapshot.systemEval, madeFrom: snapshot.madeFrom,
			baselineCommit: baselineCommit, baselineDesignCommit: baselineDesignCommit, baselineEval: baselineEval,
		}, false)
		if err != nil {
			unlockLocks()
			return nil, fmt.Errorf("determine required service specifications: %w", err)
		}
		skepticStatus = skepticStatusDidNotRun
		if reviewable {
			skepticStatus = skepticStatusPending
		}
		card.SkepticStatus = new(skepticStatus)
		card.SkepticFindings = []*genhighbay.SkepticFinding{}
	}
	rev, err := computeCanonicalRevisionWithEvidence(
		card, principal.ID, designCommit, snapshot.designDeps,
		canonicalStorySummariesFromItems(card.Stories), nil, nil, dependencyReview,
		architectureReview.revisionIdentity(baselineCommit), snapshot.madeFrom,
	)
	if err != nil {
		unlockLocks()
		span.SetAttributes(attribute.String("highbay.public_summary", cp1SafeFaultSummary(false, cp1FaultRevision)))
		span.RecordError(err)
		span.SetStatus(codes.Error, "compute cp1 card revision")
		return nil, err
	}
	card.RequestRevision = rev
	var revTargets map[string]map[string]string
	var revOrder []string
	var draftSeq uint64
	var skepticPass savedSkepticPass
	if snapshot.systemEval != nil {
		if draftSeq, err = c.nextDraftSeqLocked(storedChangeCard{}); err != nil {
			unlockLocks()
			span.SetAttributes(attribute.String("highbay.public_summary", cp1SafeFaultSummary(false, cp1FaultRevision)))
			span.RecordError(err)
			span.SetStatus(codes.Error, "number cp1 draft")
			return nil, err
		}
		if reviewable {
			skepticPass = newSkepticPass(draftSeq)
			revTargets = map[string]map[string]string{rev: allTargetFingerprints(snapshot.systemEval)}
		}
		revOrder = []string{rev}
	}
	saved := storedChangeCard{
		card:                 card,
		owner:                principal.ID,
		designCommit:         designCommit,
		designDeps:           snapshot.designDeps,
		dependencyReview:     dependencyReview,
		stories:              snapshot.stories,
		architecture:         snapshot.architecture,
		systemEval:           snapshot.systemEval,
		madeFrom:             snapshot.madeFrom,
		baselineCommit:       baselineCommit,
		baselineDesignCommit: baselineDesignCommit,
		baselineEval:         baselineEval,
		architectureReview:   architectureReview,
		skepticStatus:        skepticStatus,
		skepticPass:          skepticPass,
		revisionTargets:      revTargets,
		revisionOrder:        revOrder,
		draftSeq:             draftSeq,
	}
	if err := c.cards.save(saved); err != nil {
		unlockLocks()
		span.SetAttributes(attribute.String("highbay.public_summary", cp1SafeFaultSummary(false, cp1FaultStorageSave)))
		span.RecordError(err)
		span.SetStatus(codes.Error, "save cp1 change card")
		return nil, err
	}
	if source == nil {
		c.suppressDraftDropNote(snapshot.madeFrom)
	}
	unlockLocks()
	span.SetAttributes(attribute.String("highbay.public_summary", fmt.Sprintf("Proposed Change Card (%s).", status)))
	return c.openSavedDesign(ctx, saved), nil
}

// openSavedDesign starts review after the save locks have been released.
// The overview always names the saved proposal, even when the card still
// carries the agreed revision or a later edit wins the race to the next read.
func (c *ControlPlane) openSavedDesign(ctx context.Context, saved storedChangeCard) *genhighbay.SavedDesign {
	latest := saved.latest()
	id, revision := latest.card.ChangeID, latest.card.RequestRevision
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.open_saved_design",
		trace.WithAttributes(attribute.String("highbay.change_id", id)))
	defer span.End()
	if updated := c.startSkepticReview(ctx, saved.owner, latest.pendingSkepticLaunch()); updated != nil {
		saved = *updated
	}
	card, err := c.changeResult(ctx, saved)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "open saved Change Card")
		return &genhighbay.SavedDesign{
			Design: genhighbay.NewDesignOpeningSavedOnly(&genhighbay.UnopenedCard{
				RequestRevision: revision, GetChange: &genhighbay.GetChangePayload{ChangeID: id},
			}),
		}
	}
	overview, err := c.GetDesignOverview(ctx, &genhighbay.GetDesignOverviewPayload{
		ChangeID: &id, RequestRevision: &revision,
	})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "open saved design overview")
		return &genhighbay.SavedDesign{
			Design: genhighbay.NewDesignOpeningCardOnly(&genhighbay.UnopenedDesign{
				Card: card, GetStudioSnapshot: &genhighbay.ChangeRevision{ChangeID: id, RequestRevision: revision},
			}),
		}
	}
	return &genhighbay.SavedDesign{
		Design: genhighbay.NewDesignOpeningOpened(&genhighbay.OpenedDesign{Card: card, Overview: overview}),
	}
}
