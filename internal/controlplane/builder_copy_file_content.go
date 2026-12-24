// A live working-copy file read compares its exact base, HEAD and index
// entries separately from the regular file currently present on disk.
package controlplane

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// file reads a selected path and refuses to display bytes if the listing,
// index entries or file identity changed while assembling the response.
func (read workingCopyFilesRead) file(
	ctx context.Context, changed workingCopyPath,
) (*genhighbay.WorkingCopyFileDetail, error) {
	head := read.commits.Head
	versions, err := read.copy.FileEntries(ctx, head, changed.path)
	if err != nil {
		return nil, err
	}
	current, info, err := read.workingFile(changed.path)
	if err != nil {
		return nil, err
	}
	detail := &genhighbay.WorkingCopyFileDetail{
		File:    describeWorkingCopyPath(changed, workingCopyDisplayName(changed.path)),
		Head:    genhighbay.RepositoryCommit(head),
		Current: current.fileText(),
	}
	if detail.Committed, err = read.committedChange(ctx, changed); err != nil {
		return nil, err
	}
	if err := read.compareFileVersions(ctx, changed, versions, current, &detail.Index); err != nil {
		return nil, err
	}
	latest, err := read.copy.FileEntries(ctx, head, changed.path)
	if err != nil {
		return nil, err
	}
	_, _, revision, err := read.status(ctx)
	if err != nil {
		return nil, err
	}
	latestCurrent, latestInfo, err := read.workingFile(changed.path)
	if err != nil {
		return nil, err
	}
	sameFile := info == nil && latestInfo == nil || info != nil && latestInfo != nil && os.SameFile(info, latestInfo)
	if latest != versions || revision != read.revision || !sameFile ||
		current.present != latestCurrent.present || current.omitted != latestCurrent.omitted ||
		!bytes.Equal(current.text, latestCurrent.text) {
		return nil, genhighbay.MakeConflict(errors.New("The selected file changed. Reopen the Builder's list."))
	}
	return detail, nil
}

// committedChange compares the path at the assignment's base with the path
// at HEAD through the same reader as a finished service's commit. A listing
// that does not compare commits says so instead.
func (read workingCopyFilesRead) committedChange(
	ctx context.Context, changed workingCopyPath,
) (*genhighbay.CommittedFileChange, error) {
	change := &genhighbay.CommittedFileChange{}
	if !read.comparesCommits(read.commits) {
		change.Content.SetNotCompared(&genhighbay.NotComparedCommits{})
		return change, nil
	}
	detail, changedByCommits, err := read.committedComparison(read.commits.Head).file(ctx, changed.path)
	if err != nil {
		return nil, err
	}
	if !changedByCommits {
		change.Content.SetCompared(unchangedFilePatch())
		return change, nil
	}
	change.Content.SetCompared(detail.patch)
	return change, nil
}

// compareFileVersions records the index state and builds only the comparisons
// the current status supports. Unresolved merge stages have no comparisons,
// while the current working file can still have text.
func (read workingCopyFilesRead) compareFileVersions(
	ctx context.Context, changed workingCopyPath, versions testwriter.CopyFileEntries,
	current fileVersion, state *genhighbay.WorkingCopyIndex,
) error {
	if versions.Conflict != ([3]testwriter.CopyFileEntry{}) {
		state.SetUnresolved(&genhighbay.UnresolvedWorkingCopyIndex{})
		return nil
	}
	resolved := &genhighbay.ResolvedWorkingCopyIndex{Staged: unchangedFilePatch(), Unstaged: unchangedFilePatch()}
	if changed.index != '?' {
		index, err := read.readGitVersion(ctx, versions.Index)
		if err != nil {
			return err
		}
		if changed.index != ' ' {
			head, err := read.readGitVersion(ctx, versions.Head)
			if err != nil {
				return err
			}
			if resolved.Staged, err = compareFileVersions(ctx, read.scratch, head, index); err != nil {
				return err
			}
		}
		if changed.worktree != ' ' {
			if resolved.Unstaged, err = compareFileVersions(ctx, read.scratch, index, current); err != nil {
				return err
			}
		}
	}
	state.SetResolved(resolved)
	return nil
}

// workingFile opens a regular file relative to the held root without following
// links in any component. Non-regular leaves are never read.
func (read workingCopyFilesRead) workingFile(name string) (fileVersion, fs.FileInfo, error) {
	parent, err := openDirAt(int(read.root.Fd()), path.Dir(name))
	if errors.Is(err, unix.ENOENT) {
		return fileVersion{}, nil, nil
	}
	if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
		return fileVersion{present: true, omitted: "non_regular"}, nil, nil
	}
	if err != nil {
		return fileVersion{}, nil, err
	}
	defer unix.Close(parent)
	fd, err := unix.Openat(parent, path.Base(name), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return fileVersion{}, nil, nil
	}
	if errors.Is(err, unix.ELOOP) {
		return fileVersion{present: true, omitted: "non_regular"}, nil, nil
	}
	if err != nil {
		return fileVersion{}, nil, err
	}
	file := os.NewFile(uintptr(fd), path.Base(name))
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fileVersion{}, nil, err
	}
	if !info.Mode().IsRegular() {
		return fileVersion{present: true, omitted: "non_regular"}, info, nil
	}
	if info.Size() > browserFileTextLimit {
		return fileVersion{present: true, omitted: "too_large"}, info, nil
	}
	raw, err := io.ReadAll(io.LimitReader(file, browserFileTextLimit+1))
	if err != nil {
		return fileVersion{}, nil, err
	}
	return describeFileText(raw), info, nil
}

// readGitVersion reads an exact object from the repository shared by the bound
// copy and project. Blob size is checked before requesting its body.
func (read workingCopyFilesRead) readGitVersion(
	ctx context.Context, entry testwriter.CopyFileEntry,
) (fileVersion, error) {
	if entry.ObjectID == "" {
		return fileVersion{}, nil
	}
	if entry.Mode != "100644" && entry.Mode != "100755" {
		return fileVersion{present: true, omitted: "non_regular"}, nil
	}
	sizeText, err := runGitRead(ctx, read.project, "cat-file", "-s", entry.ObjectID)
	if err != nil {
		return fileVersion{}, err
	}
	size, err := strconv.ParseInt(strings.TrimSpace(string(sizeText)), 10, 64)
	if err != nil || size < 0 {
		return fileVersion{}, errors.New("Git returned an invalid blob size for the working copy")
	}
	if size > browserFileTextLimit {
		return fileVersion{present: true, omitted: "too_large"}, nil
	}
	raw, err := runGitRead(ctx, read.project, "cat-file", "blob", entry.ObjectID)
	if err != nil {
		return fileVersion{}, err
	}
	return describeFileText(raw), nil
}
