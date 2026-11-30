// This file checks and publishes Git changes from accepted Studio base updates.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.opentelemetry.io/otel"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// publishPendingStudioBase serializes the immutable ref write with DropBuild,
// which records the refs that exist when the build is dropped.
func (c *ControlPlane) publishPendingStudioBase(
	ctx context.Context, repo, prefix, attemptID string, nextGen int,
) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, err := c.currentPendingStudioBase(attemptID, nextGen)
	if err != nil {
		return "", err
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	pending := saved.PendingBaseGen
	base, err := c.commitManifestBaseGeneration(
		work, repo, prefix, saved.CurrentBaseCommit(), saved.Number, nextGen, pending.GoMod, pending.GoSum,
	)
	if err == nil {
		return base, nil
	}
	// Git can publish the ref before an error or cancellation reaches us.
	// Only a successful exact ref listing can establish that it is absent.
	ref := "refs/heads/" + testwriter.BaseBranch(saved.Number, nextGen)
	names, readErr := runGitRead(work, repo, "for-each-ref", "--format=%(refname)", ref)
	if readErr == nil && !slices.Contains(strings.Split(string(names), "\n"), ref) {
		saved.PendingBaseGen = nil
		err = errors.Join(err, c.cards.saveOpenBuild(saved))
	}
	return "", err
}

// currentPendingStudioBase verifies the transition against the current build
// and its drop provenance. The caller holds c.mu until Git and the record
// changes it intends to make have finished.
func (c *ControlPlane) currentPendingStudioBase(attemptID string, nextGen int) (buildFile, error) {
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil {
		return buildFile{}, err
	}
	if !found || saved.AttemptID != attemptID || saved.PendingBaseGen == nil ||
		saved.PendingBaseGen.Generation != nextGen {
		return buildFile{}, genhighbay.MakeConflict(errors.New("The shared Studio base changed. Read the current assignment before retrying."))
	}
	active, err := c.activeBuildFound(saved, found)
	if err != nil {
		return buildFile{}, err
	}
	if !active {
		return buildFile{}, genhighbay.MakeNoBuild(errors.New("The user dropped this Studio build. Stop work on the dropped build."))
	}
	return saved, nil
}

// transplantAndRecheckSlice transplants sl.SliceCommit onto nextBaseCommit,
// verifies ownership and tests on the immutable commit object. Branches and
// worktrees stay available to the user while these checks run.
func (c *ControlPlane) transplantAndRecheckSlice(
	ctx context.Context,
	repo, prefix string,
	nextGen int,
	prevBaseCommit, nextBaseCommit string,
	sl sliceAssignment,
) transplantedSliceOutcome {
	newCommit, conflict, err := testwriter.TransplantOntoBase(ctx, repo, prevBaseCommit, nextBaseCommit, sl.SliceCommit)
	if err != nil || conflict {
		msg := "Transplant onto updated base_generation conflicted; rebase and re-run check_project."
		if err != nil {
			msg = fmt.Sprintf("Transplant onto updated base_generation failed: %v", err)
		}
		return transplantedSliceOutcome{passed: false, finding: msg}
	}
	_, disallowed, treeDigest, err := testwriter.CheckSliceOwnedPaths(ctx, repo, prefix, nextBaseCommit, newCommit, sl.ServiceKey)
	if err != nil || len(disallowed) > 0 {
		return transplantedSliceOutcome{finding: "Transplanted slice violated owned path rules."}
	}
	outcome := transplantedSliceOutcome{sliceCommit: newCommit, treeDigest: treeDigest}
	if err := c.verifyExportedSliceTest(ctx, repo, prefix, newCommit, sl.ServiceKey); err != nil {
		outcome.finding = fmt.Sprintf("Slice %s failed go test under base_generation g%d: %v", sl.ServiceKey, nextGen, err)
		return outcome
	}
	outcome.passed = true
	return outcome
}

// publishTransplantedStudioSlice installs a checked proposal. A replay may
// find an earlier checkout of the same validated tree with a different commit
// timestamp. Its proof binds the commit actually on the branch.
func publishTransplantedStudioSlice(
	ctx context.Context,
	workspace, repo, nextBase, branch, attemptID string,
	nextGen int,
	slice sliceAssignment,
	outcome transplantedSliceOutcome,
) transplantedSliceOutcome {
	updated, syncErr := syncOrUpdateSliceBranch(ctx, workspace, repo, branch, slice.SliceCommit, outcome.sliceCommit)
	if !updated {
		ref := "refs/heads/" + branch
		raw, readErr := runGitRead(ctx, repo, "show", "--no-patch", "--format=%H%n%T", "--end-of-options", ref)
		fields := strings.Fields(string(raw))
		if readErr == nil && len(fields) == 2 && fields[1] == outcome.treeDigest {
			var ancestorErr error
			updated, ancestorErr = buildCommitInHistory(ctx, repo, nextBase, fields[0])
			if updated {
				outcome.sliceCommit = fields[0]
				syncErr = nil
			} else {
				syncErr = errors.Join(syncErr, ancestorErr)
			}
		} else {
			syncErr = errors.Join(syncErr, readErr)
		}
	}
	if syncErr != nil {
		otel.Handle(syncErr)
	}
	outcome.branchUpdated = updated
	if !updated {
		outcome.passed = false
		if outcome.finding == "" {
			outcome.finding = "The checked slice could not move to the new base. Preserve your edits and check it again."
		}
	}
	if outcome.passed {
		outcome.proofDigest = computeSliceProofDigest(
			attemptID, nextGen, slice.ServiceKey, outcome.sliceCommit, outcome.treeDigest, "transplant",
		)
	}
	return outcome
}
