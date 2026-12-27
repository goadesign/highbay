// This file records an accepted Check verdict as one commit on the copy's
// tests branch.
package testwriter

import (
	"context"
	"errors"
	"strings"
)

// Record commits an accepted verdict's tree, exactly the files Check built
// and described, on branch in the working copy's repository with message and
// the user's own git identity, never signed and with hooks disabled, and
// returns the commit. checkedTip is the full commit ID the caller checked
// with CheckBuildCommit. It must be the commit Check staged the copy's files
// on, and the commit uses exactly that parent; the branch must still point at
// it when Record moves it. The message carries no attribution. When the branch
// already holds that tree, as when the copy did not change since the last
// record, it returns the branch's commit and makes none, after a last read
// confirms that the tip still equals checkedTip. Edits made after Check are
// not recorded. BranchMovedError marks a checkedTip other than Check's, or a
// branch read at another commit: nothing is written. AuthorError marks a copy
// that left its branch, a path the index staged when Check read the copy's
// files and no longer stages, as after a switch to another branch and back,
// an index entry staged in a version that matches neither the checked tip
// nor the recorded files (recording would replace the index and drop it), or
// a Git operation the author can fix. Other errors, such as a failed read of
// the branch, preserve operational causes; if the reference was published but
// its index could not be updated, both the returned commit and error name
// that publication. Empty branch, checkedTip or message, and a verdict not
// made by Check or with findings are refused.
func Record(
	ctx context.Context, v Verdict, branch, checkedTip, message string,
) (string, error) {
	if !v.Accepted() {
		return "", errors.New("record: the verdict has findings; only an accepted working copy is recorded")
	}
	if v.tree == "" {
		return "", errors.New("record: the verdict did not come from Check")
	}
	if strings.TrimSpace(branch) == "" {
		return "", errors.New("record: the branch is empty")
	}
	if strings.TrimSpace(checkedTip) == "" {
		return "", errors.New("record: the checked tip is empty")
	}
	if strings.TrimSpace(message) == "" {
		return "", errors.New("record: the commit message is empty")
	}
	tip, err := v.copy.requireCommit(ctx, checkedTip)
	if err != nil {
		return "", err
	}
	if tip != checkedTip {
		return "", errors.New("record: the checked tip must be a full commit ID")
	}
	if checkedTip != v.tip {
		return "", &BranchMovedError{Branch: branch, From: v.tip, To: checkedTip}
	}
	rawBranch, facts, err := v.copy.readFacts(ctx)
	if err != nil {
		return "", err
	}
	if facts.Detached || rawBranch != branch || facts.Operation != "none" {
		return "", &AuthorError{Finding: workingCopyFinding(branch, facts)}
	}
	return commitTree(ctx, v.copy, "refs/heads/"+branch, v.tree, checkedTip, message, v.staged)
}
