// This file owns the explicit rebuilding of working copies for a saved target.
package controlplane

import (
	"context"
	"errors"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// RebuildFromScratch starts a new numbered build from the exact selected
// target. It stops managed workers and leaves the old branches available.
func (c *ControlPlane) RebuildFromScratch(
	ctx context.Context, p *genhighbay.RebuildFromScratchPayload,
) (*genhighbay.BuildTargetProgress, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	accepted, finish, err := c.admitBuildStart(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	work, cancel := c.buildStartDeadline(accepted)
	defer cancel()
	release, err := c.holdTargetCopies(work)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	defer release()
	workspace := c.currentWorkspaceDir()
	repo, _, err := resolveStarterRepo(work, workspace)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	initial, err := c.readBuildTarget(work, team, string(p.TargetID))
	if err != nil {
		return nil, err
	}
	if initial.Setup.Progress.Kind() != genhighbay.BuildSetupStateKindReady {
		return nil, genhighbay.MakeConflict(errors.New("Finish setup for this target before rebuilding its working copies."))
	}
	snapshot, err := team.ReadTeam(work)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	for _, role := range snapshot.Roles {
		if (role.Role == "builder" || role.Role == "test_writer") && role.HasTerminal && !role.TerminalManaged && role.State != "ended" {
			return nil, genhighbay.MakeConflict(errors.New("Close the attached workers before rebuilding their working copies."))
		}
	}
	branch := ""
	if initial.Target.ProjectBranch != nil {
		branch = *initial.Target.ProjectBranch
	}
	if err := checkProjectCheckout(work, repo, branch, initial.Target.ProjectCommit); err != nil {
		return nil, err
	}
	paused, err := c.pauseBuildTarget(string(p.TargetID))
	if err != nil {
		return nil, err
	}
	if err := team.StopWorkers(work, BuildIdentity{ChangeID: paused.ChangeID, StartedAt: paused.StartedAt}); err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	number, err := testwriter.NextNumber(work, workspace, paused.Number)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	saved, err := c.saveFreshBuild(work, repo, string(p.TargetID), number)
	if err != nil {
		return nil, err
	}
	prepareErr := c.prepareInitialBuildTarget(work, team, saved, workspace, repo)
	progress, err := c.readBuildTarget(accepted, team, saved.AttemptID)
	if err != nil {
		return nil, err
	}
	if prepareErr != nil && progress.Setup.Progress.Kind() != genhighbay.BuildSetupStateKindStopped {
		return nil, genhighbay.MakeUnavailable(prepareErr)
	}
	return progress, nil
}

// saveFreshBuild records the owner's decision to discard only the selected
// build's copies. Ref and copy effects begin after the new target is saved.
func (c *ControlPlane) saveFreshBuild(ctx context.Context, repo, targetID string, number int) (buildFile, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	current, err := c.buildAtTarget(targetID)
	if err != nil {
		return buildFile{}, err
	}
	if !current.Paused || len(current.PendingTargets) > 0 {
		return buildFile{}, genhighbay.MakeConflict(errors.New("The build resumed or changed while preparing the rebuild. Review it before trying again."))
	}
	target := current.Targets[len(current.Targets)-1]
	if err := checkProjectCheckout(ctx, repo, target.ProjectBranch, target.ProjectCommit); err != nil {
		return buildFile{}, err
	}
	id, err := newStudioAttemptID()
	if err != nil {
		return buildFile{}, genhighbay.MakeUnavailable(err)
	}
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return buildFile{}, genhighbay.MakeUnavailable(err)
	}
	state.finishCurrentBuild(false)
	saved := current
	target.ID, target.Cause = id, buildTargetRebuild
	saved.Targets = []publishedBuildTarget{target}
	saved.PendingTargets = nil
	saved.TargetSetup = buildTargetSetup{State: "preparing"}
	saved.AttemptID, saved.Number, saved.StartedAt = id, number, time.Now().UTC()
	saved.Paused, saved.ReplaceCopies = false, true
	saved.BaseGeneration, saved.BaseCommits, saved.PendingBaseGen = 0, map[int]string{0: target.BaseCommit}, nil
	saved.AssembledCommit, saved.LastRepairedRunID = "", ""
	if saved.TestWriterOnly {
		saved.AssembledCommit = target.BaseCommit
	}
	saved.Builder, saved.TestWriter, saved.ReportNumber = builderAssignment{}, testWriterAssignment{State: testsAssigned}, 0
	for i, slice := range saved.Slices {
		saved.Slices[i] = sliceAssignment{ServiceKey: slice.ServiceKey, State: "queued", WorkerSlot: -1}
	}
	assignIdleBuilderSlotsToQueuedSlices(&saved)
	state.Current = &saved
	return saved, c.cards.saveProjectBuilds(state)
}

// discardRebuiltCopies applies the saved rebuild once before its new copies
// exist. It rechecks the selected checkout before every working-copy removal.
func (c *ControlPlane) discardRebuiltCopies(ctx context.Context, saved buildFile, workspace, repo string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	current, err := c.buildAtTarget(saved.AttemptID)
	if err != nil || !current.ReplaceCopies {
		return err
	}
	target := current.newestAcceptedTarget()
	roles := make([]testwriter.Role, 0, len(current.WorkerSlots)+1)
	for _, slot := range current.WorkerSlots {
		roles = append(roles, testwriter.BuilderSlotRole(slot.Slot))
	}
	if current.Roles != buildRolesBuilderOnly {
		roles = append(roles, testwriter.TestsRole)
	}
	for _, role := range roles {
		if err := checkProjectCheckout(ctx, repo, target.ProjectBranch, target.ProjectCommit); err != nil {
			return err
		}
		if err := testwriter.DiscardCopy(ctx, workspace, role); err != nil {
			return err
		}
	}
	current.ReplaceCopies = false
	return c.cards.saveOpenBuild(current)
}
