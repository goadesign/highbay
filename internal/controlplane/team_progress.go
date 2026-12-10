// This file accepts live progress checklists from authenticated coding agents
// and forwards them to the project team observer for the browser workspace.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// ReportProgress publishes the calling agent's live work headline and ordered
// checklist for the browser workspace. Highbay derives the calling role and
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
		build        *BuildIdentity
		changeID     *string
		alreadyClear bool
		settledCard  storedChangeCard
	)
	c.mu.RLock()
	if principal.Kind == CallerBuilder || principal.Kind == CallerTestWriter {
		open, found, err := c.cards.loadOpenBuild()
		c.mu.RUnlock()
		if err != nil {
			return nil, err
		}
		if found {
			build = &BuildIdentity{ChangeID: open.ChangeID, StartedAt: open.StartedAt}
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
			card, cardExists, err := c.cards.load(requested)
			if err != nil {
				c.mu.RUnlock()
				return nil, err
			}
			allowed := cardExists && card.owner == principal.ID
			if allowed && !changeHasOpenDesign(card) {
				alreadyClear = true
				settledCard = card
			}
			if !allowed {
				brief, briefExists, briefErr := c.cards.loadBrief(requested)
				c.mu.RUnlock()
				if briefErr != nil {
					return nil, briefErr
				}
				allowed = briefExists && brief.Owner == principal.ID
			} else {
				c.mu.RUnlock()
			}
			if !allowed {
				return nil, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", requested))
			}
			changeID = &requested
		} else {
			c.mu.RUnlock()
		}
	}
	updatedAt := time.Now().UTC()
	if alreadyClear && designProgressStage(p.Stage) {
		if cutoff, settled := c.designSettledCutoff(settledCard); settled && !updatedAt.After(cutoff) {
			// A post-agreement amendment report accepted within the same clock tick
			// as confirmation stays strictly newer than the settlement cutoff.
			updatedAt = cutoff.Add(time.Nanosecond)
		}
	}
	progress := &genhighbay.TeamRoleProgress{
		ChangeID:  changeID,
		Stage:     p.Stage,
		Headline:  strings.TrimSpace(p.Headline),
		UpdatedAt: updatedAt.Format(time.RFC3339Nano),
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
	c.team.Service.RecordRoleProgress(string(principal.Kind), principal.CallerID, progress, build)
	return progress, nil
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

// changeHasOpenDesign reports whether a saved Change Card still has open design
// work: an unconfirmed latest revision (including a newer proposal beside an
// agreed card) or a pending, applying, or attention-needing design update.
func changeHasOpenDesign(record storedChangeCard) bool {
	if record.latest().card.Status == StatusNeedsConfirmation {
		return true
	}
	for _, update := range record.designUpdates {
		switch update.Item.Status.Kind() {
		case genhighbay.DesignUpdateStateKindPending,
			genhighbay.DesignUpdateStateKindApplying,
			genhighbay.DesignUpdateStateKindNeedsAttention:
			return true
		}
	}
	return false
}

// markDesignSettled records the current UTC agreement, declined-revision, or
// merge time for each non-empty changeID so pre-settlement design reports and
// design operation labels retire while post-agreement amendment reports remain
// visible.
func (c *ControlPlane) markDesignSettled(changeIDs ...string) {
	now := time.Now().UTC()
	c.designWorkMu.Lock()
	defer c.designWorkMu.Unlock()
	if c.designSettledAt == nil {
		c.designSettledAt = make(map[string]time.Time)
	}
	for _, changeID := range changeIDs {
		if changeID == "" {
			continue
		}
		if prev := c.designSettledAt[changeID]; now.After(prev) {
			c.designSettledAt[changeID] = now
		}
	}
}

// designSettledCutoff returns the retirement cutoff for a saved card that has
// no open design work. Returns settled=false when open design work remains.
func (c *ControlPlane) designSettledCutoff(record storedChangeCard) (cutoff time.Time, settled bool) {
	if changeHasOpenDesign(record) {
		return time.Time{}, false
	}
	c.designWorkMu.RLock()
	at := c.designSettledAt[record.card.ChangeID]
	c.designWorkMu.RUnlock()
	if !at.IsZero() {
		return at, true
	}
	return record.savedAt, true
}

// retireSettledDesignWork removes pre-settlement Architect and Skeptic design
// progress checklists and design operation labels from snapshot once their
// bound change has no open design work. Post-settlement amendment reports,
// newer proposals, pending design updates, verification/build reports, other
// active changes, and unbound work pass through unchanged.
func (c *ControlPlane) retireSettledDesignWork(
	snapshot *genhighbay.TeamSnapshot, records []storedChangeCard,
) {
	if snapshot == nil || len(records) == 0 {
		return
	}
	cutoffs := make(map[string]time.Time, len(records))
	for _, record := range records {
		if cutoff, settled := c.designSettledCutoff(record); settled {
			cutoffs[record.card.ChangeID] = cutoff
		}
	}
	if len(cutoffs) == 0 {
		return
	}
	var copied bool
	for i, role := range snapshot.Roles {
		if role == nil || (role.Role != "guide" && role.Role != "skeptic") {
			continue
		}
		clearProgress := false
		if role.Progress != nil &&
			role.Progress.ChangeID != nil &&
			designProgressStage(role.Progress.Stage) {
			if cutoff, ok := cutoffs[*role.Progress.ChangeID]; ok {
				updatedAt, err := time.Parse(time.RFC3339Nano, role.Progress.UpdatedAt)
				if err != nil || cutoff.IsZero() || !updatedAt.After(cutoff) {
					clearProgress = true
				}
			}
		}
		clearActivity := false
		if role.ActiveChangeID != nil && role.Activity != nil {
			if cutoff, ok := cutoffs[*role.ActiveChangeID]; ok {
				tag := c.lookupDesignActivityTag(role.Role, role.Handle)
				if tag != nil &&
					tag.isDesign &&
					tag.changeID == *role.ActiveChangeID &&
					!tag.pending &&
					(cutoff.IsZero() || !tag.at.After(cutoff)) {
					clearActivity = true
				}
			}
		}
		if !clearProgress && !clearActivity {
			continue
		}
		if !copied {
			snapshot.Roles = slices.Clone(snapshot.Roles)
			copied = true
		}
		updated := *role
		if clearProgress {
			updated.Progress = nil
		}
		if clearActivity {
			updated.Activity = nil
			updated.ActivitySince = nil
			updated.ActiveChangeID = nil
		}
		snapshot.Roles[i] = &updated
	}
}

// retireSettledDesignWorkForRoles applies retireSettledDesignWork for GetTeam
// by loading only the distinct change IDs currently bound to Architect or
// Skeptic roles instead of scanning the entire card store.
func (c *ControlPlane) retireSettledDesignWorkForRoles(snapshot *genhighbay.TeamSnapshot) {
	if snapshot == nil {
		return
	}
	var ids []string
	for _, role := range snapshot.Roles {
		if role == nil || (role.Role != "guide" && role.Role != "skeptic") {
			continue
		}
		if role.Progress != nil && role.Progress.ChangeID != nil && designProgressStage(role.Progress.Stage) {
			if id := *role.Progress.ChangeID; id != "" && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		if role.ActiveChangeID != nil && role.Activity != nil {
			if id := *role.ActiveChangeID; id != "" && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return
	}
	c.mu.RLock()
	records := make([]storedChangeCard, 0, len(ids))
	for _, id := range ids {
		record, exists, err := c.cards.load(id)
		if err == nil && exists && record.owner == c.team.Owner {
			records = append(records, record)
		}
	}
	c.mu.RUnlock()
	c.retireSettledDesignWork(snapshot, records)
}
