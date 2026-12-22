// The owner can inspect current files in the exact working copy an unresolved
// Builder review names. Reading never changes the review or the copy.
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
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// workingCopyFilesRead is one short read of the active review's registered copy.
type workingCopyFilesRead struct {
	review   builderCopyReview
	copy     testwriter.WorkingCopy
	root     *os.File
	project  string
	scratch  string
	head     string
	revision genhighbay.WorkingCopyListingRevision
	paths    []testwriter.CopyPathChange
}

// workingCopyPageSize bounds the number of path names in one browser response.
const workingCopyPageSize = 50

// ListBuildWorkingCopyFiles returns a page of current paths, separately from
// the historical observation in the review. Reopen a listing after it changes.
func (c *ControlPlane) ListBuildWorkingCopyFiles(
	ctx context.Context, p *genhighbay.ListBuildWorkingCopyFilesPayload,
) (*genhighbay.WorkingCopyFiles, error) {
	var page *genhighbay.WorkingCopyFiles
	err := c.readWorkingCopyFiles(ctx, string(p.TargetID), string(p.ReviewID), "list", func(
		_ context.Context, read workingCopyFilesRead,
	) error {
		var err error
		page, err = read.page(p.Query, p.Cursor)
		return err
	})
	return page, err
}

// GetBuildWorkingCopyFile opens one listed path and checks its Git entries
// again before returning any current source or staged and unstaged changes.
func (c *ControlPlane) GetBuildWorkingCopyFile(
	ctx context.Context, p *genhighbay.GetBuildWorkingCopyFilePayload,
) (*genhighbay.WorkingCopyFileDetail, error) {
	var detail *genhighbay.WorkingCopyFileDetail
	err := c.readWorkingCopyFiles(ctx, string(p.TargetID), string(p.ReviewID), "open", func(
		work context.Context, read workingCopyFilesRead,
	) error {
		if p.Revision != read.revision {
			return genhighbay.MakeConflict(errors.New("The current files changed. Reopen the working-copy list."))
		}
		raw, err := base64.RawURLEncoding.Strict().DecodeString(string(p.File))
		name := string(raw)
		if err != nil || !validWorkingCopyPath(name) {
			return genhighbay.MakeUnprocessable(errors.New("Select a file from the working-copy list."))
		}
		idx, found := slices.BinarySearchFunc(read.paths, name, func(item testwriter.CopyPathChange, name string) int {
			return strings.Compare(item.Path, name)
		})
		if !found {
			return genhighbay.MakeWorkingCopyFileMissing(errors.New("This file is no longer in the current working-copy list."))
		}
		detail, err = read.file(work, read.paths[idx])
		return err
	})
	return detail, err
}

// readWorkingCopyFiles shares the owner, active review and slot checks for both
// operations. A second review lookup after reading prevents a cleared request
// from returning data. The slot prevents Highbay from moving the copy mid-read.
func (c *ControlPlane) readWorkingCopyFiles(
	ctx context.Context, targetID, reviewID, action string,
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
	review, err := c.workingCopyFileReview(work, workspace, targetID, reviewID)
	if err != nil {
		return err
	}
	turn := c.builderSlotTurns[review.Slot]
	select {
	case turn <- struct{}{}:
		defer func() { <-turn }()
	default:
		return genhighbay.MakeConflict(errors.New("The Builder's copy is in use. Reopen the list when the current operation ends."))
	}
	current, err := openWorkingCopyFiles(work, workspace, c.cards.dir, review)
	if err != nil {
		if expectedRequestRefusal(err) {
			return err
		}
		return genhighbay.MakeUnavailable(recordBuildError(span, err, "open reviewed working copy"))
	}
	defer current.root.Close()
	if err := read(work, current); err != nil {
		if expectedRequestRefusal(err) {
			return err
		}
		return genhighbay.MakeUnavailable(recordBuildError(span, err, "read reviewed working copy"))
	}
	if err := current.confirmRoot(work); err != nil {
		return err
	}
	latest, err := c.workingCopyFileReview(work, workspace, targetID, reviewID)
	if err != nil {
		return err
	}
	if latest.Slot != review.Slot || latest.Handle != review.Handle || latest.Service != review.Service {
		return genhighbay.MakeConflict(errors.New("The assigned Builder's copy changed. Reopen the working-copy review."))
	}
	return nil
}

// workingCopyFileReview resolves the requested review only while it still
// blocks the same target and assignment.
func (c *ControlPlane) workingCopyFileReview(
	ctx context.Context, workspace, targetID, reviewID string,
) (builderCopyReview, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	build, _, err := c.buildAtTarget(ctx, workspace, targetID)
	if err != nil {
		return builderCopyReview{}, err
	}
	review, found := build.copyReviewByID(reviewID)
	if !found || review.Resumed {
		return builderCopyReview{}, genhighbay.MakeNotFound(errors.New("This working-copy review is no longer open."))
	}
	return review, nil
}

// openWorkingCopyFiles opens the verified copy without following symlinks,
// then records the current HEAD and NUL-delimited status entries.
func openWorkingCopyFiles(
	ctx context.Context, workspace, scratch string, review builderCopyReview,
) (workingCopyFilesRead, error) {
	copy, found, err := testwriter.OpenCopy(ctx, workspace, testwriter.BuilderSlotRole(review.Slot))
	if err != nil {
		return workingCopyFilesRead{}, err
	}
	if !found {
		return workingCopyFilesRead{}, genhighbay.MakeNotFound(errors.New("The Builder's current working copy is missing."))
	}
	fd, err := openDirNoFollow(copy.Dir(), ".")
	if err != nil {
		return workingCopyFilesRead{}, err
	}
	root := os.NewFile(uintptr(fd), copy.Dir())
	read := workingCopyFilesRead{review: review, copy: copy, root: root, project: workspace, scratch: scratch}
	read.head, read.paths, read.revision, err = read.status(ctx)
	if err != nil {
		return workingCopyFilesRead{}, errors.Join(err, root.Close())
	}
	return read, nil
}

// status binds path and status bytes to the opened copy, current HEAD and review.
// No token can authorize a file without reading the current copy again.
func (read workingCopyFilesRead) status(ctx context.Context) (
	string, []testwriter.CopyPathChange, genhighbay.WorkingCopyListingRevision, error,
) {
	head, err := read.copy.Head(ctx)
	if err != nil {
		return "", nil, "", err
	}
	paths, err := read.copy.ChangedPaths(ctx)
	if err != nil {
		return "", nil, "", err
	}
	var root unix.Stat_t
	if err := unix.Fstat(int(read.root.Fd()), &root); err != nil {
		return "", nil, "", err
	}
	hash := sha256.New()
	fmt.Fprintf(hash, "%s\x00%s\x00%s\x00%d\x00%d\x00%s\x00", read.review.TargetID,
		read.review.Evidence.ID, read.review.Handle, root.Dev, root.Ino, head)
	for _, path := range paths {
		fmt.Fprintf(hash, "%c%c%s\x00", path.Index, path.Worktree, path.Path)
	}
	return head, paths, genhighbay.WorkingCopyListingRevision(hex.EncodeToString(hash.Sum(nil))), nil
}

// confirmRoot refuses to return data if the registered directory was replaced.
func (read workingCopyFilesRead) confirmRoot(ctx context.Context) error {
	original, err := read.root.Stat()
	if err != nil {
		return genhighbay.MakeUnavailable(err)
	}
	current, registered, err := testwriter.OpenCopy(ctx, read.project, testwriter.BuilderSlotRole(read.review.Slot))
	if err != nil || !registered || current != read.copy {
		return genhighbay.MakeConflict(errors.New("The Builder's registered working copy changed. Reopen the current list."))
	}
	folder, err := os.Lstat(current.Dir())
	if err != nil || !os.SameFile(original, folder) {
		return genhighbay.MakeConflict(errors.New("The Builder's working directory changed. Reopen the current list."))
	}
	return nil
}

// page keeps files whose label or exact path contains the search, with each
// file's raw identity and both status columns. A path that is not UTF-8 is
// searched by its label alone, so a typed U+FFFD never matches a bad byte.
func (read workingCopyFilesRead) page(query, cursor *string) (*genhighbay.WorkingCopyFiles, error) {
	search := ""
	if query != nil {
		search = strings.ToLower(*query)
	}
	scope := sha256.Sum256([]byte(string(read.revision) + "\x00" + search))
	prefix := hex.EncodeToString(scope[:])
	offset := 0
	if cursor != nil {
		encoded, value, ok := strings.Cut(*cursor, ".")
		var err error
		offset, err = strconv.Atoi(value)
		if !ok || len(encoded) != len(prefix) || err != nil || offset < 1 {
			return nil, genhighbay.MakeUnprocessable(errors.New("Open the working-copy list to start a new search."))
		}
		if encoded != prefix {
			return nil, genhighbay.MakeConflict(errors.New("The current list or search changed. Reopen the working-copy list."))
		}
	}
	page := &genhighbay.WorkingCopyFiles{
		Revision: read.revision, Files: []*genhighbay.WorkingCopyFile{},
		LastCheckMatches: []*genhighbay.WorkingCopyPathMatch{},
	}
	for _, path := range read.paths {
		if search == "" && cursor == nil && path.Path != testwriter.UnshownName &&
			slices.Contains(read.review.Evidence.Paths, path.Path) && validWorkingCopyPath(path.Path) {
			page.LastCheckMatches = append(page.LastCheckMatches, &genhighbay.WorkingCopyPathMatch{
				Name: path.Path, Key: workingCopyFileKey(path.Path),
			})
		}
		name := workingCopyDisplayName(path.Path)
		if !strings.Contains(strings.ToLower(name), search) &&
			!(utf8.ValidString(path.Path) && strings.Contains(strings.ToLower(path.Path), search)) {
			continue
		}
		page.Total++
		if page.Total > offset && len(page.Files) < workingCopyPageSize {
			page.Files = append(page.Files, describeWorkingCopyPath(path, name))
		}
	}
	if next := offset + len(page.Files); next < page.Total {
		cursor := prefix + "." + strconv.Itoa(next)
		page.NextCursor = &cursor
	}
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

// workingCopyFileKey preserves the exact path bytes in browser selections.
func workingCopyFileKey(path string) genhighbay.WorkingCopyFileKey {
	return genhighbay.WorkingCopyFileKey(base64.RawURLEncoding.EncodeToString([]byte(path)))
}

// describeWorkingCopyPath keeps the exact path key independent from its display label.
func describeWorkingCopyPath(path testwriter.CopyPathChange, name string) *genhighbay.WorkingCopyFile {
	return &genhighbay.WorkingCopyFile{
		Key:            workingCopyFileKey(path.Path),
		Name:           name,
		IndexStatus:    string(path.Index),
		WorktreeStatus: string(path.Worktree),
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
