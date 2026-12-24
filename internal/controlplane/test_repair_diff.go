// This file captures the exact diff with a check and reads it one page at a time.
package controlplane

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
	goa "goa.design/goa/v3/pkg"
	"golang.org/x/sys/unix"
)

// repositoryDiff holds a complete evidence file and the bounds and identity
// of its patch bytes. The caller closes the file.
type repositoryDiff struct {
	file     *os.File
	size     int64
	revision string
	digest   [sha256.Size]byte
}

// repositoryDiffCapture ends a Git query that cannot produce complete evidence.
type repositoryDiffCapture struct {
	capture capWriter
	cancel  context.CancelFunc
}

// Saved diffs survive cleanup with the candidate check's output.
const (
	repositoryDiffFile = "changes.diff"

	// The header binds offsets to one capture and verifies the bytes at a
	// first-page read or approval, without scanning the patch on workspace polls.
	repositoryDiffPrefix     = "Highbay review diff "
	repositoryDiffHeaderSize = int64(len(repositoryDiffPrefix) + 32 + 1 + 16 + 1 + sha256.Size*2 + 1)
)

var (
	// errRepositoryDiffTooLarge means the complete patch did not fit in evidence.
	errRepositoryDiffTooLarge = errors.New("the complete diff exceeds the 64 MiB evidence budget")
	// errRepositoryDiffMissing tells the owner the check has no readable patch yet.
	errRepositoryDiffMissing = errors.New("the complete diff for this check is unavailable")
)

// diffOperation identifies the only patch that can be shown for this repair.
func (repair testRepairRecord) diffOperation() string {
	if repair.Candidate == nil || repair.Candidate.CandidateCheck == nil ||
		repair.State == "discarding" || repair.State == "discarded" {
		return ""
	}
	return repair.Candidate.CandidateCheck.OpID
}

// diffOperation identifies the only patch that can be shown for this cleanup.
func (cleanup legacyCleanupRecord) diffOperation() string {
	if cleanup.Candidate == nil || cleanup.Candidate.ModuleCheck == nil ||
		cleanup.State == "discarding" || cleanup.State == "discarded" {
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
func captureRepositoryDiff(ctx context.Context, repo, base, commit string, evidence *os.Root) error {
	return writeCheckEvidence(evidence, repositoryDiffFile, func(file *os.File) error {
		return writeRepositoryDiff(ctx, repo, base, commit, file)
	})
}

// writeRepositoryDiff writes the patch and its header into a staged file.
// The caller publishes the file only when the comparison is complete.
func writeRepositoryDiff(ctx context.Context, repo, base, commit string, file *os.File) error {
	if _, err := file.Seek(repositoryDiffHeaderSize, io.SeekStart); err != nil {
		return err
	}
	digest := sha256.New()
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	// Unlike a command log, a truncated diff is unusable. End the command
	// as soon as we have evidence that its output cannot fit.
	cmd := gitread.Command(work, repo, "-c", "core.quotePath=true", "diff", "--patch", "--no-ext-diff", "--no-textconv",
		"--no-color", "--no-renames", "--no-relative", "--ignore-submodules=none", "--submodule=short",
		"--src-prefix=a/", "--dst-prefix=b/", base, commit, "--")
	out := &repositoryDiffCapture{capture: capWriter{f: file, limit: maxCheckLogBytes}, cancel: cancel}
	stderr := &cappedBuffer{limit: gitReadMaxStderr}
	cmd.Stdout, cmd.Stderr = io.MultiWriter(out, digest), stderr
	runErr := cmd.Run()
	if out.capture.err != nil {
		return out.capture.err
	}
	if out.capture.dropped != 0 {
		return errRepositoryDiffTooLarge
	}
	if runErr != nil {
		return fmt.Errorf("capture repository diff (%s): %w", strings.TrimSpace(stderr.buf.String()), runErr)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if out.capture.captured == 0 {
		return errors.New("Git returned an empty diff for the checked changes")
	}
	header := fmt.Appendf(nil, "%s%s %016x %x\n",
		repositoryDiffPrefix, newOperationID(), out.capture.captured, digest.Sum(nil))
	_, err := file.WriteAt(header, 0)
	return err
}

// Write streams Git's bytes and cancels Git as soon as publication is impossible.
func (out *repositoryDiffCapture) Write(p []byte) (int, error) {
	n, err := out.capture.Write(p)
	if out.capture.dropped != 0 || out.capture.err != nil {
		out.cancel()
	}
	return n, err
}

// repositoryDiffAvailable reports whether the owner can open this check's
// complete artifact. Staging files and incomplete artifacts cannot be read.
func (c *ControlPlane) repositoryDiffAvailable(opID string) bool {
	diff, err := c.openRepositoryDiff(opID)
	if err != nil {
		return false
	}
	return diff.file.Close() == nil
}

// openRepositoryDiff validates the header and bounds without reading the
// patch bodies. A caller that presents or accepts evidence verifies its bytes.
func (c *ControlPlane) openRepositoryDiff(opID string) (*repositoryDiff, error) {
	if c.checkWorkDir == "" || !opIDPattern.MatchString(opID) {
		return nil, genhighbay.MakeUnavailable(errRepositoryDiffMissing)
	}
	dir := filepath.Join(c.checkWorkDir, opID)
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
	dirFD, err := unix.Open(dir, openDirFlags, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, genhighbay.MakeUnavailable(errRepositoryDiffMissing)
	}
	if err != nil {
		return nil, err
	}
	fd, openErr := unix.Openat(dirFD, repositoryDiffFile, flags, 0)
	if errors.Is(openErr, fs.ErrNotExist) {
		openErr = genhighbay.MakeUnavailable(errRepositoryDiffMissing)
	}
	if err := errors.Join(openErr, unix.Close(dirFD)); err != nil {
		if openErr == nil {
			err = errors.Join(err, unix.Close(fd))
		}
		return nil, err
	}
	file := os.NewFile(uintptr(fd), filepath.Join(dir, repositoryDiffFile))
	diff := &repositoryDiff{file: file}
	info, err := file.Stat()
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	diff.size = info.Size() - repositoryDiffHeaderSize
	if !info.Mode().IsRegular() || diff.size <= 0 || diff.size > maxCheckLogBytes {
		return nil, diff.incomplete()
	}
	var header [repositoryDiffHeaderSize]byte
	if _, err := file.ReadAt(header[:], 0); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, diff.incomplete()
		}
		return nil, errors.Join(err, file.Close())
	}
	body, ok := strings.CutPrefix(string(header[:]), repositoryDiffPrefix)
	fields := strings.Fields(body)
	if !ok || len(fields) != 3 || !opIDPattern.MatchString(fields[0]) ||
		len(fields[1]) != 16 || len(fields[2]) != sha256.Size*2 {
		return nil, diff.incomplete()
	}
	size, sizeErr := strconv.ParseInt(fields[1], 16, 64)
	digestSize, digestErr := hex.Decode(diff.digest[:], []byte(fields[2]))
	if sizeErr != nil || size != diff.size || digestErr != nil || digestSize != sha256.Size {
		return nil, diff.incomplete()
	}
	diff.revision = fields[0]
	return diff, nil
}

// verify checks a complete patch before the first page, approval or recovery.
// It detects changed patch bytes against the captured header, not deliberate
// replacement of the whole trusted evidence file with a valid new header.
func (diff *repositoryDiff) verify() error {
	digest := sha256.New()
	read, err := io.Copy(digest, io.NewSectionReader(diff.file, repositoryDiffHeaderSize, diff.size))
	if err != nil {
		return err
	}
	if read != diff.size || !bytes.Equal(digest.Sum(nil), diff.digest[:]) {
		return genhighbay.MakeUnavailable(errors.New("the saved diff is incomplete; recover it for this checked commit"))
	}
	return nil
}

// verifyRepositoryDiff verifies the patch before accepting an owner's action.
func (c *ControlPlane) verifyRepositoryDiff(opID string) error {
	diff, err := c.openRepositoryDiff(opID)
	if err != nil {
		return err
	}
	return errors.Join(diff.verify(), diff.file.Close())
}

// incomplete closes evidence that cannot be served as a complete patch.
func (diff *repositoryDiff) incomplete() error {
	return errors.Join(genhighbay.MakeUnavailable(errors.New("the saved diff is incomplete; recover it for this checked commit")), diff.file.Close())
}

// repositoryDiffIsUnavailable distinguishes missing or incomplete evidence
// from a temporary file read failure.
func repositoryDiffIsUnavailable(err error) bool {
	refusal, ok := requestErrorOwner(err).(*goa.ServiceError)
	return ok && refusal.Name == "unavailable"
}
