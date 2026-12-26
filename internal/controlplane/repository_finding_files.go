// This file opens only the files a current repository finding names.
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
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sys/unix"
)

// repositoryFindingPreviewSize limits the paths in a workspace finding.
const repositoryFindingPreviewSize = 5

// ListRepositoryFindingFiles returns one page and exact count of matching paths
// from a current finding. Only the workspace owner can use a selection.
func (c *ControlPlane) ListRepositoryFindingFiles(
	ctx context.Context, p *genhighbay.ListRepositoryFindingFilesPayload,
) (*genhighbay.RepositoryFindingFilePage, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	search, err := newAdoptionFileSearch("finding\x00"+string(p.Selection), p.Query, p.Cursor)
	if err != nil {
		return nil, err
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	_, _, finding, err := c.currentRepositoryFinding(work, p.Selection)
	if err != nil {
		return nil, err
	}
	paths := make([]repoclass.FindingPath, 0, adoptionFilePageSize)
	total := 0
	for _, path := range finding.Paths {
		if search.matches(path.Path) {
			total++
			if search.onPage(total, len(paths)) {
				paths = append(paths, path)
			}
		}
	}
	previous, next, err := search.cursors(total, len(paths))
	if err != nil {
		return nil, err
	}
	return &genhighbay.RepositoryFindingFilePage{
		Files: repositoryFindingFilePaths(paths), Offset: int(search.offset), Total: total,
		PreviousCursor: previous, NextCursor: next,
	}, nil
}

// GetRepositoryFindingFile returns a named regular file from the version the
// finding authorizes. A committed selection never reads working tree bytes.
func (c *ControlPlane) GetRepositoryFindingFile(
	ctx context.Context, p *genhighbay.GetRepositoryFindingFilePayload,
) (*genhighbay.RepositoryFindingFile, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	name := string(p.Path)
	if !fs.ValidPath(name) || name == "." || strings.ContainsRune(name, 0) {
		return nil, genhighbay.MakeUnprocessable(errors.New("select a valid repository finding file path"))
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	insp, target, finding, err := c.currentRepositoryFinding(work, p.Selection)
	if err != nil {
		return nil, err
	}
	index, found := slices.BinarySearchFunc(finding.Paths, name, func(entry repoclass.FindingPath, requested string) int {
		return strings.Compare(entry.Path, requested)
	})
	if !found || !finding.Paths[index].Regular {
		return nil, genhighbay.MakeNotFound(errors.New("this finding does not name a regular file at the selected path"))
	}

	result := &genhighbay.RepositoryFindingFile{Path: p.Path}
	var text []byte
	var omitted genhighbay.SourceTextOmission
	switch insp.Source {
	case repoclass.SourceCommittedTree:
		result.Version = genhighbay.NewRepositoryFindingFileVersionCommitted(target.Commit)
		var leaf committedLeaf
		var found bool
		leaf, found, err = readCommittedLeaf(work, insp.GitRoot, string(target.Commit), name)
		if err == nil && !found {
			err = errors.New("the selected file is missing from the inspected commit")
		}
		if err == nil {
			text, omitted, err = readCommittedText(work, insp.GitRoot, leaf, gitReadMaxOutput)
		}
	case repoclass.SourceWorkingTree:
		result.Version = genhighbay.NewRepositoryFindingFileVersionLocal(&genhighbay.CurrentLocalFile{})
		text, omitted, err = readLocalRepositoryFindingFile(target, name)
	default:
		err = errors.New("unknown repository inspection source")
	}
	if err != nil {
		return nil, repositoryFindingReadUnavailable(work, "Highbay could not read the selected file")
	}
	if omitted != "" {
		result.Content = genhighbay.NewRepositoryFindingFileContentOmitted(omitted)
	} else {
		result.Content = genhighbay.NewRepositoryFindingFileContentText(genhighbay.RepositoryFindingFileContentBranchText(text))
	}
	return result, nil
}

// currentRepositoryFinding reauthorizes the selection against the current
// adoption workspace, its live inspection and the saved dependency check.
// The caller holds workspaceMu.
func (c *ControlPlane) currentRepositoryFinding(
	ctx context.Context, selection genhighbay.RepositoryFindingFileSelection,
) (repoclass.Inspection, adoptionTarget, repoclass.ReadinessFinding, error) {
	c.mu.RLock()
	established, err := c.workspaceHasDesign()
	c.mu.RUnlock()
	if err != nil {
		return repoclass.Inspection{}, adoptionTarget{}, repoclass.ReadinessFinding{},
			repositoryFindingReadUnavailable(ctx, "Highbay could not check the current repository findings")
	}
	if !established {
		insp, target, err := c.inspectAdoption(ctx)
		if err != nil {
			return repoclass.Inspection{}, adoptionTarget{}, repoclass.ReadinessFinding{},
				repositoryFindingReadUnavailable(ctx, "Highbay could not check the current repository findings")
		}
		for _, finding := range insp.Findings {
			if len(finding.Paths) > 0 && repositoryFindingSelection(insp, target, finding) == selection {
				return insp, target, finding, nil
			}
		}
		c.mu.RLock()
		defer c.mu.RUnlock()
		saved, err := c.reviewedAdoption()
		if err != nil {
			return repoclass.Inspection{}, adoptionTarget{}, repoclass.ReadinessFinding{},
				repositoryFindingReadUnavailable(ctx, "Highbay could not check the current repository findings")
		}
		_, manifest := c.designReadiness(insp, target, saved, c.activeAdoptionBaseline)
		if manifest != nil && len(manifest.Paths) > 0 && repositoryFindingSelection(insp, target, *manifest) == selection {
			return insp, target, *manifest, nil
		}
	}
	return repoclass.Inspection{}, adoptionTarget{}, repoclass.ReadinessFinding{},
		genhighbay.MakeConflict(errors.New("the repository finding changed; select Check again"))
}

// repositoryFindingOverview presents the same finding that authorizes its
// files, including a bounded preview the owner can open from Discover.
func repositoryFindingOverview(
	insp repoclass.Inspection, target adoptionTarget, finding repoclass.ReadinessFinding,
) *genhighbay.RepositoryFinding {
	return &genhighbay.RepositoryFinding{
		Code: string(finding.Code), Severity: string(finding.Severity),
		Title: finding.Title, Detail: finding.Detail, Files: repositoryFindingFileSummary(insp, target, finding),
	}
}

// repositoryFindingFileSummary exposes a fixed-size preview and no file
// selection when the finding names no path.
func repositoryFindingFileSummary(
	insp repoclass.Inspection, target adoptionTarget, finding repoclass.ReadinessFinding,
) genhighbay.RepositoryFindingFiles {
	if len(finding.Paths) == 0 {
		return genhighbay.NewRepositoryFindingFilesNone(&genhighbay.NoRepositoryFindingFiles{})
	}
	return genhighbay.NewRepositoryFindingFilesListed(&genhighbay.RepositoryFindingFileSummary{
		Selection: repositoryFindingSelection(insp, target, finding),
		Total:     len(finding.Paths),
		Preview:   repositoryFindingFilePaths(finding.Paths[:min(repositoryFindingPreviewSize, len(finding.Paths))]),
	})
}

// repositoryFindingSelection binds a finding's ordered paths and file kinds
// to its workspace and source without retaining an inspection.
func repositoryFindingSelection(
	insp repoclass.Inspection, target adoptionTarget, finding repoclass.ReadinessFinding,
) genhighbay.RepositoryFindingFileSelection {
	h := sha256.New()
	fmt.Fprintf(h, "%q %d %d %q %q %q %q\n",
		target.Directory, target.Device, target.Inode, insp.GitRoot, insp.Source, target.Commit, finding.Code)
	for _, entry := range finding.Paths {
		fmt.Fprintf(h, "%q %t\n", entry.Path, entry.Regular)
	}
	return genhighbay.RepositoryFindingFileSelection(hex.EncodeToString(h.Sum(nil)))
}

// repositoryFindingFilePaths converts only the bounded paths a caller returns.
func repositoryFindingFilePaths(paths []repoclass.FindingPath) []*genhighbay.RepositoryFindingPath {
	result := make([]*genhighbay.RepositoryFindingPath, len(paths))
	for i, entry := range paths {
		result[i] = &genhighbay.RepositoryFindingPath{
			Path:    genhighbay.RepositoryFindingFilePath(entry.Path),
			Regular: entry.Regular,
		}
	}
	return result
}

// readLocalRepositoryFindingFile opens only a regular file inside the bound
// folder and returns no text when it exceeds the inline limit or is not UTF-8.
func readLocalRepositoryFindingFile(target adoptionTarget, name string) (
	text []byte, omitted genhighbay.SourceTextOmission, err error,
) {
	rootFD, err := unix.Open(target.Directory, openDirFlags, 0)
	if err != nil {
		return nil, "", err
	}
	defer func() { err = errors.Join(err, unix.Close(rootFD)) }()
	var root unix.Stat_t
	if err := unix.Fstat(rootFD, &root); err != nil {
		return nil, "", err
	}
	if uint64(root.Dev) != target.Device || root.Ino != target.Inode {
		return nil, "", errors.New("the selected folder was replaced")
	}
	parentFD, err := openDirAt(rootFD, path.Dir(name))
	if err != nil {
		return nil, "", err
	}
	defer func() { err = errors.Join(err, unix.Close(parentFD)) }()
	fd, err := openEntry(parentFD, path.Base(name))
	if err != nil {
		return nil, "", err
	}
	file := os.NewFile(uintptr(fd), name)
	defer func() { err = errors.Join(err, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return nil, "", err
	}
	if !info.Mode().IsRegular() {
		return nil, "", errors.New("the selected path is no longer a regular file")
	}
	if info.Size() > gitReadMaxOutput {
		return nil, "too_large", nil
	}
	text, err = io.ReadAll(io.LimitReader(file, gitReadMaxOutput+1))
	if err != nil {
		return nil, "", err
	}
	if len(text) > gitReadMaxOutput {
		return nil, "too_large", nil
	}
	if !utf8.Valid(text) || bytes.IndexByte(text, 0) >= 0 {
		return nil, "non_text", nil
	}
	return text, "", nil
}

// repositoryFindingReadUnavailable records the failed operation without logging
// private paths or file content. A canceled caller retains its own error.
func repositoryFindingReadUnavailable(ctx context.Context, message string) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	failure := errors.New(message)
	span := trace.SpanFromContext(ctx)
	span.RecordError(failure)
	span.SetStatus(codes.Error, message)
	return genhighbay.MakeUnavailable(failure)
}
