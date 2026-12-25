// This file owns the explicit rebuilding of working copies for a saved target.
package controlplane

import (
	"context"
	"errors"
	"fmt"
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
	repo, prefix, err := resolveStarterRepo(work, workspace)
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
	if err := requireNoAttachedWorkers(work, team); err != nil {
		return nil, err
	}
	branch := ""
	if initial.Target.ProjectBranch != nil {
		branch = *initial.Target.ProjectBranch
	}
	if err := checkProjectCheckout(work, repo, branch, initial.Target.ProjectCommit); err != nil {
		return nil, err
	}
	paused, err := c.pauseBuildTarget(work, string(p.TargetID))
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
	saved, err := c.saveFreshBuild(work, workspace, repo, prefix, string(p.TargetID), number)
	if err != nil {
		return nil, err
	}
	prepareErr := c.prepareInitialBuildTarget(work, team, saved, workspace, repo)
	release()
	return c.startPreparedBuildWorkers(accepted, team, saved.AttemptID, prepareErr)
}

// saveFreshBuild records the owner's decision to discard only the selected
// build's copies. Ref and copy effects begin after the new target is saved.
func (c *ControlPlane) saveFreshBuild(
	ctx context.Context, workspace, repo, prefix, targetID string, number int,
) (buildFile, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	current, _, err := c.buildAtTarget(ctx, workspace, targetID)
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
	var changesFlows bool
	if !c.storedEvaluator() {
		changesFlows, err = c.agreementsChangeFinishedFlows(target.Agreements)
		if err != nil {
			return buildFile{}, genhighbay.MakeUnavailable(err)
		}
	}
	roles, existingSuite, err := c.studioBuildRoles(ctx, len(current.Slices), changesFlows, repo, prefix, target.BaseCommit)
	if err != nil {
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
	state.finishCurrentBuild(nil)
	saved := current
	target.ID, target.Cause = id, buildTargetRebuild
	target.UsesExistingSuite = existingSuite
	saved.Targets = []publishedBuildTarget{target}
	saved.PendingTargets = nil
	saved.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_base"}
	saved.AttemptID, saved.Number, saved.StartedAt = id, number, time.Now().UTC()
	saved.Paused, saved.ReplaceCopies = false, true
	saved.BaseGeneration, saved.BaseCommits, saved.PendingBaseGen = 0, map[int]string{0: target.BaseCommit}, nil
	saved.AssembledCommit, saved.AutoVerifyFailure, saved.LastRepairedRunID = "", nil, ""
	saved.Roles, saved.TestWriterOnly = roles, roles == buildRolesTestWriterOnly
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
// exist, removing only the working copies that hold the replaced build's work.
// Setup reaches it from the rebuild itself, from Retry build setup and after a
// restart, so it first refuses while an attached Builder or Tester session is
// connected. It checks every copy before removing any and rechecks the
// selected checkout before every removal. A removal interrupted part way is
// finished on the next attempt: removed copies are missing, and the others
// are checked again.
func (c *ControlPlane) discardRebuiltCopies(
	ctx context.Context, team Team, saved buildFile, workspace, repo string,
) (resultErr error) {
	defer func() {
		if resultErr != nil {
			resultErr = fmt.Errorf("rebuild the selected working copies: %w", resultErr)
		}
	}()
	if err := requireNoAttachedWorkers(ctx, team); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	current, _, err := c.buildAtTarget(ctx, workspace, saved.AttemptID)
	if err != nil || !current.owesRebuiltCopies() {
		return err
	}
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	rebuild, err := replacedBuild(state, current)
	if err != nil {
		return err
	}
	target := current.newestAcceptedTarget()
	roles := make([]testwriter.Role, 0, len(current.WorkerSlots)+1)
	for _, slot := range current.WorkerSlots {
		roles = append(roles, testwriter.BuilderSlotRole(slot.Slot))
	}
	if current.Roles != buildRolesBuilderOnly {
		if err := c.requireTesterCopyAvailableLocked(); err != nil {
			return err
		}
		roles = append(roles, testwriter.TestsRole)
	}
	for _, role := range roles {
		if err := testwriter.CheckRebuiltCopy(ctx, workspace, role, rebuild); err != nil {
			return err
		}
	}
	// Each removal reads its copy's branch again right before removing it. The
	// card lock orders Highbay's own writers only: a Git command or editor in a
	// copy can still change it after that read.
	for _, role := range roles {
		if err := checkProjectCheckout(ctx, repo, target.ProjectBranch, target.ProjectCommit); err != nil {
			return err
		}
		if err := testwriter.DiscardCopy(ctx, workspace, role, rebuild); err != nil {
			return err
		}
	}
	current.ReplaceCopies = false
	return c.cards.saveOpenBuild(current)
}

// requireNoAttachedWorkers refuses while an attached Builder or Tester session
// is connected: Highbay cannot stop a session the person controls, and it may
// be writing in the working copies a rebuild removes. It reads the team once
// and holds no lock, so a session that connects after that read is not seen.
func requireNoAttachedWorkers(ctx context.Context, team Team) error {
	snapshot, err := team.ReadTeam(ctx)
	if err != nil {
		return genhighbay.MakeUnavailable(err)
	}
	for _, role := range snapshot.Roles {
		if (role.Role == "builder" || role.Role == "test_writer") && role.Availability == "connected" {
			return genhighbay.MakeConflict(errors.New("Close the attached workers before rebuilding their working copies."))
		}
	}
	return nil
}

// replacedBuild derives the build that the rebuilt build replaced from the
// transition that saved them. saveFreshBuild finishes the replaced build and
// installs the rebuilt one in one save, and only finishCurrentBuild appends a
// finished build, each time clearing Current, so while the rebuilt build still
// owes its copy removal the last finished build is the one it replaced. That
// build can have any lower number: agents' branches can make NextNumber skip
// some. A history without it is refused, so no copy is removed on a guess.
// The replaced build's Builder services are the rebuilt build's, which
// saveFreshBuild copied from it.
func replacedBuild(state projectBuilds, rebuilt buildFile) (testwriter.Rebuild, error) {
	if len(state.Finished) == 0 {
		return testwriter.Rebuild{}, fmt.Errorf(
			"build %d records no finished build that it replaced, so Highbay removed no working copy", rebuilt.Number,
		)
	}
	last := state.Finished[len(state.Finished)-1]
	if last.ChangeID != rebuilt.ChangeID || last.Number >= rebuilt.Number {
		return testwriter.Rebuild{}, fmt.Errorf(
			"the last finished build, build %d, is not the one build %d replaced, so Highbay removed no working copy",
			last.Number, rebuilt.Number,
		)
	}
	keys := make([]string, 0, len(rebuilt.Slices))
	for _, slice := range rebuilt.Slices {
		keys = append(keys, slice.ServiceKey)
	}
	return testwriter.Rebuild{Replaced: last.Number, ServiceKeys: keys}, nil
}

// owesRebuiltCopies reports whether the build still holds the permission its
// rebuild from scratch granted to remove the replaced build's working copies.
// saveFreshBuild grants it, with replace_copies, to a build that holds only
// the rebuild's own target (whose ID is the build's attempt ID) at base
// generation 0 with nothing queued, and the first removal step that succeeds
// ends it. Until that build's setup is first ready no worker reads an
// assignment, so its copies hold only what they held at the rebuild. Any later
// target or base change in the same build ends the permission too: a build
// saved ready with replace_copies still set never has edits made since then
// removed.
func (build buildFile) owesRebuiltCopies() bool {
	if !build.ReplaceCopies || len(build.Targets) != 1 || build.BaseGeneration != 0 ||
		build.PendingBaseGen != nil || len(build.PendingTargets) != 0 {
		return false
	}
	target := build.Targets[0]
	return target.ID == build.AttemptID && target.Cause == buildTargetRebuild
}
