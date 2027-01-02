// This file owns the agreement selection that starts or changes a target.
package controlplane

import (
	"context"
	"errors"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane/internal/records"
	goa "goa.design/goa/v3/pkg"
)

type (
	// buildAgreementSource identifies the saved source used to check the final
	// agreement in a group. Its revision already names the agreed design.
	buildAgreementSource struct {
		// revision names the Agreement read before checking Git.
		revision string
		// reviewedProgram is where the owner reviewed a program this agreement changes.
		reviewedProgram string
		// reviewedProject and draftStart are the project commits the manifest check uses.
		reviewedProject, draftStart string
	}

	// addedAgreementComparison records what Git showed about adding the
	// group's final agreement to the requested target.
	addedAgreementComparison struct {
		// source and projectCommit identify the compared agreement and target.
		source        buildAgreementSource
		projectCommit string
		// dependencyBase is empty when a predecessor has yet to publish its inputs.
		dependencyBase string
		// readErr is a failure opening the repository for the recorded inputs.
		readErr error
		// programRefusal and dependencyRefusal hold the independent decisions.
		programRefusal, dependencyRefusal error
	}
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
	return saved.targetProgress(WorkspaceTeam{}, roleAttentionContext{}), nil
}

// acceptAddedAgreements updates one project build record after checking both
// the base target and the agreements against current state.
func (c *ControlPlane) acceptAddedAgreements(
	ctx context.Context, principal Principal, targetID string, agreements []buildAgreement,
) (buildFile, error) {
	workspace := c.currentWorkspaceDir()
	last := agreements[len(agreements)-1]
	comparison := c.readAddedAgreementComparison(ctx, workspace, principal, targetID, last)
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, _, err := c.buildAtTarget(ctx, workspace, targetID)
	if err != nil {
		return buildFile{}, err
	}
	if err := c.checkReadyAgreements(ctx, principal, agreements, nil); err != nil {
		return buildFile{}, err
	}
	record, err := c.buildableCard(principal, last.ChangeID, last.RequestRevision)
	if err != nil {
		return buildFile{}, err
	}
	base := saved.newestAcceptedTarget()
	if err := comparison.check(record.revisionInForce(), base.ProjectCommit, saved.publishedDependencyBase()); err != nil {
		return buildFile{}, err
	}
	if comparison.programRefusal != nil {
		return buildFile{}, comparison.programRefusal
	}
	target := buildTargetTransition{
		buildTarget: buildTarget{
			Agreements:   addAgreementMembers(base.Agreements, agreements),
			DesignCommit: record.designCommit, ProjectCommit: base.ProjectCommit, ProjectBranch: base.ProjectBranch,
			Cause: buildTargetAgreement,
		},
		PredecessorID: base.ID,
	}
	repair, err := c.cards.architectureRepairForBuild(target.buildTarget)
	if err != nil {
		return buildFile{}, err
	}
	// A drawing review keeps the project's manifests. Only ordinary targets
	// stage a new manifest with dependencies carried from the Build.
	if repair == nil && comparison.dependencyRefusal != nil {
		var refusal *goa.ServiceError
		if errors.As(comparison.dependencyRefusal, &refusal) && refusal.Name == "design_changed_outside" {
			if comparison.dependencyBase == "" {
				next := "After the current setup finishes, try adding this agreement again."
				if saved.TargetSetup.State == "stopped" {
					next = "In Build, select Retry build setup. After setup finishes, try adding this agreement again."
				}
				return buildFile{}, genhighbay.MakeConflict(errors.New(
					"This agreement does not match go.mod at the Build’s project commit. " + next,
				))
			}
			reason := "This agreement cannot use go.mod from the open Build’s project commit. " +
				"After the open Build closes, start a Build from the project commit this agreement reviewed."
			if saved.Paused {
				reason += " " + buildResumeOnPinnedProject(base.ProjectCommit)
			}
			return buildFile{}, genhighbay.MakeDesignChangedOutside(errors.New(reason))
		}
		return buildFile{}, comparison.dependencyRefusal
	}
	target.ID, err = newStudioAttemptID()
	if err != nil {
		return buildFile{}, genhighbay.MakeUnavailable(err)
	}
	saved.queueTarget(target)
	if err := c.cards.saveOpenBuild(saved); err != nil {
		return buildFile{}, genhighbay.MakeUnavailable(err)
	}
	return saved, nil
}

// readAddedAgreementComparison checks project history and manifests before the
// write lock. The group's last agreement describes the resulting design, even
// when the group replaces an earlier request. Acceptance rechecks the inputs
// before reporting either result or saving a successor.
func (c *ControlPlane) readAddedAgreementComparison(
	ctx context.Context, workspace string, principal Principal, targetID string, agreement buildAgreement,
) addedAgreementComparison {
	c.mu.RLock()
	saved, found, buildErr := c.cards.loadOpenBuild()
	record, cardErr := c.buildableCard(principal, agreement.ChangeID, agreement.RequestRevision)
	c.mu.RUnlock()
	if buildErr != nil || cardErr != nil {
		// Admission rereads both records under the write lock. An earlier
		// failure cannot decide what to do with records now ready to add.
		return addedAgreementComparison{}
	}
	base := saved.newestAcceptedTarget()
	if !found || base == nil || base.ID != targetID {
		return addedAgreementComparison{}
	}
	revision := record.revisionInForce()
	comparison := addedAgreementComparison{
		source:         agreementSource(revision),
		projectCommit:  base.ProjectCommit,
		dependencyBase: saved.publishedDependencyBase(),
	}
	if comparison.source.reviewedProgram == "" && revision.madeFrom == nil {
		return comparison
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, prefix, err := resolveStarterRepo(ctx, workspace)
	if err != nil {
		comparison.readErr = genhighbay.MakeUnavailable(err)
		return comparison
	}
	comparison.programRefusal = checkBuildProgramHistory(ctx, repo, revision, base.ProjectCommit,
		"The open build cannot include it. After that build is merged or dropped, start one from a branch that contains that commit.")
	if comparison.programRefusal == nil && revision.madeFrom != nil {
		// Setup may still change the previous Build's dependencies. Admit
		// only an agreement that already accepts the pinned project go.mod
		// when no published base can prove an exact staged match.
		if comparison.dependencyBase == "" {
			comparison.dependencyRefusal = c.cards.checkAgreedBuildGoMod(
				ctx, repo, prefix, base.ProjectCommit, revision.designCommit,
				revision.madeFrom, revision.dependencyReview,
			)
		} else {
			comparison.dependencyRefusal = c.checkBuildRuntimeDependencies(ctx, repo, prefix, base.ProjectCommit, saved, revision)
		}
	}
	return comparison
}

// check verifies the commits that produced the comparison against the
// agreement and target now held under the write lock.
func (comparison addedAgreementComparison) check(
	revision storedRevision, commit, dependencyBase string,
) error {
	if comparison.projectCommit != commit || comparison.source != agreementSource(revision) ||
		comparison.dependencyBase != dependencyBase {
		return genhighbay.MakeConflict(errors.New(
			"The build changed while Highbay checked this agreement. Review the waiting requests, then try adding again.",
		))
	}
	return comparison.readErr
}

// agreementSource captures the commits that can change when a later draft
// on the same reviewed design becomes the agreement in force.
func agreementSource(revision storedRevision) buildAgreementSource {
	source := buildAgreementSource{
		revision: revision.card.RequestRevision, reviewedProgram: reviewedProgramCommit(revision),
	}
	if revision.madeFrom != nil {
		source.reviewedProject = revision.madeFrom.projectCommit()
		source.draftStart = revision.madeFrom.Start.ProjectCommit
	}
	return source
}

// publishedDependencyBase names the Build base whose Builder dependencies
// an addition would carry. A pending predecessor can still change that base,
// so setup makes the manifest decision once it knows the preceding target.
func (build buildFile) publishedDependencyBase() string {
	if len(build.Targets) == 0 || len(build.PendingTargets) != 0 || build.PendingBaseGen != nil {
		return ""
	}
	return build.CurrentBaseCommit()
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
// It is the first read of the build history for every Add, so an unreadable
// history refuses here, before the start takes a turn or changes anything.
func (c *ControlPlane) replayedAddition(
	ctx context.Context, team Team, predecessorID string, selected []buildAgreement,
) (*genhighbay.BuildTargetProgress, error) {
	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	if errors.Is(err, records.ErrClosed) {
		// The server is stopping. The start that follows says so.
		c.mu.RUnlock()
		return nil, nil
	}
	if err != nil {
		c.mu.RUnlock()
		return nil, refuseBuildWithoutHistory(ctx, err)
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
