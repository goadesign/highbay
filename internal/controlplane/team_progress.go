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
		build    *BuildIdentity
		changeID *string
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
	progress := &genhighbay.TeamRoleProgress{
		ChangeID:  changeID,
		Stage:     p.Stage,
		Headline:  strings.TrimSpace(p.Headline),
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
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
