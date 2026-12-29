// This file resumes the paused build and pins a moved project before work starts.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	goa "goa.design/goa/v3/pkg"
)

// ResumeBuild opens the paused target to workers again. If the project has
// moved, the server checks the saved design and prepares a successor first.
func (c *ControlPlane) ResumeBuild(
	ctx context.Context, p *genhighbay.ResumeBuildPayload,
) (*genhighbay.BuildTargetProgress, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	accepted, finish, err := c.admitBuildStart(ctx)
	if err != nil {
		return nil, err
	}
	work, cancel := c.buildStartDeadline(accepted)
	defer cancel()
	target, preparing, err := c.resumeBuildTarget(work, string(p.TargetID))
	if err != nil {
		finish()
		return nil, err
	}
	if preparing {
		go c.prepareAcceptedTargets(accepted, finish, team)
		return c.readBuildTarget(ctx, team, target.ID)
	}
	defer finish()
	progress, err := c.readBuildTarget(accepted, team, target.ID)
	if err != nil || progress.Setup.Progress.Kind() != genhighbay.BuildSetupStateKindReady {
		return progress, err
	}
	if err := team.StartBuildWorkers(accepted, genhighbay.BuildTargetID(target.ID)); err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	c.scheduleAutoVerification()
	return c.readBuildTarget(accepted, team, target.ID)
}

// resumeBuildTarget reads one exact project checkout and compares it again
// before saving any change to the paused state.
func (c *ControlPlane) resumeBuildTarget(ctx context.Context, targetID string) (buildTarget, bool, error) {
	workspace := c.currentWorkspaceDir()
	c.mu.RLock()
	saved, _, err := c.buildAtTarget(ctx, workspace, targetID)
	if err != nil {
		c.mu.RUnlock()
		return buildTarget{}, false, err
	}
	target := *saved.newestAcceptedTarget()
	last := target.Agreements[len(target.Agreements)-1]
	_, revision, err := c.agreementRevision(last)
	c.mu.RUnlock()
	if err != nil {
		return buildTarget{}, false, genhighbay.MakeUnavailable(err)
	}
	repo, prefix, err := resolveStarterRepo(ctx, workspace)
	if err != nil {
		return buildTarget{}, false, genhighbay.MakeUnavailable(err)
	}
	branch, commit, err := projectCheckout(ctx, repo)
	if err != nil {
		return buildTarget{}, false, genhighbay.MakeUnavailable(err)
	}
	moved := branch != target.ProjectBranch || commit != target.ProjectCommit
	if moved {
		c.mu.RLock()
		repair, err := c.cards.architectureRepairForBuild(target)
		c.mu.RUnlock()
		if err != nil {
			return buildTarget{}, false, err
		}
		if repair != nil {
			return buildTarget{}, false, drawingReviewBuildCheckoutChanged(repair)
		}
		if err := checkDesignBase(ctx, workspace, commit, revision.madeFrom); err != nil {
			return buildTarget{}, false, genhighbay.MakeConflict(errors.New("The project design changed while the build was paused. Reconcile the agreed design before resuming."))
		}
		if err := checkBuildProgramHistory(ctx, repo, revision, commit,
			"Switch the project to a branch that contains that commit, then resume the build."); err != nil {
			return buildTarget{}, false, err
		}
		// A refused dependency check leaves the paused target available.
		if err := c.checkBuildRuntimeDependencies(ctx, repo, prefix, commit, saved, revision); err != nil {
			var refusal *goa.ServiceError
			if !errors.As(err, &refusal) || refusal.Name != "design_changed_outside" && refusal.Name != "conflict" {
				return buildTarget{}, false, err
			}
			reason := refusal.Message
			if refusal.Name == "design_changed_outside" {
				reason = fmt.Sprintf("Highbay couldn’t verify go.mod at project commit %s for this paused Build.", commit)
			}
			return buildTarget{}, false, genhighbay.MakeConflict(fmt.Errorf(
				"%s %s", reason, buildResumeOnPinnedProject(target.ProjectCommit),
			))
		}
	}

	observedBase := saved.CurrentBaseCommit()
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, _, err = c.buildAtTarget(ctx, workspace, targetID)
	if err != nil {
		return buildTarget{}, false, err
	}
	if moved && observedBase != saved.CurrentBaseCommit() {
		return buildTarget{}, false, genhighbay.MakeConflict(errors.New(
			"The Build's dependency base changed while Highbay checked this commit. Reopen the Build, then resume.",
		))
	}
	if err := checkProjectCheckout(ctx, repo, branch, commit); err != nil {
		return buildTarget{}, false, err
	}
	if moved {
		id, err := newStudioAttemptID()
		if err != nil {
			return buildTarget{}, false, genhighbay.MakeUnavailable(err)
		}
		target = buildTarget{
			ID: id, ProjectBranch: branch, ProjectCommit: commit,
			DesignCommit: target.DesignCommit, Agreements: slices.Clone(target.Agreements), Cause: buildTargetProjectMoved,
		}
		saved.queueTarget(buildTargetTransition{buildTarget: target, PredecessorID: targetID})
	}
	saved.Paused = false
	if err := c.cards.saveOpenBuild(saved); err != nil {
		return buildTarget{}, false, genhighbay.MakeUnavailable(err)
	}
	return target, saved.canPreparePendingSetup(), nil
}

// buildResumeOnPinnedProject tells the owner which commit to check out when
// dependency changes prevent a paused Build from resuming on a newer commit.
func buildResumeOnPinnedProject(commit string) string {
	return "To keep this Build and its working copies, save any uncommitted project edits before you " +
		"check out a local branch at commit " + commit + ". Then select Resume build. Later commits stay on their branch."
}

// projectCheckout returns a local branch name or an empty name on a detached
// checkout, together with the commit that was checked out.
func projectCheckout(ctx context.Context, repo string) (string, string, error) {
	branch, attached, err := checkedOutBranch(ctx, repo)
	if err != nil {
		return "", "", err
	}
	if !attached {
		branch = ""
	}
	commit, err := runGitRead(ctx, repo, "rev-parse", "--verify", "HEAD^{commit}")
	return branch, strings.TrimSpace(string(commit)), err
}

// checkProjectCheckout refuses a moved ref or a different checked-out branch.
func checkProjectCheckout(ctx context.Context, repo, branch, commit string) error {
	currentBranch, currentCommit, err := projectCheckout(ctx, repo)
	if err != nil {
		return genhighbay.MakeUnavailable(err)
	}
	if branch != currentBranch || commit != currentCommit {
		return genhighbay.MakeConflict(errors.New("The project checkout changed. Review its current branch and commit before trying again."))
	}
	return nil
}
