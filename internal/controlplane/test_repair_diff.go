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

// Saved diffs survive cleanup with the candidate check's output. The file
// name is the capture's proof of format: only captureRepositoryDiff writes
// repositoryDiffFile, in the format it states.
const (
	repositoryDiffFile = "changes.diff"
	// unprovenDiffFile is a diff an earlier build saved with the repository's
	// diff settings. Remove its read in the release after the first release
	// that writes repositoryDiffFile, whose projects hold no other diff.
	unprovenDiffFile = "repair.diff"
)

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
// The options fix the format the owner's view reads, whatever the
// repository's diff settings: every file, a submodule included, starts with
// its own "diff --git a/<path> b/<path>" line naming it from the repository
// root, and a name with bytes outside printable ASCII is always quoted.
func captureRepositoryDiff(ctx context.Context, repo, base, commit, evidenceDir string) error {
	path := filepath.Join(evidenceDir, repositoryDiffFile)
	staging := path + ".tmp"
	file, err := os.OpenFile(staging, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create repair diff evidence: %w", err)
	}
	cmd := gitread.Command(ctx, repo, "-c", "core.quotePath=true", "diff", "--no-ext-diff", "--no-textconv",
		"--no-color", "--no-renames", "--ignore-submodules=none", "--submodule=short",
		"--src-prefix=a/", "--dst-prefix=b/", base, commit, "--")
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
	file, size, _, err := c.openRepositoryDiff(repair.Candidate.CandidateCheck.OpID)
	return file, size, err
}

// repositoryDiffAvailable reports whether the owner can open this check's
// complete artifact. Staging files and incomplete artifacts cannot be read.
func (c *ControlPlane) repositoryDiffAvailable(opID string) bool {
	if opID == "" {
		return false
	}
	diff, _, _, err := c.openRepositoryDiff(opID)
	return err == nil && diff.Close() == nil
}

// openRepositoryDiff opens a completed diff from its check evidence directory
// and reports whether its file lines name files exactly: "exact" for a diff
// in the fixed format, "unproven" for one an earlier build saved.
func (c *ControlPlane) openRepositoryDiff(opID string) (*os.File, int64, string, error) {
	dir := filepath.Join(c.checkWorkDir, opID)
	headings := "exact"
	file, err := os.Open(filepath.Join(dir, repositoryDiffFile))
	if errors.Is(err, fs.ErrNotExist) {
		headings = "unproven"
		file, err = os.Open(filepath.Join(dir, unprovenDiffFile))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, "", genhighbay.MakeUnavailable(errors.New("the complete diff for this check is unavailable"))
	}
	if err != nil {
		return nil, 0, "", err
	}
	info, err := file.Stat()
	if err != nil {
		return nil, 0, "", errors.Join(err, file.Close())
	}
	if !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxCheckLogBytes {
		return nil, 0, "", errors.Join(genhighbay.MakeUnavailable(errors.New("the saved repair diff is incomplete; check the candidate again")), file.Close())
	}
	return file, info.Size(), headings, nil
}
