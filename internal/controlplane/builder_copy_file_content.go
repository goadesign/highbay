// A live working-copy file read compares its exact index and HEAD entries
// separately from the regular file currently present on disk.
package controlplane

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/testwriter"
)

// workingCopyTextLimit reserves at most 64 KiB each for current text and the
// two index comparisons in a single browser file response.
const workingCopyTextLimit = 64 << 10

// copyVersion is one bounded version. A present version can have omitted text.
type copyVersion struct {
	present bool
	text    []byte
	omitted genhighbay.FileTextOmission
}

// file reads a selected path and refuses to display bytes if the listing,
// index entries or file identity changed while assembling the response.
func (read workingCopyFilesRead) file(
	ctx context.Context, changed testwriter.CopyPathChange,
) (*genhighbay.WorkingCopyFileDetail, error) {
	versions, err := read.copy.FileEntries(ctx, read.head, changed.Path)
	if err != nil {
		return nil, err
	}
	current, info, err := read.workingFile(changed.Path)
	if err != nil {
		return nil, err
	}
	detail := &genhighbay.WorkingCopyFileDetail{
		File:    describeWorkingCopyPath(changed, workingCopyDisplayName(changed.Path)),
		Head:    genhighbay.RepositoryCommit(read.head),
		Current: &genhighbay.FileText{},
	}
	switch {
	case !current.present:
		detail.Current.Content.SetAbsent(&genhighbay.AbsentFile{})
	case current.omitted != "":
		detail.Current.Content.SetOmitted(current.omitted)
	default:
		detail.Current.Content.SetText(genhighbay.FileTextContentBranchText(current.text))
	}
	if err := read.compareFileVersions(ctx, changed, versions, current, &detail.Index); err != nil {
		return nil, err
	}
	latest, err := read.copy.FileEntries(ctx, read.head, changed.Path)
	if err != nil {
		return nil, err
	}
	_, _, revision, err := read.status(ctx)
	if err != nil {
		return nil, err
	}
	latestCurrent, latestInfo, err := read.workingFile(changed.Path)
	if err != nil {
		return nil, err
	}
	sameFile := info == nil && latestInfo == nil || info != nil && latestInfo != nil && os.SameFile(info, latestInfo)
	if latest != versions || revision != read.revision || !sameFile ||
		current.present != latestCurrent.present || current.omitted != latestCurrent.omitted ||
		!bytes.Equal(current.text, latestCurrent.text) {
		return nil, genhighbay.MakeConflict(errors.New("The selected file changed. Reopen the working-copy list."))
	}
	return detail, nil
}

// compareFileVersions records the index state and builds only the comparisons
// the current status supports. Unresolved merge stages have no comparisons,
// while the current working file can still have text.
func (read workingCopyFilesRead) compareFileVersions(
	ctx context.Context, changed testwriter.CopyPathChange, versions testwriter.CopyFileEntries,
	current copyVersion, state *genhighbay.WorkingCopyIndex,
) error {
	if versions.Conflict != ([3]testwriter.CopyFileEntry{}) {
		state.SetUnresolved(&genhighbay.UnresolvedWorkingCopyIndex{})
		return nil
	}
	resolved := &genhighbay.ResolvedWorkingCopyIndex{Staged: unchangedCopyPatch(), Unstaged: unchangedCopyPatch()}
	if changed.Index != '?' {
		index, err := read.readGitVersion(ctx, versions.Index)
		if err != nil {
			return err
		}
		if changed.Index != ' ' {
			head, err := read.readGitVersion(ctx, versions.Head)
			if err != nil {
				return err
			}
			if resolved.Staged, err = compareCopyVersions(ctx, read.scratch, head, index); err != nil {
				return err
			}
		}
		if changed.Worktree != ' ' {
			if resolved.Unstaged, err = compareCopyVersions(ctx, read.scratch, index, current); err != nil {
				return err
			}
		}
	}
	state.SetResolved(resolved)
	return nil
}

// workingFile opens a regular file relative to the held root without following
// links in any component. Non-regular leaves are never read.
func (read workingCopyFilesRead) workingFile(name string) (copyVersion, fs.FileInfo, error) {
	parent, err := openDirAt(int(read.root.Fd()), path.Dir(name))
	if errors.Is(err, unix.ENOENT) {
		return copyVersion{}, nil, nil
	}
	if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
		return copyVersion{present: true, omitted: "non_regular"}, nil, nil
	}
	if err != nil {
		return copyVersion{}, nil, err
	}
	defer unix.Close(parent)
	fd, err := unix.Openat(parent, path.Base(name), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return copyVersion{}, nil, nil
	}
	if errors.Is(err, unix.ELOOP) {
		return copyVersion{present: true, omitted: "non_regular"}, nil, nil
	}
	if err != nil {
		return copyVersion{}, nil, err
	}
	file := os.NewFile(uintptr(fd), path.Base(name))
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return copyVersion{}, nil, err
	}
	if !info.Mode().IsRegular() {
		return copyVersion{present: true, omitted: "non_regular"}, info, nil
	}
	if info.Size() > workingCopyTextLimit {
		return copyVersion{present: true, omitted: "too_large"}, info, nil
	}
	raw, err := io.ReadAll(io.LimitReader(file, workingCopyTextLimit+1))
	if err != nil {
		return copyVersion{}, nil, err
	}
	return describeCopyText(raw), info, nil
}

// readGitVersion reads an exact object from the repository shared by the bound
// copy and project. Blob size is checked before requesting its body.
func (read workingCopyFilesRead) readGitVersion(
	ctx context.Context, entry testwriter.CopyFileEntry,
) (copyVersion, error) {
	if entry.ObjectID == "" {
		return copyVersion{}, nil
	}
	if entry.Mode != "100644" && entry.Mode != "100755" {
		return copyVersion{present: true, omitted: "non_regular"}, nil
	}
	sizeText, err := runGitRead(ctx, read.project, "cat-file", "-s", entry.ObjectID)
	if err != nil {
		return copyVersion{}, err
	}
	size, err := strconv.ParseInt(strings.TrimSpace(string(sizeText)), 10, 64)
	if err != nil || size < 0 {
		return copyVersion{}, errors.New("Git returned an invalid blob size for the working copy")
	}
	if size > workingCopyTextLimit {
		return copyVersion{present: true, omitted: "too_large"}, nil
	}
	raw, err := runGitRead(ctx, read.project, "cat-file", "blob", entry.ObjectID)
	if err != nil {
		return copyVersion{}, err
	}
	return describeCopyText(raw), nil
}

// describeCopyText preserves the original bytes only when they fit the browser
// response and can be represented as text.
func describeCopyText(raw []byte) copyVersion {
	switch {
	case len(raw) > workingCopyTextLimit:
		return copyVersion{present: true, omitted: "too_large"}
	case !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0:
		return copyVersion{present: true, omitted: "non_text"}
	default:
		return copyVersion{present: true, text: raw}
	}
}

// compareCopyVersions computes Git hunks from two already bounded versions.
// Git reads only private, temporary inputs. The copy, index and object store
// are never written, and the input files are removed before this read returns.
func compareCopyVersions(
	ctx context.Context, scratch string, before, after copyVersion,
) (_ *genhighbay.FilePatch, err error) {
	for _, version := range []copyVersion{before, after} {
		if version.omitted != "" {
			return omittedCopyPatch(version.omitted), nil
		}
	}
	if bytes.Equal(before.text, after.text) {
		patch := &genhighbay.FilePatch{}
		patch.Content.SetMetadataOnly(&genhighbay.FileMetadataChange{})
		return patch, nil
	}
	dir, err := os.MkdirTemp(scratch, "working-copy-diff-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	if err := os.WriteFile(filepath.Join(dir, "before"), before.text, 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "after"), after.text, 0o600); err != nil {
		return nil, err
	}
	cmd := gitread.Command(ctx, dir, "diff", "--no-index", "--no-ext-diff", "--no-textconv",
		"--no-color", "--word-diff=none", "--text", "--unified=3", "--", "before", "after")
	out := &cappedBuffer{limit: workingCopyTextLimit}
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return nil, err
		}
	}
	if out.overflow {
		return omittedCopyPatch("too_large"), nil
	}
	_, hunks, ok := strings.Cut(out.buf.String(), "\n@@ ")
	if !ok {
		return nil, errors.New("Git returned no hunks for the changed file")
	}
	patch := &genhighbay.FilePatch{}
	patch.Content.SetPatch(genhighbay.FilePatchContentBranchPatch("@@ " + hunks))
	return patch, nil
}

// unchangedCopyPatch reports that the requested comparison has no changes.
func unchangedCopyPatch() *genhighbay.FilePatch {
	patch := &genhighbay.FilePatch{}
	patch.Content.SetUnchanged(&genhighbay.UnchangedFile{})
	return patch
}

// omittedCopyPatch preserves why an affected path has no displayable patch.
func omittedCopyPatch(reason genhighbay.FileTextOmission) *genhighbay.FilePatch {
	patch := &genhighbay.FilePatch{}
	patch.Content.SetOmitted(reason)
	return patch
}
