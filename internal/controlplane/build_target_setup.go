// This file prepares the refs and working copies of a saved build target.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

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
	saved, err := c.restartBuildSetup(string(p.TargetID))
	if err != nil {
		release()
		return nil, err
	}
	var prepareErr error
	if len(saved.PendingTargets) > 0 {
		release()
		prepareErr = c.prepareTargetTransitions(accepted, team)
	} else {
		prepareErr = c.resumeInitialBuildTarget(work, team, saved)
		release()
	}
	// The outcome is read from the saved target so a pause or newer acceptance
	// during preparation is reflected in the response.
	progress, err := c.readBuildTarget(accepted, team, string(p.TargetID))
	if err != nil {
		return nil, err
	}
	if prepareErr != nil && progress.Setup.Progress.Kind() != genhighbay.BuildSetupStateKindStopped {
		return nil, genhighbay.MakeUnavailable(prepareErr)
	}
	return progress, nil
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
	observed, err := team.ReadTeam(ctx)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	saved, err := c.buildAtTarget(targetID)
	if err != nil {
		return nil, err
	}
	return saved.targetProgress(observed), nil
}

// restartBuildSetup records the owner's retry before resuming preparation.
// Acquiring both copy turns before calling this also permits interrupted work
// whose last on-disk state is still preparing to resume after restart.
func (c *ControlPlane) restartBuildSetup(targetID string) (buildFile, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, err := c.buildAtTarget(targetID)
	if err != nil {
		return buildFile{}, err
	}
	if saved.TargetSetup.State == "ready" {
		return buildFile{}, genhighbay.MakeConflict(errors.New("Setup is already complete for this target."))
	}
	saved.TargetSetup = buildTargetSetup{State: "preparing"}
	if err := c.cards.saveOpenBuild(saved); err != nil {
		return buildFile{}, genhighbay.MakeUnavailable(fmt.Errorf("save setup retry: %w", err))
	}
	return saved, nil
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
