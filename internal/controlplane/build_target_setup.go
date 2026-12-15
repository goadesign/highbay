// This file prepares the refs and working copies of a saved build target.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"go.opentelemetry.io/otel/codes"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// StartBuildWorkers asks the team owner to start missing workers for the
// accepted target. A process-start failure leaves the saved setup ready.
func (c *ControlPlane) StartBuildWorkers(
	ctx context.Context, p *genhighbay.StartBuildWorkersPayload,
) (*genhighbay.BuildTargetProgress, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	if err := team.StartBuildWorkers(ctx, p.TargetID); err != nil {
		var changed *genhighbay.BuildTargetChanged
		var policy *TeamPolicyRefusal
		var named interface{ GoaErrorName() string }
		switch {
		case errors.As(err, &changed):
			return nil, changed
		case errors.As(err, &policy):
			return nil, genhighbay.MakeUnprocessable(errors.New(policy.Step("then choose Start the agents again.")))
		case errors.As(err, &named) && (named.GoaErrorName() == "conflict" || named.GoaErrorName() == "unprocessable"):
			return nil, err
		default:
			return nil, genhighbay.MakeUnavailable(err)
		}
	}
	return c.readBuildTarget(ctx, team, string(p.TargetID))
}

// FinishBuildSetup retries the saved preparation for the exact build target.
// It uses the same preparation as the original start and keeps existing work.
func (c *ControlPlane) FinishBuildSetup(
	ctx context.Context, p *genhighbay.FinishBuildSetupPayload,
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
	saved, priorStep, err := c.restartBuildSetup(work, string(p.TargetID))
	if err != nil {
		release()
		return nil, err
	}
	var prepareErr error
	switch {
	case saved.PendingBaseGen != nil || len(saved.PendingTargets) > 0:
		release()
		prepareErr = c.prepareTargetTransitions(accepted, team)
	case priorStep == "start_workers":
		release()
	case priorStep == "prepare_workers":
		prepareErr = c.resumePublishedTargetWorkers(work, team, saved)
		release()
	default:
		prepareErr = c.resumeInitialBuildTarget(work, team, saved)
		release()
	}
	return c.startPreparedBuildWorkers(accepted, team, string(p.TargetID), prepareErr)
}

// startPreparedBuildWorkers starts workers after releasing the copy turns.
// The owner still receives a ready target if a worker cannot be started.
func (c *ControlPlane) startPreparedBuildWorkers(
	ctx context.Context, team Team, targetID string, prepareErr error,
) (*genhighbay.BuildTargetProgress, error) {
	progress, err := c.readBuildTarget(ctx, team, targetID)
	if err != nil {
		return nil, err
	}
	if prepareErr != nil && progress.Setup.Progress.Kind() != genhighbay.BuildSetupStateKindStopped {
		return nil, genhighbay.MakeUnavailable(prepareErr)
	}
	if progress.Paused {
		if progress.Setup.Progress.Kind() == genhighbay.BuildSetupStateKindPreparing {
			if prep, ok := progress.Setup.Progress.AsPreparing(); ok && prep.Step == "start_workers" {
				if err := c.saveBuildTargetSetup(targetID, buildTargetSetup{State: "ready"}); err != nil {
					return nil, err
				}
				return c.readBuildTarget(ctx, team, targetID)
			}
		}
		return progress, nil
	}
	readyToStart := progress.Setup.Progress.Kind() == genhighbay.BuildSetupStateKindReady
	startingWorkers := false
	if !readyToStart && progress.Setup.Progress.Kind() == genhighbay.BuildSetupStateKindPreparing {
		if prep, ok := progress.Setup.Progress.AsPreparing(); ok && prep.Step == "start_workers" {
			readyToStart = true
			startingWorkers = true
		}
	}
	if !readyToStart {
		return progress, nil
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.start_prepared_build_workers")
	defer span.End()
	if err := team.StartBuildWorkers(ctx, genhighbay.BuildTargetID(targetID)); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "start prepared build workers")
	}
	if startingWorkers && c.serverCtx.Err() == nil {
		if err := c.saveBuildTargetSetup(targetID, buildTargetSetup{State: "ready"}); err != nil {
			return nil, err
		}
	}
	return c.readBuildTarget(ctx, team, targetID)
}

// resumeInitialBuildTarget resolves the project before replaying the saved
// initial target's preparation.
func (c *ControlPlane) resumeInitialBuildTarget(ctx context.Context, team Team, saved buildFile) error {
	workspace := c.currentWorkspaceDir()
	repo, _, err := resolveStarterRepo(ctx, workspace)
	if err != nil {
		setup := buildTargetSetup{State: "stopped", Step: "prepare_base", Reason: "The project repository could not be opened. Open the project and finish setup again."}
		return errors.Join(err, c.saveBuildTargetSetup(saved.newestAcceptedTarget().ID, setup))
	}
	return c.prepareInitialBuildTarget(ctx, team, saved, workspace, repo)
}

// readBuildTarget pairs the saved target with observed workers for a response.
// It refuses an intervening target change, including while reading team state.
func (c *ControlPlane) readBuildTarget(
	ctx context.Context, team Team, targetID string,
) (*genhighbay.BuildTargetProgress, error) {
	observed, err := team.ReadWorkspaceTeam(ctx)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	workspace := c.currentWorkspaceDir()
	c.mu.RLock()
	defer c.mu.RUnlock()
	saved, runs, err := c.buildAtTarget(ctx, workspace, targetID)
	if err != nil {
		return nil, err
	}
	record, found, err := c.cards.load(saved.ChangeID)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	if !found {
		return nil, genhighbay.MakeUnavailable(errors.New("open build has no change card"))
	}
	disposition := genhighbay.BuildDispositionKindBuilding
	if passingTargetRun(saved, eligibleBuildRuns(saved, runs)) != nil {
		disposition = genhighbay.BuildDispositionKindPassed
	}
	return c.targetProgress(ctx, workspace, saved, record, observed, runs, disposition)
}

// restartBuildSetup records the owner's retry before resuming preparation and
// returns the prior step so published targets resume worker preparation or
// launch instead of replaying g0 base publication.
func (c *ControlPlane) restartBuildSetup(ctx context.Context, targetID string) (buildFile, string, error) {
	workspace := c.currentWorkspaceDir()
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, _, err := c.buildAtTarget(ctx, workspace, targetID)
	if err != nil {
		return buildFile{}, "", err
	}
	if saved.TargetSetup.State == "ready" {
		return buildFile{}, "", genhighbay.MakeConflict(errors.New("Setup is already complete for this target."))
	}
	priorStep := saved.TargetSetup.Step
	nextStep := "prepare_base"
	if saved.PendingBaseGen == nil && len(saved.PendingTargets) == 0 {
		switch priorStep {
		case "start_workers", "prepare_workers":
			nextStep = priorStep
		}
	}
	saved.TargetSetup = buildTargetSetup{State: "preparing", Step: nextStep}
	if err := c.cards.saveOpenBuild(saved); err != nil {
		return buildFile{}, "", genhighbay.MakeUnavailable(fmt.Errorf("save setup retry: %w", err))
	}
	return saved, priorStep, nil
}

// resumeSavedBuildSetup continues accepted preparation after a process
// restart and reconciles automatic verification for an already-ready build.
// A saved failure stays available for the owner's recovery action.
func (c *ControlPlane) resumeSavedBuildSetup() error {
	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	if err == nil && found {
		found, err = c.activeBuildFound(saved, found)
	}
	c.mu.RUnlock()
	if err != nil || !found {
		return err
	}
	if saved.TargetSetup.State == "ready" && !saved.Paused {
		saved, err = c.queueServiceLocationRebuild(saved)
		if err != nil {
			return err
		}
	}
	if saved.TargetSetup.State != "preparing" {
		c.scheduleAutoVerification()
		return nil
	}
	ctx := WithPrincipal(c.serverCtx, Principal{ID: c.team.Owner, CallerID: "highbay", Kind: CallerUser})
	accepted, finish, err := c.admitBuildStart(ctx)
	if err != nil {
		return err
	}
	switch {
	case len(saved.PendingTargets) > 0 || saved.PendingBaseGen != nil:
		go c.prepareAcceptedTargets(accepted, finish, c.team.Service)
	case saved.TargetSetup.Step == "start_workers":
		go c.resumeSavedWorkerStart(accepted, finish, saved)
	case saved.TargetSetup.Step == "prepare_workers":
		go c.resumeSavedPublishedWorkers(accepted, finish, saved)
	default:
		go c.resumeSavedInitialTarget(accepted, finish, saved)
	}
	return nil
}

// queueServiceLocationRebuild prepares a replacement for a published base
// whose inventory cannot name service locations. The previous base and its
// working copies stay available while the same saved inputs are rebuilt.
func (c *ControlPlane) queueServiceLocationRebuild(saved buildFile) (buildFile, error) {
	ctx, cancel := context.WithTimeout(c.serverCtx, layoutReadTimeout)
	defer cancel()
	repo, prefix, err := resolveStarterRepo(ctx, c.activeWorkspaceDir)
	if err != nil || !buildNeedsServiceLocations(ctx, repo, prefix, saved) {
		return saved, nil
	}
	// Startup owns this transition before any requests can change the target.
	next, err := buildFromSameInputs(saved)
	if err != nil {
		return buildFile{}, err
	}
	return next, c.cards.saveOpenBuild(next)
}

// buildFromSameInputs prepares a new generation with the exact agreements
// and project commit the user already accepted. The caller saves it once.
func buildFromSameInputs(saved buildFile) (buildFile, error) {
	target := *saved.newestAcceptedTarget()
	id, err := newStudioAttemptID()
	if err != nil {
		return buildFile{}, err
	}
	predecessor := target.ID
	target.ID = id
	target.Cause = buildTargetRebuild
	saved.PendingTargets = append(saved.PendingTargets, buildTargetTransition{
		buildTarget: target, PredecessorID: predecessor,
	})
	saved.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_base"}
	return saved, nil
}

// resumeSavedWorkerStart finishes launching workers for an already-published
// target interrupted during start_workers.
func (c *ControlPlane) resumeSavedWorkerStart(ctx context.Context, finish func(), saved buildFile) {
	defer finish()
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.resume_worker_start")
	defer span.End()
	target := saved.newestAcceptedTarget()
	if target == nil {
		return
	}
	if _, err := c.startPreparedBuildWorkers(ctx, c.team.Service, target.ID, nil); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "resume worker start")
	}
}

// resumeSavedPublishedWorkers finishes worker copy preparation, role
// registration, and worker launch for a published target interrupted during
// prepare_workers (at either g0 or a successor generation).
func (c *ControlPlane) resumeSavedPublishedWorkers(ctx context.Context, finish func(), saved buildFile) {
	defer finish()
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.resume_published_workers")
	defer span.End()
	work, cancel := c.buildStartDeadline(ctx)
	defer cancel()
	release, err := c.holdTargetCopies(work)
	if err == nil {
		prepareErr := c.resumePublishedTargetWorkers(work, c.team.Service, saved)
		release()
		_, err = c.startPreparedBuildWorkers(ctx, c.team.Service, saved.newestAcceptedTarget().ID, prepareErr)
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "resume published workers")
	}
}

// resumePublishedTargetWorkers finishes copy creation, role registration, and
// worker handle sync for an already-published target (initial or successor)
// using its current base commit instead of replaying g0 publication.
func (c *ControlPlane) resumePublishedTargetWorkers(ctx context.Context, team Team, saved buildFile) (resultErr error) {
	target := saved.newestAcceptedTarget()
	if target == nil {
		return nil
	}
	workspace := c.currentWorkspaceDir()
	defer func() {
		if resultErr != nil && c.serverCtx.Err() == nil {
			setup := buildTargetSetup{
				State: "stopped", Step: "prepare_workers",
				Reason: boundedBuildReason(testwriter.WithoutAbsolutePaths(resultErr.Error())),
			}
			resultErr = errors.Join(resultErr, c.saveBuildTargetSetup(target.ID, setup))
		}
	}()
	folders, err := c.preparePublishedTargetFolders(ctx, saved, nil, workspace, "", saved.CurrentBaseCommit())
	if err != nil {
		return err
	}
	if err := team.RegisterBuildRoles(ctx, folders); err != nil {
		return fmt.Errorf("register the build roles: %w", err)
	}
	if saved.BaseGeneration == 0 {
		if err := c.syncStudioWorkerHandles(ctx, team, saved.AttemptID); err != nil {
			return err
		}
	}
	return c.advancePublishedTargetSetup(target.ID)
}

// resumeSavedInitialTarget replays the first saved target before admitting
// its workers. The server owns the operation from acceptance through launch.
func (c *ControlPlane) resumeSavedInitialTarget(ctx context.Context, finish func(), saved buildFile) {
	defer finish()
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.resume_build_setup")
	defer span.End()
	work, cancel := c.buildStartDeadline(ctx)
	defer cancel()
	release, err := c.holdTargetCopies(work)
	if err == nil {
		prepareErr := c.resumeInitialBuildTarget(work, c.team.Service, saved)
		release()
		_, err = c.startPreparedBuildWorkers(ctx, c.team.Service, saved.newestAcceptedTarget().ID, prepareErr)
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "resume build setup")
	}
}

// prepareInitialBuildTarget publishes the accepted base before preparing
// workers. The caller owns both copy turns. Each step can be repeated with
// the same saved target after an interruption.
func (c *ControlPlane) prepareInitialBuildTarget(
	ctx context.Context, team Team, saved buildFile, workspace, repo string,
) (resultErr error) {
	target := saved.newestAcceptedTarget()
	step := "prepare_base"
	defer func() {
		if c.serverCtx.Err() != nil && resultErr != nil {
			return
		}
		setup := buildTargetSetup{State: "ready"}
		if resultErr != nil {
			setup = buildTargetSetup{
				State: "stopped", Step: step,
				Reason: boundedBuildReason(testwriter.WithoutAbsolutePaths(resultErr.Error())),
			}
		}
		resultErr = errors.Join(resultErr, c.saveBuildTargetSetup(target.ID, setup))
	}()
	commit := saved.BaseCommits[0]
	if err := publishBuildBranch(ctx, repo, testwriter.BaseBranch(saved.Number, 0), commit); err != nil {
		return fmt.Errorf("publish the generated base: %w", err)
	}
	for _, slice := range saved.Slices {
		if slice.WorkerSlot < 0 {
			continue
		}
		branch := testwriter.SliceBranch(saved.Number, slice.ServiceKey)
		if err := publishBuildBranch(ctx, repo, branch, commit); err != nil {
			return fmt.Errorf("publish the first branch for %s: %w", slice.ServiceKey, err)
		}
	}
	if saved.TestWriterOnly {
		if err := publishBuildBranch(ctx, repo, testwriter.BuilderRole.Branch(saved.Number), commit); err != nil {
			return fmt.Errorf("publish the checks-only branch: %w", err)
		}
	}

	step = "prepare_workers"
	if saved.ReplaceCopies {
		if err := c.discardRebuiltCopies(ctx, saved, workspace, repo); err != nil {
			return fmt.Errorf("rebuild the selected working copies: %w", err)
		}
	}
	builders := make([]BuilderWorkerSlot, 0, len(saved.WorkerSlots))
	for _, slice := range saved.Slices {
		if slice.WorkerSlot < 0 {
			continue
		}
		role := testwriter.BuilderSlotRole(slice.WorkerSlot)
		branch := testwriter.SliceBranch(saved.Number, slice.ServiceKey)
		copy, err := testwriter.MakeCopy(ctx, workspace, role, branch, commit)
		if err != nil {
			return fmt.Errorf("prepare the working copy for %s: %w", slice.ServiceKey, err)
		}
		builders = append(builders, BuilderWorkerSlot{Slot: slice.WorkerSlot, Folder: copy.Project(), ServiceKey: slice.ServiceKey})
	}
	var tester string
	if saved.Roles != buildRolesBuilderOnly {
		copy, err := testwriter.MakeCopy(ctx, workspace, testwriter.TestsRole, testwriter.TestsRole.Branch(saved.Number), commit)
		if err != nil {
			return fmt.Errorf("prepare the Tester's working copy: %w", err)
		}
		tester = copy.Project()
	}
	var folders BuildFolders = SliceBuilders{Builders: builders, TestWriterFolder: tester}
	if saved.TestWriterOnly {
		folders = TestWriterOnly{TestWriterFolder: tester}
	}
	if err := team.RegisterBuildRoles(ctx, folders); err != nil {
		return fmt.Errorf("register the build roles: %w", err)
	}
	return c.syncStudioWorkerHandles(ctx, team, saved.AttemptID)
}

// publishBuildBranch creates the ref once. An interrupted publication can
// revisit the same value, while an independently moved ref stays untouched.
func publishBuildBranch(ctx context.Context, repo, branch, commit string) error {
	ref := "refs/heads/" + branch
	current, err := runGitRead(ctx, repo, "rev-parse", "--verify", "--quiet", ref)
	if err == nil {
		if strings.TrimSpace(string(current)) == commit {
			return nil
		}
		return fmt.Errorf("branch %s already points to a different commit", branch)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || ctx.Err() != nil {
		return err
	}
	_, err = runGitWrite(ctx, repo, "update-ref", ref, commit, strings.Repeat("0", len(commit)))
	return err
}

// preparingBuildWork keeps a worker on its existing copy while the target
// is prepared or until the owner retries stopped setup.
func preparingBuildWork() error {
	return genhighbay.MakeNoBuild(errors.New("Target setup has not finished. Keep your working copy and wait for the target to be ready."))
}
