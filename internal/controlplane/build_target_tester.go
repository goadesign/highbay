// This file carries the Tester's committed tests when the Tester takes work.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// carryTesterWork finds the newest prepared base the tests branch descends
// from, then moves the clean copy to the new target. Dirty files or a
// conflicting commit leave the branch and work untouched.
func carryTesterWork(ctx context.Context, copy testwriter.WorkingCopy, repo string, saved buildFile) error {
	if len(saved.Targets) < 2 {
		return nil
	}
	branch := testwriter.TestsRole.Branch(saved.Number)
	raw, err := runGitRead(ctx, repo, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return err
	}
	tip := strings.TrimSpace(string(raw))
	newBase := saved.testsBaseCommit()
	var oldBase string
	for _, target := range slices.Backward(saved.Targets) {
		contains, err := buildCommitInHistory(ctx, repo, target.BaseCommit, tip)
		if err != nil {
			return err
		}
		if contains {
			oldBase = target.BaseCommit
			break
		}
	}
	if oldBase == newBase {
		return nil
	}
	if oldBase == "" {
		return &genhighbay.CopyOffBranch{
			Name: "copy_off_branch", Message: "The tests branch does not include a recorded base. Put your work back on the Highbay tests branch before taking this assignment.",
			Branch: &branch, BuildBranch: &branch, Operation: "none", Uncommitted: []string{},
		}
	}
	outcome, _, facts, err := copy.RebaseSliceOntoBase(ctx, testwriter.TestsRole, branch, oldBase, newBase)
	if err != nil {
		return err
	}
	if outcome == testwriter.SliceRebased {
		return nil
	}
	var message string
	switch outcome {
	case testwriter.SliceRebaseDirty:
		message = "Save your tests and finish any Git operation, then take your assignment again. Highbay kept your working copy."
	case testwriter.SliceRebaseConflict:
		message = fmt.Sprintf("Your saved tests conflict with the new build target in %s. Resolve the differences, then take your assignment again.", strings.Join(facts.ConflictPaths, ", "))
	default:
		return errors.New("rebase returned an unknown working-copy outcome")
	}
	return &genhighbay.CopyOffBranch{
		Name: "copy_off_branch", Message: message, Branch: &branch, BuildBranch: &branch,
		Operation: facts.Operation, Uncommitted: append([]string{}, facts.Uncommitted...), UncommittedCount: facts.UncommittedCount,
	}
}
