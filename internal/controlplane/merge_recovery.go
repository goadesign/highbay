// This file recovers a completed merge whose landing was not yet recorded.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// pendingMergeForReview selects only a recoverable attempt on the build that
// owns this offer. Reviewing a finished build cannot close a different build.
func pendingMergeForReview(build *buildFile, targetID string) *mergeAttempt {
	if build == nil || build.MergeAttempt == nil || build.MergeAttempt.Unconfirmed || build.MergeAttempt.ReviewID == "" {
		return nil
	}
	if !slices.ContainsFunc(build.Targets, func(target publishedBuildTarget) bool { return target.ID == targetID }) {
		return nil
	}
	return build.MergeAttempt
}

// recoverMergeBeforeReview closes a proven landing before the owner can open
// another offer for that build. It uses the recorded decision even when the
// browser reopened another result or the current checkout is on another branch.
// The caller holds the workspace and card locks through preparation. Git
// integration also holds the card lock through its branch writes and closure.
func (c *ControlPlane) recoverMergeBeforeReview(
	ctx context.Context, state projectBuilds, owner Principal, targetID string,
) (*genhighbay.MergedBranch, BuildIdentity, error) {
	attempt := pendingMergeForReview(state.Current, targetID)
	if attempt == nil {
		return nil, BuildIdentity{}, nil
	}
	request, observed, err := verifyrun.Read(c.runsDir, attempt.RunID)
	if err != nil {
		return nil, BuildIdentity{}, fmt.Errorf("read the saved merge's verification: %w", err)
	}
	if request.Owner != owner.ID || request.RunID != attempt.RunID ||
		request.StoryContext.TargetID != attempt.TargetID || observed.Kind != verifyrun.StateCompleted ||
		!observed.Report.Passed {
		return nil, BuildIdentity{}, errors.New("the saved merge attempt has no matching passing verification")
	}
	return c.recoverRecordedMerge(ctx, state, attempt, verifyrun.Run{Request: request, State: observed})
}

// recoverRecordedMerge checks a saved, authorized attempt against its bound
// workspace and records the same landing for either reader or action retry.
func (c *ControlPlane) recoverRecordedMerge(
	ctx context.Context, state projectBuilds, attempt *mergeAttempt, run verifyrun.Run,
) (*genhighbay.MergedBranch, BuildIdentity, error) {
	// Verify the bound workspace before attributing a branch's history to it.
	workspace := c.activeWorkspaceDir
	_, root, err := openModuleRootWithIdentity(workspace, c.boundWorkspaceDev, c.boundWorkspaceIno)
	if err != nil {
		return nil, BuildIdentity{}, err
	}
	if err := root.Close(); err != nil {
		return nil, BuildIdentity{}, err
	}
	repo, _, err := resolveStarterRepo(ctx, workspace)
	if err != nil {
		return nil, BuildIdentity{}, err
	}
	landing, err := recoverMergeAttempt(ctx, repo, attempt, run)
	if err != nil || landing == nil {
		return nil, BuildIdentity{}, err
	}
	return c.recordMergeLanding(state, attempt.ReviewID, run, landing)
}

// recoverMergeAttempt finds the first landing with the approved tree and
// commits on the recorded branch's integration history. A later commit may
// retain the landing. The base must be an ancestor of the landing, even when
// a fast-forward to the candidate reaches that base through a second parent.
// The caller holds the workspace and card locks. No Git command writes here.
func recoverMergeAttempt(
	ctx context.Context, repo string, attempt *mergeAttempt, run verifyrun.Run,
) (*genhighbay.MergedBranch, error) {
	if attempt.Unconfirmed {
		return nil, nil
	}
	branchRef := "refs/heads/" + attempt.Branch
	head, err := runGitRead(ctx, repo, "rev-parse", "--verify", "--quiet", branchRef)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return nil, nil
		}
		return nil, err
	}
	tip := strings.TrimSpace(string(head))
	if tip == attempt.BaseCommit {
		return nil, nil
	}
	commits, err := runGitRead(ctx, repo, "rev-list", "--first-parent", "--ancestry-path", "--reverse",
		"--no-commit-header", "--format=%H %T", attempt.BaseCommit+".."+tip)
	if err != nil {
		return nil, err
	}
	for line := range strings.SplitSeq(string(commits), "\n") {
		commit, tree, _ := strings.Cut(line, " ")
		if tree != attempt.Tree {
			continue
		}
		contains := true
		for _, approved := range mergeRunCommits(run) {
			ancestor, err := buildCommitInHistory(ctx, repo, approved, commit)
			if err != nil {
				return nil, err
			}
			if !ancestor {
				contains = false
				break
			}
		}
		if !contains {
			continue
		}
		latest, err := runGitRead(ctx, repo, "rev-parse", "--verify", branchRef)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(string(latest)) != tip {
			return nil, genhighbay.MakeBranchChanged(errors.New("The branch moved while Highbay checked the earlier merge. Review the current branch."))
		}
		landing := &genhighbay.MergedBranch{Branch: attempt.Branch, HeadCommit: commit}
		if attempt.DesignDocPath != "" {
			landing.DesignDocPath = &attempt.DesignDocPath
		}
		return landing, nil
	}
	return nil, nil
}

// recordMergeLanding closes the current build once and stores the original
// reviewed run and branch result, whether the merge just ran or was recovered.
func (c *ControlPlane) recordMergeLanding(
	state projectBuilds, reviewID genhighbay.MergeReviewID, run verifyrun.Run, landing *genhighbay.MergedBranch,
) (*genhighbay.MergedBranch, BuildIdentity, error) {
	proof := buildMerge{
		TargetID: run.Request.StoryContext.TargetID, RunID: run.Request.RunID, ReviewID: reviewID,
		Landing: &genhighbay.BranchCommit{Branch: landing.Branch, HeadCommit: landing.HeadCommit},
	}
	if landing.DesignDocPath != nil {
		proof.DesignDocPath = *landing.DesignDocPath
	}
	build := BuildIdentity{ChangeID: state.Current.ChangeID, StartedAt: state.Current.StartedAt}
	state.finishCurrentBuild(&proof)
	if err := c.cards.saveProjectBuilds(state); err != nil {
		return nil, BuildIdentity{}, err
	}
	return mergedBranchResult(proof, run), build, nil
}
