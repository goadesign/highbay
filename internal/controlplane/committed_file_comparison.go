// This file compares two authorized, immutable Git versions for browser
// readers. Each caller selects both versions before creating the comparison.
package controlplane

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
)

type (
	// committedFileComparison compares exact commits or prepared trees in one
	// object store. Its caller authorizes both versions and the selected path.
	committedFileComparison struct {
		// repo can read both trees and their objects without touching a checkout.
		repo string
		// scratch owns temporary patch inputs, outside the project's checkout.
		scratch string
		// before is the original commit or tree.
		before string
		// after is the commit or prepared tree the caller is reviewing.
		after string
	}

	// committedFileChange is one of the comparison's changed paths, with its
	// exact Git path bytes and single-letter name-status result.
	committedFileChange struct {
		path   string
		status byte
	}

	// committedFileDetail gives the two bounded file versions and their patch.
	committedFileDetail struct {
		before *genhighbay.FileText
		after  *genhighbay.FileText
		patch  *genhighbay.FilePatch
	}
)

// page lists the next paths between the two selected versions. The caller
// binds offset to this comparison and sets limit to the endpoint's page size,
// or above the number of changed paths to read them all. The read retains at
// most limit paths and stops reading Git after finding the next path.
func (c committedFileComparison) page(ctx context.Context, offset, limit int) (
	files []committedFileChange, more bool, err error,
) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	command := gitread.Command(ctx, c.repo, "diff-tree", "--no-commit-id", "-r", "-z",
		"--name-status", "--no-renames", "--ignore-submodules=none", "--no-ext-diff", "--no-textconv",
		"--no-relative", "-O/dev/null", c.before, c.after, "--")
	stderr := &cappedBuffer{limit: gitReadMaxStderr}
	command.Stderr = stderr
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, false, fmt.Errorf("open the file comparison path stream: %w", err)
	}
	if err := command.Start(); err != nil {
		return nil, false, fmt.Errorf("start the file comparison path read: %w", err)
	}

	files = make([]committedFileChange, 0, min(limit, workingCopyPageSize))
	scanner := bufio.NewScanner(stdout)
	scanner.Split(splitCommittedPathRecord)
	for scanner.Scan() {
		status := scanner.Text()
		if len(status) != 1 || !strings.Contains("ADMT", status) || !scanner.Scan() || scanner.Text() == "" {
			err = errors.Join(errors.New("Git returned an incomplete file comparison path"), scanner.Err())
			break
		}
		if offset > 0 {
			offset--
			continue
		}
		if len(files) == limit {
			more = true
			break
		}
		files = append(files, committedFileChange{path: scanner.Text(), status: status[0]})
	}
	err = errors.Join(err, scanner.Err())
	contextErr := ctx.Err()
	if more || err != nil {
		stop()
	}
	waitErr := command.Wait()
	switch {
	case contextErr != nil:
		return nil, false, contextErr
	case err != nil:
		return nil, false, fmt.Errorf("read the file comparison paths: %w", err)
	case !more && waitErr != nil:
		return nil, false, fmt.Errorf("read the file comparison paths: %w: %s", waitErr, stderr.buf.String())
	}
	return files, more, nil
}

// file reads two exact Git entries and only opens the regular blobs in a
// changed path. The equality check also refuses unchanged paths even if a
// client has obtained their names. A directory is absence at the file path.
func (c committedFileComparison) file(ctx context.Context, name string) (committedFileDetail, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	before, _, err := readCommittedLeaf(ctx, c.repo, c.before, name)
	if err != nil {
		return committedFileDetail{}, false, err
	}
	after, _, err := readCommittedLeaf(ctx, c.repo, c.after, name)
	if err != nil {
		return committedFileDetail{}, false, err
	}
	if before.mode == "040000" {
		before = committedLeaf{}
	}
	if after.mode == "040000" {
		after = committedLeaf{}
	}
	if before.committedTreeEntry == after.committedTreeEntry {
		return committedFileDetail{}, false, nil
	}
	original, err := readCommittedFileVersion(ctx, c.repo, before)
	if err != nil {
		return committedFileDetail{}, false, err
	}
	proposed, err := readCommittedFileVersion(ctx, c.repo, after)
	if err != nil {
		return committedFileDetail{}, false, err
	}
	patch, err := compareFileVersions(ctx, c.scratch, original, proposed)
	if err != nil {
		return committedFileDetail{}, false, err
	}
	return committedFileDetail{
		before: original.fileText(),
		after:  proposed.fileText(),
		patch:  patch,
	}, true, nil
}

// readCommittedFileVersion reads a sized regular leaf and labels absence, binary
// content and non-regular entries without opening those objects as text.
func readCommittedFileVersion(ctx context.Context, repo string, leaf committedLeaf) (fileVersion, error) {
	if leaf.mode == "" {
		return fileVersion{}, nil
	}
	if !leaf.regular() {
		return fileVersion{present: true, omitted: "non_regular"}, nil
	}
	text, omitted, err := readCommittedText(ctx, repo, leaf, browserFileTextLimit)
	if err != nil {
		return fileVersion{}, err
	}
	return fileVersion{present: true, text: text, omitted: genhighbay.FileTextOmission(omitted)}, nil
}

// splitCommittedPathRecord preserves every path byte. The scan has a bounded
// record size and a trailing partial record is an error.
func splitCommittedPathRecord(data []byte, atEOF bool) (int, []byte, error) {
	if end := bytes.IndexByte(data, 0); end >= 0 {
		return end + 1, data[:end], nil
	}
	if atEOF && len(data) > 0 {
		return 0, nil, errors.New("Git truncated a file comparison record")
	}
	return 0, nil, nil
}
