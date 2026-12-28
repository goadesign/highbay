// This file carries the project's saved work to a successor build target.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// prepareAcceptedTargets works through accepted targets in order. The
// admission belongs to the project server even if the owner's page closes.
func (c *ControlPlane) prepareAcceptedTargets(ctx context.Context, finish func(), team Team) {
	defer finish()
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.prepare_build_targets")
	defer span.End()
	if err := c.prepareTargetTransitions(ctx, team); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "prepare build target")
		return
	}
	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	if err == nil {
		found, err = c.activeBuildFound(saved, found)
	}
	c.mu.RUnlock()
	if err == nil && found && !saved.Paused && saved.targetSetupAcceptsWork() {
		target := saved.newestAcceptedTarget()
		if target != nil {
			err = team.StartBuildWorkers(ctx, genhighbay.BuildTargetID(target.ID))
			if saved.TargetSetup.State == "preparing" && c.serverCtx.Err() == nil {
				err = errors.Join(err, c.saveBuildTargetSetup(target.ID, buildTargetSetup{State: "ready"}))
			}
		}
	} else if err == nil && found && saved.Paused && saved.TargetSetup.State == "preparing" && saved.TargetSetup.Step == "start_workers" {
		if target := saved.newestAcceptedTarget(); target != nil && c.serverCtx.Err() == nil {
			err = c.saveBuildTargetSetup(target.ID, buildTargetSetup{State: "ready"})
		}
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "start prepared build workers")
	}
}

// prepareTargetTransitions serializes branch preparation with worker copy
// operations and dependency changes. Each target's work has its own deadline.
func (c *ControlPlane) prepareTargetTransitions(ctx context.Context, team Team) error {
	for ctx.Err() == nil {
		work, cancel := c.buildStartDeadline(ctx)
		err := c.prepareNextTarget(work, team)
		cancel()
		if errors.Is(err, errNoTargetTransition) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}

// errNoTargetTransition means no saved target setup can run now.
var errNoTargetTransition = errors.New("no accepted build target is ready to prepare")

// prepareNextTarget prepares the first saved successor, retaining its
// generated commit across retries and leaving occupied copies for workers.
func (c *ControlPlane) prepareNextTarget(ctx context.Context, team Team) (resultErr error) {
	release, err := c.holdTargetCopies(ctx)
	if err != nil {
		return err
	}
	defer release()
	c.baseGenMu.Lock()
	defer c.baseGenMu.Unlock()
	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	if err == nil {
		found, err = c.activeBuildFound(saved, found)
	}
	if err != nil {
		c.mu.RUnlock()
		return err
	}
	// An earlier worker can have stopped setup while this worker waited for
	// the turns. Read that outcome before attempting either queue.
	if !found || !saved.canPreparePendingSetup() {
		c.mu.RUnlock()
		return errNoTargetTransition
	}
	if saved.PendingBaseGen != nil {
		c.mu.RUnlock()
		return c.resumePendingBaseGeneration(ctx, c.currentWorkspaceDir())
	}
	next := saved.PendingTargets[0]
	_, revision, err := c.agreementRevision(next.Agreements[len(next.Agreements)-1])
	var changesFlows bool
	if err == nil && !c.storedEvaluator() {
		changesFlows, err = c.agreementsChangeFinishedFlows(next.Agreements)
	}
	c.mu.RUnlock()
	step := "prepare_base"
	defer func() {
		if resultErr == nil {
			return
		}
		span := trace.SpanFromContext(ctx)
		fault, stopped := unconfirmedStopFault(span, resultErr, "Build setup")
		if stopped {
			resultErr = fault
		}
		// Close waits for accepted Build setup. Save an unconfirmed stop
		// before it can reopen this target as interrupted preparation.
		if c.serverCtx.Err() != nil && !stopped {
			return
		}
		failure := stoppedBuildSetup(next.ID, step, resultErr)
		saveErr := c.stopTargetAfterFailure(next.ID, failure)
		if stopped {
			if saveErr != nil {
				span.RecordError(saveErr)
			}
			return
		}
		resultErr = errors.Join(resultErr, saveErr)
	}()
	if err != nil {
		return err
	}
	workspace, repo, prefix, err := c.boundBuildRepository(ctx)
	if err != nil {
		return err
	}
	source, err := c.buildTestSource(ctx, repo, prefix, next.ProjectCommit, revision.designCommit, revision.card.ChangeID)
	if err != nil {
		return err
	}
	isInitial := len(saved.Targets) == 0
	number, generation := saved.Number, saved.BaseGeneration+1
	prevBuild := saved
	if isInitial {
		generation = 0
		prevBuild = buildFile{}
	}
	c.saveBuildTargetPreparingStep(ctx, next.ID, "prepare_base")
	if next.BaseCommit == "" {
		if err := checkDesignBase(ctx, workspace, next.ProjectCommit, revision.madeFrom); err != nil {
			return err
		}
		next.BaseCommit, next.Services, err = c.synthesizeBuildTargetBase(
			ctx, revision, source, repo, prefix, next.buildTarget, number, generation, prevBuild,
		)
		if err != nil {
			return err
		}
		if err := c.saveGeneratedTarget(next); err != nil {
			return err
		}
	}
	roles, existingSuite, err := c.studioBuildRoles(ctx, len(next.Services), changesFlows, repo, prefix, next.BaseCommit)
	if err != nil {
		return err
	}
	c.mu.RLock()
	_, err = c.pendingTargetBuild(next.ID)
	if err == nil {
		err = publishBuildBranch(ctx, repo, testwriter.BaseBranch(number, generation), next.BaseCommit)
	}
	c.mu.RUnlock()
	if err != nil {
		return err
	}

	step = "carry_work"
	carry := make(map[string]transplantedSliceOutcome)
	if !isInitial {
		hasChecked := false
		for _, slice := range saved.Slices {
			if slice.State == "checked" && slices.Contains(next.Services, slice.ServiceKey) {
				hasChecked = true
				break
			}
		}
		if hasChecked {
			c.saveBuildTargetPreparingStep(ctx, next.ID, "carry_work")
		}
	}
	for _, slice := range saved.Slices {
		if slice.State != "checked" || !slices.Contains(next.Services, slice.ServiceKey) {
			continue
		}
		available, err := checkedSliceCanCarry(ctx, repo, number, slice)
		if err != nil {
			return err
		}
		if !available {
			continue
		}
		next.RecheckingService = slice.ServiceKey
		if err := c.saveGeneratedTarget(next); err != nil {
			return err
		}
		outcome, err := c.transplantAndRecheckSlice(
			ctx, repo, prefix, next, generation, saved.CurrentBaseCommit(), slice, revision.designDeps,
		)
		if err != nil {
			return err
		}
		carry[slice.ServiceKey] = outcome
	}
	if next.RecheckingService != "" {
		next.RecheckingService = ""
		if err := c.saveGeneratedTarget(next); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(next.Services) > 0 && len(saved.WorkerSlots) == 0 {
		saved.WorkerSlots, err = c.planStudioWorkerSlots(ctx, team, len(next.Services))
		if err != nil {
			return err
		}
	}
	for _, slice := range saved.Slices {
		outcome, checked := carry[slice.ServiceKey]
		if !checked {
			continue
		}
		// A late commit or checkout leaves the work for the next assignment.
		// A passing result only changes its own Git reference.
		c.mu.RLock()
		_, err = c.pendingTargetBuild(next.ID)
		if err != nil {
			c.mu.RUnlock()
			return err
		}
		available, carryErr := checkedSliceCanCarry(ctx, repo, number, slice)
		if carryErr == nil && available && outcome.passed {
			outcome, carryErr = retainTransplantedStudioSlice(ctx, repo, saved, generation, next.BaseCommit, slice, outcome)
		}
		c.mu.RUnlock()
		if carryErr != nil {
			return carryErr
		}
		if !available {
			delete(carry, slice.ServiceKey)
			continue
		}
		carry[slice.ServiceKey] = outcome
	}

	nextSlices := studioSlicesForTarget(saved.Slices, next.Services)
	var queuedBases map[string]int
	if !isInitial {
		queuedBases, err = queuedEditingBaseGenerations(ctx, repo, saved, nextSlices)
		if err != nil {
			return err
		}
	}
	step = "prepare_workers"
	c.saveBuildTargetPreparingStep(ctx, next.ID, "prepare_workers")
	updated := transitionBuild(saved, next, revision, generation, nextSlices, carry, queuedBases)
	updated.Roles = roles
	if isInitial {
		for _, slice := range updated.Slices {
			if slice.WorkerSlot < 0 {
				continue
			}
			branch := testwriter.SliceBranch(number, slice.ServiceKey)
			if err := publishBuildBranch(ctx, repo, branch, next.BaseCommit); err != nil {
				return fmt.Errorf("publish the first branch for %s: %w", slice.ServiceKey, err)
			}
		}
		if updated.TestWriterOnly {
			if err := publishBuildBranch(ctx, repo, testwriter.BuilderRole.Branch(number), next.BaseCommit); err != nil {
				return fmt.Errorf("publish the checks-only branch: %w", err)
			}
		}
	}
	if next.CandidateCommit != "" && !updated.TestWriterOnly && !allSlicesCheckedAt(updated) {
		next.CandidateCommit = ""
		if err := c.saveGeneratedTarget(next); err != nil {
			return err
		}
	} else if next.CandidateCommit == "" {
		switch {
		case updated.TestWriterOnly:
			next.CandidateCommit = next.BaseCommit
		case allSlicesCheckedAt(updated):
			next.CandidateCommit, err = createStudioCandidateCommit(ctx, repo, updated)
			if err != nil {
				return fmt.Errorf("assemble the carried service slices: %w", err)
			}
		}
		if next.CandidateCommit != "" {
			if err := c.saveGeneratedTarget(next); err != nil {
				return err
			}
		}
	}
	updated.AssembledCommit = next.CandidateCommit
	updated.AutoVerifyFailure = nil
	folders, err := c.preparePublishedTargetFolders(ctx, updated, &saved, workspace, prefix, next.BaseCommit)
	if err != nil {
		return err
	}
	target := publishedBuildTarget{
		buildTarget: next.buildTarget, BaseCommit: next.BaseCommit, UsesExistingSuite: existingSuite,
	}
	if err := c.publishTargetRecord(ctx, repo, next, target, updated); err != nil {
		return err
	}
	if err := team.RegisterBuildRoles(ctx, folders); err != nil {
		return err
	}
	if isInitial {
		if err := c.syncStudioWorkerHandles(ctx, team, updated.AttemptID); err != nil {
			return err
		}
	}
	return c.advancePublishedTargetSetup(next.ID)
}

// holdTargetCopies reserves the worker copies in the same order as build
// start and waits for existing bounded operations to release their turns.
func (c *ControlPlane) holdTargetCopies(ctx context.Context) (func(), error) {
	var turns []chan struct{}
	release := func() {
		for _, turn := range slices.Backward(turns) {
			<-turn
		}
		turns = nil
	}
	for _, turn := range append(c.builderSlotTurns[:], c.workingCopyTurn) {
		if turn == nil {
			continue
		}
		select {
		case turn <- struct{}{}:
			turns = append(turns, turn)
		case <-ctx.Done():
			release()
			return nil, ctx.Err()
		}
	}
	return release, nil
}

// agreementRevision loads the saved revision, including a superseded
// agreement already accepted into a target. The caller holds the card lock.
func (c *ControlPlane) agreementRevision(agreement buildAgreement) (storedChangeCard, storedRevision, error) {
	record, revision, err := c.agreementMetadata(agreement)
	if err != nil {
		return storedChangeCard{}, storedRevision{}, err
	}
	if err := c.cards.readRevisionEvaluations(&revision); err != nil {
		return storedChangeCard{}, storedRevision{}, fmt.Errorf("read saved revision evidence: %w", err)
	}
	return record, revision, nil
}

// agreementMetadata reads the exact confirmed revision accepted by the target
// without opening its design details. The caller holds the card lock.
func (c *ControlPlane) agreementMetadata(agreement buildAgreement) (storedChangeCard, storedRevision, error) {
	record, found, err := c.cards.loadWorkflow(agreement.ChangeID)
	if err != nil {
		return storedChangeCard{}, storedRevision{}, err
	}
	if found {
		revision, exists, err := record.confirmedAgreement(agreement.RequestRevision)
		if err != nil {
			return storedChangeCard{}, storedRevision{}, err
		}
		if exists {
			return record, revision, nil
		}
	}
	return storedChangeCard{}, storedRevision{}, fmt.Errorf(
		"accepted change %q has no agreement at revision %q", agreement.ChangeID, agreement.RequestRevision,
	)
}

// confirmedAgreement resolves the exact revision already adopted by the
// owner, including revisions since replaced by another agreement.
func (record storedChangeCard) confirmedAgreement(revision string) (storedRevision, bool, error) {
	saved, found, err := record.revisionMetadataAt(revision)
	return saved, found && saved.card.Status == StatusConfirmed, err
}

// saveGeneratedTarget stores the generated commit before its ref is visible.
func (c *ControlPlane) saveGeneratedTarget(generated buildTargetTransition) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, err := c.pendingTargetBuild(generated.ID)
	if err != nil {
		return err
	}
	saved.PendingTargets[0] = generated
	return c.cards.saveOpenBuild(saved)
}

// pendingTargetBuild checks the expected next target under the card lock.
func (c *ControlPlane) pendingTargetBuild(id string) (buildFile, error) {
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil {
		return buildFile{}, err
	}
	active, err := c.activeBuildFound(saved, found)
	if err != nil {
		return buildFile{}, err
	}
	if !active || len(saved.PendingTargets) == 0 || saved.PendingTargets[0].ID != id {
		return buildFile{}, errors.New("the accepted build changed during target preparation")
	}
	return saved, nil
}

// stopTargetAfterFailure preserves the failed target's setup reason whether
// the failure occurred before or after publishTargetRecord installed it.
func (c *ControlPlane) stopTargetAfterFailure(id string, setup buildTargetSetup) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil || !found {
		return err
	}
	matchesPending := len(saved.PendingTargets) > 0 && saved.PendingTargets[0].ID == id
	current := saved.newestAcceptedTarget()
	matchesCurrent := current != nil && current.ID == id
	if !matchesPending && !matchesCurrent {
		return nil
	}
	saved.TargetSetup = setup
	return c.cards.saveOpenBuild(saved)
}

// advancePublishedTargetSetup moves a freshly published and registered target
// to start_workers (or ready when paused) once no older pending target remains.
func (c *ControlPlane) advancePublishedTargetSetup(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil || !found {
		return err
	}
	current := saved.newestAcceptedTarget()
	if current == nil || current.ID != id {
		return nil
	}
	if len(saved.PendingTargets) > 0 {
		saved.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_base"}
	} else if saved.Paused {
		saved.TargetSetup = buildTargetSetup{State: "ready"}
	} else {
		saved.TargetSetup = buildTargetSetup{State: "preparing", Step: "start_workers"}
	}
	return c.cards.saveOpenBuild(saved)
}

// checkedSliceCanCarry leaves attached, missing, or changed editing branches
// for an assignment read. A checked commit can outlive the branch that supplied it.
func checkedSliceCanCarry(ctx context.Context, repo string, number int, slice sliceAssignment) (bool, error) {
	branch := testwriter.SliceBranch(number, slice.ServiceKey)
	if attached, err := branchCheckedOut(ctx, repo, branch); err != nil || attached {
		return false, err
	}
	tip, err := runGitRead(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return strings.TrimSpace(string(tip)) == slice.checkedBranchSource().Commit, err
}

// studioSlicesForTarget keeps the assignments for retained services and queues
// services introduced by the next agreement. The new target owns this slice list.
func studioSlicesForTarget(previous []sliceAssignment, services []string) []sliceAssignment {
	retained := slices.DeleteFunc(slices.Clone(previous), func(slice sliceAssignment) bool {
		return !slices.Contains(services, slice.ServiceKey)
	})
	oldServices := make(map[string]bool, len(retained))
	for _, slice := range retained {
		oldServices[slice.ServiceKey] = true
	}
	for _, service := range services {
		if !oldServices[service] {
			retained = append(retained, sliceAssignment{ServiceKey: service, State: "queued", WorkerSlot: -1})
		}
	}
	return retained
}

// transitionBuild prepares the next assignments from the new base and the
// old slices' work. Only rechecked slices carry a positive proof forward.
func transitionBuild(
	saved buildFile, next buildTargetTransition, revision storedRevision, generation int,
	nextSlices []sliceAssignment, carry map[string]transplantedSliceOutcome,
	queuedEditingBases map[string]int,
) buildFile {
	updated := saved
	updated.BaseCommits = maps.Clone(saved.BaseCommits)
	updated.Slices = nextSlices
	applyCommittedBaseGeneration(&updated, generation, next.BaseCommit, carry, queuedEditingBases)
	for i := range updated.Slices {
		slice := &updated.Slices[i]
		if slice.State != "checked" {
			slice.LastCheckAt, slice.LastCheckPassed = nil, nil
			slice.LatestCheckFailure = nil
			if slice.State == "needs_changes" && slice.FindingCount == 0 {
				slice.State = "active"
			}
		}
	}
	last := next.Agreements[len(next.Agreements)-1]
	updated.ChangeID, updated.RequestRevision = last.ChangeID, last.RequestRevision
	updated.Base, updated.DesignCommit = next.ProjectCommit, next.DesignCommit
	updated.MadeFrom, updated.DesignDeps = *revision.madeFrom, maps.Clone(revision.designDeps)
	updated.Stories = cloneStorySummaries(revision.stories)
	updated.Answers = confirmedAnswers(revision.card)
	updated.Examples = slices.Clone(revision.card.Examples)
	updated.PreservedBehaviors = slices.Clone(revision.card.PreservedBehaviors)
	updated.Builder = builderAssignment{}
	updated.TestWriter, updated.ReportNumber = testWriterAssignment{State: testsAssigned}, 0
	updated.LastRepairedRunID = ""
	updated.TestWriterOnly = len(next.Services) == 0
	return updated
}

// preparePublishedTargetFolders is the single owner that ensures working copies
// exist and returns the BuildFolders for a published or transitioning target.
// When previous is non-nil, already-assigned but unavailable Builder slots keep
// their recorded path so restart stays an explicit owner recovery action.
func (c *ControlPlane) preparePublishedTargetFolders(
	ctx context.Context, updated buildFile, previous *buildFile, workspace, prefix, commit string,
) (BuildFolders, error) {
	c.mu.RLock()
	state, err := c.cards.loadProjectBuilds()
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	builders := make([]BuilderWorkerSlot, 0, len(updated.WorkerSlots))
	for _, slot := range updated.WorkerSlots {
		idx := activeSliceIndexForSlot(updated, slot.Slot)
		if idx < 0 {
			idx = lastCheckedSliceIndexForSlot(updated, slot.Slot)
			if idx >= 0 && updated.Slices[idx].WorkerSlot != slot.Slot {
				continue
			}
		}
		if idx < 0 {
			continue
		}
		slice := updated.Slices[idx]
		role := testwriter.BuilderSlotRole(slot.Slot)
		branch := testwriter.SliceBranch(updated.Number, slice.ServiceKey)
		copy, exists, err := testwriter.InspectCopy(ctx, workspace, role, branch)
		if err != nil {
			return nil, fmt.Errorf("inspect the working copy for %s: %w", slice.ServiceKey, err)
		}
		folder := copy.Project()
		// An assigned but unavailable Builder keeps its previous path.
		// Restarting the role is the project owner's explicit recovery.
		assigned := !exists && previous != nil && slices.ContainsFunc(previous.Slices, func(earlier sliceAssignment) bool {
			return earlier.WorkerSlot == slot.Slot
		})
		if exists || assigned {
			err = state.copyUpdate(slot.Slot).setupBlock()
			if assigned {
				folder = filepath.Join(workspace, role.Folder, filepath.FromSlash(prefix))
			}
		} else {
			copy, err = c.prepareWorkingCopy(ctx, workspace, branch, commit, role, slot.Slot, slice.ServiceKey)
			folder = copy.Project()
		}
		if err != nil {
			return nil, fmt.Errorf("prepare the working copy for %s: %w", slice.ServiceKey, err)
		}
		builders = append(builders, BuilderWorkerSlot{Slot: slot.Slot, Folder: folder, ServiceKey: slice.ServiceKey})
	}
	var tester string
	if updated.Roles != buildRolesBuilderOnly {
		copy, err := c.makeTesterCopy(ctx, workspace, updated.Number, commit)
		if err != nil {
			return nil, fmt.Errorf("prepare the Tester's working copy: %w", err)
		}
		tester = copy.Project()
	}
	if updated.TestWriterOnly {
		return TestWriterOnly{TestWriterFolder: tester}, nil
	}
	if len(builders) > 0 {
		return SliceBuilders{Builders: builders, TestWriterFolder: tester}, nil
	}
	return nil, errors.New("The prepared service slices have no Builder slot to take the build.")
}

// publishTargetRecord installs the target and its assignments together. An
// owner may have paused the build or accepted another successor meanwhile.
func (c *ControlPlane) publishTargetRecord(
	ctx context.Context, repo string, next buildTargetTransition, published publishedBuildTarget, updated buildFile,
) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, err := c.pendingTargetBuild(next.ID)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if next.CandidateCommit != "" {
		branch := testwriter.BuilderRole.Branch(saved.Number)
		held, err := branchCheckedOut(ctx, repo, branch)
		if err != nil {
			return err
		}
		if held {
			return fmt.Errorf("branch %s is checked out in a working copy. Check out another branch there and finish setup again", branch)
		}
		if tip, err := runGitRead(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err != nil ||
			next.CandidateCommit != strings.TrimSpace(string(tip)) {
			if err := publishStudioCandidateRef(ctx, repo, saved, next.CandidateCommit); err != nil {
				return err
			}
		}
	}
	updated.Paused = saved.Paused
	updated.PendingTargets = saved.PendingTargets[1:]
	updated.Targets = append(saved.Targets, published)
	updated.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_workers"}
	if err := c.cards.saveOpenBuild(updated); err != nil {
		return err
	}
	c.clearAllUnconsumedChecks()
	return nil
}

// branchCheckedOut checks every worktree for the exact Git branch the build
// intends to carry or publish. NUL separators keep paths out of branch matching.
func branchCheckedOut(ctx context.Context, repo, branch string) (bool, error) {
	out, err := runGitRead(ctx, repo, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return false, err
	}
	return slices.Contains(strings.Split(string(out), "\x00"), "branch refs/heads/"+branch), nil
}
