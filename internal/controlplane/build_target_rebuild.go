// This file owns the explicit rebuilding of working copies for a saved target.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"
)

var (
	// ErrWorkersRunning is what Team.WhileWorkersClosed returns, without
	// calling remove, while a Builder or Tester session of the project still
	// runs. RebuildFromScratch turns it into a conflict that keeps every copy.
	ErrWorkersRunning = errors.New("a Builder or Tester session of the project is still running")
)

// RebuildFromScratch starts a new numbered build from the exact selected
// target. It pauses the build and stops the workers Highbay started. Then,
// while the project's terminal owner confirms from a fresh terminal list that
// no Builder or Tester session runs and holds off every start and restart of
// a role, it settles the paused build's saved merge attempt, writes the new
// build's record, removes the copies that hold the paused build's work and
// puts the record in place, all under the card lock. This request is the
// only one that ever removes a working copy: Retry build setup and a server
// restart prepare the new build with the copies they find. The old branches
// stay available.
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
	// The removal runs inside the terminal owner's check, which reads Herdr
	// Core now rather than its last observation: a session the person
	// attached, or a worker Highbay could not stop, keeps every copy.
	var saved buildFile
	var saveErr error
	err = team.WhileWorkersClosed(work, func() error {
		saved, saveErr = c.saveFreshBuild(work, workspace, repo, prefix, string(p.TargetID), number)
		return saveErr
	})
	switch {
	case saveErr != nil:
		return nil, saveErr
	case errors.Is(err, ErrWorkersRunning):
		return nil, genhighbay.MakeConflict(errors.New("A Builder or Tester session is still running in this build's " +
			"working copies, so Highbay kept every copy and the build stays paused. Close the session, then choose " +
			"Rebuild from scratch again."))
	case err != nil:
		return nil, genhighbay.MakeUnavailable(fmt.Errorf("Highbay could not check whether a Builder or Tester "+
			"session is still running, so it kept every working copy and the build stays paused. Try again: %w", err))
	}
	prepareErr := c.prepareInitialBuildTarget(work, team, saved, workspace, repo)
	release()
	return c.startPreparedBuildWorkers(accepted, team, saved.AttemptID, prepareErr)
}

// saveFreshBuild replaces the paused build with a new numbered one. The caller
// runs it inside Team.WhileWorkersClosed, so it must not call the Team. Under
// the card lock it checks that the build is still paused at the selected
// target, settles the build's saved merge attempt and checks that the
// project checkout has not moved. It then builds the new record, checks
// every copy it would remove and stages the record: every check, and every
// write the record needs, is done before the paused build's own working
// copies are removed, and only the rename that puts the record in place
// comes after. A refusal by a check writes nothing, and a failure before the
// removals keeps every copy. A failure after one, the rename included,
// leaves the paused build current with every copy not yet removed, which
// choosing Rebuild from scratch again checks before removing any.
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
	// The rebuild settles a merge attempt of the paused build under the card
	// lock, before any copy is removed. An attempt that left the checkout
	// exactly as it found it changed nothing, so it goes with its build,
	// which records no merge. Any other attempt refuses the rebuild and keeps
	// the build, its copies and the attempt as they are.
	if attempt := current.MergeAttempt; attempt != nil && !checkoutUnchangedByMerge(ctx, repo, attempt) {
		return buildFile{}, unsettledMergeRefusal(current.Number, attempt)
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
	buildRoles, existingSuite, err := c.studioBuildRoles(ctx, len(current.Slices), changesFlows, repo, prefix, target.BaseCommit)
	if err != nil {
		return buildFile{}, err
	}
	// Building the new record reuses the paused build's slice storage, so the
	// copies it holds are named first.
	roles, rebuild := replacedCopies(current, buildRoles != buildRolesBuilderOnly)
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
	saved.Paused = false
	saved.MergeAttempt, saved.CopyReviews = nil, nil
	saved.BaseGeneration, saved.BaseCommits, saved.PendingBaseGen = 0, map[int]string{0: target.BaseCommit}, nil
	saved.AssembledCommit, saved.AutoVerifyFailure, saved.LastRepairedRunID = "", nil, ""
	saved.Roles, saved.TestWriterOnly = buildRoles, buildRoles == buildRolesTestWriterOnly
	if saved.TestWriterOnly {
		saved.AssembledCommit = target.BaseCommit
	}
	saved.Builder, saved.TestWriter, saved.ReportNumber = builderAssignment{}, testWriterAssignment{State: testsAssigned}, 0
	for i, slice := range saved.Slices {
		saved.Slices[i] = sliceAssignment{ServiceKey: slice.ServiceKey, State: "queued", WorkerSlot: -1}
	}
	assignIdleBuilderSlotsToQueuedSlices(&saved)
	state.Current = &saved
	if err := c.checkReplacedCopies(ctx, workspace, roles, rebuild); err != nil {
		return buildFile{}, rebuildStopped(current.Number, 0, err)
	}
	staged, err := c.cards.stageProjectBuilds(state)
	if err != nil {
		return buildFile{}, rebuildStopped(current.Number, 0, err)
	}
	removed, err := c.removeReplacedCopies(ctx, workspace, repo, target, roles, rebuild)
	if err != nil {
		return buildFile{}, rebuildStopped(current.Number, removed, err)
	}
	err = c.cards.publishProjectBuilds(staged)
	if !savePublished(err) {
		return buildFile{}, rebuildStopped(current.Number, removed, err)
	}
	// A record in place has replaced the paused build for every later read,
	// so setup goes on. When its folder flush failed, the next save flushes
	// the folder again; until then a machine crash can bring back the paused
	// build with these copies removed, and choosing Rebuild from scratch
	// again checks the copies still there before removing any. When the
	// paused build's merge comparison could not be removed, the server's next
	// start removes it.
	if err != nil {
		step := "flush the rebuilt build record"
		if _, kept := err.(*keptComparisonError); kept {
			step = "remove the replaced build's merge comparison"
		}
		span := trace.SpanFromContext(ctx)
		span.RecordError(err)
		span.SetStatus(codes.Error, step)
	}
	return saved, nil
}

// replacedCopies names the working copies of the paused build that a rebuild
// replaces: one per Builder slot, and the Tester's when the new build has a
// Tester to prepare a copy for, with the replaced build's number and Builder
// services that name its branches.
func replacedCopies(replaced buildFile, withTester bool) ([]testwriter.Role, testwriter.Rebuild) {
	roles := make([]testwriter.Role, 0, len(replaced.WorkerSlots)+1)
	for _, slot := range replaced.WorkerSlots {
		roles = append(roles, testwriter.BuilderSlotRole(slot.Slot))
	}
	if withTester {
		roles = append(roles, testwriter.TestsRole)
	}
	keys := make([]string, 0, len(replaced.Slices))
	for _, slice := range replaced.Slices {
		keys = append(keys, slice.ServiceKey)
	}
	return roles, testwriter.Rebuild{Replaced: replaced.Number, ServiceKeys: keys}
}

// checkReplacedCopies checks every copy a rebuild would remove before any is
// removed, so a copy it must keep, or a Tester copy an operation holds, stops
// the rebuild with nothing removed. The caller holds the card lock.
func (c *ControlPlane) checkReplacedCopies(
	ctx context.Context, workspace string, roles []testwriter.Role, rebuild testwriter.Rebuild,
) error {
	if slices.Contains(roles, testwriter.TestsRole) {
		if err := c.requireTesterCopyAvailableLocked(); err != nil {
			return err
		}
	}
	for _, role := range roles {
		if err := testwriter.CheckRebuiltCopy(ctx, workspace, role, rebuild); err != nil {
			return err
		}
	}
	return nil
}

// removeReplacedCopies removes the copies a rebuild replaces, which
// checkReplacedCopies checked, and returns how many it removed, also when it
// stops. It checks the project checkout again right before each removal, and
// DiscardCopy reads each copy's fate again right before removing it.
// Cancelling the request does not stop it, but the removals keep the
// request's deadline, which buildStartDeadline sets, so a Git command that
// hangs cannot keep the card lock, or the Team's hold on Builder and Tester
// starts, past it; a context without a deadline removes nothing. The caller
// holds the card lock, which orders Highbay's own writers only: a Git
// command or editor in a copy can still change it after the last check.
func (c *ControlPlane) removeReplacedCopies(
	ctx context.Context, workspace, repo string, target publishedBuildTarget,
	roles []testwriter.Role, rebuild testwriter.Rebuild,
) (int, error) {
	deadline, _ := ctx.Deadline()
	removing, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	removed := 0
	for _, role := range roles {
		if err := checkProjectCheckout(removing, repo, target.ProjectBranch, target.ProjectCommit); err != nil {
			return removed, err
		}
		done, err := testwriter.DiscardCopy(removing, workspace, role, rebuild)
		if err != nil {
			return removed, err
		}
		if done {
			removed++
		}
	}
	return removed, nil
}

// unsettledMergeRefusal refuses a rebuild while the paused build's saved merge
// attempt may have changed the project. Nothing is removed and the build
// stays paused. Review changes records a confirmed attempt's merge when it
// can prove it reached Git; an unconfirmed attempt is never recovered
// automatically, so its text makes no such promise.
func unsettledMergeRefusal(number int, attempt *mergeAttempt) error {
	restore := fmt.Sprintf("or check out %s at %s with no uncommitted tracked change and no Git operation in "+
		"progress, then choose Rebuild from scratch again", attempt.Branch, attempt.BaseCommit)
	if attempt.Unconfirmed {
		return genhighbay.MakeConflict(fmt.Errorf("Highbay could not confirm what build %d's merge into %s "+
			"changed, so it kept the build paused with its working copies. Check %s, then merge again from "+
			"Review changes in Validate, %s.", number, attempt.Branch, attempt.Branch, restore))
	}
	return genhighbay.MakeConflict(fmt.Errorf("Build %d's merge into %s may have changed the project checkout, "+
		"so Highbay kept the build paused with its working copies. Open Review changes in Validate to record "+
		"the merge if it reached Git, %s.", number, attempt.Branch, restore))
}

// rebuildStopped states what a rebuild that stopped before saving the new
// build changed. The paused build stays current, so the person chooses Rebuild
// from scratch again; Resume cannot start a worker whose copy was removed. A
// stop before any removal keeps its own refusal. A copy kept for the person's
// work, a held Tester copy and a moved checkout are conflicts the person
// resolves; any other failure is unavailable.
func rebuildStopped(number, removed int, err error) error {
	var refused *goa.ServiceError
	typed := errors.As(err, &refused)
	if removed == 0 && typed {
		return err
	}
	conflict := errors.Is(err, testwriter.ErrCopyKept) || errors.Is(err, testwriter.ErrFolderInUse) ||
		errors.Is(err, errTesterCheckHeld) || typed && refused.Name == "conflict"
	if removed > 0 {
		copies := "working copies"
		if removed == 1 {
			copies = "working copy"
		}
		err = fmt.Errorf("Highbay removed %d %s of build %d, then stopped. Build %d stays paused; choosing "+
			"Rebuild from scratch again checks the remaining copies before removing any. Why it stopped: %w",
			removed, copies, number, number, err)
	}
	if conflict {
		return genhighbay.MakeConflict(err)
	}
	return genhighbay.MakeUnavailable(err)
}
