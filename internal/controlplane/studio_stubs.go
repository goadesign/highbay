// This file provides the Wave 1.5 Studio endpoint stubs on *ControlPlane;
// Slice 2B-1 replaces these stubs with full 4-layer SystemEvaluation storage,
// seen_revision Decision resolution, Skeptic carry-forward, and layout persistence.
package controlplane

import (
	"context"
	"errors"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// GetStudioSnapshot returns the baseline 4-layer Studio snapshot stub for
// repository HEAD or an owned Change Card revision.
func (c *ControlPlane) GetStudioSnapshot(
	ctx context.Context, p *genhighbay.GetStudioSnapshotPayload,
) (*genhighbay.StudioSnapshotResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_studio_snapshot")
	defer span.End()

	subjectKind := "repository_head"
	var changeID, requestRev *string
	skepticStatus := "pending"
	var skepticFindings []*genhighbay.SkepticFindingItem

	if p != nil && p.ChangeID != nil && *p.ChangeID != "" {
		c.mu.RLock()
		stored, err := c.ownedCard(principal, *p.ChangeID)
		c.mu.RUnlock()
		if err != nil {
			return nil, err
		}
		id := stored.card.ChangeID
		changeID = &id
		targetCard := stored.card
		if p.RequestRevision != nil && *p.RequestRevision != "" {
			switch {
			case *p.RequestRevision == stored.card.RequestRevision:
				targetCard = stored.card
			case stored.proposed != nil && *p.RequestRevision == stored.proposed.card.RequestRevision:
				targetCard = stored.proposed.card
			default:
				return nil, genhighbay.MakeConflict(errors.New("request_revision is neither the revision in force nor the waiting proposal"))
			}
		} else if stored.proposed != nil {
			targetCard = stored.proposed.card
		}
		rev := targetCard.RequestRevision
		requestRev = &rev
		if targetCard.Status == StatusConfirmed {
			subjectKind = "confirmed"
		} else {
			subjectKind = "proposal"
		}
		if targetCard.SkepticStatus != nil {
			skepticStatus = *targetCard.SkepticStatus
		}
		skepticFindings = targetCard.SkepticFindings
	}
	if skepticFindings == nil {
		skepticFindings = []*genhighbay.SkepticFindingItem{}
	}

	return &genhighbay.StudioSnapshotResult{
		SubjectKind:         subjectKind,
		ChangeID:            changeID,
		RequestRevision:     requestRev,
		HeadVerified:        false,
		RefreshState:        "none",
		Stale:               false,
		Diagnostics:         []*genhighbay.StudioDesignDiagnosticItem{},
		ModelJSON:           "",
		LayoutJSON:          "{}",
		BaselineLayoutDirty: false,
		Areas:               []*genhighbay.StudioAreaItem{},
		Flows:               []*genhighbay.StudioFlowItem{},
		Decisions:           []*genhighbay.StudioDecisionItem{},
		DecisionAnswers:     []*genhighbay.DecisionAnswerStateItem{},
		SkepticStatus:       skepticStatus,
		SkepticFindings:     skepticFindings,
		TraceTicks:          []*genhighbay.TraceTickItem{},
		ServiceContracts:    []*genhighbay.StudioServiceContractItem{},
		PulseStreams:        []*genhighbay.StudioPulseStreamItem{},
		PulsePools:          []*genhighbay.StudioPulsePoolItem{},
		DesignDocs: &genhighbay.StudioDesignDocsItem{
			Files:           []string{},
			HasModularIndex: false,
			ServiceDocs:     map[string]string{},
			DecisionDocs:    map[string]string{},
			Refs:            []*genhighbay.StudioDesignDocRefItem{},
			MarkdownFiles:   map[string]string{},
			SourceFiles:     map[string]string{},
		},
	}, nil
}

// AnswerDecision validates Change Card ownership and refuses until Slice 2B-1
// wires revision-bound Decision answers.
func (c *ControlPlane) AnswerDecision(
	ctx context.Context, p *genhighbay.AnswerDecisionPayload,
) (*genhighbay.StudioSnapshotResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.answer_decision")
	defer span.End()

	c.mu.RLock()
	_, err := c.ownedCard(principal, p.ChangeID)
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	return nil, genhighbay.MakeUnprocessable(errors.New("Studio Decision answers are not yet enabled on this server"))
}

// DismissSkepticFinding validates Change Card ownership and refuses until
// Slice 2B-1 wires Skeptic finding dismissals.
func (c *ControlPlane) DismissSkepticFinding(
	ctx context.Context, p *genhighbay.DismissSkepticFindingPayload,
) (*genhighbay.ChangeCardResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.dismiss_skeptic_finding")
	defer span.End()

	c.mu.RLock()
	_, err := c.ownedCard(principal, p.ChangeID)
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	return nil, genhighbay.MakeUnprocessable(errors.New("Skeptic finding dismissal is not yet enabled on this server"))
}

// SubmitDesignReview validates Change Card ownership and refuses until Slice
// 2B-1 wires Skeptic finding carry-forward storage.
func (c *ControlPlane) SubmitDesignReview(
	ctx context.Context, p *genhighbay.SubmitDesignReviewPayload,
) (*genhighbay.SubmitDesignReviewResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.submit_design_review")
	defer span.End()

	c.mu.RLock()
	_, err := c.ownedCard(principal, p.ChangeID)
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	return nil, genhighbay.MakeUnprocessable(errors.New("Skeptic design review storage is not yet enabled on this server"))
}

// SaveDiagramLayout validates optional Change Card ownership and refuses until
// Slice 2B-1 wires Change Card and baseline layout persistence.
func (c *ControlPlane) SaveDiagramLayout(
	ctx context.Context, p *genhighbay.SaveDiagramLayoutPayload,
) (*genhighbay.SaveDiagramLayoutResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.save_diagram_layout")
	defer span.End()

	if p.ChangeID != nil && *p.ChangeID != "" {
		c.mu.RLock()
		_, err := c.ownedCard(principal, *p.ChangeID)
		c.mu.RUnlock()
		if err != nil {
			return nil, err
		}
	}
	return nil, genhighbay.MakeUnprocessable(errors.New("Studio diagram layout saving is not yet enabled on this server"))
}

// WriteBaselineLayout refuses until Slice 2B-1 wires clean-worktree writing to
// diagram/layout.json.
func (c *ControlPlane) WriteBaselineLayout(ctx context.Context) (*genhighbay.WriteBaselineLayoutResult, error) {
	if _, ok := PrincipalFromContext(ctx); !ok {
		return nil, errors.New("authenticated principal is required")
	}
	_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.write_baseline_layout")
	defer span.End()

	return nil, genhighbay.MakeUnprocessable(errors.New("No unwritten baseline layout changes exist."))
}
