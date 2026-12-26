// The owner can read what the Builder working on one service changed: its
// commits since the assignment's base and what it has not committed yet, from
// the exact registered copy that holds the assignment. Reading never changes
// the copy, its review or the build.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// workingCopyAssignment is the assignment a file read addresses: the
	// working slice of one service in the newest target, and the slot copy
	// that holds it. A read never follows the slot to its next assignment.
	workingCopyAssignment struct {
		// targetID is the newest build target the read addresses.
		targetID string
		// service is the service key of the working slice.
		service string
		// slot is the Builder slot whose copy holds the slice.
		slot int
		// handle is the registered handle of the slice's Builder.
		handle string
		// branch is the slice branch the Builder commits to.
		branch string
		// base is the commit the slice started from.
		base string
		// lastCheckPaths are the paths saved by the slot's unresolved copy
		// review for this service, and empty when it has none.
		lastCheckPaths []string
	}

	// workingCopyPath is one listed path with how the Builder's commits
	// change it and Git's two status columns for its uncommitted state. A
	// space means no change of that kind.
	workingCopyPath struct {
		// path is the exact repository path bytes.
		path string
		// committed is the change from the base to HEAD: A, M, D or T.
		committed byte
		// index and worktree are Git's staged and unstaged status columns.
		index, worktree byte
	}

	// workingCopyFilesRead is one short read of an assignment's registered copy.
	workingCopyFilesRead struct {
		// assignment is the service assignment the read addresses.
		assignment workingCopyAssignment
		// copy is the registered copy of the assignment's slot.
		copy testwriter.WorkingCopy
		// root holds the copy's directory open so a replaced folder is refused.
		root *os.File
		// project is the bound project folder, inside the shared repository.
		project string
		// scratch holds temporary comparison files.
		scratch string
		// readAt is when the copy was read.
		readAt time.Time
		// commits are the copy's HEAD, branch and ancestry from the base.
		commits testwriter.CopyCommits
		// revision binds the assignment, the copy and every listed path.
		revision genhighbay.WorkingCopyListingRevision
		// paths are the listed paths in byte order.
		paths []workingCopyPath
	}
)

// reopenFilesFromBuild is how the owner reads a missing copy's files again.
// After that not_found refusal, the Builder's file pane hides its list and
// Refresh and offers only the way back to Build, whose Review files opens the
// pane again.
const reopenFilesFromBuild = "reopen the files from Build"

// ListBuildWorkingCopyFiles returns a page of the paths the Builder of one
// service changed, read from its copy now. Reopen a listing after it changes.
func (c *ControlPlane) ListBuildWorkingCopyFiles(
	ctx context.Context, p *genhighbay.ListBuildWorkingCopyFilesPayload,
) (*genhighbay.WorkingCopyFiles, error) {
	var page *genhighbay.WorkingCopyFiles
	// The list's Refresh control reads the copy again after a refusal.
	const refresh = "Refresh"
	err := c.readWorkingCopyFiles(ctx, string(p.TargetID), p.ServiceKey, "list", refresh, func(
		_ context.Context, read workingCopyFilesRead,
	) error {
		var err error
		page, err = read.page(p.Query, p.Cursor)
		return err
	})
	return page, err
}

// GetBuildWorkingCopyFile opens one listed path and checks its Git entries
// again before returning its current text and its committed, staged and
// unstaged changes.
func (c *ControlPlane) GetBuildWorkingCopyFile(
	ctx context.Context, p *genhighbay.GetBuildWorkingCopyFilePayload,
) (*genhighbay.WorkingCopyFileDetail, error) {
	var detail *genhighbay.WorkingCopyFileDetail
	// The file opens again from the list after a refusal.
	const reopen = "Back to files and open this file again"
	err := c.readWorkingCopyFiles(ctx, string(p.TargetID), p.ServiceKey, "open", reopen, func(
		work context.Context, read workingCopyFilesRead,
	) error {
		if p.Revision != read.revision {
			return genhighbay.MakeConflict(errors.New("The Builder's files changed. Reopen the list."))
		}
		raw, err := base64.RawURLEncoding.Strict().DecodeString(string(p.File))
		name := string(raw)
		if err != nil || !validWorkingCopyPath(name) {
			return genhighbay.MakeUnprocessable(errors.New("Select a file from the Builder's list."))
		}
		idx, found := slices.BinarySearchFunc(read.paths, name, func(item workingCopyPath, name string) int {
			return strings.Compare(item.path, name)
		})
		if !found {
			return genhighbay.MakeWorkingCopyFileMissing(errors.New("This file is no longer in the Builder's list."))
		}
		detail, err = read.file(work, read.paths[idx])
		return err
	})
	return detail, err
}

// readWorkingCopyFiles shares the owner, assignment and slot checks for both
// operations. A second assignment lookup after reading refuses data from a
// slot that moved to other work or a Builder that was replaced. The slot turn
// prevents Highbay from moving the copy mid-read. action names the operation's
// span; retry names the control that repeats the operation after Highbay
// could not read the copy or verify that its folder holds it.
func (c *ControlPlane) readWorkingCopyFiles(
	ctx context.Context, targetID, service, action, retry string,
	read func(context.Context, workingCopyFilesRead) error,
) error {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerUser || principal.ID != c.team.Owner {
		return genhighbay.MakeForbidden(errors.New("Only the project owner can read the Builder's working copy."))
	}
	work, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.working_copy_files."+action)
	defer span.End()
	work, cancel := context.WithTimeout(work, layoutReadTimeout)
	defer cancel()
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	workspace := c.activeWorkspaceDir
	assignment, err := c.workingCopyAssignment(work, workspace, targetID, service)
	if err != nil {
		return err
	}
	turn := c.builderSlotTurns[assignment.slot]
	select {
	case turn <- struct{}{}:
		defer func() { <-turn }()
	default:
		return genhighbay.MakeWorkingCopyBusy(errors.New(
			"The Builder’s files are busy. Try again in a moment.",
		))
	}
	folder := testwriter.BuilderSlotRole(assignment.slot).Folder
	current, err := openWorkingCopyFiles(work, workspace, c.cards.dir, assignment)
	if err != nil {
		return workingCopyReadFailure(span, "Builder", folder, retry, err)
	}
	defer current.root.Close()
	if err := read(work, current); err != nil {
		return workingCopyReadFailure(span, "Builder", folder, retry, err)
	}
	if err := current.confirmRoot(work); err != nil {
		return workingCopyReadFailure(span, "Builder", folder, retry, err)
	}
	latest, err := c.workingCopyAssignment(work, workspace, targetID, service)
	if err != nil {
		return err
	}
	if latest.slot != assignment.slot || latest.handle != assignment.handle ||
		latest.branch != assignment.branch || latest.base != assignment.base {
		return genhighbay.MakeConflict(errors.New("The service's Builder or its copy changed. Reopen the list."))
	}
	return nil
}

// workingCopyAssignment resolves the service's working slice in the newest
// target. One slice per service holds one slot while it works, so the target
// and service name exactly one registered copy.
func (c *ControlPlane) workingCopyAssignment(
	ctx context.Context, workspace, targetID, service string,
) (workingCopyAssignment, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	build, _, err := c.buildAtTarget(ctx, workspace, targetID)
	if err != nil {
		return workingCopyAssignment{}, err
	}
	idx := slices.IndexFunc(build.Slices, func(slice sliceAssignment) bool { return slice.ServiceKey == service })
	if idx < 0 {
		return workingCopyAssignment{}, genhighbay.MakeNotFound(fmt.Errorf("This build has no service %q.", service))
	}
	slice := build.Slices[idx]
	if !isWorkingSliceState(slice.State) {
		return workingCopyAssignment{}, genhighbay.MakeServiceNotInProgress(fmt.Errorf(
			"No Builder is working on %s in this build: its work is %s.", service, slice.State,
		))
	}
	if slice.WorkerHandle == "" {
		return workingCopyAssignment{}, fmt.Errorf("the working slice for %q has no Builder handle", service)
	}
	assignment := workingCopyAssignment{
		targetID: targetID, service: service, slot: slice.WorkerSlot, handle: slice.WorkerHandle,
		branch: testwriter.SliceBranch(build.Number, service), base: build.BaseCommits[slice.BaseGeneration],
		lastCheckPaths: []string{},
	}
	if review, found := build.copyReview(slice.WorkerSlot); found && !review.Resumed && review.Service == service {
		assignment.lastCheckPaths = review.Evidence.Paths
	}
	return assignment, nil
}

// openWorkingCopyFiles opens the verified copy without following symlinks,
// then records its commits and NUL-delimited status entries.
func openWorkingCopyFiles(
	ctx context.Context, workspace, scratch string, assignment workingCopyAssignment,
) (workingCopyFilesRead, error) {
	role := testwriter.BuilderSlotRole(assignment.slot)
	copy, found, err := testwriter.OpenCopy(ctx, workspace, role)
	if err != nil {
		return workingCopyFilesRead{}, err
	}
	if !found {
		return workingCopyFilesRead{}, genhighbay.MakeNotFound(missingWorkingCopy("Builder", role.Folder, reopenFilesFromBuild))
	}
	fd, err := openDirNoFollow(copy.Dir(), ".")
	if err != nil {
		return workingCopyFilesRead{}, err
	}
	root := os.NewFile(uintptr(fd), copy.Dir())
	read := workingCopyFilesRead{
		assignment: assignment, copy: copy, root: root, project: workspace, scratch: scratch,
		readAt: time.Now().UTC(),
	}
	read.commits, read.paths, read.revision, err = read.status(ctx)
	if err != nil {
		return workingCopyFilesRead{}, errors.Join(err, root.Close())
	}
	return read, nil
}

// status binds the assignment, the opened copy, its commits and every listed
// path to one revision. No token can authorize a file without reading the
// copy again. Commits are listed only when they are compared with the base.
func (read workingCopyFilesRead) status(ctx context.Context) (
	testwriter.CopyCommits, []workingCopyPath, genhighbay.WorkingCopyListingRevision, error,
) {
	commits, err := read.copy.Commits(ctx, read.assignment.base)
	if err != nil {
		return testwriter.CopyCommits{}, nil, "", err
	}
	byPath := map[string]*workingCopyPath{}
	if read.comparesCommits(commits) {
		err := read.committedComparison(commits.Head).visitPaths(ctx, func(change committedFileChange) bool {
			byPath[change.path] = &workingCopyPath{path: change.path, committed: change.status, index: ' ', worktree: ' '}
			return true
		})
		if err != nil {
			return testwriter.CopyCommits{}, nil, "", err
		}
	}
	changed, err := read.copy.ChangedPaths(ctx)
	if err != nil {
		return testwriter.CopyCommits{}, nil, "", err
	}
	for _, change := range changed {
		path, found := byPath[change.Path]
		if !found {
			path = &workingCopyPath{path: change.Path, committed: ' '}
			byPath[change.Path] = path
		}
		path.index, path.worktree = change.Index, change.Worktree
	}
	// The earlier branch still owns the copy even if Git already installed
	// some incoming evaluator paths in its index. Exclude those paths from
	// the shared list and detail lookup until the branch switch completes.
	if len(changed) > 0 && (commits.Detached || commits.Branch != read.assignment.branch) {
		unconfirmed, err := read.copy.UnconfirmedSliceFiles(ctx, commits.Head, read.assignment.branch, read.assignment.base)
		if err != nil {
			return testwriter.CopyCommits{}, nil, "", err
		}
		for _, name := range unconfirmed {
			delete(byPath, name)
		}
	}
	paths := make([]workingCopyPath, 0, len(byPath))
	for _, path := range byPath {
		paths = append(paths, *path)
	}
	slices.SortFunc(paths, func(a, b workingCopyPath) int { return strings.Compare(a.path, b.path) })
	var root unix.Stat_t
	if err := unix.Fstat(int(read.root.Fd()), &root); err != nil {
		return testwriter.CopyCommits{}, nil, "", err
	}
	hash := sha256.New()
	assignment := read.assignment
	fmt.Fprintf(hash, "%s\x00%s\x00%s\x00%d\x00%s\x00%s\x00%d\x00%d\x00%s\x00%s\x00%t\x00%t\x00%t\x00",
		assignment.targetID, assignment.service, assignment.handle, assignment.slot, assignment.branch,
		assignment.base, root.Dev, root.Ino, commits.Head, commits.Branch, commits.Detached,
		commits.BaseFound, commits.ContainsBase)
	for _, path := range paths {
		fmt.Fprintf(hash, "%c%c%c%s\x00", path.committed, path.index, path.worktree, path.path)
	}
	return commits, paths, genhighbay.WorkingCopyListingRevision(hex.EncodeToString(hash.Sum(nil))), nil
}

// comparesCommits reports whether HEAD is on the assigned branch and contains
// the assignment's base, so its commits can be compared with that base.
func (read workingCopyFilesRead) comparesCommits(commits testwriter.CopyCommits) bool {
	return !commits.Detached && commits.Branch == read.assignment.branch && commits.ContainsBase
}

// committedComparison compares the assignment's base with head, the copy's
// checked-out commit, for the listing's rows and each file's committed patch.
func (read workingCopyFilesRead) committedComparison(head string) committedFileComparison {
	return committedFileComparison{
		repo: read.project, scratch: read.scratch, before: read.assignment.base, after: head,
	}
}

// committedChanges says, for the whole listing, whether the files state their
// committed change, or why they do not.
func (read workingCopyFilesRead) committedChanges() *genhighbay.CommittedChanges {
	changes := &genhighbay.CommittedChanges{}
	switch commits := read.commits; {
	case commits.Detached:
		changes.State.SetDetached(&genhighbay.DetachedWorkingCopy{})
	case commits.Branch != read.assignment.branch:
		changes.State.SetOtherBranch(&genhighbay.WorkingCopyBranch{Name: testwriter.CleanName(commits.Branch)})
	case !commits.BaseFound:
		changes.State.SetBaseMissing(&genhighbay.MissingBaseCommit{})
	case !commits.ContainsBase:
		changes.State.SetBaseNotContained(&genhighbay.BaseNotContained{})
	default:
		changes.State.SetCompared(&genhighbay.ComparedCommits{})
	}
	return changes
}

// confirmRoot refuses to return data if the registered directory was replaced.
// A failure to read the opened folder itself is returned unnamed.
func (read workingCopyFilesRead) confirmRoot(ctx context.Context) error {
	original, err := read.root.Stat()
	if err != nil {
		return err
	}
	role := testwriter.BuilderSlotRole(read.assignment.slot)
	current, registered, err := testwriter.OpenCopy(ctx, read.project, role)
	if err != nil || !registered || current != read.copy {
		return genhighbay.MakeConflict(errors.New("The Builder's registered working copy changed. Reopen the list."))
	}
	folder, err := os.Lstat(current.Dir())
	if err != nil || !os.SameFile(original, folder) {
		return genhighbay.MakeConflict(errors.New("The Builder's working directory changed. Reopen the list."))
	}
	return nil
}

// page keeps files whose label or exact path contains the search, with each
// file's raw identity and its committed and uncommitted statuses.
func (read workingCopyFilesRead) page(query, cursor *string) (*genhighbay.WorkingCopyFiles, error) {
	search, err := newPathSearch(string(read.revision), query, cursor)
	if err != nil {
		return nil, err
	}
	page := &genhighbay.WorkingCopyFiles{
		Revision: read.revision, Builder: read.assignment.handle, Branch: read.assignment.branch,
		Base: genhighbay.RepositoryCommit(read.assignment.base), Head: genhighbay.RepositoryCommit(read.commits.Head),
		ReadAt: read.readAt.Format(time.RFC3339Nano), Committed: read.committedChanges(),
		Files: []*genhighbay.WorkingCopyFile{}, LastCheckMatches: []*genhighbay.WorkingCopyPathMatch{},
	}
	for _, path := range read.paths {
		if search.text == "" && cursor == nil && path.path != testwriter.UnshownName &&
			slices.Contains(read.assignment.lastCheckPaths, path.path) && validWorkingCopyPath(path.path) {
			page.LastCheckMatches = append(page.LastCheckMatches, &genhighbay.WorkingCopyPathMatch{
				Name: path.path, Key: gitPathKey(path.path),
			})
		}
		name := workingCopyDisplayName(path.path)
		if !search.matches(path.path, name) {
			continue
		}
		page.Total++
		if search.onPage(page.Total, len(page.Files)) {
			page.Files = append(page.Files, describeWorkingCopyPath(path, name))
		}
	}
	page.NextCursor = search.next(page.Total, len(page.Files))
	return page, nil
}

// validWorkingCopyPath allows arbitrary Git filename bytes but only whole
// relative components. The working copy's administrative files are private.
func validWorkingCopyPath(name string) bool {
	if strings.ContainsRune(name, 0) {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") {
			return false
		}
	}
	return true
}

// workingCopyDisplayName labels a path for the browser, which shows the label
// as is and groups it at "/". Each part between slashes follows the browser's
// displayFilePath rule (ui/src/domain/file-paths.ts): a backslash is doubled,
// a tab, line feed or carriage return reads \t, \n or \r, any other control,
// format, default-ignorable or non-space whitespace character reads \uXXXX for
// each UTF-16 unit,
// and spaces at a part's edge or in a run read \x20. A byte that is not UTF-8,
// which the browser never receives, reads \xNN. Every escape starts with a
// backslash, so two paths never share a label. The key selects the file.
func workingCopyDisplayName(name string) string {
	var label strings.Builder
	for i, part := range strings.Split(name, "/") {
		if i > 0 {
			label.WriteByte('/')
		}
		writePathPartLabel(&label, part)
	}
	return label.String()
}

// describeWorkingCopyPath keeps the exact path key independent from its display label.
func describeWorkingCopyPath(path workingCopyPath, name string) *genhighbay.WorkingCopyFile {
	return &genhighbay.WorkingCopyFile{
		Key:             gitPathKey(path.path),
		Name:            name,
		CommittedStatus: string(path.committed),
		IndexStatus:     string(path.index),
		WorktreeStatus:  string(path.worktree),
	}
}

// isHiddenPathRune reports whether r would read as nothing, or as some other
// character, in a label: a control or format character, a Unicode
// default-ignorable code point, or whitespace. Go has no table for the derived
// Default_Ignorable_Code_Point property the browser rule matches: Unicode
// defines it as Other_Default_Ignorable_Code_Point, Cf and Variation_Selector,
// less white space and a few format characters that stay visible. This rule
// escapes every format character and all white space too, so both rules escape
// the same characters.
func isHiddenPathRune(r rune) bool {
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point,
		unicode.Variation_Selector) || unicode.IsSpace(r)
}

// writePathPartLabel writes the label of one path part for
// workingCopyDisplayName. A single space between other characters stays.
func writePathPartLabel(label *strings.Builder, part string) {
	for i := 0; i < len(part); {
		if part[i] == ' ' {
			run := len(part[i:]) - len(strings.TrimLeft(part[i:], " "))
			if run == 1 && i > 0 && i+1 < len(part) {
				label.WriteByte(' ')
			} else {
				label.WriteString(strings.Repeat(`\x20`, run))
			}
			i += run
			continue
		}
		r, size := utf8.DecodeRuneInString(part[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(label, `\x%02x`, part[i])
		case r == '\\':
			label.WriteString(`\\`)
		case r == '\t':
			label.WriteString(`\t`)
		case r == '\n':
			label.WriteString(`\n`)
		case r == '\r':
			label.WriteString(`\r`)
		case isHiddenPathRune(r):
			for _, unit := range utf16.Encode([]rune{r}) {
				fmt.Fprintf(label, `\u%04x`, unit)
			}
		default:
			label.WriteString(part[i : i+size])
		}
		i += size
	}
}
