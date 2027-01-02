// This file owns persisted design provenance and content-addressed design text.
package controlplane

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/goadesign/highbay/internal/controlplane/internal/records"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/goadesign/highbay/internal/testwriter"
	"golang.org/x/sys/unix"
)

type (
	// madeFromSnapshot is the immutable provenance saved with a revision or build.
	// Mutable draft recovery state belongs only to madeFromRecord.
	madeFromSnapshot struct {
		// Start identifies the list generation in which this revision was drafted.
		Start madeFromStart `json:"start"`
		// ProjectCommit names the latest repository commit cleanly reconciled by
		// update_draft when newer than Start.ProjectCommit.
		ProjectCommit string `json:"project_commit,omitempty"`
		// ReconcilesAgreement names the prior agreement whose predecessors were
		// verified in this evaluated project source.
		ReconcilesAgreement string `json:"reconciles_agreement,omitempty"`
		// Entries lists each file's distinct versions in entry order.
		Entries map[string][]madeFromVersion `json:"entries"`
		// Embedded records the project asset digests accepted into this draft.
		Embedded map[string]string `json:"embedded,omitempty"`
	}

	// madeFromRecord is the guide draft's current provenance and recovery state.
	madeFromRecord struct {
		// Write is the last completed or pending list write's number.
		Write uint64 `json:"write"`
		// Start begins the current generation, including a drop when one caused it.
		Start madeFromStart `json:"start"`
		// ProjectCommit names the latest repository commit cleanly reconciled by
		// update_draft when newer than Start.ProjectCommit.
		ProjectCommit string `json:"project_commit,omitempty"`
		// Entries contains versions entered from the project, revisions or takes.
		Entries map[string][]madeFromVersion `json:"entries"`
		// Embedded records the project asset digests already copied or accepted.
		Embedded map[string]string `json:"embedded,omitempty"`
		// Taken records the outside version each file most recently incorporated;
		// its Entered is the take time, not a later revision re-entry time.
		Taken map[string]madeFromTake `json:"taken"`
		// Pending describes the single file write interrupted between list saves.
		Pending *pendingDraftWrite `json:"pending,omitempty"`
		// Request names the exact proposal whose saved edits are entering this draft.
		Request *pendingDraftRequest `json:"request,omitempty"`
	}

	// madeFromStart identifies a provenance generation independently of later writes.
	madeFromStart struct {
		// Write is the list write that began this generation, starting at one.
		Write uint64 `json:"write"`
		// ProjectCommit is the starting project commit, or empty before its first commit.
		ProjectCommit string `json:"project_commit"`
		// Origin identifies an explicitly selected source for a new proposal.
		Origin madeFromOrigin `json:"origin,omitempty"`
		// FolderVersions is the immutable original project-folder design. A
		// missing path denotes absence; re-entry cannot change this identity.
		FolderVersions map[string]string `json:"folder_versions"`
		// Dropped names the build whose drop began this generation, when applicable.
		Dropped *droppedBuild `json:"dropped,omitempty"`
	}

	// madeFromOrigin identifies how a revision's starting project was chosen.
	madeFromOrigin string

	// droppedBuild preserves the identity and retained branch tips of one drop.
	droppedBuild struct {
		// ChangeID names the dropped build's change.
		ChangeID string `json:"change_id"`
		// StartedAt distinguishes a replacement build of the same change.
		StartedAt time.Time `json:"started_at"`
		// Number is the dropped build's positive branch number.
		Number int `json:"number"`
		// BranchTips records only this build's branches that existed at the drop.
		BranchTips map[string]string `json:"branch_tips"`
	}

	// madeFromVersion names one file version and when it last entered the list.
	madeFromVersion struct {
		// Version is a canonical text's digest, or none for an absent file.
		Version string `json:"version"`
		// Entered is the list write that most recently entered this version.
		Entered uint64 `json:"entered"`
	}

	// madeFromTake binds an incorporated outside version to the project history
	// observed then; later merges are compared with this commit, never a new HEAD.
	madeFromTake struct {
		Version string `json:"version"`
		Entered uint64 `json:"entered"`
		// ProjectCommit is empty only when the project had no commit at the take.
		ProjectCommit string `json:"project_commit"`
	}

	// pendingDraftWrite lets a stopped update distinguish before, result and later edits.
	pendingDraftWrite struct {
		// File is the design-relative path whose replacement was prepared.
		File string `json:"file"`
		// OutsideVersion is the project version being taken, possibly absent.
		OutsideVersion string `json:"outside_version"`
		// Before is the draft version before the write, or none before an addition.
		Before string `json:"before"`
		// Result is the prepared replacement version, or none after a deletion.
		Result string `json:"result"`
		// ProjectCommit preserves the original outside history across recovery.
		ProjectCommit string `json:"project_commit"`
	}

	// pendingDraftRequest records the card transaction and the last completed
	// path. The card's two saved designs supply the bytes on recovery.
	pendingDraftRequest struct {
		ChangeID string `json:"change_id"`
		UpdateID string `json:"update_id"`
		Revision string `json:"revision"`
		Through  string `json:"through,omitempty"`
	}
)

const (
	// projectRefreshOrigin marks a project commit selected by the owner for this proposal.
	projectRefreshOrigin madeFromOrigin = "project_refresh"
	// absentDesignVersion represents absence without a content-addressed text file.
	absentDesignVersion = "none"
	// madeFromFileName and madeFromStagingFile are separate from card/build staging.
	madeFromFileName    = "made-from.json"
	madeFromStagingFile = "pending-made-from"
	// designVersionsDirectory holds immutable canonical texts named by their digest.
	designVersionsDirectory = "made-from"
	// designVersionStagingFile is private to serialized version-text writes.
	designVersionStagingFile = "pending-version"
)

// decodeMadeFrom decodes a current provenance record and its ordering.
func decodeMadeFrom(data []byte) (madeFromRecord, error) {
	var saved madeFromRecord
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&saved); err != nil {
		return madeFromRecord{}, fmt.Errorf("decode design provenance: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return madeFromRecord{}, errors.New("decode design provenance: trailing data")
	}
	if err := validateMadeFromRecord(saved); err != nil {
		return madeFromRecord{}, err
	}
	return saved, nil
}

// buildBranchTipNumber parses the build number from a build, base, or slice branch name.
func buildBranchTipNumber(branch string) (int, bool) {
	if _, number, ok := testwriter.ParseBuildBranch(branch); ok {
		return number, true
	}
	if number, _, ok := testwriter.ParseBaseBranch(branch); ok {
		return number, true
	}
	if number, _, ok := testwriter.ParseSliceBranch(branch); ok {
		return number, true
	}
	return 0, false
}

// projectCommit returns the latest repository commit reconciled into s,
// falling back to Start.ProjectCommit before update_draft advances past it.
func (s madeFromSnapshot) projectCommit() string {
	return cmp.Or(s.ProjectCommit, s.Start.ProjectCommit)
}

// reviewedProjectCommit returns the source selected for this proposal's review.
// Other proposals keep the identity they had before owners could request a refresh.
func (s *madeFromSnapshot) reviewedProjectCommit() string {
	if s == nil || s.Start.Origin != projectRefreshOrigin {
		return ""
	}
	return s.Start.ProjectCommit
}

// snapshot extracts the immutable revision provenance from r.
func (r madeFromRecord) snapshot() madeFromSnapshot {
	return madeFromSnapshot{
		Start:         r.Start,
		ProjectCommit: r.ProjectCommit,
		Entries:       r.Entries,
		Embedded:      r.Embedded,
	}
}

// validateMadeFromSnapshot checks immutable history without comparing it with
// the guide's newer generation. Distinct versions may enter in the same write.
func validateMadeFromSnapshot(saved madeFromSnapshot) error {
	entryDir, err := recordedDraftEntry(saved.Start)
	if err != nil {
		return err
	}
	return validateScopedMadeFromSnapshot(saved, entryDir)
}

// validateScopedMadeFromSnapshot checks history within its original folder
// scope. File-opening callers verify that scope against the authorized commit.
func validateScopedMadeFromSnapshot(saved madeFromSnapshot, entryDir string) error {
	if saved.Start.Write == 0 {
		return errors.New("design provenance has no positive start write")
	}
	if saved.Start.ProjectCommit != "" && !commitIDPattern.MatchString(saved.Start.ProjectCommit) {
		return errors.New("design provenance has an invalid starting project commit")
	}
	if saved.ProjectCommit != "" && !commitIDPattern.MatchString(saved.ProjectCommit) {
		return errors.New("design provenance has an invalid reconciled project commit")
	}
	if saved.ReconcilesAgreement != "" &&
		(!cardFileDigestPattern.MatchString(saved.ReconcilesAgreement) || saved.projectCommit() == "") {
		return errors.New("reconciled agreement provenance needs an exact agreement and project commit")
	}
	switch saved.Start.Origin {
	case "":
	case projectRefreshOrigin:
		if saved.Start.ProjectCommit == "" || saved.ProjectCommit != "" || saved.Start.Dropped != nil {
			return errors.New("proposal refresh provenance needs one selected project commit")
		}
	default:
		return errors.New("design provenance has an unknown origin")
	}
	for file, version := range saved.Start.FolderVersions {
		if !validScopedProvenancePath(file, entryDir) || !validDesignVersion(version) {
			return errors.New("design provenance has an invalid original folder version")
		}
	}
	for file, digest := range saved.Embedded {
		if !validScopedEmbeddedPath(file, entryDir) || !cardFileDigestPattern.MatchString(digest) {
			return fmt.Errorf("design provenance has an invalid embedded file version for %q", file)
		}
	}
	if dropped := saved.Start.Dropped; dropped != nil {
		if dropped.ChangeID == "" || dropped.StartedAt.IsZero() || dropped.Number < 1 {
			return errors.New("design provenance has an incomplete dropped-build identity")
		}
		for branch, commit := range dropped.BranchTips {
			number, ok := buildBranchTipNumber(branch)
			if !ok || number != dropped.Number || !commitIDPattern.MatchString(commit) {
				return errors.New("design provenance has an invalid dropped-build branch tip")
			}
		}
	}
	for file, versions := range saved.Entries {
		if !validScopedProvenancePath(file, entryDir) || len(versions) == 0 {
			return fmt.Errorf("design provenance has no versions for a valid design file: %q", file)
		}
		seen := make(map[string]bool, len(versions))
		previous := saved.Start.Write
		for _, version := range versions {
			if !validDesignVersion(version.Version) || version.Entered < previous || seen[version.Version] {
				return fmt.Errorf("design provenance has invalid or unordered versions for %q", file)
			}
			seen[version.Version] = true
			previous = version.Entered
		}
	}
	return nil
}

// validateMadeFromRecord adds the current write bound and interrupted-take state.
func validateMadeFromRecord(saved madeFromRecord) error {
	entryDir, err := recordedDraftEntry(saved.Start)
	if err != nil {
		return err
	}
	if err := validateScopedMadeFromSnapshot(saved.snapshot(), entryDir); err != nil {
		return err
	}
	if saved.Write < saved.Start.Write {
		return errors.New("design provenance start follows its last write")
	}
	for file, versions := range saved.Entries {
		for _, version := range versions {
			if version.Entered > saved.Write {
				return fmt.Errorf("design provenance version of %q follows its last write", file)
			}
		}
	}
	for file, taken := range saved.Taken {
		if !validScopedProvenancePath(file, entryDir) || !validDesignVersion(taken.Version) ||
			taken.Entered < saved.Start.Write || taken.Entered > saved.Write ||
			(taken.ProjectCommit != "" && !commitIDPattern.MatchString(taken.ProjectCommit)) ||
			(taken.ProjectCommit == "" && saved.Start.ProjectCommit != "") {
			return fmt.Errorf("design provenance has an invalid taken version for %q", file)
		}
		found := false
		for _, version := range saved.Entries[file] {
			found = found || version.Version == taken.Version && taken.Entered <= version.Entered
		}
		if !found {
			return fmt.Errorf("design provenance taken version of %q is absent from its entries", file)
		}
	}
	if pending := saved.Pending; pending != nil {
		validPath := validScopedProvenancePath(pending.File, entryDir)
		validSource := (pending.ProjectCommit == "" && saved.Start.ProjectCommit == "") ||
			commitIDPattern.MatchString(pending.ProjectCommit)
		if saved.Request != nil {
			validPath = validRequestDraftPath(pending.File, entryDir) && pending.File > saved.Request.Through
			validSource = pending.ProjectCommit == ""
		}
		if !validPath || !validSource || !validDesignVersion(pending.OutsideVersion) ||
			!validDesignVersion(pending.Before) || !validDesignVersion(pending.Result) {
			return errors.New("design provenance has an invalid pending draft write")
		}
	}
	if request := saved.Request; request != nil {
		if request.ChangeID == "" || request.UpdateID == "" || !cardFileDigestPattern.MatchString(request.Revision) ||
			(request.Through != "" && !validRequestDraftPath(request.Through, entryDir)) {
			return errors.New("design provenance has an invalid pending Design change request")
		}
	}
	return nil
}

// recordedDraftEntry derives the one additional package represented in the
// original folder versions. This is a record check, not source authorization.
func recordedDraftEntry(start madeFromStart) (string, error) {
	var entryDir string
	for file := range start.FolderVersions {
		if validProvenancePath(file) {
			continue
		}
		dir := path.Dir(file)
		if start.ProjectCommit == "" || !validScopedProvenancePath(file, dir) ||
			(entryDir != "" && entryDir != dir) {
			return "", errors.New("design provenance has an invalid original folder version")
		}
		entryDir = dir
	}
	return cmp.Or(entryDir, repoclass.StandardDesignDir), nil
}

// loadMadeFrom reads the guide record, with absence as a value and corruption as an error.
func (s *cardStore) loadMadeFrom() (madeFromRecord, bool, error) {
	if s.files.Closed() {
		return madeFromRecord{}, false, records.ErrClosed
	}
	f, err := os.OpenFile(filepath.Join(s.dir, madeFromFileName), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return madeFromRecord{}, false, nil
	}
	if err != nil {
		return madeFromRecord{}, false, fmt.Errorf("read design provenance: %w", err)
	}
	info, statErr := f.Stat()
	if statErr != nil || !info.Mode().IsRegular() {
		return madeFromRecord{}, false, errors.Join(errors.New("record is not a regular file"), statErr, f.Close())
	}
	data, readErr := io.ReadAll(f)
	if err := errors.Join(readErr, f.Close()); err != nil {
		return madeFromRecord{}, false, fmt.Errorf("read design provenance: %w", err)
	}
	saved, err := decodeMadeFrom(data)
	return saved, err == nil, err
}

// saveMadeFrom publishes one complete list after callers have written any new
// version texts. Callers hold draftMu; Drop also holds c.mu. It never rereads
// all historical blobs, which their individual consumers verify when loading.
func (s *cardStore) saveMadeFrom(saved madeFromRecord) error {
	if s.files.Closed() {
		return records.ErrClosed
	}
	if err := validateMadeFromRecord(saved); err != nil {
		return err
	}
	saved.Start = utcMadeFromStart(saved.Start)
	data, err := json.Marshal(saved)
	if err != nil {
		return fmt.Errorf("encode design provenance: %w", err)
	}
	staging := filepath.Join(s.dir, madeFromStagingFile)
	f, err := openRegularStaging(unix.AT_FDCWD, staging)
	if err == nil {
		_, err = f.Write(data)
		if err == nil {
			err = f.Sync()
		}
		err = errors.Join(err, f.Close())
	}
	if err == nil {
		err = os.Rename(staging, filepath.Join(s.dir, madeFromFileName))
	}
	if err != nil {
		return fmt.Errorf("save design provenance: %w", err)
	}
	if err := syncDir(s.dir); err != nil {
		return fmt.Errorf("design provenance is saved but may not survive a crash: %w", err)
	}
	return nil
}

// loadDesignVersion returns absence only for none. A named digest is required
// to load, be canonical Go text and match its file name; corruption is not absence.
func (s *cardStore) loadDesignVersion(version string) (text string, present bool, retErr error) {
	return s.loadDesignVersionForPath("design/version.go", version)
}

// loadDesignVersionForPath loads the content-addressed text for file at version,
// verifying canonical form (gofmt for .go, LF-normalized UTF-8 for .md) and digest.
func (s *cardStore) loadDesignVersionForPath(file, version string) (text string, present bool, retErr error) {
	if s.files.Closed() {
		return "", false, records.ErrClosed
	}
	if !validDesignVersion(version) {
		return "", false, errors.New("invalid design version")
	}
	if version == absentDesignVersion {
		return "", false, nil
	}
	dir, err := s.openDesignVersions(false)
	if err != nil {
		return "", false, fmt.Errorf("open design versions: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, dir.Close()) }()
	text, err = readDesignVersionFile(dir, file, version)
	if err != nil {
		return "", false, err
	}
	return text, true, nil
}

// saveDesignVersion durably writes canonical Go text before a provenance list can
// name its digest. Existing valid text is reused; corrupt text is never repaired
// implicitly. Callers serialize this write with draftMu.
func (s *cardStore) saveDesignVersion(text string) (version string, retErr error) {
	return s.saveDesignVersionForPath("design/version.go", text)
}

// saveDesignVersionForPath durably writes canonical authored text (Go or
// generated-block-stripped Markdown) for file before a provenance list names
// its version digest.
func (s *cardStore) saveDesignVersionForPath(file, text string) (version string, retErr error) {
	if s.files.Closed() {
		return "", records.ErrClosed
	}
	canonical, err := designversion.Canonical(file, text)
	if err != nil {
		return "", err
	}
	if canonical != text {
		if strings.HasSuffix(file, ".md") {
			return "", errors.New("design version text is not in canonical LF form")
		}
		return "", errors.New("design version text is not in canonical gofmt form")
	}
	stored, err := designversion.AuthoredText(file, text)
	if err != nil {
		return "", err
	}
	version = designversion.Version(file, stored)
	dir, err := s.openDesignVersions(true)
	if err != nil {
		return "", fmt.Errorf("open design versions: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, dir.Close()) }()
	if _, err := readDesignVersionFile(dir, file, version); err == nil {
		return version, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	f, err := openRegularStaging(int(dir.Fd()), designVersionStagingFile)
	if err != nil {
		return "", fmt.Errorf("stage design version: %w", err)
	}
	_, writeErr := f.WriteString(stored)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return "", fmt.Errorf("write design version: %w", err)
	}
	if err := unix.Renameat(int(dir.Fd()), designVersionStagingFile, int(dir.Fd()), version); err != nil {
		return "", fmt.Errorf("publish design version: %w", err)
	}
	if err := dir.Sync(); err != nil {
		return "", fmt.Errorf("design version is saved but may not survive a crash: %w", err)
	}
	return version, nil
}

// openDesignVersions opens the directory without following a link at either
// the store or version directory. The returned descriptor owns subsequent paths.
func (s *cardStore) openDesignVersions(create bool) (*os.File, error) {
	parent, err := unix.Open(s.dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if create {
		if err := unix.Mkdirat(parent, designVersionsDirectory, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, errors.Join(err, unix.Close(parent))
		}
		if err := unix.Fsync(parent); err != nil {
			return nil, errors.Join(err, unix.Close(parent))
		}
	}
	fd, openErr := unix.Openat(parent, designVersionsDirectory,
		unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err := errors.Join(openErr, unix.Close(parent)); err != nil {
		if openErr == nil {
			err = errors.Join(err, unix.Close(fd))
		}
		return nil, err
	}
	return os.NewFile(uintptr(fd), designVersionsDirectory), nil
}

// openRegularStaging never waits for a FIFO reader and never writes or
// truncates a non-regular descriptor. dir is either the held version directory
// or AT_FDCWD with an absolute path inside the card store.
func openRegularStaging(dir int, name string) (*os.File, error) {
	fd, err := unix.Openat(dir, name,
		unix.O_WRONLY|unix.O_CREAT|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	info, statErr := f.Stat()
	if statErr != nil || !info.Mode().IsRegular() {
		return nil, errors.Join(errors.New("staging path is not a regular file"), statErr, f.Close())
	}
	if err := f.Truncate(0); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

// readDesignVersionFile validates only the requested immutable blob. Nonblocking
// open permits rejecting a planted FIFO/device without waiting for its writer.
func readDesignVersionFile(dir *os.File, file, version string) (string, error) {
	fd, err := unix.Openat(int(dir.Fd()), version, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", fmt.Errorf("read design version %s: %w", version, err)
	}
	f := os.NewFile(uintptr(fd), version)
	info, statErr := f.Stat()
	if statErr != nil || !info.Mode().IsRegular() {
		return "", errors.Join(errors.New("design version is not a regular file"), statErr, f.Close())
	}
	data, readErr := io.ReadAll(f)
	if err := errors.Join(readErr, f.Close()); err != nil {
		return "", fmt.Errorf("read design version %s: %w", version, err)
	}
	text := string(data)
	authored, err := designversion.AuthoredText(file, text)
	if err != nil {
		return "", err
	}
	if authored != text || designversion.Version(file, text) != version {
		return "", errors.New("design version text does not match its canonical digest")
	}
	return text, nil
}

// validDesignVersion keeps absent files distinct from their content-addressed text.
func validDesignVersion(version string) bool {
	return version == absentDesignVersion || cardFileDigestPattern.MatchString(version)
}

// validProvenancePath accepts only files the 4-layer design walk can include.
func validProvenancePath(file string) bool {
	if !designeval.IsAuthoredDesignPath(file) {
		return false
	}
	for _, dir := range strings.Split(path.Dir(file), "/") {
		if strings.HasPrefix(dir, ".") || dir == "vendor" || dir == "testdata" {
			return false
		}
	}
	return true
}

// authoredRevisionPath classifies a path from the private revision comparison.
// Each revision's provenance records the authored files in its extra package.
func authoredRevisionPath(file string, before, after *madeFromSnapshot) bool {
	if validProvenancePath(file) {
		return true
	}
	for _, revision := range []*madeFromSnapshot{before, after} {
		if revision != nil && len(revision.Entries[file]) != 0 {
			return true
		}
	}
	return false
}

// validScopedProvenancePath admits existing authored paths and source directly
// inside the selected entry package. It never admits an adjacent package.
func validScopedProvenancePath(file, entryDir string) bool {
	if validProvenancePath(file) {
		return true
	}
	if entryDir == repoclass.StandardDesignDir || !designeval.IsGoaEntrySourcePath(file, entryDir) {
		return false
	}
	for segment := range strings.SplitSeq(entryDir, "/") {
		if segment != "." && (strings.HasPrefix(segment, ".") || strings.HasPrefix(segment, "_") ||
			segment == "vendor" || segment == "testdata") {
			return false
		}
	}
	return entryDir != "gen" && !strings.HasPrefix(entryDir, "gen/")
}

// validEmbeddedDesignPath confines recorded assets to an authored Go package.
// A live file enters the record only when a Go embed directive selects it.
func validEmbeddedDesignPath(file string) bool {
	if !fs.ValidPath(file) || strings.ContainsRune(file, '\\') {
		return false
	}
	parts := strings.Split(file, "/")
	return len(parts) >= 2 && (parts[0] == "design" || parts[0] == "diagram") ||
		len(parts) >= 4 && parts[0] == "services" && parts[2] == "design"
}

// validScopedEmbeddedPath admits asset names within the captured entry.
// The draft's Go embed directives select the actual assets to read or write.
func validScopedEmbeddedPath(file, entryDir string) bool {
	if validEmbeddedDesignPath(file) {
		return true
	}
	if !fs.ValidPath(file) || file == "." || strings.ContainsAny(file, "\\\x00") ||
		entryDir == "" || entryDir == repoclass.StandardDesignDir {
		return false
	}
	return entryDir == "." || strings.HasPrefix(file, entryDir+"/")
}

// utcMadeFromStart normalizes persisted time without mutating a shared snapshot.
func utcMadeFromStart(start madeFromStart) madeFromStart {
	if start.Dropped != nil {
		dropped := *start.Dropped
		dropped.StartedAt = dropped.StartedAt.UTC()
		start.Dropped = &dropped
	}
	return start
}
