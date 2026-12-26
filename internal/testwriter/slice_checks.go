// This file retains rechecked slice commits independently of editing branches.
package testwriter

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// CheckedSlice names one commit tested on a numbered build base. The build
// record owns the verdict. Its Git reference keeps the tested object reachable.
type CheckedSlice struct {
	// Number and Attempt identify the build even if its editing branches move.
	Number  int
	Attempt string
	// Generation identifies the tested base within that build.
	Generation int
	// Service names the slice the Builder implemented.
	Service string
	// Base, Commit, and Tree describe the exact contents tested.
	Base   string
	Commit string
	Tree   string
}

// checkedSliceRefs holds the tested commits that do not live on editing branches.
const checkedSliceRefs = "refs/highbay/checked/"

// RetainCheckedSlice makes result's tested object reachable without changing
// a branch or working copy. A restart can reuse an existing reference only
// when it still holds the tested tree on the same base.
func RetainCheckedSlice(ctx context.Context, project string, result CheckedSlice) (string, error) {
	ref := checkedSliceRef(result.Number, result.Attempt, result.Generation, result.Base, result.Service)
	if _, _, ok := parseCheckedSliceRef(ref); !ok {
		return "", fmt.Errorf("invalid checked slice reference %q", ref)
	}
	if result.Commit == result.Base {
		return result.Commit, nil
	}
	raw, err := readGit(ctx, project, "for-each-ref", "--format=%(refname) %(objectname) %(symref)", ref)
	if err != nil {
		return "", fmt.Errorf("read checked slice reference %s: %w", ref, err)
	}
	if raw == "" {
		zero := strings.Repeat("0", len(result.Commit))
		if _, err := git(ctx, project, nil, "update-ref", "--no-deref", ref, result.Commit, zero); err != nil {
			return "", fmt.Errorf("retain checked slice at %s: %w", ref, err)
		}
		return result.Commit, nil
	}
	name, fields, named := strings.Cut(raw, " ")
	retained, symbolic, separated := strings.Cut(fields, " ")
	if !named || !separated || name != ref || retained == "" || symbolic != "" {
		return "", fmt.Errorf("expected one direct checked slice reference at %s", ref)
	}
	if retained == result.Commit {
		return retained, nil
	}
	commit, err := requireCommit(ctx, project, retained)
	if err != nil {
		return "", fmt.Errorf("read checked slice commit at %s: %w", ref, err)
	}
	if commit != retained {
		return "", fmt.Errorf("checked slice reference %s must point directly to a commit", ref)
	}
	tree, err := readGit(ctx, project, "rev-parse", "--verify", retained+"^{tree}")
	if err != nil {
		return "", fmt.Errorf("read checked slice tree at %s: %w", ref, err)
	}
	containsBase, err := isAncestor(ctx, project, result.Base, retained)
	if err != nil {
		return "", fmt.Errorf("read checked slice base at %s: %w", ref, err)
	}
	if tree != result.Tree || !containsBase {
		return "", fmt.Errorf("checked slice reference %s holds a different result", ref)
	}
	return retained, nil
}

// checkedSliceRef gives a retry the same name for a build attempt and generation.
func checkedSliceRef(number int, attempt string, generation int, base, service string) string {
	return fmt.Sprintf("%s%d/%s/%d/%s/%s", checkedSliceRefs, number, attempt, generation, base, service)
}

// parseCheckedSliceRef recognizes references owned by numbered slice checks.
func parseCheckedSliceRef(ref string) (int, string, bool) {
	path, ok := strings.CutPrefix(ref, checkedSliceRefs)
	if !ok {
		return 0, "", false
	}
	parts := strings.Split(path, "/")
	if len(parts) != 5 || len(parts[1]) != 32 || strings.Trim(parts[1], "0123456789abcdef") != "" ||
		(len(parts[3]) != 40 && len(parts[3]) != 64) || strings.Trim(parts[3], "0123456789abcdef") != "" ||
		!validSliceServiceKey(parts[4]) {
		return 0, "", false
	}
	number, numberErr := strconv.Atoi(parts[0])
	generation, generationErr := strconv.Atoi(parts[2])
	if numberErr != nil || generationErr != nil || number < 1 || generation < 0 ||
		checkedSliceRef(number, parts[1], generation, parts[3], parts[4]) != ref {
		return 0, "", false
	}
	return number, parts[1], true
}
