// This file records the agreements the owner keeps outside the build.
package controlplane

import (
	"context"
	"errors"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// SetAsideChange retains the exact agreed revision while removing it from
// the waiting design order or the build that includes it.
func (c *ControlPlane) SetAsideChange(
	ctx context.Context, p *genhighbay.SetAsideChangePayload,
) (*genhighbay.WorkspaceOverview, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	principal, _ := PrincipalFromContext(ctx)
	agreement := buildAgreement{ChangeID: p.Agreement.ChangeID, RequestRevision: p.Agreement.RequestRevision}
	accepted, finish, err := c.admitBuildStart(ctx)
	if err != nil {
		return nil, err
	}
	if err := c.setAsideAgreement(principal, agreement, p.From); err != nil {
		finish()
		return nil, err
	}
	go c.prepareAcceptedTargets(accepted, finish, team)
	return c.GetWorkspace(ctx)
}

// RestoreSetAsideChange returns the exact saved agreement to the design list.
// Its earlier agreements must still match before it can enter a build.
func (c *ControlPlane) RestoreSetAsideChange(
	ctx context.Context, p *genhighbay.BuildAgreement,
) (*genhighbay.WorkspaceOverview, error) {
	if _, err := c.ownedTeam(ctx); err != nil {
		return nil, err
	}
	principal, _ := PrincipalFromContext(ctx)
	agreement := buildAgreement{ChangeID: p.ChangeID, RequestRevision: p.RequestRevision}
	if err := c.restoreAgreement(principal, agreement); err != nil {
		return nil, err
	}
	return c.GetWorkspace(ctx)
}

// setAsideAgreement writes the placement and any successor to the same record.
// A removed prerequisite sends its dependent suffix back for reconciliation.
func (c *ControlPlane) setAsideAgreement(principal Principal, agreement buildAgreement, from genhighbay.AgreementPlacement) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	record, err := c.ownedCard(principal, agreement.ChangeID)
	if err != nil {
		return err
	}
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	if slices.Contains(state.SetAside, agreement) {
		return nil
	}
	if _, exists := record.agreementSummary(agreement.RequestRevision); !exists {
		return genhighbay.MakeConflict(errors.New("The named revision is no longer an agreement in this placement."))
	}
	var target *buildTarget
	if state.Current != nil {
		active, err := c.activeBuildFound(*state.Current, true)
		if err != nil {
			return err
		}
		if active {
			target = state.Current.newestAcceptedTarget()
		}
	}
	if base, included := from.AsCurrentTarget(); included {
		if target == nil || target.ID != string(base.TargetID) || !slices.Contains(target.Agreements, agreement) {
			return buildTargetChanged(target)
		}
		keep := target.Agreements[:slices.Index(target.Agreements, agreement)]
		if len(keep) == 0 {
			state.finishCurrentBuild(false)
		} else {
			last, err := c.agreementRevision(keep[len(keep)-1])
			if err != nil {
				return err
			}
			id, err := newStudioAttemptID()
			if err != nil {
				return err
			}
			state.Current.PendingTargets = append(state.Current.PendingTargets, buildTargetTransition{
				PredecessorID: target.ID,
				buildTarget: buildTarget{
					ID: id, Agreements: slices.Clone(keep), DesignCommit: last.designCommit,
					ProjectCommit: target.ProjectCommit, ProjectBranch: target.ProjectBranch, Cause: buildTargetSetAside,
				},
			})
			state.Current.TargetSetup = buildTargetSetup{State: "preparing"}
		}
	} else {
		if target != nil && slices.Contains(target.Agreements, agreement) {
			return buildTargetChanged(target)
		}
		if record.agreedRevision() != agreement.RequestRevision {
			return genhighbay.MakeConflict(errors.New("Review the current agreement before setting it aside."))
		}
	}
	state.SetAside = append(state.SetAside, agreement)
	return c.cards.saveProjectBuilds(state)
}

// restoreAgreement releases the same saved placement the owner saw.
func (c *ControlPlane) restoreAgreement(principal Principal, agreement buildAgreement) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.ownedCard(principal, agreement.ChangeID); err != nil {
		return err
	}
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	index := slices.Index(state.SetAside, agreement)
	if index < 0 {
		return genhighbay.MakeConflict(errors.New("The named agreement is no longer set aside."))
	}
	state.SetAside = slices.Delete(state.SetAside, index, index+1)
	return c.cards.saveProjectBuilds(state)
}
