// This file accepts live progress checklists from authenticated coding agents
// and forwards them to the project team observer for the browser workspace.
package controlplane

import (
	"context"
	"errors"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// ReportProgress publishes the calling agent's live work headline and ordered
// checklist for the browser workspace. Highbay derives the calling role and
// handle from authentication and binds worker updates to the current open build.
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
	var build *BuildIdentity
	if principal.Kind == CallerBuilder || principal.Kind == CallerTestWriter {
		c.mu.RLock()
		if open, found, err := c.cards.loadOpenBuild(); err == nil && found {
			build = &BuildIdentity{ChangeID: open.ChangeID, StartedAt: open.StartedAt}
		}
		c.mu.RUnlock()
	}
	progress := &genhighbay.TeamRoleProgress{
		ChangeID:  p.ChangeID,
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
