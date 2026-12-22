// This file merges the exact approved result into the user's current branch.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/modelsettings"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// mergeSelection holds the server-derived inputs of an authorized comparison.
// ExpectedTree names the complete reviewed result. A completed selection
// replays its saved receipt without approval or Git writes.
type mergeSelection struct {
	ChangeID, RequestRevision, CandidateCommit, ReportDigest string
	RunID, TargetBranch, ExpectedHeadCommit, ExpectedTree    string
	TargetID                                                 genhighbay.BuildTargetID
	ReviewID                                                 genhighbay.MergeReviewID
	completed                                                bool
}

const (
	// mergeWriteTimeout bounds the two Git writes while the build and approval
	// are reserved. Rollback gets its own time budget if that limit expires.
	mergeWriteTimeout = 30 * time.Second
	// workerStopTimeout bounds lifecycle cleanup after the durable user action.
	workerStopTimeout = 45 * time.Second
)

var (
	// errMergeGitProcessActive means a Git hook may continue to use the working
	// tree after the Git command exits. In that case rollback is unconfirmed.
	errMergeGitProcessActive = errors.New("Git still has running child processes")
	// errMergeOwnershipLost means another Git operation switched branches or
	// moved the branch past the last tip Highbay verified, so a rollback would
	// discard that operation's work.
	errMergeOwnershipLost = errors.New("another Git operation changed the branch during the merge")
)

// MergeChange applies the exact comparison for an already approved run.
func (c *ControlPlane) MergeChange(
	ctx context.Context, p *genhighbay.MergeChangePayload,
) (*genhighbay.MergedBranch, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	principal, _ := PrincipalFromContext(ctx)
	selection, err := c.resolveMergeDecision(ctx, p.ChangeID, p.RunID, p.ReviewID)
	if err != nil {
		return nil, err
	}
	return c.mergeAndFinish(ctx, team, principal, &selection)
}

// ApproveAndMerge approves the exact report behind the selected comparison
// and applies that comparison. Ordinary Git refusals keep the saved approval.
func (c *ControlPlane) ApproveAndMerge(
	ctx context.Context, p *genhighbay.ApproveAndMergePayload,
) (*genhighbay.MergedBranch, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	principal, _ := PrincipalFromContext(ctx)
	selection, err := c.resolveMergeDecision(ctx, p.ChangeID, p.RunID, p.ReviewID)
	if err != nil {
		return nil, err
	}
	return c.approveSelectedAndMerge(ctx, team, principal, &selection)
}

// approveSelectedAndMerge uses the same approval owner as ApproveMerge.
// Once the approval is saved, Git integration completes independently of
// the browser connection. An already completed review only reads the receipt.
func (c *ControlPlane) approveSelectedAndMerge(
	ctx context.Context, team Team, principal Principal, merge *mergeSelection,
) (*genhighbay.MergedBranch, error) {
	if !merge.completed {
		if _, err := c.ApproveMerge(ctx, approvalFromMerge(merge)); err != nil {
			return nil, err
		}
	}
	return c.mergeAndFinish(context.WithoutCancel(ctx), team, principal, merge)
}

// approvalFromMerge names the same verification result across the two actions.
func approvalFromMerge(p *mergeSelection) *genhighbay.ApproveMergePayload {
	return &genhighbay.ApproveMergePayload{
		ChangeID: p.ChangeID, RequestRevision: p.RequestRevision,
		TargetID: p.TargetID, RunID: p.RunID, CandidateCommit: p.CandidateCommit, ReportDigest: p.ReportDigest,
	}
}

// mergeAndFinish merges the approved result, then stops the merged build's
// workers once mergeApproved has released the locks the team's assignment
// reads need.
func (c *ControlPlane) mergeAndFinish(
	ctx context.Context, team Team, principal Principal, p *mergeSelection,
) (*genhighbay.MergedBranch, error) {
	result, build, err := c.mergeApproved(ctx, principal, p)
	if err != nil {
		return nil, err
	}
	if build.ChangeID != "" {
		c.stopFinishedBuildWorkers(ctx, team, build)
		c.continueAfterMerge(ctx, build)
	}
	return result, nil
}

// continueAfterMerge starts the next eligible exact agreement prefix once the
// merged build releases its workers. Reconciliation refusals leave the
// agreements visible for the Architect to revise.
func (c *ControlPlane) continueAfterMerge(ctx context.Context, merged BuildIdentity) {
	accepted, finish, err := c.admitBuildStart(ctx)
	if err != nil {
		return
	}
	go c.startWaitingAgreements(accepted, finish, merged)
}

// startWaitingAgreements rereads the merged build and the ready prefix before
// using the same admission path as the owner's explicit add action.
func (c *ControlPlane) startWaitingAgreements(ctx context.Context, finish func(), merged BuildIdentity) {
	defer finish()
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.continue_after_merge")
	defer span.End()
	work, cancel := c.buildStartDeadline(ctx)
	defer cancel()
	work = WithPrincipal(work, Principal{ID: c.team.Owner, CallerID: "highbay", Kind: CallerUser})
	c.mu.RLock()
	builds, err := c.cards.loadProjectBuilds()
	c.mu.RUnlock()
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read merged build")
		return
	}
	if builds.Current != nil || len(builds.Finished) == 0 {
		return
	}
	last := builds.Finished[len(builds.Finished)-1]
	if last.Merge == nil || last.ChangeID != merged.ChangeID || !last.StartedAt.Equal(merged.StartedAt) {
		return
	}
	workspace, err := c.GetWorkspace(work)
	if err == nil && workspace.OpenBuild == nil && len(workspace.ReadyAgreements) > 0 {
		_, err = c.AddToBuild(work, &genhighbay.AddToBuildPayload{
			Agreements: workspace.ReadyAgreements,
			Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
		})
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "start agreements after merge")
	}
}

// mergeApproved holds the workspace lifetime and both copy turns for the Git
// transaction. The team calls back into the control plane to read assignments,
// so cleanup must run after this returns and releases those locks.
func (c *ControlPlane) mergeApproved(
	ctx context.Context, principal Principal, p *mergeSelection,
) (*genhighbay.MergedBranch, BuildIdentity, error) {
	busy := genhighbay.MakeWorkingCopyBusy(errors.New("Highbay is using the project or its build working copies. Try merging when that operation finishes."))
	if !c.workspaceMu.TryRLock() {
		return nil, BuildIdentity{}, busy
	}
	defer c.workspaceMu.RUnlock()
	if c.serverCtx.Err() != nil {
		return nil, BuildIdentity{}, busy
	}
	releaseBuilders, gotBuilders := c.acquireAllBuilderSlotTurns()
	if !gotBuilders {
		return nil, BuildIdentity{}, busy
	}
	defer releaseBuilders()
	select {
	case c.workingCopyTurn <- struct{}{}:
	default:
		return nil, BuildIdentity{}, busy
	}
	defer func() { <-c.workingCopyTurn }()

	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	approval := approvalFromMerge(p)
	c.mu.RLock()
	_, cardErr := c.ownedCard(principal, p.ChangeID)
	c.mu.RUnlock()
	if cardErr != nil {
		return nil, BuildIdentity{}, cardErr
	}
	req, observed, err := verifyrun.Read(c.runsDir, p.RunID)
	if err != nil || req.Owner != principal.ID || req.StoryContext.TargetID != string(p.TargetID) ||
		req.ChangeID != p.ChangeID || req.Plan.CandidateCommit != p.CandidateCommit ||
		req.Plan.RequestRevision != p.RequestRevision || observed.Kind != verifyrun.StateCompleted ||
		!observed.Report.Passed || observed.Report.Digest != p.ReportDigest {
		return nil, BuildIdentity{}, mergeNotApproved()
	}
	run := verifyrun.Run{Request: req, State: observed}
	c.mu.RLock()
	savedBuilds, readErr := c.cards.loadProjectBuilds()
	if readErr != nil {
		c.mu.RUnlock()
		return nil, BuildIdentity{}, readErr
	}
	for _, build := range savedBuilds.Finished {
		if build.Merge != nil && build.Merge.RunID == p.RunID && build.Merge.TargetID == string(p.TargetID) &&
			build.Merge.Landing != nil && build.Merge.Landing.Branch == p.TargetBranch &&
			build.Merge.ReviewID == p.ReviewID {
			result := mergedBranchResult(*build.Merge, run)
			c.mu.RUnlock()
			return result, BuildIdentity{ChangeID: build.ChangeID, StartedAt: build.StartedAt}, nil
		}
	}
	selected, err := c.approvalBuild(principal, approval, run)
	c.mu.RUnlock()
	if err != nil || !matchesApprovalRun(selected.card.Approval, approval) {
		return nil, BuildIdentity{}, mergeNotApproved()
	}
	workspace := c.activeWorkspaceDir
	card := c.currentCardAt(work, selected.record.owner, selected.card, workspace)
	if !matchesApprovalRun(card.Approval, approval) || card.UnverifiedApproval != nil {
		return nil, BuildIdentity{}, mergeNotApproved()
	}
	_, root, err := openModuleRootWithIdentity(workspace, c.boundWorkspaceDev, c.boundWorkspaceIno)
	if err != nil {
		return nil, BuildIdentity{}, fmt.Errorf("open the project's bound workspace for merge: %w", err)
	}
	if err := root.Close(); err != nil {
		return nil, BuildIdentity{}, fmt.Errorf("close the project's bound workspace: %w", err)
	}
	repo, prefix, err := resolveStarterRepo(work, workspace)
	if err != nil {
		return nil, BuildIdentity{}, err
	}

	// Repeat the exact target and approval comparison after the report and
	// artifact reads. Keep the lock through the Git integration and closure.
	c.mu.Lock()
	defer c.mu.Unlock()
	now, err := c.approvalBuild(principal, approval, run)
	if err != nil || now.build.Number != selected.build.Number || now.target.BaseCommit != selected.target.BaseCommit ||
		!matchesApprovalRun(now.card.Approval, approval) ||
		!maps.Equal(now.card.Approval.Artifacts, card.Approval.Artifacts) {
		return nil, BuildIdentity{}, mergeNotApproved()
	}
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return nil, BuildIdentity{}, err
	}
	current := now.build
	evidence, err := c.mergedDesignEvidence(workspace, now.target.buildTarget, run)
	if err != nil {
		return nil, BuildIdentity{}, err
	}
	layouts, err := mergeDesignLayouts(now.record, now.card.RequestRevision)
	if err != nil {
		return nil, BuildIdentity{}, err
	}
	previous := state.Current.MergeAttempt
	landing, err := recoverMergeAttempt(work, repo, p, previous, run)
	if err != nil {
		return nil, BuildIdentity{}, err
	}
	if landing == nil {
		var started *mergeAttempt
		landing, err = c.mergeIntoCurrentBranch(work, repo, prefix, p.TargetBranch,
			p.ExpectedHeadCommit, evidence, layouts, func(comparison mergeComparison) error {
				if comparison.tree != p.ExpectedTree {
					return staleMergeReview()
				}
				attempt := &mergeAttempt{
					ReviewID: p.ReviewID,
					TargetID: string(p.TargetID), RunID: p.RunID, Branch: p.TargetBranch,
					BaseCommit: p.ExpectedHeadCommit, Tree: comparison.tree, DesignDocPath: comparison.designPath,
				}
				state.Current.MergeAttempt = attempt
				if err := c.cards.saveProjectBuilds(state); err != nil {
					return err
				}
				started = attempt
				return nil
			})
		if err != nil {
			if started != nil {
				err = c.recordMergeRefusal(ctx, repo, state, previous, started, err)
			}
			return nil, BuildIdentity{}, err
		}
	}
	proof := buildMerge{
		TargetID: string(p.TargetID), RunID: p.RunID, ReviewID: p.ReviewID,
		Landing: &genhighbay.BranchCommit{Branch: landing.Branch, HeadCommit: landing.HeadCommit},
	}
	if landing.DesignDocPath != nil {
		proof.DesignDocPath = *landing.DesignDocPath
	}
	state.finishCurrentBuild(&proof)
	if err := c.cards.saveProjectBuilds(state); err != nil {
		return nil, BuildIdentity{}, err
	}
	return mergedBranchResult(proof, run), BuildIdentity{ChangeID: current.ChangeID, StartedAt: current.StartedAt}, nil
}

// recoverMergeAttempt confirms a result that reached the branch before Highbay
// could save the receipt. It never runs Git writes or hooks.
func recoverMergeAttempt(
	ctx context.Context, repo string, p *mergeSelection,
	attempt *mergeAttempt, run verifyrun.Run,
) (*genhighbay.MergedBranch, error) {
	if attempt == nil || attempt.Unconfirmed || attempt.Branch != p.TargetBranch ||
		attempt.RunID != p.RunID || attempt.TargetID != string(p.TargetID) || attempt.ReviewID != p.ReviewID {
		return nil, nil
	}
	out, err := runGitRead(ctx, repo, "rev-parse", "--verify", "refs/heads/"+attempt.Branch)
	if err != nil {
		return nil, err
	}
	head := strings.TrimSpace(string(out))
	if head == attempt.BaseCommit || (p.ExpectedHeadCommit != head && p.ExpectedHeadCommit != attempt.BaseCommit) {
		return nil, nil
	}
	tree, err := runGitRead(ctx, repo, "rev-parse", "--verify", head+"^{tree}")
	if err != nil || strings.TrimSpace(string(tree)) != attempt.Tree {
		return nil, err
	}
	for _, commit := range mergeRunCommits(run) {
		ancestor, err := buildCommitInHistory(ctx, repo, commit, head)
		if err != nil || !ancestor {
			return nil, err
		}
	}
	landing := &genhighbay.MergedBranch{Branch: attempt.Branch, HeadCommit: head}
	if attempt.DesignDocPath != "" {
		landing.DesignDocPath = &attempt.DesignDocPath
	}
	return landing, nil
}

// recordMergeRefusal retires a harmless attempt when the original checkout is
// intact. An unconfirmed attempt keeps ancestry-only observers from closing
// the build around changes whose integration Highbay did not prove.
func (c *ControlPlane) recordMergeRefusal(
	ctx context.Context, repo string, state projectBuilds, previous, attempt *mergeAttempt, cause error,
) error {
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), layoutReadTimeout)
	defer cancel()
	if checkMergeTip(work, repo, attempt.Branch, attempt.BaseCommit) == nil && checkMergeWorktree(work, repo) == nil {
		state.Current.MergeAttempt = previous
	} else {
		attempt.Unconfirmed = true
	}
	if err := c.cards.saveProjectBuilds(state); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// mergedBranchResult combines Git's landing with the original run agreements.
func mergedBranchResult(proof buildMerge, run verifyrun.Run) *genhighbay.MergedBranch {
	result := &genhighbay.MergedBranch{
		Branch: proof.Landing.Branch, HeadCommit: proof.Landing.HeadCommit,
		TargetID: genhighbay.BuildTargetID(proof.TargetID), RunID: proof.RunID,
		MergedAgreements: runAgreementSummaries(run.Request.StoryContext.Agreements),
	}
	if proof.DesignDocPath != "" {
		result.DesignDocPath = &proof.DesignDocPath
	}
	return result
}

func mergeNotApproved() error {
	return genhighbay.MakeNotApproved(errors.New("This result has no current approval for the open build. Review the current result and approve it before merging."))
}

// mergeIntoCurrentBranch completes the Git transaction while the approved
// inputs are held. The checked-out branch must still be targetBranch, the
// branch the user saw, before Git reads or writes anything else. An
// already-taken result needs a branch and head to return, and does not need a
// clean worktree because the call makes no Git writes.
func (c *ControlPlane) mergeIntoCurrentBranch(
	ctx context.Context,
	repo, prefix, targetBranch, expectedHead string,
	evidence mergedDesignEvidence,
	diagramLayouts map[string]json.RawMessage,
	saveAttempt func(mergeComparison) error,
) (*genhighbay.MergedBranch, error) {
	branch, attached, err := checkedOutBranch(ctx, repo)
	if err != nil {
		return nil, err
	}
	if !attached {
		return nil, genhighbay.MakeDetachedHead(errors.New("The project has a detached HEAD or no local branch checked out. Check out the branch that should receive the approved result."))
	}
	if branch != targetBranch {
		return nil, genhighbay.MakeBranchChanged(fmt.Errorf(
			"The project is on branch %q, not %q as shown when you chose to merge. Review the change again before merging.",
			branch, targetBranch,
		))
	}
	// Read the target branch's own tip rather than HEAD, so the receipt of an
	// already-taken result, and every later check, names the target's commit.
	tipOut, err := runGitRead(ctx, repo, "rev-parse", "--verify", "refs/heads/"+branch)
	if err != nil {
		return nil, err
	}
	origHEAD := strings.TrimSpace(string(tipOut))
	if origHEAD != expectedHead {
		return nil, genhighbay.MakeBranchChanged(fmt.Errorf(
			"Branch %q moved from %s to %s. Review the new branch tip before merging.", branch, expectedHead, origHEAD,
		))
	}
	commits, err := pendingMergeCommits(ctx, repo, origHEAD, evidence.run)
	if err != nil {
		return nil, err
	}
	if err := checkMergeGitSettings(ctx, repo, append([]string{origHEAD}, commits...)); err != nil {
		return nil, err
	}
	if err := checkMergeWorktree(ctx, repo); err != nil {
		return nil, err
	}
	hooks, err := mergeHooksPath(ctx, repo)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Once Git can change the project, a disconnected browser cannot interrupt
	// the transaction. Both commands and rollback remain bounded.
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.merge_change")
	defer span.End()
	comparison, err := compareMergedProject(ctx, repo, prefix, branch, origHEAD, c.cards.dir,
		commits, evidence, diagramLayouts)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := os.RemoveAll(comparison.repo); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "remove private merge comparison")
		}
	}()
	if err := saveAttempt(comparison); err != nil {
		return nil, err
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), mergeWriteTimeout)
	defer cancel()
	// tip is the commit the branch must still be at when the next write
	// starts: the original HEAD, then each merge's result.
	tip := origHEAD
	for i, commit := range commits {
		tree, err := mergeTreeWithoutOverwrites(write, repo, branch, commit)
		if err != nil {
			if i == 0 {
				return nil, genhighbay.MakeMergeConflict(err)
			}
			return nil, rollbackMerge(ctx, span, repo, hooks, branch, origHEAD, tip, err)
		}
		if err := checkMergeTip(write, repo, branch, tip); err != nil {
			if i == 0 {
				return nil, err
			}
			return nil, mergeInterrupted(span, branch, commits[0], err)
		}
		if _, err := runMergeGit(write, repo, hooks, branch, "merge", "--strategy=ort", "--no-edit", "--no-autostash", "--no-overwrite-ignore",
			"--commit", "--no-squash", "--", commit); err != nil {
			return nil, rollbackMerge(ctx, span, repo, hooks, branch, origHEAD, tip, err)
		}
		merged, err := mergedTip(write, repo, branch, tip, commit)
		if err != nil {
			return nil, mergeInterrupted(span, branch, commits[0], err)
		}
		if err := checkIntegratedTree(write, repo, branch, merged, tree); err != nil {
			return nil, mergeUnconfirmed(span, branch, err)
		}
		tip = merged
	}
	// Save the diagram layout and the review record together in one generated
	// commit. The existing Git merge and rollback keep the project's hooks,
	// signing, and worktree protections in effect for the complete operation.
	docCommit, designPath, buildErr := buildMergedProjectFiles(write, repo, tip, prefix, origHEAD, hooks, branch, diagramLayouts, evidence)
	if buildErr != nil {
		if tip == origHEAD {
			return nil, genhighbay.MakeMergeConflict(buildErr)
		}
		return nil, rollbackMerge(ctx, span, repo, hooks, branch, origHEAD, tip, buildErr)
	}
	if docCommit != tip {
		tree, err := mergeTreeWithoutOverwrites(write, repo, branch, docCommit)
		if err != nil {
			if tip == origHEAD {
				return nil, genhighbay.MakeMergeConflict(err)
			}
			return nil, rollbackMerge(ctx, span, repo, hooks, branch, origHEAD, tip, err)
		}
		if tree != comparison.tree {
			return nil, mergeUnconfirmed(span, branch, errors.New("the generated files differ from the prepared result"))
		}
		if err := checkMergeTip(write, repo, branch, tip); err != nil {
			if tip == origHEAD {
				return nil, err
			}
			return nil, mergeInterrupted(span, branch, tip, err)
		}
		if _, err := runMergeGit(write, repo, hooks, branch, "merge", "--ff-only", "--no-overwrite-ignore", "--", docCommit); err != nil {
			return nil, rollbackMerge(ctx, span, repo, hooks, branch, origHEAD, tip, err)
		}
		commits = append(commits, docCommit)
		tip = docCommit
	}
	requiredCommits := commits
	if len(requiredCommits) == 0 {
		requiredCommits = mergeRunCommits(evidence.run)
	}
	// The target branch's own tip, never HEAD, proves completion: a hook may
	// have switched branches after the last write. Success requires that tip
	// to hold every approved commit and the content prepared for it.
	landed, err := mergedTarget(write, repo, branch, tip, comparison.tree, requiredCommits)
	if err != nil {
		return nil, mergeUnconfirmed(span, branch, err)
	}
	result := &genhighbay.MergedBranch{Branch: branch, HeadCommit: landed}
	if designPath != "" {
		result.DesignDocPath = &designPath
	}
	return result, nil
}

// pendingMergeCommits gives the preview and the live merge the same decision
// about which commits still need integration.
func pendingMergeCommits(ctx context.Context, repo, tip string, run verifyrun.Run) ([]string, error) {
	taken, err := runTaken(ctx, repo, tip, run)
	if err != nil || taken {
		return nil, err
	}
	return mergeRunCommits(run), nil
}

// mergeRunCommits orders the candidate before written tests. An evaluator
// from another repository supplies verification evidence but no merge commit.
func mergeRunCommits(run verifyrun.Run) []string {
	plan := run.Request.Plan
	commits := []string{plan.CandidateCommit}
	if plan.Tests == verify.TestsWritten {
		commits = append(commits, plan.SuiteCommit)
	}
	return commits
}

// mergedTarget returns the named tip only when that exact result holds every
// required commit and matches the tree prepared for the last merge.
func mergedTarget(
	ctx context.Context, repo, branch, expectedCommit, expectedTree string, commits []string,
) (string, error) {
	out, err := runGitRead(ctx, repo, "rev-parse", "--verify", "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	tip := strings.TrimSpace(string(out))
	for _, commit := range commits {
		_, err := runGitRead(ctx, repo, "merge-base", "--is-ancestor", commit, tip)
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return "", fmt.Errorf("branch %q at %s does not hold approved commit %s", branch, tip, commit)
		}
		if err != nil {
			return "", err
		}
	}
	if tip != expectedCommit {
		return "", fmt.Errorf("branch %q at %s differs from the prepared result at %s", branch, tip, expectedCommit)
	}
	// With no writes, the exact original tip already identifies the tree.
	if expectedTree != "" {
		if err := checkIntegratedTree(ctx, repo, branch, tip, expectedTree); err != nil {
			return "", err
		}
	}
	return tip, nil
}

// checkIntegratedTree compares an observed commit's complete contents with
// the tree Git prepared before writing the branch.
func checkIntegratedTree(ctx context.Context, repo, branch, tip, expected string) error {
	out, err := runGitRead(ctx, repo, "rev-parse", "--verify", tip+"^{tree}")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(out)) != expected {
		return fmt.Errorf("branch %q at %s has a tree that differs from the prepared result", branch, tip)
	}
	return nil
}

// mergeUnconfirmed leaves an observed divergent branch or checkout untouched.
func mergeUnconfirmed(span trace.Span, branch string, err error) error {
	span.RecordError(err)
	span.SetStatus(codes.Error, "confirm the merged branch")
	return genhighbay.MakeMergeConflict(fmt.Errorf(
		"Highbay could not confirm that branch %q holds the approved result, and undid nothing. "+
			"Another Git operation may have changed the project during the merge. Inspect the branch before merging again.\n%w",
		branch, err,
	))
}

// checkedOutBranch names the local branch checked out in repo. attached is
// false when HEAD is detached or names something other than a local branch.
// The change list shows this branch as the merge target, and the merge checks
// it again before any Git write.
func checkedOutBranch(ctx context.Context, repo string) (branch string, attached bool, err error) {
	refOut, err := runGitRead(ctx, repo, "symbolic-ref", "-q", "HEAD")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	branch, local := strings.CutPrefix(strings.TrimSuffix(string(refOut), "\n"), "refs/heads/")
	return branch, local && branch != "", nil
}

// mergeInterrupted reports a merge that another Git process interrupted after
// an earlier write: the branch was switched or its tip moved before the next
// write. Rolling back would reset the branch over that process's work, so the
// project is left exactly as the other process left it, and the refusal says
// what was merged.
func mergeInterrupted(span trace.Span, branch, candidate string, cause error) error {
	span.RecordError(cause)
	span.SetStatus(codes.Error, "another Git operation changed the project during the merge")
	return genhighbay.MakeMergeConflict(fmt.Errorf(
		"Highbay merged the approved candidate %s into %q, then another Git operation changed the project before the tests' merge. "+
			"Highbay merged nothing more and undid nothing, so that operation's work is kept. Inspect the branch before merging again.\n%w",
		candidate, branch, cause,
	))
}

// mergedTip returns the branch tip after merging commit into before, and
// refuses a tip that is not exactly that merge's result: a fast-forward to
// commit, before itself when it already contained commit, or a merge commit
// whose parents are before and commit. Anything else means another Git
// operation, such as a hook, changed the branch during the write, so the next
// write must not build on it.
func mergedTip(ctx context.Context, repo, branch, before, commit string) (string, error) {
	out, err := runGitRead(ctx, repo, "rev-list", "--parents", "-n", "1", "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return "", errors.New("git rev-list returned no target branch commit")
	}
	head, parents := fields[0], fields[1:]
	if head == commit || head == before || slices.Equal(parents, []string{before, commit}) {
		return head, nil
	}
	return "", genhighbay.MakeWorkingCopyBusy(fmt.Errorf(
		"Branch %q moved to %s during the merge of %s, so it no longer holds only Highbay's merge.", branch, head, commit,
	))
}

// checkMergeTip runs immediately before each merge write: the project must
// still have branch checked out at tip. Git offers no merge that names its
// target branch, so this narrows the window in which another Git process could
// redirect the write to the write itself; it cannot exclude a checkout that
// runs concurrently with the write. A switched branch is branch_changed and
// a moved tip is working_copy_busy, as another operation is using the project.
func checkMergeTip(ctx context.Context, repo, branch, tip string) error {
	current, attached, err := checkedOutBranch(ctx, repo)
	if err != nil {
		return err
	}
	if !attached || current != branch {
		return genhighbay.MakeBranchChanged(fmt.Errorf(
			"The project switched from branch %q while Highbay prepared the merge. Review the change again before merging.", branch,
		))
	}
	out, err := runGitRead(ctx, repo, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}
	if head := strings.TrimSpace(string(out)); head != tip {
		return genhighbay.MakeBranchChanged(fmt.Errorf(
			"Branch %q moved from %s to %s while Highbay prepared the merge. Review the new branch tip before merging.", branch, tip, head,
		))
	}
	return nil
}

// checkMergeGitSettings establishes which Git configuration may participate
// before a command reads the worktree or starts a content merge.
func checkMergeGitSettings(ctx context.Context, repo string, commits []string) error {
	paths, err := runGitRead(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir",
		"--git-path", "config", "--git-path", "config.worktree", "--git-path", "info/attributes")
	if err != nil {
		return err
	}
	parts := strings.Split(strings.TrimSuffix(string(paths), "\n"), "\n")
	if len(parts) != 4 {
		return errors.New("Git did not return its configuration and attribute paths")
	}
	commonDir := parts[0]
	if err := checkMergeConfig(ctx, repo, commonDir, parts[1:3]); err != nil {
		return err
	}
	if err := checkMergeAttributes(ctx, repo, commonDir, parts[3], commits); err != nil {
		return err
	}
	return checkDefaultMergeDriver(ctx, repo)
}

// checkMergeConfig rejects command hooks and configuration sources that the
// first merge could change before Git starts the second. Installed hooks from
// a trusted filesystem path and externally owned config includes are usable.
func checkMergeConfig(ctx context.Context, repo, commonDir string, localPaths []string) error {
	global, err := runGitRead(ctx, repo, "var", "GIT_CONFIG_GLOBAL")
	if err != nil {
		return err
	}
	for path := range strings.SplitSeq(strings.TrimSuffix(string(global), "\n"), "\n") {
		if path == "" {
			continue
		}
		if err := checkMergeConfigLocation(repo, commonDir, path); err != nil {
			return err
		}
	}
	hooks, err := readMergeConfig(ctx, repo, "--name-only", "--get-regexp", `^hook\..+\.command$`)
	if err != nil {
		return err
	}
	if key, _, _ := strings.Cut(hooks, "\x00"); key != "" {
		return genhighbay.MakeMergeConflict(fmt.Errorf("Git has a command hook configured by %q. Review the hook and merge the approved commits manually.", key))
	}
	includes, err := readMergeConfig(ctx, repo, "--show-origin", "--type=path", "--get-regexp",
		`^(include\.path|includeif\..*\.path)$`)
	if err != nil {
		return err
	}
	for _, path := range localPaths {
		if err := checkMergeConfigLocation(repo, commonDir, path); err != nil {
			return err
		}
	}
	for includes != "" {
		origin, rest, _ := strings.Cut(includes, "\x00")
		entry, remainder, ok := strings.Cut(rest, "\x00")
		file, fromFile := strings.CutPrefix(origin, "file:")
		_, path, hasValue := strings.Cut(entry, "\n")
		if !ok || !fromFile || !hasValue || path == "" {
			return errors.New("Git did not report a file and path for its configuration include")
		}
		if !filepath.IsAbs(path) {
			dir := filepath.Dir(file)
			if !filepath.IsAbs(dir) {
				dir = repo + string(filepath.Separator) + dir
			}
			// Preserve parent components through symlinks, as Git does.
			path = dir + string(filepath.Separator) + path
		}
		if err := checkMergeConfigLocation(repo, commonDir, path); err != nil {
			return err
		}
		includes = remainder
	}
	return nil
}

// readMergeConfig returns the effective Git config values across includes.
// Git exits 1 when the queried key or regular expression has no match.
func readMergeConfig(ctx context.Context, repo string, args ...string) (string, error) {
	out, err := runGitRead(ctx, repo, append([]string{"config", "--null", "--includes"}, args...)...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}
	return string(out), err
}

// checkMergeConfigLocation rejects both a destination and a mutable path to
// an external destination. Git follows includes on each command invocation.
func checkMergeConfigLocation(repo, commonDir, path string) error {
	inside, err := mergeMutableConfigPath(repo, commonDir, path)
	if err != nil {
		return err
	}
	if inside {
		return genhighbay.MakeMergeConflict(errors.New("Git reads configuration from the project working tree. Review the configuration and merge the approved commits manually."))
	}
	return nil
}

// mergeMutableConfigPath checks both the resolved location and a symlink path
// that a commit could replace to point at a new file.
func mergeMutableConfigPath(repo, commonDir, path string) (bool, error) {
	if mergePathWithin(repo, path) && !mergePathWithin(commonDir, path) {
		return true, nil
	}
	return mergeWorktreePath(repo, commonDir, path)
}

// mergePathWithin checks the spelling of a path before following symlinks.
func mergePathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// checkMergeAttributes ensures that status, merge-tree and checkout can read
// only repository attributes that describe files without selecting commands
// or changing their contents.
func checkMergeAttributes(ctx context.Context, repo, commonDir, infoPath string, commits []string) error {
	if err := checkMergeAttributesFile(infoPath, "Git's local info/attributes file"); err != nil {
		return err
	}
	for _, source := range []struct{ variable, label string }{
		{"GIT_ATTR_GLOBAL", "the global Git attributes file"},
		{"GIT_ATTR_SYSTEM", "the system Git attributes file"},
	} {
		path, err := runGitRead(ctx, repo, "var", source.variable)
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(string(path), "\n")
		if name == "" {
			continue
		}
		if strings.Contains(name, "\n") {
			return refuseMergeAttributes(source.label + " with an ambiguous path")
		}
		if !filepath.IsAbs(name) {
			name = repo + string(filepath.Separator) + name
		}
		owned, err := mergeMutableConfigPath(repo, commonDir, name)
		if err != nil {
			return err
		}
		if owned {
			return refuseMergeAttributes(source.label + " inside the worktree")
		}
		if err := checkMergeAttributesFile(name, source.label); err != nil {
			return err
		}
	}

	if err := checkWorktreeAttributes(ctx, repo); err != nil {
		return err
	}
	return checkCommitAttributes(ctx, repo, commits)
}

// checkMergeAttributesFile permits an absent file or Git's explicit no-rules
// file. Other attribute sources require a manual merge.
func checkMergeAttributesFile(path, description string) error {
	if path == "" || path == os.DevNull {
		return nil
	}
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return refuseMergeAttributes(description)
}

// checkDefaultMergeDriver handles the sole external driver selection that
// needs no attributes. An undefined name falls back to Git's built-in merge.
func checkDefaultMergeDriver(ctx context.Context, repo string) error {
	name, err := readMergeConfig(ctx, repo, "--get", "merge.default")
	if err != nil || name == "" {
		return err
	}
	key := "merge." + strings.TrimSuffix(name, "\x00") + ".driver"
	command, err := readMergeConfig(ctx, repo, "--get", key)
	if err != nil || command == "" {
		return err
	}
	return genhighbay.MakeMergeConflict(fmt.Errorf("Git's merge.default selects the custom driver configured by %q. Review the driver and merge the approved commits manually.", key))
}

// refuseMergeAttributes identifies the source Git may read instead of
// returning its configuration contents to the browser.
func refuseMergeAttributes(source string) error {
	return genhighbay.MakeMergeConflict(fmt.Errorf("Git can read attribute rules from %s. Review the attributes and merge the approved commits manually.", source))
}

// mergeTreeWithoutOverwrites returns the prospective tree after checking the paths it adds.
// The ort strategy can overwrite ignored files during a true merge even when
// --no-overwrite-ignore protects fast-forwards.
// merge-tree also produces a tree for conflicts, which is checked because
// Git can update other paths in the worktree before reporting the conflict.
func mergeTreeWithoutOverwrites(ctx context.Context, repo, branch, commit string) (_ string, retErr error) {
	out, err := runMergeGit(ctx, repo, "/dev/null", branch,
		"merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", "HEAD", commit)
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1 ||
		errors.Is(err, errMergeGitProcessActive)) {
		return "", err
	}
	tree, _, _ := strings.Cut(strings.TrimSuffix(out, "\n"), "\x00")
	if !commitIDPattern.MatchString(tree) {
		return "", errors.Join(errors.New("Git did not return the prospective merge tree"), err)
	}
	paths, err := runGitRead(ctx, repo, "diff-tree", "-r", "--no-renames", "--no-ext-diff", "--no-textconv",
		"--ignore-submodules=none", "--name-only", "--diff-filter=A", "-z", "HEAD", tree)
	if err != nil || len(paths) == 0 {
		return tree, err
	}
	root, err := os.OpenRoot(repo)
	if err != nil {
		return "", err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	for _, path := range strings.Split(strings.TrimSuffix(string(paths), "\x00"), "\x00") {
		if err := checkMergeAddedPath(ctx, root, path); err != nil {
			return "", err
		}
	}
	return tree, nil
}

// checkMergeAddedPath protects ignored files blocking a newly tracked path.
// Walk ancestors before inspecting the leaf so a symlink is tested as the
// entry Git would replace. Git protects other untracked paths during merge.
func checkMergeAddedPath(ctx context.Context, root *os.Root, path string) error {
	parts := strings.Split(path, "/")
	for i := range parts {
		if err := ctx.Err(); err != nil {
			return err
		}
		prefix := strings.Join(parts[:i+1], "/")
		info, err := root.Lstat(prefix)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.IsDir() {
			if i < len(parts)-1 {
				continue
			}
			// A newly tracked file may replace a directory. Check only
			// that directory for ignored files Git might remove with it.
			ignored, err := runGitRead(ctx, root.Name(), "ls-files", "--others", "--ignored", "--exclude-standard",
				"--directory", "-z", "--", prefix)
			if err != nil || len(ignored) == 0 {
				return err
			}
		} else {
			// check-ignore takes pathnames but rejects Git's global literal
			// pathspec flag. Prefix ./ so a filename cannot start with magic.
			_, err := runMergeGit(ctx, root.Name(), "/dev/null", "", "check-ignore", "--quiet", "--", "./"+prefix)
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 1 {
				return nil
			}
			if err != nil {
				return err
			}
		}
		return fmt.Errorf("Untracked work at %q would be overwritten by the merge. Move it before retrying.", prefix)
	}
	return nil
}

// checkMergeWorktree names modified and staged tracked paths and leaves an
// existing Git operation alone even when it has not written tracked changes.
func checkMergeWorktree(ctx context.Context, repo string) error {
	return checkCleanGitWorktree(
		ctx,
		repo,
		"Commit or stash these tracked changes before merging:\n",
		genhighbay.MakeWorkingCopyBusy(errors.New("Finish or abort the Git operation already in progress before merging.")),
	)
}

// checkBaselineLayoutWorktree verifies that tracked working-tree paths are
// clean and no Git merge, rebase, cherry-pick, or revert is in progress before
// writing diagram/layout.json, mapping both conflicts to dirty_worktree.
func checkBaselineLayoutWorktree(ctx context.Context, repo string) error {
	return checkCleanGitWorktree(
		ctx,
		repo,
		"Commit or stash these tracked changes before writing diagram/layout.json:\n",
		genhighbay.MakeDirtyWorktree(errors.New("Finish or abort the Git operation already in progress before writing diagram/layout.json.")),
	)
}

// checkCleanGitWorktree checks tracked working-tree cleanliness and active Git
// sequencer state, returning dirtyPrompt wrapped in dirty_worktree when tracked
// edits exist and inProgressErr when an operation such as merge or rebase is active.
func checkCleanGitWorktree(ctx context.Context, repo, dirtyPrompt string, inProgressErr error) error {
	status, err := runMergeGit(ctx, repo, os.DevNull, "", "status", "--porcelain", "--untracked-files=no", "--ignore-submodules=untracked")
	if err != nil {
		return err
	}
	if len(status) != 0 {
		return genhighbay.MakeDirtyWorktree(fmt.Errorf("%s%s", dirtyPrompt, strings.TrimRight(status, "\n")))
	}
	paths, err := runGitRead(ctx, repo, "rev-parse", "--path-format=absolute",
		"--git-path", "MERGE_HEAD", "--git-path", "CHERRY_PICK_HEAD", "--git-path", "REVERT_HEAD",
		"--git-path", "sequencer", "--git-path", "rebase-merge", "--git-path", "rebase-apply")
	if err != nil {
		return err
	}
	for _, path := range strings.Split(strings.TrimSuffix(string(paths), "\n"), "\n") {
		if _, err := os.Lstat(path); err == nil {
			return inProgressErr
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// mergeHooksPath permits hooks owned by the local Git installation and refuses
// paths the merge itself could replace with worker-authored hook code.
func mergeHooksPath(ctx context.Context, repo string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "--no-optional-locks", "rev-parse",
		"--path-format=absolute", "--git-common-dir", "--git-path", "hooks")
	_, cmd.Env = modelsettings.Split(gitread.Environment())
	cmd.WaitDelay = time.Second
	stdout := &cappedBuffer{limit: gitReadMaxStderr}
	cmd.Stdout = stdout
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("resolve the project's Git hooks: %w", err)
	}
	commonDir, hooks, ok := strings.Cut(strings.TrimSuffix(stdout.buf.String(), "\n"), "\n")
	if !ok || !filepath.IsAbs(commonDir) || !filepath.IsAbs(hooks) || strings.Contains(hooks, "\n") {
		return "", errors.New("Git did not return absolute paths for its common directory and hooks")
	}
	if err := checkMergeHookPath(repo, commonDir, hooks); err != nil {
		return "", err
	}
	resolved, err := abspath.EvalMissing(hooks)
	if err != nil {
		return "", err
	}
	// A locally installed hook may itself be a symlink into the worktree.
	for _, name := range []string{"pre-merge-commit", "pre-commit", "prepare-commit-msg", "commit-msg",
		"post-merge", "reference-transaction", "post-index-change"} {
		if err := checkMergeHookPath(repo, commonDir, filepath.Join(resolved, name)); err != nil {
			// Git's standard disabled hook path is /dev/null, a regular file.
			if !errors.Is(err, syscall.ENOTDIR) {
				return "", err
			}
		}
	}
	return resolved, nil
}

// checkMergeHookPath distinguishes a resolved hook path inside Git's
// administrative directory from paths the checkout can replace.
func checkMergeHookPath(repo, commonDir, path string) error {
	owned, err := mergeWorktreePath(repo, commonDir, path)
	if err != nil {
		return err
	}
	if owned {
		return genhighbay.MakeMergeConflict(errors.New("Git hooks for this merge are in the tracked working tree. Move the hooks outside the working tree or merge manually."))
	}
	return nil
}

// mergeWorktreePath reports whether the resolved path is in the project
// worktree outside the repository's administrative directory.
func mergeWorktreePath(repo, commonDir, path string) (bool, error) {
	pointsIntoWorktree, err := abspath.Within(repo, path)
	if err != nil || !pointsIntoWorktree {
		return false, err
	}
	pointsIntoAdmin, err := abspath.Within(commonDir, path)
	return !pointsIntoAdmin, err
}

// rollbackMerge restores the original branch tip and tracked files, and
// distinguishes a Git refusal from one whose recovery also failed. verified is
// the last branch tip Highbay checked: when another Git operation moved the
// branch past it or switched branches, rolling back would discard that
// operation's work, so nothing is undone.
func rollbackMerge(
	ctx context.Context, span trace.Span, repo, hooks, branch, origHEAD, verified string, mergeErr error,
) error {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), mergeWriteTimeout)
	defer cancel()
	err := restoreMergeWorktree(rollback, repo, hooks, branch, origHEAD, verified)
	if errors.Is(err, errMergeOwnershipLost) {
		span.RecordError(err)
		span.SetStatus(codes.Error, "another Git operation changed the project during the merge")
		return genhighbay.MakeMergeConflict(fmt.Errorf(
			"Merge failed, and another Git operation changed branch %q during it, so Highbay undid nothing and that operation's work is kept. "+
				"Inspect the branch, index and working tree before merging again.\n%w",
			branch, errors.Join(mergeErr, err),
		))
	}
	if err != nil || errors.Is(mergeErr, errMergeGitProcessActive) {
		span.RecordError(errors.New("git merge rollback failed"))
		span.SetStatus(codes.Error, "original Git state could not be restored")
		return genhighbay.MakeMergeConflict(fmt.Errorf("Merge failed and Highbay could not confirm restoration to %s. Inspect the branch, index and working tree before retrying.\n%w", origHEAD, errors.Join(mergeErr, err)))
	}
	span.AddEvent("merge_rolled_back")
	return genhighbay.MakeMergeConflict(fmt.Errorf("Git restored the branch and tracked files to %s after the merge failed. Inspect the Git output before retrying.\n%w", origHEAD, mergeErr))
}

// restoreMergeWorktree resets only the branch Highbay was merging, and only
// while its tip is still verified, the last tip Highbay checked; otherwise it
// returns errMergeOwnershipLost without touching anything. It then checks that
// reset restored both the original tip and the clean tracked tree.
func restoreMergeWorktree(ctx context.Context, repo, hooks, branch, origHEAD, verified string) error {
	current, attached, err := checkedOutBranch(ctx, repo)
	if err != nil {
		return err
	}
	if !attached || current != branch {
		return fmt.Errorf("%w: the project switched from branch %q", errMergeOwnershipLost, branch)
	}
	tip, err := runGitRead(ctx, repo, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}
	if moved := strings.TrimSpace(string(tip)); moved != verified {
		return fmt.Errorf("%w: branch %q moved from %s to %s", errMergeOwnershipLost, branch, verified, moved)
	}
	if _, err := runMergeGit(ctx, repo, hooks, branch, "reset", "--merge", "--quiet", origHEAD); err != nil {
		return err
	}
	head, err := runGitRead(ctx, repo, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(head)) != origHEAD {
		return errors.New("HEAD is no longer at the original commit after Git reset")
	}
	return checkMergeWorktree(ctx, repo)
}

// stopFinishedBuildWorkers asks the team to clean up the exact completed build.
// A team failure belongs to this span because the merge or drop already took
// effect, and the project supervisor can retry the teardown.
func (c *ControlPlane) stopFinishedBuildWorkers(ctx context.Context, team Team, build BuildIdentity) {
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), workerStopTimeout)
	defer cancel()
	work, span := c.tracer("highbay/controlplane").Start(work, "highbay.controlplane.stop_finished_build_workers",
		trace.WithAttributes(attribute.String("highbay.change_id", build.ChangeID)))
	defer span.End()
	if err := team.StopWorkers(work, build); err != nil {
		span.RecordError(errors.New("project team could not stop build workers"))
		span.SetStatus(codes.Error, "build worker teardown failed")
	}
}
