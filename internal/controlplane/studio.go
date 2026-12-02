// This file implements the System Studio operations on ControlPlane: 4-layer
// snapshots for repository HEAD and Change Card revisions, revision-bound
// Decision Pin answers with structural Option transition verification, and
// server-owned Skeptic review findings with target_key carry-forward.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

type (
	// studioCardVersionPayload captures the Studio-owned card fields included in
	// ChangeList.Version so wait_for_changes wakes the browser whenever Skeptic
	// status/findings, Decision answers, diagram layouts, or 4-layer outcomes change.
	studioCardVersionPayload struct {
		// ChangeID identifies the Change Card.
		ChangeID string `json:"change_id"`
		// SkepticStatus is the Skeptic state on the revision in force.
		SkepticStatus string `json:"skeptic_status,omitempty"`
		// SkepticFindings lists Skeptic findings on the revision in force.
		SkepticFindings []*genhighbay.SkepticFindingItem `json:"skeptic_findings,omitempty"`
		// DecisionAnswers lists Decision answers on the revision in force.
		DecisionAnswers []*genhighbay.DecisionAnswerStateItem `json:"decision_answers,omitempty"`
		// DiagramLayouts holds C4 view layouts saved on the Change Card.
		DiagramLayouts map[string]json.RawMessage `json:"diagram_layouts,omitempty"`
		// ProposedSkepticStatus is the Skeptic state on a waiting proposal.
		ProposedSkepticStatus string `json:"proposed_skeptic_status,omitempty"`
		// ProposedSkepticFindings lists Skeptic findings on a waiting proposal.
		ProposedSkepticFindings []*genhighbay.SkepticFindingItem `json:"proposed_skeptic_findings,omitempty"`
		// ProposedDecisionAnswers lists Decision answers on a waiting proposal.
		ProposedDecisionAnswers []*genhighbay.DecisionAnswerStateItem `json:"proposed_decision_answers,omitempty"`
	}
)

const (
	// skepticStatusPending indicates a 4-layer draft revision awaiting Skeptic review.
	skepticStatusPending = "pending"
	// skepticStatusRunning indicates the Skeptic is actively reviewing the revision.
	skepticStatusRunning = "running"
	// skepticStatusReviewed indicates an independent model family completed review.
	skepticStatusReviewed = "reviewed"
	// skepticStatusSameModelFamily indicates Skeptic ran in a separate read-only
	// session of the same coding-agent family as the Architect.
	skepticStatusSameModelFamily = "same_model_family"
	// skepticStatusWaivedWhileRunning indicates the user clicked Agree without
	// review while a Skeptic pass was still pending or running.
	skepticStatusWaivedWhileRunning = "waived_while_running"
	// skepticStatusDidNotRun indicates Skeptic did not run (for example repository
	// HEAD, pre-cutover card, or unavailable Skeptic session).
	skepticStatusDidNotRun = "did_not_run"

	// decisionStatusConfirmed marks an answer whose Option matches the current
	// draft (NoStructuralChange) or passed VerifyOptionTransition across revisions.
	decisionStatusConfirmed = "confirmed"
	// decisionStatusDraft marks an exploratory DraftOption choice awaiting
	// concrete Option modeling by the Architect.
	decisionStatusDraft = "draft"
	// decisionStatusPendingArchitect marks an Option with structural deltas or
	// custom answer awaiting an Architect draft revision.
	decisionStatusPendingArchitect = "pending_architect"
	// decisionStatusOptionsUpdated marks an answer whose Decision prompt or
	// options changed after seen_revision and requires user reconfirmation.
	decisionStatusOptionsUpdated = "options_updated"
	// decisionStatusSuperseded marks a previously verified Decision whose
	// structural post-state was altered by a later Decision or manual edit.
	decisionStatusSuperseded = "superseded"
)

// AnswerDecision records the user's answer to one Studio Decision Pin bound to
// seen_revision, notifying the Architect when the chosen option requires a
// draft update and returning the updated StudioSnapshotResult.
func (c *ControlPlane) AnswerDecision(
	ctx context.Context,
	p *genhighbay.AnswerDecisionPayload,
) (*genhighbay.StudioSnapshotResult, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if err := genhighbay.ValidateAnswerDecisionPayloadValue(p); err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	answerText := strings.TrimSpace(p.Answer)
	if answerText == "" {
		return nil, genhighbay.MakeUnprocessable(errors.New("decision answer must not be blank"))
	}

	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.answer_decision")
	defer span.End()
	span.SetAttributes(
		attribute.String("highbay.change_id", p.ChangeID),
		attribute.String("highbay.decision_key", p.DecisionKey),
	)

	// Serialize answer persistence with message delivery to the Architect:
	// persist the revision-bound Decision answer under c.mu BEFORE sending any
	// team message so a concurrent revision can never leave a delivered
	// instruction whose answer failed checkLatestRevision.
	c.answerSends.Lock()
	defer c.answerSends.Unlock()

	c.mu.Lock()
	current, exists, err := c.cards.load(p.ChangeID)
	if err != nil {
		c.mu.Unlock()
		span.RecordError(err)
		span.SetStatus(codes.Error, "load change card")
		return nil, err
	}
	if !exists {
		c.mu.Unlock()
		return nil, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", p.ChangeID))
	}
	if current.owner != principal.ID {
		c.mu.Unlock()
		return nil, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of change_id %q", principal.ID, p.ChangeID))
	}
	if err := checkLatestRevision(current, p.RequestRevision); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if current.proposed == nil && current.card.Status == StatusConfirmed {
		c.mu.Unlock()
		return nil, genhighbay.MakeConflict(errors.New(
			"this Change Card revision is already confirmed; ask the Architect to propose a new revision before changing decisions",
		))
	}
	latest := current.latest()
	if latest.systemEval == nil {
		c.mu.Unlock()
		return nil, genhighbay.MakeNotFound(fmt.Errorf("change_id %q has no evaluated System Studio decisions", p.ChangeID))
	}
	decision := findDecision(latest.systemEval.Decisions, p.DecisionKey)
	if decision == nil {
		c.mu.Unlock()
		return nil, genhighbay.MakeNotFound(fmt.Errorf("unknown decision_key %q on change_id %q", p.DecisionKey, p.ChangeID))
	}

	status, verifiedAt, pendingCheck, notifyArchitect, seenErr := classifyDecisionAnswer(current, latest, decision, p.SeenRevision, p.Answer)
	if seenErr != nil {
		c.mu.Unlock()
		return nil, genhighbay.MakeUnprocessable(seenErr)
	}
	item := &genhighbay.DecisionAnswerStateItem{
		DecisionKey:        p.DecisionKey,
		Answer:             p.Answer,
		SeenRevision:       p.SeenRevision,
		VerifiedAtRevision: verifiedAt,
		Status:             status,
	}
	if current.proposed != nil {
		current.proposed.decisionAnswers = upsertDecisionAnswer(current.proposed.decisionAnswers, item)
		current.proposed.pendingOptionChecks = setPendingOptionCheck(current.proposed.pendingOptionChecks, p.DecisionKey, pendingCheck)
	} else {
		current.decisionAnswers = upsertDecisionAnswer(current.decisionAnswers, item)
		current.pendingOptionChecks = setPendingOptionCheck(current.pendingOptionChecks, p.DecisionKey, pendingCheck)
	}
	if err := c.cards.save(current); err != nil {
		c.mu.Unlock()
		span.RecordError(err)
		span.SetStatus(codes.Error, "save decision answer")
		return nil, err
	}
	latestRev := latest.card.RequestRevision
	decisionPrompt := decision.Prompt
	decisionKey := decision.Key
	c.mu.Unlock()

	if notifyArchitect {
		gesture := "ask_architect"
		msgText := fmt.Sprintf(
			"Decision %q (%s): apply answer %q in the system design draft, run refresh_story, and call revise_change.",
			decisionKey, decisionPrompt, p.Answer,
		)
		var ctxUnion genhighbay.Context
		ctxUnion.SetStudioKey(&genhighbay.StudioKeyContext{
			ChangeID:        &p.ChangeID,
			RequestRevision: &latestRev,
			TargetKind:      "decision",
			TargetKey:       decisionKey,
			Gesture:         &gesture,
		})
		if _, err := postTeamMessage(ctx, team, &genhighbay.SendTeamMessagePayload{
			To:      "guide",
			Text:    msgText,
			Context: ctxUnion,
		}, nil); err != nil {
			return nil, err
		}
	}

	return c.GetStudioSnapshot(ctx, &genhighbay.GetStudioSnapshotPayload{
		ChangeID:        &p.ChangeID,
		RequestRevision: &latestRev,
	})
}

// SubmitDesignReview records the read-only Skeptic's findings for a Change Card
// revision, carrying findings forward by target_key when a newer draft revision
// landed while the Skeptic was reviewing.
func (c *ControlPlane) SubmitDesignReview(
	ctx context.Context,
	p *genhighbay.SubmitDesignReviewPayload,
) (*genhighbay.SubmitDesignReviewResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if err := genhighbay.ValidateSubmitDesignReviewPayloadValue(p); err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	for i, f := range p.Findings {
		if f == nil {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("findings[%d] is nil", i))
		}
		if strings.TrimSpace(f.TargetKey) == "" ||
			strings.TrimSpace(f.Title) == "" ||
			strings.TrimSpace(f.SkepticView) == "" {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("findings[%d] requires non-blank target_key, title, and skeptic_view", i))
		}
	}

	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.submit_design_review")
	defer span.End()
	span.SetAttributes(
		attribute.String("highbay.change_id", p.ChangeID),
		attribute.Int("highbay.finding_count", len(p.Findings)),
	)

	reviewedStatus := c.skepticReviewedStatus(ctx, principal.ID)

	c.mu.Lock()
	defer c.mu.Unlock()
	record, exists, err := c.cards.load(p.ChangeID)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "load change card")
		return nil, err
	}
	if !exists {
		return nil, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", p.ChangeID))
	}
	if record.owner != principal.ID {
		return nil, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of change_id %q", principal.ID, p.ChangeID))
	}

	latest := record.latest()
	latestRev := latest.card.RequestRevision
	isExactLatest := p.ReviewedRevision == latestRev

	beforeTargets, hasBeforeTargets := record.revisionTargets[p.ReviewedRevision]
	knownRevision := hasBeforeTargets
	if !knownRevision {
		switch {
		case isExactLatest:
			if latest.systemEval != nil && !isCompleteStudioDraft(latest.systemEval) {
				return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
					"reviewed_revision %q of change_id %q is incomplete and not yet eligible for Skeptic review",
					p.ReviewedRevision, p.ChangeID,
				))
			}
			knownRevision = true
			if latest.systemEval != nil {
				beforeTargets = allTargetFingerprints(latest.systemEval)
				hasBeforeTargets = true
			}
		case p.ReviewedRevision == record.card.RequestRevision:
			if record.systemEval != nil && !isCompleteStudioDraft(record.systemEval) {
				return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
					"reviewed_revision %q of change_id %q is incomplete and not yet eligible for Skeptic review",
					p.ReviewedRevision, p.ChangeID,
				))
			}
			knownRevision = true
			if record.systemEval != nil {
				beforeTargets = allTargetFingerprints(record.systemEval)
				hasBeforeTargets = true
			}
		case slices.Contains(record.revisionOrder, p.ReviewedRevision):
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
				"reviewed_revision %q of change_id %q was incomplete and not eligible for Skeptic review",
				p.ReviewedRevision, p.ChangeID,
			))
		}
	}
	if !knownRevision {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
			"reviewed_revision %q does not belong to change_id %q",
			p.ReviewedRevision, p.ChangeID,
		))
	}

	afterTargets := allTargetFingerprints(latest.systemEval)
	baseExisting := latest.skepticFindings
	if record.proposed == nil && record.card.Status == StatusConfirmed && len(record.deferredSkepticFindings) > 0 {
		combined := make([]*genhighbay.SkepticFindingItem, 0, len(baseExisting)+len(record.deferredSkepticFindings))
		combined = append(combined, cloneSkepticFindings(baseExisting)...)
		combined = append(combined, cloneSkepticFindings(record.deferredSkepticFindings)...)
		baseExisting = combined
	}
	mergedFindings, err := mergeSubmittedSkepticFindings(
		baseExisting,
		p.Findings,
		p.ReviewedRevision,
		record.revisionOrder,
		beforeTargets,
		afterTargets,
		hasBeforeTargets,
		isExactLatest,
	)
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	if latest.systemEval != nil {
		linkSkepticFindingsToDecisions(mergedFindings, latest.systemEval.Decisions)
	}

	effectiveStatus := latest.skepticStatus
	switch {
	case record.proposed == nil && record.card.Status == StatusConfirmed:
		// Post-Agreement arrival while no Proposed Revision exists yet: preserve
		// the agreed revision's recorded skeptic_status and skeptic_findings in
		// force untouched so neither request_revision, idempotent ConfirmIntent,
		// nor an active build is altered, deferring new notes to the next proposal.
		if effectiveStatus == "" {
			effectiveStatus = reviewedStatus
		}
		existingIDs := make(map[string]bool, len(record.skepticFindings))
		for _, f := range record.skepticFindings {
			if f != nil {
				existingIDs[f.ID] = true
			}
		}
		var deferred []*genhighbay.SkepticFindingItem
		for _, f := range mergedFindings {
			if f != nil && !existingIDs[f.ID] {
				deferred = append(deferred, cloneSingleSkepticFinding(f))
			}
		}
		record.deferredSkepticFindings = deferred
	case isExactLatest:
		effectiveStatus = reviewedStatus
		if record.proposed != nil {
			record.proposed.skepticStatus = effectiveStatus
			record.proposed.skepticFindings = mergedFindings
		} else {
			record.skepticStatus = effectiveStatus
			record.skepticFindings = mergedFindings
		}
	default:
		if effectiveStatus == "" {
			effectiveStatus = skepticStatusPending
		}
		if record.proposed != nil {
			record.proposed.skepticStatus = effectiveStatus
			record.proposed.skepticFindings = mergedFindings
		} else {
			record.skepticStatus = effectiveStatus
			record.skepticFindings = mergedFindings
		}
	}
	if err := c.cards.save(record); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "save skeptic design review")
		return nil, err
	}

	return &genhighbay.SubmitDesignReviewResult{
		ChangeID:        p.ChangeID,
		RequestRevision: latestRev,
		SkepticStatus:   effectiveStatus,
		Findings:        cloneSkepticFindings(mergedFindings),
	}, nil
}

// DismissSkepticFinding records an explicit user dismissal reason on a landed
// Skeptic needs_decision finding for the latest Change Card revision.
func (c *ControlPlane) DismissSkepticFinding(
	ctx context.Context,
	p *genhighbay.DismissSkepticFindingPayload,
) (*genhighbay.ChangeCardResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if err := genhighbay.ValidateDismissSkepticFindingPayloadValue(p); err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	reason := strings.TrimSpace(p.Reason)
	if reason == "" {
		return nil, genhighbay.MakeUnprocessable(errors.New("dismissal reason must not be blank"))
	}

	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.dismiss_skeptic_finding")
	defer span.End()
	span.SetAttributes(
		attribute.String("highbay.change_id", p.ChangeID),
		attribute.String("highbay.finding_id", p.FindingID),
	)

	c.mu.Lock()
	record, exists, err := c.cards.load(p.ChangeID)
	if err != nil {
		c.mu.Unlock()
		span.RecordError(err)
		span.SetStatus(codes.Error, "load change card")
		return nil, err
	}
	if !exists {
		c.mu.Unlock()
		return nil, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", p.ChangeID))
	}
	if record.owner != principal.ID {
		c.mu.Unlock()
		return nil, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of change_id %q", principal.ID, p.ChangeID))
	}
	if err := checkLatestRevision(record, p.RequestRevision); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if record.proposed == nil && record.card.Status == StatusConfirmed {
		c.mu.Unlock()
		return nil, genhighbay.MakeConflict(errors.New(
			"this Change Card revision is already confirmed; ask the Architect to propose a new revision before dismissing findings",
		))
	}

	var findings []*genhighbay.SkepticFindingItem
	if record.proposed != nil {
		findings = cloneSkepticFindings(record.proposed.skepticFindings)
	} else {
		findings = cloneSkepticFindings(record.skepticFindings)
	}
	found := false
	for _, f := range findings {
		if f.ID == p.FindingID {
			if f.Status != "needs_decision" {
				c.mu.Unlock()
				return nil, genhighbay.MakeUnprocessable(fmt.Errorf("skeptic finding %q has status %q; only needs_decision findings require dismissal", p.FindingID, f.Status))
			}
			r := reason
			f.DismissedReason = &r
			found = true
			break
		}
	}
	if !found {
		c.mu.Unlock()
		return nil, genhighbay.MakeNotFound(fmt.Errorf("unknown skeptic finding %q on change_id %q", p.FindingID, p.ChangeID))
	}

	if record.proposed != nil {
		record.proposed.skepticFindings = findings
	} else {
		record.skepticFindings = findings
	}
	if err := c.cards.save(record); err != nil {
		c.mu.Unlock()
		span.RecordError(err)
		span.SetStatus(codes.Error, "save skeptic dismissal")
		return nil, err
	}
	c.mu.Unlock()

	return c.changeResult(ctx, record)
}

// applyRevisionStudioTransitions carries forward Skeptic findings, verifies
// pending Decision Option transitions from their answered StructuralSnapshot to
// next, and detects superseded Decisions when revise_change saves a new revision.
func applyRevisionStudioTransitions(prior storedRevision, next *storedRevision, refreshed bool) {
	next.verifiedTransitions = slices.Clone(prior.verifiedTransitions)
	pendingChecks := maps.Clone(prior.pendingOptionChecks)
	carriedFindings := cloneSkepticFindings(prior.skepticFindings)

	if next.systemEval == nil {
		next.skepticStatus = prior.skepticStatus
		next.skepticFindings = carriedFindings
		next.decisionAnswers = cloneDecisionAnswers(prior.decisionAnswers)
		next.pendingOptionChecks = pendingChecks
		return
	}

	if refreshed {
		for _, f := range carriedFindings {
			if targetKeyChangedOrRemoved(prior.systemEval, next.systemEval, f.TargetKey) {
				f.StaleTarget = true
			}
		}
	}
	linkSkepticFindingsToDecisions(carriedFindings, next.systemEval.Decisions)
	next.skepticFindings = carriedFindings

	var priorDecisions []*genhighbay.StudioDecisionItem
	if prior.systemEval != nil {
		priorDecisions = prior.systemEval.Decisions
	}
	nextDecisions := next.systemEval.Decisions

	verifiedKeys := make(map[string]bool, len(next.verifiedTransitions))
	for _, vt := range next.verifiedTransitions {
		verifiedKeys[vt.DecisionKey] = true
	}

	updatedAnswers := make([]*genhighbay.DecisionAnswerStateItem, 0, len(prior.decisionAnswers))
	for _, oldAns := range prior.decisionAnswers {
		ans := cloneSingleDecisionAnswer(oldAns)
		nextDec := findDecision(nextDecisions, ans.DecisionKey)
		if nextDec == nil {
			delete(pendingChecks, ans.DecisionKey)
			continue
		}
		priorDec := findDecision(priorDecisions, ans.DecisionKey)

		if ans.Status == decisionStatusPendingArchitect || ans.Status == decisionStatusDraft {
			pending, hasPending := pendingChecks[ans.DecisionKey]
			if !hasPending && prior.systemEval != nil && priorDec != nil {
				if priorOpt := findDecisionOption(priorDec.Options, ans.Answer); priorOpt != nil && !priorOpt.Draft && !priorOpt.NoStructuralChange {
					pending = pendingDecisionOptionCheck{
						FlowKey:     priorDec.FlowKey,
						Expectation: optionExpectationFromItem(priorDec.FlowKey, priorOpt),
						Before:      prior.systemEval.Structural,
					}
					hasPending = true
				}
			}
			nextOpt := findDecisionOption(nextDec.Options, ans.Answer)

			switch {
			case refreshed && hasPending:
				diags := designeval.VerifyOptionTransition(
					ans.DecisionKey,
					pending.Expectation,
					pending.Before,
					next.systemEval.Structural,
				)
				if len(diags) == 0 {
					verRev := next.card.RequestRevision
					ans.Status = decisionStatusConfirmed
					ans.VerifiedAtRevision = &verRev
					ans.SupersededBy = nil
					delete(pendingChecks, ans.DecisionKey)
					verifiedKeys[ans.DecisionKey] = true
					next.verifiedTransitions = append(next.verifiedTransitions, designeval.VerifiedDecisionTransition{
						DecisionKey: ans.DecisionKey,
						Expectation: pending.Expectation,
						Before:      pending.Before,
						After:       next.systemEval.Structural,
					})
				} else {
					appendOptionMismatchDiagnostics(next.systemEval, diags)
					ans.Status = decisionStatusPendingArchitect
					if pendingChecks == nil {
						pendingChecks = make(map[string]pendingDecisionOptionCheck, 1)
					}
					pendingChecks[ans.DecisionKey] = pending
				}
			case !hasPending && nextOpt != nil && !nextOpt.Draft && nextOpt.NoStructuralChange:
				verRev := next.card.RequestRevision
				ans.Status = decisionStatusConfirmed
				ans.VerifiedAtRevision = &verRev
				ans.SupersededBy = nil
			case !hasPending && priorDec != nil && !sameDecisionPromptAndOptions(priorDec, nextDec):
				ans.Status = decisionStatusOptionsUpdated
			}
		} else if ans.Status == decisionStatusConfirmed {
			if !verifiedKeys[ans.DecisionKey] && findDecisionOption(nextDec.Options, ans.Answer) == nil {
				ans.Status = decisionStatusOptionsUpdated
				ans.VerifiedAtRevision = nil
			}
		} else if priorDec != nil && !sameDecisionPromptAndOptions(priorDec, nextDec) {
			ans.Status = decisionStatusOptionsUpdated
		}
		updatedAnswers = append(updatedAnswers, ans)
	}

	if len(next.verifiedTransitions) > 0 {
		superseded := designeval.FindSupersededDecisions(next.verifiedTransitions, next.systemEval.Structural)
		for _, ans := range updatedAnswers {
			if ans.Status == decisionStatusConfirmed {
				if by, ok := superseded[ans.DecisionKey]; ok {
					s := by
					ans.Status = decisionStatusSuperseded
					ans.SupersededBy = &s
				}
			}
		}
	}
	next.decisionAnswers = updatedAnswers
	if len(pendingChecks) > 0 {
		next.pendingOptionChecks = pendingChecks
	} else {
		next.pendingOptionChecks = nil
	}

	switch {
	case !isCompleteStudioDraft(next.systemEval):
		next.skepticStatus = skepticStatusDidNotRun
	case prior.skepticStatus == "" || prior.skepticStatus == skepticStatusDidNotRun || !isCompleteStudioDraft(prior.systemEval):
		next.skepticStatus = skepticStatusPending
	case refreshed && skepticTriggerChanged(prior.systemEval, next.systemEval):
		next.skepticStatus = skepticStatusPending
	default:
		next.skepticStatus = prior.skepticStatus
	}
	if next.card != nil && next.skepticStatus != "" {
		s := next.skepticStatus
		next.card.SkepticStatus = &s
	}
}

// studioCardVersionDigest hashes the Studio-specific fields of record for
// ChangeList.Version so wait_for_changes wakes the browser on Studio updates.
func studioCardVersionDigest(record storedChangeCard) (string, error) {
	payload := studioCardVersionPayload{
		ChangeID:        record.card.ChangeID,
		SkepticStatus:   record.skepticStatus,
		SkepticFindings: record.skepticFindings,
		DecisionAnswers: record.decisionAnswers,
		DiagramLayouts:  record.diagramLayouts,
	}
	if record.proposed != nil {
		payload.ProposedSkepticStatus = record.proposed.skepticStatus
		payload.ProposedSkepticFindings = record.proposed.skepticFindings
		payload.ProposedDecisionAnswers = record.proposed.decisionAnswers
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// classifyDecisionAnswer computes the initial DecisionAnswerStateItem status,
// verified_at_revision pointer, optional pendingDecisionOptionCheck for
// multi-revision verification, and whether the Architect must be notified.
func classifyDecisionAnswer(
	record storedChangeCard,
	latest storedRevision,
	decision *genhighbay.StudioDecisionItem,
	seenRevision, answer string,
) (
	status string,
	verifiedAt *string,
	pendingCheck *pendingDecisionOptionCheck,
	notifyArchitect bool,
	seenErr error,
) {
	latestRev := latest.card.RequestRevision
	if seenRevision != latestRev {
		_, knownInTargets := record.revisionTargets[seenRevision]
		_, knownInDecOpts := record.revisionDecisionOptions[seenRevision]
		known := knownInTargets || knownInDecOpts ||
			record.card.RequestRevision == seenRevision ||
			slices.Contains(record.revisionOrder, seenRevision)
		if !known {
			return "", nil, nil, false, fmt.Errorf(
				"seen_revision %q does not belong to change_id %q",
				seenRevision, record.card.ChangeID,
			)
		}
		unchanged := false
		if seenOpts, ok := record.revisionDecisionOptions[seenRevision]; ok {
			latestOpts := decisionOptionsFingerprints(latest.systemEval)
			seenDigest := seenOpts[decision.Key]
			unchanged = seenDigest != "" && seenDigest == latestOpts[decision.Key]
		} else if record.card.RequestRevision == seenRevision && record.systemEval != nil {
			if seenDec := findDecision(record.systemEval.Decisions, decision.Key); seenDec != nil {
				unchanged = sameDecisionPromptAndOptions(seenDec, decision)
			}
		}
		if !unchanged {
			return decisionStatusOptionsUpdated, nil, nil, false, nil
		}
	}

	matched := findDecisionOption(decision.Options, answer)
	switch {
	case matched != nil && !matched.Draft && matched.NoStructuralChange:
		rev := latestRev
		return decisionStatusConfirmed, &rev, nil, false, nil
	case matched != nil && matched.Draft:
		return decisionStatusDraft, nil, nil, true, nil
	case matched != nil && !matched.Draft:
		return decisionStatusPendingArchitect, nil, &pendingDecisionOptionCheck{
			FlowKey:     decision.FlowKey,
			Expectation: optionExpectationFromItem(decision.FlowKey, matched),
			Before:      latest.systemEval.Structural,
		}, true, nil
	default:
		return decisionStatusPendingArchitect, nil, nil, true, nil
	}
}

// setPendingOptionCheck updates or clears key in in without mutating callers' maps.
func setPendingOptionCheck(
	in map[string]pendingDecisionOptionCheck,
	key string,
	check *pendingDecisionOptionCheck,
) map[string]pendingDecisionOptionCheck {
	out := maps.Clone(in)
	if check == nil {
		delete(out, key)
		if len(out) == 0 {
			return nil
		}
		return out
	}
	if out == nil {
		out = make(map[string]pendingDecisionOptionCheck, 1)
	}
	out[key] = *check
	return out
}

// jsonFingerprint returns the SHA-256 hex digest of v's JSON encoding.
func jsonFingerprint(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// optionExpectationFromItem converts a StudioDecisionOptionItem into a
// designeval.OptionExpectation for VerifyOptionTransition.
func optionExpectationFromItem(flowKey string, opt *genhighbay.StudioDecisionOptionItem) designeval.OptionExpectation {
	deltas := make([]designeval.OptionDeltaSpec, 0, len(opt.Deltas))
	for _, d := range opt.Deltas {
		if d == nil {
			continue
		}
		deltas = append(deltas, designeval.OptionDeltaSpec{
			Kind:          d.Op,
			TargetKey:     d.Target,
			SecondaryKey:  derefStr(d.Detail),
			ContainerKind: derefStr(d.ContainerKind),
			Transport:     derefStr(d.Transport),
			Operation:     derefStr(d.Operation),
		})
	}
	return designeval.OptionExpectation{
		FlowKey:            flowKey,
		OptionLabel:        opt.Label,
		Draft:              opt.Draft,
		NoStructuralChange: opt.NoStructuralChange,
		Deltas:             deltas,
	}
}

// appendOptionMismatchDiagnostics appends option_mismatch diagnostics onto sysEval.
func appendOptionMismatchDiagnostics(
	sysEval *designeval.SystemEvaluation,
	diags []designeval.OptionDiagnostic,
) {
	if sysEval == nil || len(diags) == 0 {
		return
	}
	for _, d := range diags {
		target := d.TargetKey
		item := &genhighbay.StudioDesignDiagnosticItem{
			Code:    designeval.CodeOptionMismatch,
			Message: d.Message,
		}
		if target != "" {
			item.TargetKey = &target
		}
		sysEval.Diagnostics = append(sysEval.Diagnostics, item)
	}
	if sysEval.Outcome == designeval.OutcomeSucceeded {
		sysEval.Outcome = designeval.OutcomeSucceededWithDiagnostics
	}
}

// findDecision returns the StudioDecisionItem with key, or nil when absent.
func findDecision(decisions []*genhighbay.StudioDecisionItem, key string) *genhighbay.StudioDecisionItem {
	for _, d := range decisions {
		if d != nil && d.Key == key {
			return d
		}
	}
	return nil
}

// findDecisionOption returns the StudioDecisionOptionItem matching label, or nil.
func findDecisionOption(
	options []*genhighbay.StudioDecisionOptionItem,
	label string,
) *genhighbay.StudioDecisionOptionItem {
	for _, o := range options {
		if o != nil && o.Label == label {
			return o
		}
	}
	return nil
}

// sameDecisionPromptAndOptions reports whether two Decision declarations expose
// identical prompts and option contracts.
func sameDecisionPromptAndOptions(a, b *genhighbay.StudioDecisionItem) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Prompt != b.Prompt || len(a.Options) != len(b.Options) {
		return false
	}
	for i := range a.Options {
		if !reflect.DeepEqual(a.Options[i], b.Options[i]) {
			return false
		}
	}
	return true
}

// upsertDecisionAnswer replaces an existing answer for item.DecisionKey or
// appends item in order.
func upsertDecisionAnswer(
	existing []*genhighbay.DecisionAnswerStateItem,
	item *genhighbay.DecisionAnswerStateItem,
) []*genhighbay.DecisionAnswerStateItem {
	out := cloneDecisionAnswers(existing)
	for i, cur := range out {
		if cur != nil && cur.DecisionKey == item.DecisionKey {
			out[i] = cloneSingleDecisionAnswer(item)
			return out
		}
	}
	return append(out, cloneSingleDecisionAnswer(item))
}

// cloneDecisionAnswers deep-copies a slice of DecisionAnswerStateItem pointers.
func cloneDecisionAnswers(in []*genhighbay.DecisionAnswerStateItem) []*genhighbay.DecisionAnswerStateItem {
	if len(in) == 0 {
		return nil
	}
	out := make([]*genhighbay.DecisionAnswerStateItem, 0, len(in))
	for _, item := range in {
		if item != nil {
			out = append(out, cloneSingleDecisionAnswer(item))
		}
	}
	return out
}

// cloneSingleDecisionAnswer deep-copies one DecisionAnswerStateItem.
func cloneSingleDecisionAnswer(in *genhighbay.DecisionAnswerStateItem) *genhighbay.DecisionAnswerStateItem {
	cp := *in
	if in.VerifiedAtRevision != nil {
		s := *in.VerifiedAtRevision
		cp.VerifiedAtRevision = &s
	}
	if in.SupersededBy != nil {
		s := *in.SupersededBy
		cp.SupersededBy = &s
	}
	return &cp
}
