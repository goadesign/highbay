// This file reads a changed repair file from the two revisions the owner reviews.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
)

// repairPatchOutput stops Git when inline diff text exceeds the browser budget.
type repairPatchOutput struct {
	cappedBuffer
	cancel context.CancelFunc
}

// repairFileVersion identifies the committed object and its kind in the review.
type repairFileVersion struct {
	leaf committedLeaf
	kind genhighbay.RepairFileKind
}

// GetTestRepairFile compares one listed path for the owner. It refuses a stale
// review before returning content and never substitutes a working copy for it.
func (c *ControlPlane) GetTestRepairFile(
	ctx context.Context, p *genhighbay.GetTestRepairFilePayload,
) (*genhighbay.RepairFileComparison, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	if err := validateCheckedFilePath(p.Path); err != nil {
		return nil, err
	}
	return c.readSavedRepairFile(ctx, p, layoutReadTimeout)
}

// readSavedRepairFile bounds Git work and confirms the saved selection again
// before returning any comparison, including one with omitted content.
func (c *ControlPlane) readSavedRepairFile(
	ctx context.Context, p *genhighbay.GetTestRepairFilePayload, timeout time.Duration,
) (*genhighbay.RepairFileComparison, error) {
	repair, file, err := c.repairFileSelection(p.RepairID, p.CandidateCommit, p.Path)
	if err != nil {
		return nil, err
	}

	// The stored repository root and prefix address history without requiring
	// the original nested module or private working copy to still exist.
	work, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_test_repair_file")
	defer span.End()
	work, cancel := context.WithTimeout(work, timeout)
	defer cancel()
	result, err := compareRepairFile(work, repair, file)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		if expectedRequestRefusal(err) {
			return nil, err
		}
		message := "the checked file versions are unavailable; open the saved diff when available"
		if errors.Is(work.Err(), context.DeadlineExceeded) {
			message = "the checked file lookup timed out; open the saved diff when available"
		}
		refusal := errors.New(message)
		span.RecordError(refusal)
		span.SetStatus(codes.Error, "read checked file versions")
		return nil, genhighbay.MakeUnavailable(refusal)
	}
	if _, current, err := c.repairFileSelection(p.RepairID, p.CandidateCommit, p.Path); err != nil {
		return nil, err
	} else if current != file {
		return nil, genhighbay.MakeConflict(errors.New("the checked file changed; reopen the repair review"))
	}
	if reason, omitted := result.Content.AsOmitted(); omitted {
		span.SetAttributes(attribute.String("highbay.repair.file_diff_omitted", string(reason)))
		if reason == "timed_out" {
			span.RecordError(context.DeadlineExceeded)
			span.SetStatus(codes.Error, "compare checked file versions")
		}
	}
	return result, nil
}

// Write closes the comparison subprocess as soon as its text cannot fit.
func (out *repairPatchOutput) Write(p []byte) (int, error) {
	n, err := out.cappedBuffer.Write(p)
	if err != nil {
		out.cancel()
	}
	return n, err
}

// repairFileSelection resolves the exact path against the owner's saved candidate.
func (c *ControlPlane) repairFileSelection(
	id genhighbay.TestRepairID, candidate genhighbay.RepositoryCommit, name string,
) (testRepairRecord, genhighbay.RepairFileChange, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	repair, found, err := c.cards.loadTestRepair()
	if err != nil {
		return testRepairRecord{}, genhighbay.RepairFileChange{}, err
	}
	if !found || repair.ID != id || repair.Candidate == nil ||
		repair.State == "discarding" || repair.State == "discarded" {
		return testRepairRecord{}, genhighbay.RepairFileChange{}, genhighbay.MakeNotFound(
			errors.New("there is no saved repair to inspect"))
	}
	if repair.Candidate.Commit != candidate {
		return testRepairRecord{}, genhighbay.RepairFileChange{}, genhighbay.MakeConflict(
			errors.New("the checked candidate changed; reopen the repair review"))
	}
	var foundFile *genhighbay.RepairFileChange
	for _, file := range repair.Candidate.ChangedFiles {
		if file == nil || file.Path != name {
			continue
		}
		if foundFile != nil {
			return testRepairRecord{}, genhighbay.RepairFileChange{}, genhighbay.MakeConflict(
				errors.New("the checked file list has duplicate paths; check the repair again"))
		}
		foundFile = file
	}
	if foundFile == nil {
		return testRepairRecord{}, genhighbay.RepairFileChange{}, genhighbay.MakeNotFound(
			errors.New("this path is not in the repair's checked files"))
	}
	return repair, *foundFile, nil
}

// compareRepairFile resolves exact leaves before reading their bounded content.
func compareRepairFile(ctx context.Context, repair testRepairRecord, file genhighbay.RepairFileChange) (
	*genhighbay.RepairFileComparison, error,
) {
	before, after, err := checkedRepairFileLeaves(ctx, repair, file)
	if err != nil {
		return nil, err
	}
	result := &genhighbay.RepairFileComparison{
		RepairID: repair.ID, Path: file.Path, Change: file.Change, Category: file.Category,
		BaseCommit: repair.Target.Commit, CandidateCommit: repair.Candidate.Commit,
		BeforeKind: before.kind, AfterKind: after.kind,
	}
	if !before.leaf.regular() && before.kind != "absent" || !after.leaf.regular() && after.kind != "absent" {
		result.Content.SetOmitted("non_text")
		return result, nil
	}
	if before.leaf.oid != "" && before.leaf.oid == after.leaf.oid {
		result.Content.SetOmitted("metadata_only")
		return result, nil
	}
	patch, reason, err := compareRepairText(ctx, repair.Repo, before.leaf, after.leaf)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		result.Content.SetOmitted("timed_out")
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	if reason != "" {
		result.Content.SetOmitted(reason)
	} else {
		result.Content.SetPatch(genhighbay.RepairFileContentBranchPatch(patch))
	}
	return result, nil
}

// checkedRepairFileLeaves verifies that the listed change matches the two commits.
func checkedRepairFileLeaves(ctx context.Context, repair testRepairRecord, file genhighbay.RepairFileChange) (
	before, after repairFileVersion, err error,
) {
	if err := requireCheckedRepository(ctx, repair.Repo); err != nil {
		return before, after, err
	}
	name := path.Join(repair.Prefix, file.Path)
	before, err = readRepairFileEntry(ctx, repair.Repo, string(repair.Target.Commit), name)
	if err != nil {
		return before, after, err
	}
	after, err = readRepairFileEntry(ctx, repair.Repo, string(repair.Candidate.Commit), name)
	if err != nil {
		return before, after, err
	}
	change := "modified"
	switch {
	case before == after:
		change = ""
	case before.kind == "absent":
		change = "added"
	case after.kind == "absent":
		change = "deleted"
	}
	if change != file.Change {
		return before, after, genhighbay.MakeConflict(errors.New("the file does not match the checked change; check the repair again"))
	}
	return before, after, nil
}

// readRepairFileEntry treats a directory as absent at the selected leaf.
func readRepairFileEntry(ctx context.Context, repo, commit, name string) (
	repairFileVersion, error,
) {
	leaf, found, err := readCommittedLeaf(ctx, repo, commit, name)
	if err != nil {
		return repairFileVersion{}, err
	}
	if !found {
		return repairFileVersion{kind: "absent"}, nil
	}
	switch leaf.mode {
	case "040000":
		return repairFileVersion{kind: "absent"}, nil
	case "100644":
		return repairFileVersion{leaf: leaf, kind: "regular"}, nil
	case "100755":
		return repairFileVersion{leaf: leaf, kind: "executable"}, nil
	case "120000":
		return repairFileVersion{leaf: leaf, kind: "symlink"}, nil
	case "160000":
		return repairFileVersion{leaf: leaf, kind: "submodule"}, nil
	default:
		return repairFileVersion{}, errors.New("Git returned an unknown file kind")
	}
}

// compareRepairText checks the combined blob size before opening either body.
func compareRepairText(ctx context.Context, repo string, before, after committedLeaf) (
	string, genhighbay.RepairDiffOmission, error,
) {
	var size int64
	for _, leaf := range []committedLeaf{before, after} {
		if leaf.oid != "" {
			size += leaf.size
		}
	}
	if size > gitReadMaxOutput {
		return "", "too_large", nil
	}
	var oneSide []byte
	for _, leaf := range []committedLeaf{before, after} {
		if leaf.oid == "" {
			continue
		}
		raw, omitted, err := readCommittedText(ctx, repo, leaf, gitReadMaxOutput)
		if err != nil {
			return "", "", err
		}
		if omitted != "" {
			return "", genhighbay.RepairDiffOmission(omitted), nil
		}
		if before.oid == "" || after.oid == "" {
			oneSide = raw
		}
	}
	if before.oid == "" || after.oid == "" {
		patch, reason := repairOneSidedPatch(string(oneSide), before.oid == "")
		return patch, reason, nil
	}

	// Comparing only the selected blob IDs keeps descendants and worktree files out.
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	output := &repairPatchOutput{cappedBuffer: cappedBuffer{limit: maxCheckMessageBytes}, cancel: cancel}
	cmd := gitread.Command(work, repo, "diff", "--no-ext-diff", "--no-textconv", "--no-color",
		"--no-renames", "--word-diff=none", "--text", "--unified=3", before.oid, after.oid, "--")
	cmd.Stdout = output
	err := cmd.Run()
	if output.overflow {
		return "", "too_large", nil
	}
	if err != nil {
		return "", "", err
	}
	_, hunks, ok := strings.Cut(output.buf.String(), "\n@@ ")
	if !ok {
		return "", "", errors.New("Git returned no hunks for changed text")
	}
	return "@@ " + hunks, "", nil
}

// repairOneSidedPatch renders an absent leaf without matching child paths.
func repairOneSidedPatch(text string, added bool) (string, genhighbay.RepairDiffOmission) {
	if text == "" {
		return "", "metadata_only"
	}
	lines := strings.Count(text, "\n")
	noNewline := !strings.HasSuffix(text, "\n")
	if noNewline {
		lines++
	}
	marker, heading := "-", fmt.Sprintf("@@ -1,%d +0,0 @@\n", lines)
	if added {
		marker, heading = "+", fmt.Sprintf("@@ -0,0 +1,%d @@\n", lines)
	}
	suffix := ""
	if noNewline {
		suffix = "\n\\ No newline at end of file\n"
	}
	if len(heading)+len(text)+lines+len(suffix) > maxCheckMessageBytes {
		return "", "too_large"
	}
	var patch strings.Builder
	patch.WriteString(heading)
	for line := range strings.SplitAfterSeq(text, "\n") {
		if line != "" {
			patch.WriteString(marker)
			patch.WriteString(line)
		}
	}
	patch.WriteString(suffix)
	return patch.String(), ""
}
