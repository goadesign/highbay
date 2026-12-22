// This file lets the project owner reopen named failures from the original
// check without running tests again or consulting a repair candidate.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// baselineEvidenceTarget identifies the checked module without a verdict.
type baselineEvidenceTarget struct {
	// Commit pins the source read even when the workspace has moved.
	Commit genhighbay.RepositoryCommit
	// ModulePath locates a recorded package inside that commit.
	ModulePath string
}

const (
	// baselineTestFailurePageSize limits the rows returned in one read.
	baselineTestFailurePageSize = 32
	// baselineTestCursorPrefix distinguishes failure-list continuations from
	// byte offsets in read_check_output.
	baselineTestCursorPrefix = "tests."
)

// GetBaselineTestFailures pages the failures of the baseline saved in
// Discover or pinned to the saved repair. Only the project owner can read the
// evidence. A missing report leaves the original verdict and log available.
func (c *ControlPlane) GetBaselineTestFailures(
	ctx context.Context, p *genhighbay.GetBaselineTestFailuresPayload,
) (*genhighbay.BaselineTestFailurePage, error) {
	if err := c.requireBaselineEvidenceOwner(ctx); err != nil {
		return nil, err
	}
	baseline, err := c.baselineForEvidence(p.OpID)
	if err != nil {
		return nil, err
	}
	var offset int64
	if p.Cursor != nil {
		raw, found := strings.CutPrefix(*p.Cursor, baselineTestCursorPrefix)
		opID, start, err := decodeCursor(raw)
		if !found || err != nil || opID != p.OpID {
			return nil, genhighbay.MakeUnprocessable(errors.New("cursor does not address this baseline's test failures"))
		}
		offset = start
	}
	page := genhighbay.BaselineTestFailurePage{
		OpID: p.OpID, Commit: baseline.Commit, Capture: "unavailable",
		Failures: []*genhighbay.BaselineTestFailure{},
	}
	if !opIDPattern.MatchString(p.OpID) || c.checkWorkDir == "" {
		return &page, nil
	}
	dir := filepath.Join(c.checkWorkDir, p.OpID)
	record, err := readBaselineTestFailures(dir)
	if errors.Is(err, os.ErrNotExist) {
		if p.Cursor != nil {
			return nil, genhighbay.MakeUnprocessable(errors.New("the baseline's failure evidence is no longer available"))
		}
		return &page, nil
	}
	if err != nil {
		return nil, err
	}
	if offset > int64(len(record.Failures)) {
		return nil, genhighbay.MakeUnprocessable(errors.New("cursor is past the end of the baseline's failure list"))
	}
	page.Capture = "partial"
	if record.Complete {
		page.Capture = "complete"
	}
	end := min(int(offset)+baselineTestFailurePageSize, len(record.Failures))
	logEnd, err := retainedBaselineLogEnd(dir)
	if err != nil {
		return nil, err
	}
	for _, failure := range record.Failures[offset:end] {
		row := &genhighbay.BaselineTestFailure{Package: failure.Package, Test: failure.Test}
		if failure.Offset != nil && *failure.Offset >= 0 && *failure.Offset < logEnd {
			row.OutputCursor = new(encodeCursor(p.OpID, *failure.Offset))
		}
		page.Failures = append(page.Failures, row)
	}
	if end < len(record.Failures) {
		page.NextCursor = new(baselineTestCursorPrefix + encodeCursor(p.OpID, int64(end)))
	}
	return &page, nil
}

// requireBaselineEvidenceOwner grants the two evidence reads only to the browser owner.
func (c *ControlPlane) requireBaselineEvidenceOwner(ctx context.Context) error {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerUser || principal.ID != c.team.Owner {
		return genhighbay.MakeForbidden(errors.New("only the project owner can open starting-test evidence"))
	}
	return nil
}

// baselineForEvidence admits the visible baseline results, the saved repair's
// starting check, or an operation explicitly retained in this project's store.
func (c *ControlPlane) baselineForEvidence(opID string) (baselineEvidenceTarget, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return baselineEvidenceTarget{}, err
	}
	if saved.Baseline != nil && saved.Baseline.OpID == opID {
		return baselineEvidenceTarget{Commit: saved.Baseline.Commit, ModulePath: saved.Baseline.ModulePath}, nil
	}
	if saved.PreviousBaseline != nil && saved.PreviousBaseline.OpID == opID {
		return baselineEvidenceTarget{Commit: saved.PreviousBaseline.Commit, ModulePath: saved.PreviousBaseline.ModulePath}, nil
	}
	repair, found, err := c.cards.loadTestRepair()
	if err != nil {
		return baselineEvidenceTarget{}, err
	}
	if found && repair.Baseline != nil && repair.Baseline.OpID == opID {
		return baselineEvidenceTarget{Commit: repair.Baseline.Commit, ModulePath: repair.Baseline.ModulePath}, nil
	}
	missing := genhighbay.MakeNotFound(errors.New("Discover and the saved repair do not address this baseline"))
	if !opIDPattern.MatchString(opID) || c.checkWorkDir == "" {
		return baselineEvidenceTarget{}, missing
	}
	raw, found, err := readNoFollow(c.checkWorkDir, opID+"/"+baselineSourceFile)
	if errors.Is(err, os.ErrNotExist) || (err == nil && !found) {
		return baselineEvidenceTarget{}, missing
	}
	if err != nil {
		return baselineEvidenceTarget{}, err
	}
	var tree baselineSourceTree
	if err := decodeObject(raw, &tree); err != nil {
		return baselineEvidenceTarget{}, err
	}
	if !commitIDPattern.MatchString(tree.Commit) || tree.Module == "" || !c.registeredBaselineSource(tree) {
		return baselineEvidenceTarget{}, missing
	}
	return baselineEvidenceTarget{Commit: genhighbay.RepositoryCommit(tree.Commit), ModulePath: tree.Module}, nil
}

// readBaselineTestFailures decodes the bounded report saved by the original
// check worker. It does not read or infer test identities from the output log.
func readBaselineTestFailures(dir string) (baselineTestFailures, error) {
	file, err := os.Open(filepath.Join(dir, baselineTestFailuresFile))
	if err != nil {
		return baselineTestFailures{}, err
	}
	raw, readErr := io.ReadAll(io.LimitReader(file, baselineTestEvidenceBytes+1))
	if err := errors.Join(readErr, file.Close()); err != nil {
		return baselineTestFailures{}, err
	}
	if len(raw) > baselineTestEvidenceBytes {
		return baselineTestFailures{}, errors.New("the baseline test evidence exceeds its recorded size limit")
	}
	var record baselineTestFailures
	if err := decodeObject(raw, &record); err != nil {
		return baselineTestFailures{}, fmt.Errorf("decode baseline test evidence: %w", err)
	}
	return record, nil
}

// retainedBaselineLogEnd excludes any report appended by read_check_output.
// Missing or shortened output cannot supply a link even if names survived.
func retainedBaselineLogEnd(dir string) (int64, error) {
	raw, err := os.ReadFile(filepath.Join(dir, outputMetaFile))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	meta, err := decodeOutputMeta(raw)
	if err != nil {
		return 0, err
	}
	info, err := os.Stat(filepath.Join(dir, outputFile))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() || info.Size() < meta.Captured {
		return 0, nil
	}
	return meta.Captured, nil
}
