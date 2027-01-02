// This file prepares the refs and working copies of a saved build target.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// setupEnd is what a build setup preparer reports when it returns: why the
// preparation failed, if it did, and the result of the save that recorded
// where the setup ended, ready or stopped. Only the preparer that ran that
// save builds one, so an owner's action answers from the save's own result,
// never from a later read that another action can already have changed. The
// zero value reports a preparation that finished with its end saved, or an
// action that prepared nothing.
type setupEnd struct {
	// failure is the preparation's own error; nil when it finished.
	failure error
	// record is the result of recording the end: nil once saved and flushed;
	// an error savePublished accepts when other reads see the record but a
	// restart can undo it; otherwise why it isn't recorded, such as a failed
	// save or the server stopping first.
	record error
}

const (
	// buildReadAfterAction is the answer to an owner's build action when the
	// read of the build that follows the action failed.
	buildReadAfterAction = "Highbay couldn't read the build after this action."
	// setupStopUnrecorded is the answer when a build's setup failed and
	// Highbay couldn't record where it stopped.
	setupStopUnrecorded = "Highbay saved this build, but its setup didn't finish, and Highbay couldn't record where it stopped."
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
	targetID := string(p.TargetID)
	saved, priorStep, saveErr := c.restartBuildSetup(work, targetID)
	if !savePublished(saveErr) {
		release()
		return nil, saveErr
	}
	var progress *genhighbay.BuildTargetProgress
	switch {
	case saved.PendingBaseGen != nil || len(saved.PendingTargets) > 0:
		release()
		progress, err = c.answerQueuedSetup(accepted, team, targetID, c.prepareTargetTransitions(accepted, team))
	case priorStep == "start_workers":
		release()
		progress, err = c.startPreparedBuildWorkers(accepted, team, targetID, setupEnd{})
	case priorStep == "prepare_workers":
		end := c.resumePublishedTargetWorkers(work, team, saved)
		release()
		progress, err = c.startPreparedBuildWorkers(accepted, team, targetID, end)
	default:
		end := c.resumeInitialBuildTarget(work, team, saved)
		release()
		progress, err = c.startPreparedBuildWorkers(accepted, team, targetID, end)
	}
	if saveErr != nil {
		return nil, buildEffectFault(accepted, saveErr,
			"Highbay retried this build's setup, but "+publishedSaveCaveat(saveErr)+".")
	}
	return progress, err
}

// buildEffectFault answers an owner's build action that already changed the
// build when Highbay cannot report what that change led to. The answer is a
// fault, so the page reads the build again and shows what the action left.
// message says, in the owner's words, what took effect and what is at risk;
// err, which can name the cards folder, goes only to the call's span.
func buildEffectFault(ctx context.Context, err error, message string) error {
	span := trace.SpanFromContext(ctx)
	span.RecordError(err)
	span.SetStatus(codes.Error, message)
	return goa.Fault("%s", message)
}

// fault answers an owner's build action whose record of where the setup ended
// failed. A record other reads already see (savePublished) took effect, so
// the answer says what Highbay recorded and what a restart can undo;
// otherwise the setup still shows its earlier step. The record's error,
// which can name the cards folder, goes only to the call's span.
func (end setupEnd) fault(ctx context.Context) error {
	published := savePublished(end.record)
	switch {
	case end.failure == nil && published:
		return buildEffectFault(ctx, end.record,
			"Highbay finished this build's setup, but "+publishedSaveCaveat(end.record)+".")
	case end.failure == nil:
		return buildEffectFault(ctx, end.record, "Highbay couldn't record that this build's setup finished.")
	case published:
		return buildEffectFault(ctx, end.record,
			"Highbay recorded where this build's setup stopped, but "+publishedSaveCaveat(end.record)+".")
	default:
		return buildEffectFault(ctx, end.record, setupStopUnrecorded)
	}
}

// startPreparedBuildWorkers answers an owner's build action from where its
// setup ended (end), then starts the build's workers when the setup is ready
// for them. Callers release the copy turns first; one that prepared nothing
// passes the zero setupEnd. The preparation's failure goes to the call's span.
// An end Highbay couldn't record is a fault that starts nothing: the setup
// still shows its earlier step. Otherwise startReadyBuildWorkers reads the
// build the recorded end left, and a recorded end that a restart can undo is
// a fault, after any workers start, saying what took effect and what is at
// risk.
func (c *ControlPlane) startPreparedBuildWorkers(
	ctx context.Context, team Team, targetID string, end setupEnd,
) (*genhighbay.BuildTargetProgress, error) {
	if end.failure != nil {
		span := trace.SpanFromContext(ctx)
		span.RecordError(end.failure)
		span.SetStatus(codes.Error, "prepare the build's setup")
	}
	if !savePublished(end.record) {
		return nil, end.fault(ctx)
	}
	progress, err := c.startReadyBuildWorkers(ctx, team, targetID)
	if err != nil || end.record == nil {
		return progress, err
	}
	return nil, end.fault(ctx)
}

// startReadyBuildWorkers reads the build and starts its workers only when
// that read shows the target current, not paused, and ready or at
// start_workers, so a stopped, replaced or paused target starts nobody. A
// paused target at start_workers is recorded ready without starting them.
// The owner still receives a ready target if a worker cannot be started: the
// failure goes to the span, and Build offers Start the agents.
func (c *ControlPlane) startReadyBuildWorkers(
	ctx context.Context, team Team, targetID string,
) (*genhighbay.BuildTargetProgress, error) {
	progress, err := c.readBuildTarget(ctx, team, targetID)
	if err != nil {
		return nil, err
	}
	if progress.Paused {
		if progress.Setup.Progress.Kind() == genhighbay.BuildSetupStateKindPreparing {
			if prep, ok := progress.Setup.Progress.AsPreparing(); ok && prep.Step == "start_workers" {
				if err := c.saveBuildTargetSetup(targetID, buildTargetSetup{State: "ready"}); err != nil {
					return nil, setupEnd{record: err}.fault(ctx)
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
			return nil, setupEnd{record: err}.fault(ctx)
		}
	}
	return c.readBuildTarget(ctx, team, targetID)
}

// answerQueuedSetup answers Retry build setup after it prepared the build's
// queued targets, with err from that preparation. Their preparer, shared with
// Add to build, returns its failure joined with the result of the save that
// stopped the setup, so after a failure the read decides: a stopped setup
// shows its reason, and any other setup is a fault, because Highbay couldn't
// record where it stopped. This read goes once that preparer reports a
// setupEnd.
func (c *ControlPlane) answerQueuedSetup(
	ctx context.Context, team Team, targetID string, err error,
) (*genhighbay.BuildTargetProgress, error) {
	if err == nil {
		return c.startPreparedBuildWorkers(ctx, team, targetID, setupEnd{})
	}
	span := trace.SpanFromContext(ctx)
	span.RecordError(err)
	span.SetStatus(codes.Error, "prepare the queued build targets")
	progress, readErr := c.readBuildTarget(ctx, team, targetID)
	if readErr != nil {
		return nil, readErr
	}
	if progress.Setup.Progress.Kind() != genhighbay.BuildSetupStateKindStopped {
		return nil, buildEffectFault(ctx, err, setupStopUnrecorded)
	}
	return progress, nil
}

// resumeInitialBuildTarget resolves the project before replaying the saved
// initial target's preparation, and reports where that preparation ended.
func (c *ControlPlane) resumeInitialBuildTarget(ctx context.Context, team Team, saved buildFile) setupEnd {
	workspace := c.currentWorkspaceDir()
	repo, _, err := resolveStarterRepo(ctx, workspace)
	if err != nil {
		setup := buildTargetSetup{State: "stopped", Step: "prepare_base", Reason: "The project repository could not be opened. Open the project and finish setup again."}
		return setupEnd{failure: err, record: c.saveBuildTargetSetup(saved.newestAcceptedTarget().ID, setup)}
	}
	return c.prepareInitialBuildTarget(ctx, team, saved, workspace, repo)
}

// readBuildTarget answers an owner's build action with the saved target and
// its observed workers. Every caller reads after an action that can have
// changed the build (a save, a worker start or stop). A newer target is the
// typed change of target (BuildTargetChanged); any other failed read is a
// fault, so the page reads the build again.
func (c *ControlPlane) readBuildTarget(
	ctx context.Context, team Team, targetID string,
) (*genhighbay.BuildTargetProgress, error) {
	progress, err := c.observeBuildTarget(ctx, team, targetID)
	var changed *genhighbay.BuildTargetChanged
	if err != nil && !errors.As(err, &changed) {
		return nil, buildEffectFault(ctx, err, buildReadAfterAction)
	}
	return progress, err
}

// observeBuildTarget pairs the saved target with observed workers. It refuses
// an intervening target change, including while reading team state.
func (c *ControlPlane) observeBuildTarget(
	ctx context.Context, team Team, targetID string,
) (*genhighbay.BuildTargetProgress, error) {
	observed, err := team.ReadWorkspaceTeam(ctx)
	if err != nil {
		return nil, err
	}
	workspace := c.currentWorkspaceDir()
	c.mu.RLock()
	state, runs, err := c.projectBuildsAtTarget(ctx, workspace, targetID)
	var record storedChangeCard
	var found bool
	if err == nil {
		record, found, err = c.cards.load(state.Current.ChangeID)
	}
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.New("open build has no change card")
	}
	saved := *state.Current
	disposition := genhighbay.BuildDispositionKindBuilding
	if passingTargetRun(saved, eligibleBuildRuns(saved, runs)) != nil {
		disposition = genhighbay.BuildDispositionKindPassed
	}
	tester := c.readTesterAssignmentCheck(ctx, state)
	progress, _, err := c.targetProgress(ctx, workspace, state, tester, record, observed,
		buildVerificationEvidence{runs: runs}, disposition)
	return progress, err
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
	if saved.TargetSetup.CopyHoldID != "" || saved.TargetSetup.CopyOffer.ID != "" {
		return buildFile{}, "", genhighbay.MakeConflict(errors.New("Review and release the working copy before retrying build setup."))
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
	err = c.cards.saveOpenBuild(saved)
	if !savePublished(err) {
		return buildFile{}, "", genhighbay.MakeUnavailable(fmt.Errorf("save setup retry: %w", err))
	}
	return saved, priorStep, err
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
	if saved.TargetSetup.State != "preparing" {
		if saved.existingSuiteCommit() == "" || c.runsDir == "" {
			c.scheduleAutoVerification()
		} else {
			c.work.start(checkWork, func() { c.reconcileResumedStoryVerification(c.serverCtx, saved) })
		}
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
	if _, err := c.startPreparedBuildWorkers(ctx, c.team.Service, target.ID, setupEnd{}); err != nil {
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
		end := c.resumePublishedTargetWorkers(work, c.team.Service, saved)
		release()
		_, err = c.startPreparedBuildWorkers(ctx, c.team.Service, saved.newestAcceptedTarget().ID, end)
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "resume published workers")
	}
}

// resumePublishedTargetWorkers finishes copy creation, role registration, and
// worker handle sync for an already-published target (initial or successor)
// using its current base commit instead of replaying g0 publication, then
// records the next step (advancePublishedTargetSetup) and reports that end. A
// next step other reads already see is taken, even when its flush failed;
// any other failure stops the setup at prepare_workers.
func (c *ControlPlane) resumePublishedTargetWorkers(ctx context.Context, team Team, saved buildFile) setupEnd {
	target := saved.newestAcceptedTarget()
	if target == nil {
		return setupEnd{}
	}
	err := c.preparePublishedTargetWorkers(ctx, team, saved, *target)
	if err == nil {
		advanced := c.advancePublishedTargetSetup(target.ID)
		if savePublished(advanced) {
			return setupEnd{record: advanced}
		}
		err = advanced
	}
	return c.saveSetupEnd(target.ID, "prepare_workers", err)
}

// preparePublishedTargetWorkers creates the worker copies of the published
// target, registers its roles and syncs the Builders' handles.
func (c *ControlPlane) preparePublishedTargetWorkers(
	ctx context.Context, team Team, saved buildFile, target buildTarget,
) error {
	workspace := c.currentWorkspaceDir()
	if target.Cause == buildTargetStoryTests {
		copy, err := c.makeTesterCopy(ctx, workspace, saved.Number, saved.CurrentBaseCommit())
		if err != nil {
			return err
		}
		folders := TestWriterForTarget{
			TargetID: genhighbay.BuildTargetID(target.ID), TestWriterFolder: copy.Project(),
		}
		if err := team.RegisterBuildRoles(ctx, folders); err != nil {
			return fmt.Errorf("register the Tester: %w", err)
		}
		return nil
	}
	folders, err := c.preparePublishedTargetFolders(ctx, saved, nil, workspace, "", saved.CurrentBaseCommit())
	if err != nil {
		return err
	}
	if err := team.RegisterBuildRoles(ctx, folders); err != nil {
		return fmt.Errorf("register the build roles: %w", err)
	}
	if saved.BaseGeneration == 0 {
		return c.syncStudioWorkerHandles(ctx, team, saved.AttemptID)
	}
	return nil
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
		end := c.resumeInitialBuildTarget(work, c.team.Service, saved)
		release()
		_, err = c.startPreparedBuildWorkers(ctx, c.team.Service, saved.newestAcceptedTarget().ID, end)
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "resume build setup")
	}
}

// prepareInitialBuildTarget publishes the accepted base before preparing
// workers, then records where the setup ended and reports that end. The
// caller owns both copy turns. Each step can be repeated with the same saved
// target after an interruption.
func (c *ControlPlane) prepareInitialBuildTarget(
	ctx context.Context, team Team, saved buildFile, workspace, repo string,
) setupEnd {
	step, err := c.runInitialBuildSetup(ctx, team, saved, workspace, repo)
	return c.saveSetupEnd(saved.newestAcceptedTarget().ID, step, err)
}

// runInitialBuildSetup runs the initial target's setup steps and returns the
// step it reached, with the failure that stopped it there.
func (c *ControlPlane) runInitialBuildSetup(
	ctx context.Context, team Team, saved buildFile, workspace, repo string,
) (string, error) {
	step := "prepare_base"
	commit := saved.BaseCommits[0]
	if err := publishBuildBranch(ctx, repo, testwriter.BaseBranch(saved.Number, 0), commit); err != nil {
		return step, fmt.Errorf("publish the generated base: %w", err)
	}
	for _, slice := range saved.Slices {
		if slice.WorkerSlot < 0 {
			continue
		}
		branch := testwriter.SliceBranch(saved.Number, slice.ServiceKey)
		if err := publishBuildBranch(ctx, repo, branch, commit); err != nil {
			return step, fmt.Errorf("publish the first branch for %s: %w", slice.ServiceKey, err)
		}
	}
	if saved.TestWriterOnly {
		if err := publishBuildBranch(ctx, repo, testwriter.BuilderRole.Branch(saved.Number), commit); err != nil {
			return step, fmt.Errorf("publish the checks-only branch: %w", err)
		}
	}

	step = "prepare_workers"
	builders := make([]BuilderWorkerSlot, 0, len(saved.WorkerSlots))
	for _, slice := range saved.Slices {
		if slice.WorkerSlot < 0 {
			continue
		}
		role := testwriter.BuilderSlotRole(slice.WorkerSlot)
		branch := testwriter.SliceBranch(saved.Number, slice.ServiceKey)
		copy, err := c.prepareWorkingCopy(ctx, workspace, branch, commit, role, slice.WorkerSlot, slice.ServiceKey)
		if err != nil {
			return step, fmt.Errorf("prepare the working copy for %s: %w", slice.ServiceKey, err)
		}
		builders = append(builders, BuilderWorkerSlot{Slot: slice.WorkerSlot, Folder: copy.Project(), ServiceKey: slice.ServiceKey})
	}
	var tester string
	if saved.Roles != buildRolesBuilderOnly {
		copy, err := c.makeTesterCopy(ctx, workspace, saved.Number, commit)
		if err != nil {
			return step, fmt.Errorf("prepare the Tester's working copy: %w", err)
		}
		tester = copy.Project()
	}
	var folders BuildFolders = SliceBuilders{Builders: builders, TestWriterFolder: tester}
	if saved.TestWriterOnly {
		folders = TestWriterOnly{TestWriterFolder: tester}
	}
	if err := team.RegisterBuildRoles(ctx, folders); err != nil {
		return step, fmt.Errorf("register the build roles: %w", err)
	}
	return step, c.syncStudioWorkerHandles(ctx, team, saved.AttemptID)
}

// saveSetupEnd records where the preparation of the target targetID ended:
// ready when failure is nil, otherwise stopped at step with failure's reason.
// A failed preparation goes unrecorded while the server is stopping, so the
// next start resumes the step, and the end reports the server's stop as why.
func (c *ControlPlane) saveSetupEnd(targetID, step string, failure error) setupEnd {
	if failure != nil && c.serverCtx.Err() != nil {
		return setupEnd{failure: failure, record: c.serverCtx.Err()}
	}
	setup := buildTargetSetup{State: "ready"}
	if failure != nil {
		setup = stoppedBuildSetup(targetID, step, failure)
	}
	return setupEnd{failure: failure, record: c.saveBuildTargetSetup(targetID, setup)}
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
