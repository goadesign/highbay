// This file accepts live progress checklists from authenticated coding agents
// and forwards them to the project team observer for the browser workspace.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"
)

// ReportProgress saves the calling agent's work headline and ordered checklist
// for the browser workspace. Highbay derives the calling role and
// handle from authentication, binds build workers to their active build's
// changes, and rejects unknown or foreign change identifiers at entry.
func (c *ControlPlane) ReportProgress(
	ctx context.Context, p *genhighbay.ReportProgressPayload,
) (*genhighbay.TeamRoleProgress, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if c.team.Service == nil {
		return nil, genhighbay.MakeTeamUnavailable(errors.New("team progress is not configured on this server"))
	}
	var (
		work      *BuildWork
		changeID  *string
		openBuild buildFile
		openFound bool
	)
	c.mu.RLock()
	defer c.mu.RUnlock()
	if principal.Kind == CallerBuilder || principal.Kind == CallerTestWriter {
		open, found, err := c.cards.loadOpenBuild()
		if err != nil {
			return nil, err
		}
		openBuild, openFound = open, found
		if found {
			switch principal.Kind {
			case CallerBuilder:
				for _, slot := range open.WorkerSlots {
					if slot.Handle == principal.CallerID {
						work = open.builderWork(slot.Slot)
						break
					}
				}
			case CallerTestWriter:
				work = new(open.testWriterWork())
			}
			allowed := openBuildChangeIDs(open)
			if p.ChangeID != nil {
				requested := strings.TrimSpace(*p.ChangeID)
				if !slices.Contains(allowed, requested) {
					return nil, genhighbay.MakeUnprocessable(fmt.Errorf("change_id %q is not part of the active build", requested))
				}
				changeID = &requested
			} else if open.ChangeID != "" {
				id := open.ChangeID
				changeID = &id
			}
		} else if p.ChangeID != nil {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("change_id %q cannot be reported while no build is open", strings.TrimSpace(*p.ChangeID)))
		}
	} else {
		if p.ChangeID != nil {
			requested := strings.TrimSpace(*p.ChangeID)
			card, cardExists, err := c.cards.loadWorkflow(requested)
			if err != nil {
				return nil, err
			}
			allowed := cardExists && card.owner == principal.ID
			if !allowed {
				brief, briefExists, briefErr := c.cards.loadBrief(requested)
				if briefErr != nil {
					return nil, briefErr
				}
				allowed = briefExists && brief.Owner == principal.ID
			}
			if !allowed {
				return nil, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", requested))
			}
			changeID = &requested
		}
	}
	progress := &genhighbay.TeamRoleProgress{
		ChangeID: changeID,
		Stage:    p.Stage,
		Headline: strings.TrimSpace(p.Headline),
	}
	if p.NextStep != nil {
		next := strings.TrimSpace(*p.NextStep)
		if next != "" {
			progress.NextStep = &next
		}
	}
	if len(p.Steps) > 0 {
		progress.Steps = make([]*genhighbay.ProgressStep, 0, len(p.Steps))
		for _, step := range p.Steps {
			if step == nil {
				continue
			}
			item := &genhighbay.ProgressStep{
				Title:  strings.TrimSpace(step.Title),
				Status: step.Status,
			}
			if step.Detail != nil {
				detail := strings.TrimSpace(*step.Detail)
				if detail != "" {
					item.Detail = &detail
				}
			}
			progress.Steps = append(progress.Steps, item)
		}
	}
	_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.save_role_progress")
	defer span.End()
	err := c.team.Service.RecordRoleProgress(
		string(principal.Kind), principal.CallerID, principal.Program, principal.Terminal, progress, work,
	)
	// A refusal the method declares, such as a report from a session that no
	// longer runs the Architect, is an expected result the caller reads.
	var refusal *goa.ServiceError
	if errors.As(err, &refusal) {
		span.SetAttributes(attribute.String("progress.refused", refusal.Name))
		return nil, err
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "save role progress")
		return nil, errors.New("Highbay could not save the progress report. Try again later.")
	}
	bound := ""
	if changeID != nil {
		bound = *changeID
	}
	facts := c.progressMilestoneFacts(ctx, openBuild, openFound, bound)
	// The saved report stays the agent's own steps only: derived milestone
	// rows ride a copy returned to this caller, never the stored progress.
	result := *progress
	result.Milestones = c.derivedProgressMilestones(string(principal.Kind), principal.CallerID, bound, work, facts)
	return &result, nil
}

// builderWork names the exact current service slice, including a repair of that
// same service.
func (build buildFile) builderWork(slot int) *BuildWork {
	index := activeSliceIndexForSlot(build, slot)
	if index < 0 {
		return nil
	}
	work := build.workerWork()
	slice := build.Slices[index]
	work.ServiceKey = slice.ServiceKey
	work.BaseGeneration = slice.BaseGeneration
	// Repair reopens slices only after the whole candidate was checked. Every
	// later active slice belongs to that new round, including after its read.
	work.RepairRunID = build.LastRepairedRunID
	return &work
}

// testWriterWork distinguishes a new test report cycle within the same target.
func (build buildFile) testWriterWork() BuildWork {
	work := build.workerWork()
	work.ReportNumber = build.ReportNumber
	return work
}

// workerWork identifies the build and accepted target shared by both roles.
func (build buildFile) workerWork() BuildWork {
	work := BuildWork{BuildIdentity: BuildIdentity{ChangeID: build.ChangeID, StartedAt: build.StartedAt}}
	if target := build.newestAcceptedTarget(); target != nil {
		work.TargetID = target.ID
	}
	return work
}

// openBuildChangeIDs returns every saved change identifier belonging to build.
func openBuildChangeIDs(build buildFile) []string {
	var ids []string
	if build.ChangeID != "" {
		ids = append(ids, build.ChangeID)
	}
	if target := build.newestAcceptedTarget(); target != nil {
		for _, ag := range target.Agreements {
			if ag.ChangeID != "" && !slices.Contains(ids, ag.ChangeID) {
				ids = append(ids, ag.ChangeID)
			}
		}
	}
	return ids
}

// designProgressStage reports whether stage belongs to pre-agreement discovery,
// drafting, or review work rather than build, testing, verification, or fixing.
func designProgressStage(stage string) bool {
	switch stage {
	case "discovering", "designing", "reviewing":
		return true
	default:
		return false
	}
}

// completedProgressChecklist reports whether progress carries an explicit
// checklist whose steps are all finished ("done"). Reports with unfinished
// steps or no checklist remain visible so unstored post-agreement amendment
// drafting and plain work updates are never hidden.
func completedProgressChecklist(progress *genhighbay.TeamRoleProgress) bool {
	if progress == nil || len(progress.Steps) == 0 {
		return false
	}
	for _, step := range progress.Steps {
		if step == nil || step.Status != "done" {
			return false
		}
	}
	return true
}

// roleHasOpenDesign reports whether a saved Change Card still has open design
// or review work for role ("guide" or "skeptic"):
//   - an unconfirmed latest revision (including a newer proposal beside an
//     agreed card) keeps both Architect and Skeptic work open;
//   - an in-flight early-agreement review keeps Skeptic work open until its
//     report digest lands;
//   - a pending, applying, or attention-needing design update keeps Architect
//     work open until applied, cancelled, or resolved.
func roleHasOpenDesign(role string, record storedChangeCard) bool {
	if record.latest().card.Status == StatusNeedsConfirmation {
		return true
	}
	switch role {
	case "skeptic":
		return record.earlyAgreementReview.ProposalRevision != "" &&
			record.earlyAgreementReview.ReportDigest == ""
	case "guide":
		for _, update := range record.designUpdates {
			switch update.Item.Status.Kind() {
			case genhighbay.DesignUpdateStateKindPending,
				genhighbay.DesignUpdateStateKindApplying,
				genhighbay.DesignUpdateStateKindNeedsAttention:
				return true
			}
		}
	}
	return false
}

// retireSettledDesignWork clears completed Architect and Skeptic pre-agreement
// design progress checklists (discovering/designing/reviewing with every step
// done) and completed settled design operation labels from a freshly read
// TeamSnapshot once the bound Change Card has no open design or review work
// for that role. A Skeptic whose saved review is complete has its checklist
// retired whatever its steps say and whether or not design work is open: the
// saved review, not the model's last report, is the completion fact, and the
// derived "Review submitted" row is composed here from the loaded record so
// retiring the checklist cannot take the row with it. In-flight operations
// listed in pendingActivities (such as a running revise_change call on an
// already-confirmed card), unfinished checklists, plain headline-only
// reports, verification/build work, newer proposals, pending design updates,
// in-flight early-agreement Skeptic reviews, other active changes, pending
// briefs, and unbound work stay visible.
func retireSettledDesignWork(
	snapshot *genhighbay.TeamSnapshot, pendingActivities map[string]bool, records []storedChangeCard,
) {
	if snapshot == nil || len(records) == 0 {
		return
	}
	byID := make(map[string]storedChangeCard, len(records))
	for _, record := range records {
		if record.card != nil && record.card.ChangeID != "" {
			byID[record.card.ChangeID] = record
		}
	}
	if len(byID) == 0 {
		return
	}
	for _, role := range snapshot.Roles {
		if role == nil || (role.Role != "guide" && role.Role != "skeptic") {
			continue
		}
		if role.Role == "skeptic" {
			boundID := skepticBoundChangeID(role, byID)
			if record, ok := byID[boundID]; ok && skepticReviewComplete(record) {
				role.Progress = nil
				role.Milestones = []*genhighbay.ProgressMilestone{reviewSubmittedMilestone()}
				if role.ActiveChangeID != nil && *role.ActiveChangeID == boundID &&
					!pendingActivities[RoleActivityKey(role.Role, role.Handle)] {
					// The activity label retires with the checklist; the active
					// change stays, grouping the entry under the review's change.
					role.Activity = nil
					role.ActivitySince = nil
				}
			}
		}
		if role.Progress != nil &&
			role.Progress.ChangeID != nil &&
			designProgressStage(role.Progress.Stage) &&
			completedProgressChecklist(role.Progress) {
			if record, ok := byID[*role.Progress.ChangeID]; ok && !roleHasOpenDesign(role.Role, record) {
				role.Progress = nil
			}
		}
		if role.ActiveChangeID != nil &&
			role.Activity != nil &&
			!pendingActivities[RoleActivityKey(role.Role, role.Handle)] {
			if record, ok := byID[*role.ActiveChangeID]; ok && !roleHasOpenDesign(role.Role, record) {
				role.Activity = nil
				role.ActivitySince = nil
				role.ActiveChangeID = nil
			}
		}
	}
}

// retireSettledDesignWorkForRoles applies retireSettledDesignWork for GetTeam
// and ProjectStatus by loading only the distinct change IDs currently bound to
// Architect or Skeptic roles. The one exception is a Skeptic role with no
// checklist: its binding is the latest complete review's change, selected
// from every saved card, so that case scans the owner's full set.
// Unreadable card errors are recorded on OpenTelemetry spans without failing
// the whole team read, matching GetWorkspace's unreadable-card isolation so
// live team controls stay available when one Change Card file is damaged.
func (c *ControlPlane) retireSettledDesignWorkForRoles(
	ctx context.Context, snapshot *genhighbay.TeamSnapshot, pendingActivities map[string]bool,
) {
	if snapshot == nil {
		return
	}
	var ids []string
	scanForReview := false
	for _, role := range snapshot.Roles {
		if role == nil || (role.Role != "guide" && role.Role != "skeptic") {
			continue
		}
		if role.Role == "skeptic" {
			if role.Progress != nil && role.Progress.ChangeID != nil {
				if id := *role.Progress.ChangeID; id != "" && !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			} else {
				scanForReview = true
			}
		}
		if role.Progress != nil &&
			role.Progress.ChangeID != nil &&
			designProgressStage(role.Progress.Stage) &&
			completedProgressChecklist(role.Progress) {
			if id := *role.Progress.ChangeID; id != "" && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		if role.ActiveChangeID != nil &&
			role.Activity != nil &&
			!pendingActivities[RoleActivityKey(role.Role, role.Handle)] {
			if id := *role.ActiveChangeID; id != "" && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 && !scanForReview {
		return
	}
	type cardReadFailure struct {
		changeID string
		err      error
	}
	var readFailures []cardReadFailure
	c.mu.RLock()
	records := make([]storedChangeCard, 0, len(ids))
	loaded := make(map[string]bool, len(ids))
	for _, id := range ids {
		record, exists, err := c.cards.loadWorkflow(id)
		if err != nil {
			readFailures = append(readFailures, cardReadFailure{changeID: id, err: err})
			continue
		}
		if exists && record.owner == c.team.Owner {
			records = append(records, record)
			loaded[id] = true
		}
	}
	var scanErr error
	if scanForReview {
		var scanned []storedChangeCard
		scanned, _, scanErr = c.cards.scan()
		if scanErr == nil {
			for _, record := range scanned {
				if record.owner == c.team.Owner && record.card != nil && !loaded[record.card.ChangeID] {
					records = append(records, record)
					loaded[record.card.ChangeID] = true
				}
			}
		}
	}
	c.mu.RUnlock()
	if scanErr != nil {
		_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.scan_cards_for_roles")
		span.RecordError(scanErr)
		span.SetStatus(codes.Error, "scan Change Cards for team design status")
		span.End()
	}
	for _, failure := range readFailures {
		_, span := c.tracer("highbay/controlplane").Start(
			ctx,
			"highbay.controlplane.read_settled_design_card",
			trace.WithAttributes(attribute.String("highbay.change_id", failure.changeID)),
		)
		span.RecordError(failure.err)
		span.SetStatus(codes.Error, "read change card for team design status")
		span.End()
	}
	retireSettledDesignWork(snapshot, pendingActivities, records)
}
