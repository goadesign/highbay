// This file captures the exact diff with a check and reads it one page at a time.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
)

// testRepairDiffFile survives cleanup with the candidate check's output.
const testRepairDiffFile = "repair.diff"

// diffOperation identifies the only patch that can be shown for this repair.
func (repair testRepairRecord) diffOperation() string {
	if repair.Candidate == nil || repair.State == "discarding" || repair.State == "discarded" {
		return ""
	}
	return repair.Candidate.CandidateCheck.OpID
}

// diffOperation identifies the only patch that can be shown for this cleanup.
func (cleanup legacyCleanupRecord) diffOperation() string {
	if cleanup.Candidate == nil || cleanup.State == "discarding" || cleanup.State == "discarded" {
		return ""
	}
	return cleanup.Candidate.ModuleCheck.OpID
}

// captureRepositoryDiff publishes a complete bounded artifact only after Git
// finishes. An oversized or incomplete diff cannot authorize approval.
func captureRepositoryDiff(ctx context.Context, repo, base, commit, evidenceDir string) error {
	path := filepath.Join(evidenceDir, testRepairDiffFile)
	staging := path + ".tmp"
	file, err := os.OpenFile(staging, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create repair diff evidence: %w", err)
	}
	cmd := gitread.Command(ctx, repo, "diff", "--no-ext-diff", "--no-textconv", "--no-color",
		"--no-renames", "--ignore-submodules=none", base, commit, "--")
	capture := &capWriter{f: file, limit: maxCheckLogBytes}
	stderr := &cappedBuffer{limit: gitReadMaxStderr}
	cmd.Stdout, cmd.Stderr = capture, stderr
	if err := errors.Join(cmd.Run(), capture.err); err != nil {
		return fmt.Errorf("capture repair diff (%s): %w", strings.TrimSpace(stderr.buf.String()), errors.Join(err, file.Close()))
	}
	if capture.dropped != 0 {
		return errors.Join(errors.New("the repair diff exceeds the 64 MiB evidence budget; check a smaller candidate"), file.Close())
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return fmt.Errorf("save repair diff evidence: %w", err)
	}
	if err := os.Rename(staging, path); err != nil {
		return err
	}
	return syncDir(evidenceDir)
}

// openTestRepairDiff opens only the artifact for the saved candidate check.
// Pending, failed, or removed evidence produces an explicit unavailable result.
func (c *ControlPlane) openTestRepairDiff(repair testRepairRecord) (*os.File, int64, error) {
	return c.openRepositoryDiff(repair.Candidate.CandidateCheck.OpID)
}

// repositoryDiffAvailable reports whether the owner can open this check's
// complete artifact. Staging files and incomplete artifacts cannot be read.
func (c *ControlPlane) repositoryDiffAvailable(opID string) bool {
	if opID == "" {
		return false
	}
	diff, _, err := c.openRepositoryDiff(opID)
	return err == nil && diff.Close() == nil
}

// openRepositoryDiff opens a completed diff from its check evidence directory.
func (c *ControlPlane) openRepositoryDiff(opID string) (*os.File, int64, error) {
	path := filepath.Join(c.checkWorkDir, opID, testRepairDiffFile)
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, genhighbay.MakeUnavailable(errors.New("the complete diff for this check is unavailable"))
	}
	if err != nil {
		return nil, 0, err
	}
	info, err := file.Stat()
	if err != nil {
		return nil, 0, errors.Join(err, file.Close())
	}
	if !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxCheckLogBytes {
		return nil, 0, errors.Join(genhighbay.MakeUnavailable(errors.New("the saved repair diff is incomplete; check the candidate again")), file.Close())
	}
	return file, info.Size(), nil
}
