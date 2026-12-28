// This file decides which drawing review action the feature owner can take
// from the saved Build, the Git checkout, and the prior feature authorization.
package controlplane

import (
	"context"
	"errors"
	"os/exec"
	"path"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// drawingReviewProgress is the owner action and, when the action can start a
// fresh proposal, its exact checked-out repository target.
type drawingReviewProgress struct {
	choice  genhighbay.SeparateArchitectureRepair
	target  adoptionTarget
	branch  string
	version string
}

// drawingReviewStatus serves both browser reads and the Continue and Abandon
// writes. It keeps the historical merge distinct from the proposed feature
// scope. The caller holds the card lock.
func (c *ControlPlane) drawingReviewStatus(
	ctx context.Context, record storedChangeCard, repair savedArchitectureRepair,
) (drawingReviewProgress, error) {
	change := &genhighbay.ArchitectureRepairChange{ChangeID: repair.ChangeID}
	builds, err := c.cards.loadProjectBuilds()
	if err != nil {
		return drawingReviewProgress{}, err
	}
	if architectureRepairMergePending(builds.Current, repair.ChangeID) {
		return drawingReviewProgress{choice: genhighbay.NewSeparateArchitectureRepairMergePending(change)}, nil
	}
	var inBuild bool
	if build := builds.Current; build != nil {
		target := build.newestAcceptedTarget()
		inBuild = target != nil && architectureRepairIn(target.Agreements, repair.ChangeID)
		if inBuild {
			observed, err := c.observedHeldMerge(ctx, builds)
			if err != nil {
				return drawingReviewProgress{}, err
			}
			if observed != nil {
				builds = builds.withObservedMerge(observed)
				inBuild = false
			}
		}
	}
	merge, err := builds.drawingReviewMerge(repair)
	if err != nil {
		return drawingReviewProgress{}, err
	}
	base := record.latest().architectureReview.Target
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, _, branch, checkout, err := readDrawingReviewCheckout(ctx, base)
	if err != nil {
		return drawingReviewProgress{}, err
	}
	if merge == nil && !repair.Abandoned {
		if branch == repair.Branch && checkout.Commit == repair.StartingCommit {
			choice := genhighbay.NewSeparateArchitectureRepairWaiting(&genhighbay.OpenDrawingReview{
				ChangeID: repair.ChangeID, InOpenBuild: inBuild,
			})
			return drawingReviewProgress{choice: choice}, nil
		}
		choice := genhighbay.NewSeparateArchitectureRepairCheckoutChanged(&genhighbay.OpenDrawingReviewCheckout{
			ChangeID: repair.ChangeID, Branch: repair.Branch, Commit: repair.StartingCommit, InOpenBuild: inBuild,
		})
		return drawingReviewProgress{choice: choice}, nil
	}
	if repair.Abandoned && repair.Refresh == nil {
		if checkout.Commit == repair.StartingCommit {
			// The original proposal can use its architecture choices again.
			return drawingReviewProgress{}, nil
		}
		established, err := c.firstUseEnded(ctx)
		if err != nil || !established {
			// In first use, the existing Start owns checks on a new checkout.
			return drawingReviewProgress{}, err
		}
	}
	if branch == "" || checkout.Commit == "" {
		return drawingReviewProgress{choice: genhighbay.NewSeparateArchitectureRepairCheckoutRequired(change)}, nil
	}
	if refresh := repair.Refresh; refresh != nil && refresh.Branch == branch && refresh.Commit == checkout.Commit {
		brief, err := c.cards.originalBrief(record)
		if err != nil {
			return drawingReviewProgress{}, err
		}
		work, err := c.cards.classifyArchitectureBrief(brief, record)
		if err != nil {
			return drawingReviewProgress{}, err
		}
		if work.matchesBriefScope(brief) {
			choice := genhighbay.NewSeparateArchitectureRepairRevisingFeature(&genhighbay.DrawingReviewFeatureRefresh{
				ChangeID: repair.ChangeID, Branch: branch, Commit: checkout.Commit, Notice: work.notice(brief),
				ContinuationVersion: refresh.Version,
			})
			return drawingReviewProgress{choice: choice, target: checkout, branch: branch}, nil
		}
	}
	return c.drawingReviewContinuation(ctx, repair, merge, repo, branch, checkout)
}

// drawingReviewMerge finds only the Build target for this drawing review's
// starting branch and commit. An observed Git integration has no ReviewID or
// Landing. An incomplete record grants no continuation.
func (builds projectBuilds) drawingReviewMerge(repair savedArchitectureRepair) (*buildMerge, error) {
	for build, target := range builds.landedTargets {
		if !architectureRepairIn(target.Agreements, repair.ChangeID) {
			continue
		}
		merge := build.Merge
		if len(target.Agreements) != 1 || target.ProjectBranch != repair.Branch ||
			target.ProjectCommit != string(repair.StartingCommit) || merge.ChecksOnly == nil || !*merge.ChecksOnly ||
			(merge.ReviewID == "") != (merge.Landing == nil) ||
			merge.Landing != nil && merge.Landing.Branch != repair.Branch {
			return nil, errors.New("the drawing review's saved merge does not identify its exact checked target")
		}
		return merge, nil
	}
	return nil, nil
}

// drawingReviewContinuation binds the action shown to the owner to the
// current Git evidence and previous authorization. A stale action cannot
// authorize a different scope after the owner has continued somewhere else.
func (c *ControlPlane) drawingReviewContinuation(
	ctx context.Context, repair savedArchitectureRepair, merge *buildMerge,
	repo, branch string, checkout adoptionTarget,
) (drawingReviewProgress, error) {
	commit := string(checkout.Commit)
	kind := genhighbay.SeparateArchitectureRepairKindNewCheckout
	var landed, runID string
	if merge != nil {
		runID = merge.RunID
		if merge.Landing != nil {
			landed = merge.Landing.HeadCommit
			contains, err := architectureCommitInHistory(ctx, repo, landed, commit)
			if err != nil {
				return drawingReviewProgress{}, err
			}
			if contains {
				kind = genhighbay.SeparateArchitectureRepairKindReadyToContinue
			}
		} else {
			req, state, err := verifyrun.Read(c.runsDir, merge.RunID)
			if err != nil {
				return drawingReviewProgress{}, err
			}
			run := verifyrun.Run{Request: req, State: state}
			if !run.Passed() || req.ChangeID != repair.ChangeID || req.StoryContext.TargetID != merge.TargetID {
				return drawingReviewProgress{}, errors.New("the drawing review's Git integration has no matching passed run")
			}
			taken, err := runTaken(ctx, repo, commit, run)
			if err != nil {
				return drawingReviewProgress{}, err
			}
			if taken {
				kind = genhighbay.SeparateArchitectureRepairKindExternalMerge
			}
		}
	}
	var prior string
	if repair.Refresh != nil {
		prior = repair.Refresh.Version
	}
	version := designDigest(repair.ChangeID, repair.ProposalRevision, string(kind), runID, landed, branch, commit, prior)
	progress := drawingReviewProgress{target: checkout, branch: branch, version: version}
	scope := &genhighbay.DrawingReviewContinuation{
		ChangeID: repair.ChangeID, Branch: branch, Commit: checkout.Commit, ContinuationVersion: version,
	}
	switch kind {
	case genhighbay.SeparateArchitectureRepairKindReadyToContinue:
		progress.choice = genhighbay.NewSeparateArchitectureRepairReadyToContinue(&genhighbay.ArchitectureRepairLanding{
			ChangeID: scope.ChangeID, Branch: branch, Commit: checkout.Commit,
			LandedCommit: genhighbay.RepositoryCommit(landed), ContinuationVersion: version,
		})
	case genhighbay.SeparateArchitectureRepairKindExternalMerge:
		progress.choice = genhighbay.NewSeparateArchitectureRepairExternalMerge(scope)
	default:
		progress.choice = genhighbay.NewSeparateArchitectureRepairNewCheckout(scope)
	}
	return progress, nil
}

// readDrawingReviewCheckout reads the named local branch and commit in the
// original physical workspace. A detached or unborn checkout has no branch
// usable for continuing. Actual read failures remain errors.
func readDrawingReviewCheckout(
	ctx context.Context, target adoptionTarget,
) (repo, prefix, branch string, checkout adoptionTarget, retErr error) {
	root, err := openSavedAdoptionRoot(target)
	if err != nil {
		return "", "", "", adoptionTarget{}, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	repo, prefix, commit, err := currentProjectCommit(ctx, target.Directory)
	if err != nil || commit == "" {
		return repo, prefix, "", adoptionTarget{}, err
	}
	ref, err := runGitRead(ctx, repo, "symbolic-ref", "--quiet", "HEAD")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return repo, prefix, "", adoptionTarget{}, nil
	}
	if err != nil {
		return repo, prefix, "", adoptionTarget{}, err
	}
	branch, named := strings.CutPrefix(strings.TrimSpace(string(ref)), "refs/heads/")
	if !named {
		return repo, prefix, "", adoptionTarget{}, nil
	}
	module, err := studioSourceModule(ctx, repo, commit, path.Join(prefix, "go.mod"))
	if err != nil || module != target.Module {
		return repo, prefix, "", adoptionTarget{}, err
	}
	target.Commit = genhighbay.RepositoryCommit(commit)
	return repo, prefix, branch, target, nil
}
