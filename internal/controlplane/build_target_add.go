// This file owns the agreement selection that starts or changes a target.
package controlplane

import (
	"context"
	"errors"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// addedProgramHistory is what Git showed about an added agreement's existing
// programs before the card lock was taken, so other requests never wait for it.
type addedProgramHistory struct {
	// reviewed and commit are the two project commits that were compared.
	reviewed, commit string
	// refusal is the comparison's result, or why it could not finish.
	refusal error
}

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
	agreements := buildAgreements(p.Agreements)
	if err := validateBuildAgreements(agreements); err != nil {
		return nil, genhighbay.MakeConflict(err)
	}
	if first, ok := p.Base.AsNoOpenBuild(); ok {
		if replay, err := c.replayedAddition(ctx, team, "", agreements); replay != nil || err != nil {
			return replay, err
		}
		return c.startNumberedBuild(ctx, team, principal, agreements, first.Choices)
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
// prefix the workspace displays. A merge Git already shows counts only the
// agreements of its taken target. The caller holds the card lock.
func (c *ControlPlane) checkReadyAgreements(
	ctx context.Context, principal Principal, selected []buildAgreement, merge *buildMerge,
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
	provenance, _, err := c.cards.loadMadeFrom()
	if err != nil {
		return err
	}
	records = slices.DeleteFunc(records, func(record storedChangeCard) bool { return record.owner != principal.ID })
	planned, err := c.projectAgreements(ctx, records, state.withObservedMerge(merge), provenance)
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
	saved, err := c.acceptAddedAgreements(accepted, principal, targetID, agreements)
	if err != nil {
		finish()
		return nil, err
	}
	if saved.canPreparePendingSetup() {
		go c.prepareAcceptedTargets(accepted, finish, team)
	} else {
		finish()
	}
	return saved.targetProgress(WorkspaceTeam{}, false), nil
}

// acceptAddedAgreements updates one project build record after checking both
// the base target and the agreements against current state.
func (c *ControlPlane) acceptAddedAgreements(
	ctx context.Context, principal Principal, targetID string, agreements []buildAgreement,
) (buildFile, error) {
	workspace := c.currentWorkspaceDir()
	history := c.readAddedProgramHistory(ctx, workspace, principal, agreements[len(agreements)-1])
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, _, err := c.buildAtTarget(ctx, workspace, targetID)
	if err != nil {
		return buildFile{}, err
	}
	if err := c.checkReadyAgreements(ctx, principal, agreements, nil); err != nil {
		return buildFile{}, err
	}
	last := agreements[len(agreements)-1]
	record, err := c.buildableCard(principal, last.ChangeID, last.RequestRevision)
	if err != nil {
		return buildFile{}, err
	}
	id, err := newStudioAttemptID()
	if err != nil {
		return buildFile{}, genhighbay.MakeUnavailable(err)
	}
	base := saved.newestAcceptedTarget()
	if err := history.check(record.revisionInForce(), base.ProjectCommit); err != nil {
		return buildFile{}, err
	}
	target := buildTargetTransition{
		buildTarget: buildTarget{
			ID: id, Agreements: addAgreementMembers(base.Agreements, agreements),
			DesignCommit: record.designCommit, ProjectCommit: base.ProjectCommit, ProjectBranch: base.ProjectBranch,
			Cause: buildTargetAgreement,
		},
		PredecessorID: base.ID,
	}
	if _, err := c.cards.architectureRepairForBuild(target.buildTarget); err != nil {
		return buildFile{}, err
	}
	saved.queueTarget(target)
	if err := c.cards.saveOpenBuild(saved); err != nil {
		return buildFile{}, genhighbay.MakeUnavailable(err)
	}
	return saved, nil
}

// readAddedProgramHistory compares the commit where the owner reviewed the
// agreement's programs with the open build's own commit. That build keeps its
// commit, so changing the checkout does not make the addition possible.
// Acceptance reports a failed Git read only after its own checks pass. When
// this read of the card or build fails, nothing was compared: acceptance reads
// them again, reports its own failure, or asks the owner to repeat the action.
func (c *ControlPlane) readAddedProgramHistory(
	ctx context.Context, workspace string, principal Principal, agreement buildAgreement,
) addedProgramHistory {
	c.mu.RLock()
	saved, found, buildErr := c.cards.loadOpenBuild()
	record, cardErr := c.buildableCard(principal, agreement.ChangeID, agreement.RequestRevision)
	c.mu.RUnlock()
	if buildErr != nil || cardErr != nil {
		return addedProgramHistory{}
	}
	base := saved.newestAcceptedTarget()
	revision := record.revisionInForce()
	history := addedProgramHistory{reviewed: reviewedProgramCommit(revision)}
	if !found || base == nil || history.reviewed == "" {
		return history
	}
	history.commit = base.ProjectCommit
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, _, err := resolveStarterRepo(ctx, workspace)
	if err != nil {
		history.refusal = genhighbay.MakeUnavailable(err)
		return history
	}
	history.refusal = checkBuildProgramHistory(ctx, repo, revision, base.ProjectCommit,
		"The open build cannot include it. After that build is merged or dropped, start one from a branch that contains that commit.")
	return history
}

// check applies the comparison to the revision and build commit read under the
// card lock, and refuses when either is not the one that was compared.
func (history addedProgramHistory) check(revision storedRevision, commit string) error {
	reviewed := reviewedProgramCommit(revision)
	if reviewed == "" {
		return nil
	}
	if history.refusal != nil {
		return history.refusal
	}
	if history.reviewed != reviewed || history.commit != commit {
		return genhighbay.MakeConflict(errors.New("The open build changed while Highbay checked this agreement. Review the ready agreements, then add it again."))
	}
	return nil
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
		// An unreadable build history detects no replay; the start that
		// follows sets the file aside and starts empty (see
		// startNumberedBuild), so this check must not refuse beforehand.
		c.mu.RUnlock()
		return nil, nil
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
	if saved.PendingBaseGen != nil && saved.PendingBaseGen.Target != nil {
		previous = *saved.PendingBaseGen.Target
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
