// This file reads the paths and file versions from an already prepared
// integration tree. It does not prepare the integration again.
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
	// mergeFileChange is one of the prepared tree's changed paths, with its
	// exact Git path bytes and single-letter name-status result.
	mergeFileChange struct {
		path   string
		status byte
	}

	// mergeFileComparison gives the two bounded file versions and their patch.
	mergeFileComparison struct {
		before *genhighbay.FileText
		after  *genhighbay.FileText
		patch  *genhighbay.FilePatch
	}
)

// page lists the next paths from the exact prepared comparison. The caller
// binds offset to this review and sets limit to the endpoint's page size.
// The read retains one page and stops reading Git after finding the next path.
func (c mergeComparison) page(ctx context.Context, offset, limit int) (
	files []mergeFileChange, more bool, err error,
) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	command := gitread.Command(ctx, c.repo, "diff-tree", "--no-commit-id", "-r", "-z",
		"--name-status", "--no-renames", "--ignore-submodules=none", "--no-ext-diff", "--no-textconv",
		"--no-relative", "-O/dev/null", c.base, c.tree, "--")
	stderr := &cappedBuffer{limit: gitReadMaxStderr}
	command.Stderr = stderr
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, false, fmt.Errorf("open the merge comparison path stream: %w", err)
	}
	if err := command.Start(); err != nil {
		return nil, false, fmt.Errorf("start the merge comparison path read: %w", err)
	}

	files = make([]mergeFileChange, 0, limit)
	scanner := bufio.NewScanner(stdout)
	scanner.Split(splitMergePathRecord)
	for scanner.Scan() {
		status := scanner.Text()
		if len(status) != 1 || !strings.Contains("ADMT", status) || !scanner.Scan() || scanner.Text() == "" {
			err = errors.Join(errors.New("Git returned an incomplete merge comparison path"), scanner.Err())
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
		files = append(files, mergeFileChange{path: scanner.Text(), status: status[0]})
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
		return nil, false, fmt.Errorf("read the merge comparison paths: %w", err)
	case !more && waitErr != nil:
		return nil, false, fmt.Errorf("read the merge comparison paths: %w: %s", waitErr, stderr.buf.String())
	}
	return files, more, nil
}

// file reads two exact Git entries and only opens the regular blobs in a
// changed path. The equality check also refuses unchanged paths even if a
// client has obtained their names. A directory is absence at the file path.
func (c mergeComparison) file(ctx context.Context, name string) (mergeFileComparison, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	before, _, err := readCommittedLeaf(ctx, c.repo, c.base, name)
	if err != nil {
		return mergeFileComparison{}, false, err
	}
	after, _, err := readCommittedLeaf(ctx, c.repo, c.tree, name)
	if err != nil {
		return mergeFileComparison{}, false, err
	}
	if before.mode == "040000" {
		before = committedLeaf{}
	}
	if after.mode == "040000" {
		after = committedLeaf{}
	}
	if before.committedTreeEntry == after.committedTreeEntry {
		return mergeFileComparison{}, false, nil
	}
	original, err := readMergeFileVersion(ctx, c.repo, before)
	if err != nil {
		return mergeFileComparison{}, false, err
	}
	proposed, err := readMergeFileVersion(ctx, c.repo, after)
	if err != nil {
		return mergeFileComparison{}, false, err
	}
	patch, err := compareFileVersions(ctx, c.repo, original, proposed)
	if err != nil {
		return mergeFileComparison{}, false, err
	}
	return mergeFileComparison{
		before: original.fileText(),
		after:  proposed.fileText(),
		patch:  patch,
	}, true, nil
}

// readMergeFileVersion reads a sized regular leaf and labels absence, binary
// content and non-regular entries without opening those objects as text.
func readMergeFileVersion(ctx context.Context, repo string, leaf committedLeaf) (fileVersion, error) {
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

// splitMergePathRecord preserves every path byte. The scan has a bounded
// record size and a trailing partial record is an error.
func splitMergePathRecord(data []byte, atEOF bool) (int, []byte, error) {
	if end := bytes.IndexByte(data, 0); end >= 0 {
		return end + 1, data[:end], nil
	}
	if atEOF && len(data) > 0 {
		return 0, nil, errors.New("Git truncated a merge comparison record")
	}
	return 0, nil, nil
}
