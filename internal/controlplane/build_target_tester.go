// This file carries the Tester's work across build targets when taking work or
// checking a report.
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
// from, then advances the Tester working copy to the new target while keeping
// uncommitted authored files inside eval/. Unexpected files outside eval/,
// conflicting staged and unstaged edits, or a content conflict leave the branch
// and working copy untouched. It reports whether the tests branch moved onto a
// newer base.
func carryTesterWork(
	ctx context.Context, copy testwriter.WorkingCopy, repo string, saved buildFile, journal testwriter.CopyAdvanceJournal,
) (bool, error) {
	if len(saved.Targets) < 2 {
		return false, nil
	}
	branch := testwriter.TestsRole.Branch(saved.Number)
	raw, err := runGitRead(ctx, repo, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return false, err
	}
	tip := strings.TrimSpace(string(raw))
	newBase := saved.testsBaseCommit()
	var oldBase string
	for _, target := range slices.Backward(saved.Targets) {
		contains, err := buildCommitInHistory(ctx, repo, target.BaseCommit, tip)
		if err != nil {
			return false, err
		}
		if contains {
			oldBase = target.BaseCommit
			break
		}
	}
	if oldBase == newBase {
		return false, nil
	}
	if oldBase == "" {
		return false, &genhighbay.CopyOffBranch{
			Name: "copy_off_branch", Message: "The tests branch does not include a recorded base. Put your work back on the Highbay tests branch before taking this assignment.",
			Branch: &branch, BuildBranch: &branch, Operation: "none", Uncommitted: []string{},
		}
	}
	outcome, _, facts, err := copy.RebaseSliceOntoBase(
		ctx, testwriter.TestsRole, branch, newBase, "", []string{oldBase}, journal,
	)
	if err != nil {
		return false, err
	}
	if outcome == testwriter.SliceRebased {
		return true, nil
	}
	var message string
	switch outcome {
	case testwriter.SliceRebaseDirty:
		message = facts.Step
		if message == "" {
			message = "Your test working copy has changes outside eval/, conflicting staged and unstaged edits, or an unfinished Git operation. Clean up those changes (without committing tests), then read your assignment again. Highbay kept your working copy."
		}
	case testwriter.SliceRebaseConflict:
		message = fmt.Sprintf("Your tests conflict with the new build target in %s. Finish or discard the conflicting test edits in eval/, then read your assignment again. Highbay kept your working copy.", strings.Join(facts.ConflictPaths, ", "))
	default:
		return false, errors.New("rebase returned an unknown working-copy outcome")
	}
	return false, &genhighbay.CopyOffBranch{
		Name: "copy_off_branch", Message: message, Branch: &branch, BuildBranch: &branch,
		Operation: facts.Operation, Uncommitted: append([]string{}, facts.Uncommitted...), UncommittedCount: facts.UncommittedCount,
	}
}
