// This file owns the agreement selection that starts or changes a target.
package controlplane

import (
	"context"
	"errors"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// AddToBuild accepts the exact ordered prefix the owner saw. The first
// build and changes to an existing build pin the same agreement references.
func (c *ControlPlane) AddToBuild(
	ctx context.Context, p *genhighbay.AddToBuildPayload,
) (*genhighbay.BuildTargetProgress, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	principal, _ := PrincipalFromContext(ctx)
	if len(p.Agreements) == 0 {
		return nil, genhighbay.MakeUnprocessable(errors.New("Choose at least one ready agreement."))
	}
	agreements := buildAgreements(p.Agreements)
	if err := validateBuildAgreements(agreements); err != nil {
		return nil, genhighbay.MakeConflict(err)
	}
	if first, ok := p.Base.AsNoOpenBuild(); ok {
		if replay, err := c.replayedAddition(ctx, team, "", agreements); replay != nil || err != nil {
			return replay, err
		}
		last := agreements[len(agreements)-1]
		started, err := c.startBuild(ctx, &genhighbay.StartBuildPayload{
			ChangeID: last.ChangeID, RequestRevision: last.RequestRevision, Choices: first.Choices,
		}, agreements)
		if err != nil {
			return nil, buildAdditionError(err)
		}
		if started.Build.TargetProgress != nil {
			return started.Build.TargetProgress, nil
		}
		// A saved setup may have stopped before the legacy start's team reply.
		return c.replayedAddition(ctx, team, "", agreements)
	}
	base, ok := p.Base.AsCurrentTarget()
	if !ok {
		return nil, genhighbay.MakeUnprocessable(errors.New("Choose the current target, or start a build when none is open."))
	}
	if replay, err := c.replayedAddition(ctx, team, string(base.TargetID), agreements); replay != nil || err != nil {
		return replay, err
	}
	return c.addToOpenBuild(ctx, team, principal, string(base.TargetID), agreements)
}

// checkReadyAgreements compares the request with the same exact ordered
// prefix the workspace displays. The caller holds the card lock.
func (c *ControlPlane) checkReadyAgreements(
	principal Principal, selected []buildAgreement, held *genhighbay.StartedBuild,
) error {
	for _, reference := range selected {
		if _, err := c.buildableCard(principal, reference.ChangeID, reference.RequestRevision); err != nil {
			return err
		}
	}
	records, _, err := c.cards.scan()
	if err != nil {
		return err
	}
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	records = slices.DeleteFunc(records, func(record storedChangeCard) bool { return record.owner != principal.ID })
	planned, err := projectAgreements(records, state, held)
	if err != nil {
		return err
	}
	ready := buildAgreements(planned.Ready)
	if len(selected) <= len(ready) && slices.Equal(selected, ready[:len(selected)]) {
		return nil
	}
	for _, agreement := range buildAgreements(planned.Preparing) {
		if slices.Contains(selected, agreement) {
			return genhighbay.MakeUnprocessable(errors.New("The selected design must be reconciled with the earlier agreements before it can enter this build."))
		}
	}
	return genhighbay.MakeConflict(errors.New("Review the current ready agreements, then choose their first changes in order."))
}

// addToOpenBuild saves a successor before any ref moves. Pending targets may
// have their own successors, so the comparison always uses the last accepted
// target even when workers still occupy its predecessor.
func (c *ControlPlane) addToOpenBuild(
	ctx context.Context, team Team, principal Principal, targetID string, agreements []buildAgreement,
) (*genhighbay.BuildTargetProgress, error) {
	accepted, finish, err := c.admitBuildStart(ctx)
	if err != nil {
		return nil, err
	}
	transition, err := c.acceptAddedAgreements(principal, targetID, agreements)
	if err != nil {
		finish()
		return nil, err
	}
	go c.prepareAcceptedTargets(accepted, finish, team)
	return c.readBuildTarget(ctx, team, transition.ID)
}

// acceptAddedAgreements updates one project build record after checking both
// the base target and the agreements against current state.
func (c *ControlPlane) acceptAddedAgreements(
	principal Principal, targetID string, agreements []buildAgreement,
) (buildTargetTransition, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, err := c.buildAtTarget(targetID)
	if err != nil {
		return buildTargetTransition{}, err
	}
	if err := c.checkReadyAgreements(principal, agreements, nil); err != nil {
		return buildTargetTransition{}, err
	}
	last := agreements[len(agreements)-1]
	record, err := c.buildableCard(principal, last.ChangeID, last.RequestRevision)
	if err != nil {
		return buildTargetTransition{}, err
	}
	id, err := newStudioAttemptID()
	if err != nil {
		return buildTargetTransition{}, genhighbay.MakeUnavailable(err)
	}
	base := saved.newestAcceptedTarget()
	target := buildTargetTransition{
		buildTarget: buildTarget{
			ID: id, Agreements: addAgreementMembers(base.Agreements, agreements),
			DesignCommit: record.designCommit, ProjectCommit: base.ProjectCommit, ProjectBranch: base.ProjectBranch,
			Cause: buildTargetAgreement,
		},
		PredecessorID: base.ID,
	}
	saved.PendingTargets = append(saved.PendingTargets, target)
	saved.TargetSetup = buildTargetSetup{State: "preparing"}
	if err := c.cards.saveOpenBuild(saved); err != nil {
		return buildTargetTransition{}, genhighbay.MakeUnavailable(err)
	}
	return target, nil
}

// addAgreementMembers incorporates selected revisions in their design order.
// A replacement removes the old revision and any dependent suffix.
func addAgreementMembers(base, selected []buildAgreement) []buildAgreement {
	members := slices.Clone(base)
	for _, agreement := range selected {
		members = append(prefixBeforeChange(members, agreement.ChangeID), agreement)
	}
	return members
}

// replayedAddition recognizes the already accepted target for a repeated Add.
func (c *ControlPlane) replayedAddition(
	ctx context.Context, team Team, predecessorID string, selected []buildAgreement,
) (*genhighbay.BuildTargetProgress, error) {
	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil {
		c.mu.RUnlock()
		return nil, err
	}
	active, err := c.activeBuildFound(saved, found)
	c.mu.RUnlock()
	if err != nil || !active {
		return nil, err
	}
	var previous buildTarget
	for _, target := range saved.Targets {
		if target.Cause == buildTargetAgreement && previous.ID == predecessorID &&
			slices.Equal(target.Agreements, addAgreementMembers(previous.Agreements, selected)) &&
			saved.newestAcceptedTarget().ID == target.ID {
			return c.readBuildTarget(ctx, team, target.ID)
		}
		previous = target.buildTarget
	}
	for _, target := range saved.PendingTargets {
		if target.Cause == buildTargetAgreement && previous.ID == predecessorID &&
			slices.Equal(target.Agreements, addAgreementMembers(previous.Agreements, selected)) &&
			saved.newestAcceptedTarget().ID == target.ID {
			return c.readBuildTarget(ctx, team, target.ID)
		}
		previous = target.buildTarget
	}
	return nil, nil
}

// isOpenTarget distinguishes a build taking work from one already closed.
func isOpenTarget(progress *genhighbay.StartedBuild) bool {
	return progress != nil && progress.Taking.Kind() != genhighbay.BuildDispositionKindMerged &&
		progress.Taking.Kind() != genhighbay.BuildDispositionKindDropped
}

// buildAdditionError maps start refusals to errors declared by Add to build.
func buildAdditionError(err error) error {
	var targetChanged *genhighbay.BuildTargetChanged
	var named interface{ GoaErrorName() string }
	if errors.As(err, &targetChanged) {
		return targetChanged
	}
	if errors.As(err, &named) {
		switch named.GoaErrorName() {
		case "not_found", "conflict", "unprocessable", "unavailable":
			return err
		case "working_copy_busy", "design_changed_outside", "drafted_before_drop", "previous_change_open":
			return genhighbay.MakeConflict(err)
		}
	}
	return genhighbay.MakeUnavailable(err)
}
