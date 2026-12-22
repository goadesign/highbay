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
	transition, ended, err := c.setAsideAgreement(accepted, principal, agreement, p.From)
	if err != nil {
		finish()
		return nil, err
	}
	if transition {
		go c.prepareAcceptedTargets(accepted, finish, team)
	} else {
		defer finish()
		if ended != nil {
			c.stopFinishedBuildWorkers(accepted, team, *ended)
		}
	}
	return c.GetWorkspace(ctx, nil)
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
	return c.GetWorkspace(ctx, nil)
}

// setAsideAgreement writes the placement and any successor to the same record.
// A removed prerequisite sends its dependent suffix back for reconciliation.
func (c *ControlPlane) setAsideAgreement(
	ctx context.Context, principal Principal, agreement buildAgreement, from genhighbay.AgreementPlacement,
) (bool, *BuildIdentity, error) {
	workspace := c.currentWorkspaceDir()
	c.mu.Lock()
	defer c.mu.Unlock()
	record, err := c.ownedCard(principal, agreement.ChangeID)
	if err != nil {
		return false, nil, err
	}
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return false, nil, err
	}
	if slices.Contains(state.SetAside, agreement) {
		return false, nil, nil
	}
	if _, exists := record.agreementSummary(agreement.RequestRevision); !exists {
		return false, nil, genhighbay.MakeConflict(errors.New("The named revision is no longer an agreement in this placement."))
	}
	var target, observedMerge *buildTarget
	if state.Current != nil {
		target, observedMerge, _, err = c.observeTargetsInProject(ctx, workspace, *state.Current)
		if err != nil {
			return false, nil, err
		}
	}
	var ended *BuildIdentity
	transition := false
	if base, included := from.AsCurrentTarget(); included {
		if target == nil || target.ID != string(base.TargetID) || !slices.Contains(target.Agreements, agreement) {
			return false, nil, buildTargetChanged(target)
		}
		keep := target.Agreements[:slices.Index(target.Agreements, agreement)]
		if len(keep) == 0 {
			ended = &BuildIdentity{ChangeID: state.Current.ChangeID, StartedAt: state.Current.StartedAt}
			state.finishCurrentBuild(nil)
		} else {
			_, last, err := c.agreementRevision(keep[len(keep)-1])
			if err != nil {
				return false, nil, err
			}
			id, err := newStudioAttemptID()
			if err != nil {
				return false, nil, err
			}
			state.Current.PendingTargets = append(state.Current.PendingTargets, buildTargetTransition{
				PredecessorID: target.ID,
				buildTarget: buildTarget{
					ID: id, Agreements: slices.Clone(keep), DesignCommit: last.designCommit,
					ProjectCommit: target.ProjectCommit, ProjectBranch: target.ProjectBranch, Cause: buildTargetSetAside,
				},
			})
			state.Current.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_base"}
			transition = true
		}
	} else {
		if target != nil && slices.Contains(target.Agreements, agreement) {
			return false, nil, buildTargetChanged(target)
		}
		if (observedMerge != nil && slices.Contains(observedMerge.Agreements, agreement)) ||
			slices.ContainsFunc(state.Finished, func(build finishedBuild) bool {
				merged := build.mergedTarget()
				return merged != nil && slices.Contains(merged.Agreements, agreement)
			}) {
			return false, nil, genhighbay.MakeConflict(errors.New("This request revision has already merged."))
		}
		if record.agreedRevision() != agreement.RequestRevision {
			return false, nil, genhighbay.MakeConflict(errors.New("Review the current agreement before setting it aside."))
		}
	}
	state.SetAside = append(state.SetAside, agreement)
	return transition, ended, c.cards.saveProjectBuilds(state)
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
