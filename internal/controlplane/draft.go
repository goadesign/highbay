// This file owns the guide's draft folder and the provenance read together
// with it. Evaluation happens after releasing the draft's lock.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/repoclass"
)

// committedDesignCanonicalError preserves a failed canonicalization's actual
// Git path separately from parser positions, which //line directives can alter.
type committedDesignCanonicalError struct {
	// file is the authoritative module-relative path selected by the walk.
	file string
	// cause retains the original parser/formatter error for existing callers.
	cause error
}

// storySourceSnapshot binds the authored input and embedded bytes to the
// project commit whose Goa entry the draft or assignment opened.
type storySourceSnapshot struct {
	// drawingReview requires strict import checks for this isolated repair draft.
	drawingReview bool
	files         map[string]string
	saved         madeFromRecord
	prepared      preparedDesignCommit
	entryDir      string
}

const (
	// draftFolderName is the guide's module, outside the project's Git files.
	draftFolderName = ".highbay-draft"
	// draftStagingName is owned only when its first-written marker identifies it.
	draftStagingName = ".highbay-draft-staging"
	// draftMarkerPrefix distinguishes Highbay's folders from unrelated user files.
	draftMarkerPrefix = "# highbay draft "
)

// errCommittedDesignNotRegular marks a committed design path that is a link
// or a submodule, which the user removes or replaces with a regular file.
var errCommittedDesignNotRegular = errors.New("is a link or submodule")

// Error preserves the original diagnostic text for existing draft consumers.
func (e *committedDesignCanonicalError) Error() string { return e.cause.Error() }

// Unwrap preserves typed parser causes without trusting their reported paths.
func (e *committedDesignCanonicalError) Unwrap() error { return e.cause }

// readDraftSnapshot reads the evaluator's canonical snapshot and its provenance
// through the same materialization and lock owner used by UpdateDraft.
func (c *ControlPlane) readDraftSnapshot(
	ctx context.Context, workspace draftWorkspace,
) (snapshot storySourceSnapshot, err error) {
	err = c.withDraftSnapshot(ctx, workspace, func(project, draft *os.Root, list madeFromRecord, entryDir string) error {
		if drafted := list.snapshot().projectCommit(); workspace.started != "" && drafted != workspace.started {
			return genhighbay.MakeConflict(fmt.Errorf(
				"the draft was made from commit %s, but design started on commit %s: call update_draft to bring "+
					"the draft to this commit, then call refresh_story again", drafted, workspace.started,
			))
		}
		if err := c.applyDraftRequest(ctx, project, draft, &list, entryDir, nil); err != nil {
			return err
		}
		if list.Request != nil {
			return genhighbay.MakeConflict(errors.New("call update_draft to resolve conflicts with the saved Design update before refreshing the draft"))
		}
		snapshot.saved, snapshot.entryDir = list, entryDir
		var readErr error
		dir := filepath.Join(workspace.directory, draftFolderName)
		snapshot.files, snapshot.prepared, readErr = c.cards.readStorySource(ctx, dir, draft, entryDir)
		return readErr
	})
	return snapshot, err
}

// readStorySource captures the authored files and pins embedded inputs and
// the test module from one opened directory before evaluation can start.
func (s *cardStore) readStorySource(
	ctx context.Context, path string, root *os.Root, entryDir string,
) (map[string]string, preparedDesignCommit, error) {
	files, err := designversion.ReadDraft(path, root, entryDir)
	if err != nil {
		return nil, preparedDesignCommit{}, genhighbay.MakeUnprocessable(err)
	}
	source := designeval.SourceFromRoot(root)
	paths, err := designeval.EmbeddedDesignPaths(ctx, files, source, entryDir)
	if err != nil {
		return nil, preparedDesignCommit{}, genhighbay.MakeUnprocessable(err)
	}
	suite, err := readDraftSuite(root)
	if err != nil {
		return nil, preparedDesignCommit{}, genhighbay.MakeUnprocessable(err)
	}
	var prepared preparedDesignCommit
	if len(paths) > 0 || len(suite) > 0 {
		treeFiles := maps.Clone(files)
		maps.Copy(treeFiles, suite)
		prepared, err = s.prepareDesignTree(ctx, treeFiles, entryDir, embeddedDesignInputs{names: paths, source: source})
		if err != nil {
			return nil, preparedDesignCommit{}, err
		}
	}
	return files, prepared, nil
}

// withDraftSnapshot owns materialization, workspace identity and the draft/list
// lock. Its consumer may read malformed Go text without weakening refresh's
// canonical validation. Git queries release draftMu and revalidate before effects.
func (c *ControlPlane) withDraftSnapshot(
	ctx context.Context, workspace draftWorkspace,
	use func(project, draft *os.Root, list madeFromRecord, entryDir string) error,
) (retErr error) {
	wsDir, wsDev, wsIno := workspace.directory, workspace.device, workspace.inode
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	if c.serverCtx.Err() != nil {
		return genhighbay.MakeUnavailable(errors.New("the control plane is shutting down"))
	}
	if c.activeWorkspaceDir != wsDir || c.boundWorkspaceDev != wsDev || c.boundWorkspaceIno != wsIno {
		return genhighbay.MakeUnprocessable(errors.New("bound workspace changed; call refresh_story again"))
	}
	c.draftMu.Lock()
	defer c.draftMu.Unlock()
	_, project, err := openModuleRootWithIdentity(wsDir, wsDev, wsIno)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, project.Close()) }()
	list, exists, err := c.cards.loadMadeFrom()
	if err != nil {
		return err
	}
	if !exists {
		list = madeFromRecord{Start: madeFromStart{Write: 1}, Entries: map[string][]madeFromVersion{}}
	}
	draft, err := openDraftFolder(project, draftFolderName)
	missing := errors.Is(err, fs.ErrNotExist)
	if err != nil && !missing {
		return genhighbay.MakeUnprocessable(err)
	}
	if draft != nil && !exists {
		// Publication always saves provenance before the folder rename. Without
		// that record, even a marker cannot establish ownership of this folder.
		refusal := genhighbay.MakeUnprocessable(errors.New("The draft folder already exists but this project's draft provenance is missing. Preserve it by moving .highbay-draft aside, or restore this project's draft records, then call refresh_story again."))
		return errors.Join(refusal, draft.Close())
	}
	remake := missing || !exists
	// Drop publishes only the new start. Its first materialization must read
	// P/S even when the previous draft has already been deleted.
	unmaterializedDrop := list.Start.Dropped != nil && list.Write == list.Start.Write && len(list.Entries) == 0
	fromProject := !exists || missing && unmaterializedDrop
	var draftInfo fs.FileInfo
	var marker []byte
	var markerMissing bool
	var repairMarker bool
	if draft != nil {
		var readErr error
		draftInfo, readErr = draft.Stat(".")
		if readErr != nil {
			return errors.Join(readErr, draft.Close())
		}
		marker, readErr = designeval.ReadRegularFile(draft, ".gitignore", maxLayoutFileBytes)
		markerMissing = errors.Is(readErr, fs.ErrNotExist)
		switch {
		case errors.Is(readErr, fs.ErrNotExist):
			if unmaterializedDrop {
				// Keep the old folder unmarked until it is removed. Stamping it
				// with this start would hide a stopped remake after the list save.
				remake, fromProject, readErr = true, true, nil
			} else {
				repairMarker, readErr = true, nil
			}
		case readErr == nil:
			start, parseErr := draftMarkerStart(string(marker))
			readErr = parseErr
			if parseErr == nil && start != list.Start.Write {
				if start > list.Start.Write {
					readErr = errors.New("draft marker is newer than its design provenance")
				} else {
					remake, fromProject = true, true
				}
			}
		}
		if err := errors.Join(readErr, draft.Close()); err != nil {
			return genhighbay.MakeUnprocessable(err)
		}
	}
	entryDir := repoclass.StandardDesignDir
	if remake || list.Start.ProjectCommit != "" {
		var restoredDesign map[string]string
		var restoredHistory *madeFromSnapshot
		var restoredCommit string
		if remake && !fromProject {
			restoredDesign, restoredHistory, restoredCommit, err = c.newestDraftDesign(ctx, list.Start, list.Entries)
			if err != nil {
				return err
			}
		}
		var revision draftProjectRevision
		var committed map[string]string
		{
			// Repository commands run outside draftMu. A concurrent refresh or
			// Drop wins rather than being overwritten by this prepared read.
			c.draftMu.Unlock()
			switch {
			case fromProject:
				revision, entryDir, committed, err = workspace.committedDesign(ctx)
			case remake:
				// Recreating the draft takes its restored files at the
				// selected project revision and records that revision.
				revision, err = workspace.projectRevision(ctx)
			default:
				// The existing draft's entry comes from its starting
				// commit. Reopening it does not take files from HEAD.
				repoRead, cancel := context.WithTimeout(ctx, layoutReadTimeout)
				revision.repo, revision.prefix, err = resolveStarterRepo(repoRead, wsDir)
				cancel()
			}
			if start := list.Start.ProjectCommit; !fromProject && err == nil && start != "" {
				entryDir, err = draftEntryAt(ctx, revision.repo, revision.prefix, start)
			}
			c.draftMu.Lock()
			if err != nil {
				return genhighbay.MakeUnprocessable(err)
			}
			// The open root still names the original inode even if its path
			// was replaced while Git resolved that path. Check the binding again
			// before pairing Git's commit with any files or publishing effects.
			_, verified, err := openModuleRootWithIdentity(wsDir, wsDev, wsIno)
			if err != nil {
				return err
			}
			if err := verified.Close(); err != nil {
				return err
			}
			current, currentExists, err := c.cards.loadMadeFrom()
			if err != nil {
				return err
			}
			sameDraft, err := draftStateMatches(project, draftInfo, marker, markerMissing)
			if err != nil {
				return genhighbay.MakeUnprocessable(err)
			}
			if currentExists != exists || exists && !reflect.DeepEqual(current, list) || !sameDraft {
				return genhighbay.MakeUnprocessable(errors.New(
					"draft or design provenance changed while reading the project's commit; call refresh_story again",
				))
			}
		}
		if !fromProject {
			recorded, err := recordedDraftEntry(list.Start)
			if err != nil {
				return genhighbay.MakeUnprocessable(err)
			}
			expected := entryDir
			if validProvenancePath(path.Join(entryDir, "entry.go")) {
				expected = repoclass.StandardDesignDir
			}
			if recorded != expected || restoredHistory != nil && !reflect.DeepEqual(restoredHistory.Start, list.Start) {
				return genhighbay.MakeConflict(errors.New("the draft provenance no longer matches the original project commit; restore its original draft records, then call refresh_story again"))
			}
		}
		if remake {
			var approved *gitread.ModuleSource
			if workspace.started != "" {
				approved = gitread.NewModuleSource(ctx, revision.repo, revision.prefix, revision.commit)
				defer func() { retErr = errors.Join(retErr, approved.Close()) }()
			}
			if err := c.makeDraft(ctx, wsDir, project, &list, restoredDesign, restoredHistory, restoredCommit, fromProject,
				revision.commit, committed, approved, entryDir, draftInfo, markerMissing); err != nil {
				return draftCreationError(err)
			}
		}
	}
	draft, err = openDraftFolder(project, draftFolderName)
	if err != nil {
		return genhighbay.MakeUnprocessable(err)
	}
	if repairMarker {
		if err := writeDraftMarker(draft, list.Start.Write); err != nil {
			return errors.Join(genhighbay.MakeUnprocessable(err), draft.Close())
		}
	}
	return errors.Join(use(project, draft, list, entryDir), draft.Close())
}

// draftCreationError is what the operation that made the draft returns for
// err. A named refusal is already the caller's answer. Go commands that may
// still run stay unnamed, so the endpoint policy gives the caller its
// operator fault rather than their kept folder. Anything else means the
// project's files cannot become a draft.
func draftCreationError(err error) error {
	if expectedRequestRefusal(err) || goCommandsMayRun(err) {
		return err
	}
	return genhighbay.MakeUnprocessable(err)
}

// makeDraft prepares a complete module with its ignore written first, saves
// all new blobs and one list write, then publishes the folder. draftMu is held.
func (c *ControlPlane) makeDraft(
	ctx context.Context, wsDir string, project *os.Root, list *madeFromRecord,
	design map[string]string, restored *madeFromSnapshot, restoredCommit string, fromProject bool,
	commit string, committed map[string]string, approved *gitread.ModuleSource, entryDir string,
	draftInfo fs.FileInfo, markerMissing bool,
) (retErr error) {
	var err error
	if restored != nil {
		cloned := cloneMadeFromSnapshot(restored)
		list.ProjectCommit = cloned.ProjectCommit
		list.Entries = cloned.Entries
		list.Embedded = cloned.Embedded
	}
	var files map[string]string
	usingProject := design == nil
	switch {
	case approved != nil:
		files, err = readStartedDraftManifests(approved)
		if err != nil {
			return err
		}
		if usingProject {
			design = committed
		}
	case usingProject:
		files, err = designversion.ReadDraft(wsDir, project, entryDir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("read project module; run init_project or create go.mod before calling refresh_story: %w", err)
			}
			return err
		}
		design = draftDesignFiles(files, entryDir)
	default:
		files = map[string]string{}
		for _, file := range []string{"go.mod", "go.sum"} {
			data, readErr := designeval.ReadRegularFile(project, file, maxLayoutFileBytes)
			if file == "go.sum" && errors.Is(readErr, fs.ErrNotExist) {
				continue
			}
			if readErr != nil {
				return fmt.Errorf("read project %s: %w", file, readErr)
			}
			files[file] = string(data)
		}
	}
	if fromProject {
		list.Start.ProjectCommit = commit
		list.ProjectCommit = ""
		list.Start.FolderVersions = map[string]string{}
		for file := range design {
			list.Start.FolderVersions[file] = designFileVersion(design, file)
		}
		// A project file can be absent from the working copy. Record that
		// absence for the selected package so reopen still checks the same
		// package even if its working files were all deleted before capture.
		for file := range committed {
			if designeval.IsGoaEntrySourcePath(file, entryDir) && !validProvenancePath(file) {
				list.Start.FolderVersions[file] = designFileVersion(design, file)
			}
		}
	}
	suite, err := c.prepareDraftSuite(ctx, project, files, restoredCommit, entryDir, approved != nil)
	if err != nil {
		return err
	}
	if err := removeOwnedDraft(project, draftStagingName); err != nil {
		return err
	}
	if err := project.Mkdir(draftStagingName, 0o700); err != nil {
		return fmt.Errorf("make draft staging: %w", err)
	}
	stage, err := openDraftFolder(project, draftStagingName)
	if err != nil {
		return err
	}
	if err := writeDraftMarker(stage, list.Start.Write); err != nil {
		return errors.Join(err, stage.Close())
	}
	staged := maps.Clone(design)
	maps.Copy(staged, suite)
	staged["go.mod"] = files["go.mod"]
	if sum, ok := files["go.sum"]; ok {
		staged["go.sum"] = sum
	}
	for _, file := range slices.Sorted(maps.Keys(staged)) {
		if err := stage.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return errors.Join(err, stage.Close())
		}
		f, err := stage.OpenFile(filepath.FromSlash(file), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return errors.Join(err, stage.Close())
		}
		_, writeErr := f.WriteString(staged[file])
		if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
			return errors.Join(err, stage.Close())
		}
	}
	assetSource := designeval.SourceFromRoot(project)
	switch {
	case restoredCommit != "":
		source := gitread.NewModuleSource(ctx, filepath.Join(c.cards.dir, designRepoName), "", restoredCommit)
		defer func() { retErr = errors.Join(retErr, source.Close()) }()
		assetSource = source
	case approved != nil:
		assetSource = approved
	}
	if err := writeDesignAssets(ctx, stage, design, assetSource, entryDir); err != nil {
		return errors.Join(err, stage.Close())
	}
	if usingProject {
		list.Embedded, err = embeddedDesignHashes(ctx, design, designeval.SourceFromRoot(stage), entryDir)
		if err != nil {
			return errors.Join(err, stage.Close())
		}
	}
	if err := stage.Close(); err != nil {
		return err
	}
	list.Write++
	if list.Write < list.Start.Write {
		list.Write = list.Start.Write
	}
	if list.Entries == nil {
		list.Entries = map[string][]madeFromVersion{}
	}
	// Include absence across both initial snapshots and existing history. All
	// versions of the initial folder and S enter in this one write.
	paths := map[string]bool{}
	for _, source := range []map[string]string{design, committed} {
		for file := range source {
			paths[file] = true
		}
	}
	for file := range list.Entries {
		paths[file] = true
	}
	for _, file := range slices.Sorted(maps.Keys(paths)) {
		if fromProject && list.Start.ProjectCommit != "" {
			if _, err := c.enterDraftVersion(list, file, committed); err != nil {
				return err
			}
		}
		if usingProject {
			if _, err := c.enterDraftVersion(list, file, design); err != nil {
				return err
			}
		}
	}
	list.Taken = map[string]madeFromTake{}
	for file := range paths {
		version := absentDesignVersion
		if text, ok := design[file]; ok {
			version = designversion.Version(file, text)
		}
		for _, entered := range list.Entries[file] {
			if entered.Version == version {
				list.Taken[file] = madeFromTake{Version: entered.Version, Entered: entered.Entered, ProjectCommit: commit}
				break
			}
		}
	}
	list.Pending = nil
	if markerMissing && draftInfo != nil {
		// Only the unmaterialized Drop case retains a missing marker here.
		// Remove its exact old folder before publishing the list: a stop then
		// leaves a missing draft, never dropped text stamped as a new draft.
		if err := removeUnmarkedDroppedDraft(project, draftInfo); err != nil {
			return err
		}
	}
	if err := c.cards.saveMadeFrom(*list); err != nil {
		return err
	}
	if err := removeOwnedDraft(project, draftFolderName); err != nil {
		return err
	}
	if err := project.Rename(draftStagingName, draftFolderName); err != nil {
		return fmt.Errorf("publish draft: %w", err)
	}
	return nil
}

// enterDraftVersion saves a canonical text before entering its version once,
// moving an existing version to this write's end when a remake re-enters it.
func (c *ControlPlane) enterDraftVersion(
	list *madeFromRecord, file string, design map[string]string,
) (string, error) {
	version := absentDesignVersion
	if text, ok := design[file]; ok {
		var err error
		version, err = c.cards.saveDesignVersionForPath(file, text)
		if err != nil {
			return "", err
		}
	}
	versions := slices.DeleteFunc(list.Entries[file], func(v madeFromVersion) bool { return v.Version == version })
	list.Entries[file] = append(versions, madeFromVersion{Version: version, Entered: list.Write})
	return version, nil
}

// newestDraftDesign considers waiting proposals before their confirmed card,
// and ignores declined revisions because the card owner no longer stores them.
func (c *ControlPlane) newestDraftDesign(
	ctx context.Context, start madeFromStart, entries map[string][]madeFromVersion,
) (map[string]string, *madeFromSnapshot, string, error) {
	c.mu.RLock()
	records, unreadable, err := c.cards.scan()
	if err == nil && len(unreadable) != 0 {
		err = c.refuseUnreadableDesign(ctx, unreadable)
	}
	c.mu.RUnlock()
	if err != nil {
		return nil, nil, "", err
	}
	slices.SortStableFunc(records, func(a, b storedChangeCard) int { return b.savedAt.Compare(a.savedAt) })
	for _, record := range records {
		revisions := []storedRevision{record.latest()}
		if record.proposed != nil {
			revisions = append(revisions, record.revisionInForce())
		}
		for _, revision := range revisions {
			design, matching, err := c.designInDraftHistory(ctx, revision, start, entries)
			if err != nil {
				return nil, nil, "", err
			}
			if matching {
				return design, revision.madeFrom, revision.designCommit, nil
			}
		}
	}
	return nil, nil, "", nil
}

// designInDraftHistory reads a saved design only within the same draft
// generation and checks all its authored versions against that draft's list.
func (c *ControlPlane) designInDraftHistory(
	ctx context.Context, revision storedRevision, start madeFromStart, entries map[string][]madeFromVersion,
) (map[string]string, bool, error) {
	if revision.madeFrom == nil || revision.madeFrom.Start.Write != start.Write || revision.designCommit == "" {
		return nil, false, nil
	}
	design, err := c.cards.readAuthoredDesign(ctx, revision.designCommit)
	if err != nil {
		return nil, false, err
	}
	for file, text := range design {
		canonical, err := designversion.Canonical(file, text)
		if err != nil {
			return nil, false, err
		}
		design[file] = canonical
		if _, found := enteredVersion(entries[file], designFileVersion(design, file)); !found {
			return nil, false, nil
		}
	}
	for file := range revision.madeFrom.Entries {
		if _, found := enteredVersion(entries[file], designFileVersion(design, file)); !found {
			return nil, false, nil
		}
	}
	return design, true, nil
}

// draftDesignFiles selects only the canonical authored design entries from ReadDraft.
func draftDesignFiles(files map[string]string, entryDir string) map[string]string {
	design := make(map[string]string)
	for file, text := range files {
		if validProvenancePath(file) || designeval.IsGoaEntrySourcePath(file, entryDir) {
			design[file] = text
		}
	}
	return design
}

// openDraftFolder refuses links and verifies that the opened folder is the
// directory checked through the identity-verified project root.
func openDraftFolder(project *os.Root, name string) (*os.Root, error) {
	info, err := project.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("draft folder %s is not a directory (symbolic links are refused)", name)
	}
	root, err := project.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.Join(fmt.Errorf("draft folder %s changed while opening it", name), err, root.Close())
	}
	return root, nil
}

// draftStateMatches checks the folder identity and marker captured before an
// unlocked committed-design read. Missing and replaced folders are distinct.
func draftStateMatches(
	project *os.Root, before fs.FileInfo, marker []byte, missing bool,
) (bool, error) {
	root, err := openDraftFolder(project, draftFolderName)
	if errors.Is(err, fs.ErrNotExist) {
		return before == nil, nil
	}
	if err != nil {
		return false, err
	}
	info, statErr := root.Stat(".")
	after, readErr := designeval.ReadRegularFile(root, ".gitignore", maxLayoutFileBytes)
	if err := errors.Join(statErr, root.Close()); err != nil {
		return false, err
	}
	if before == nil || !os.SameFile(before, info) {
		return false, nil
	}
	if errors.Is(readErr, fs.ErrNotExist) {
		return missing, nil
	}
	if readErr != nil {
		return false, readErr
	}
	return !missing && string(marker) == string(after), nil
}

// writeDraftMarker creates only a missing ignore, before any other staged file.
func writeDraftMarker(root *os.Root, start uint64) error {
	f, err := root.OpenFile(".gitignore", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := fmt.Fprintf(f, "%s%d\n*\n", draftMarkerPrefix, start)
	return errors.Join(writeErr, f.Sync(), f.Close())
}

// draftMarkerStart accepts only the owned marker format and its positive start.
func draftMarkerStart(marker string) (uint64, error) {
	line, _, _ := strings.Cut(marker, "\n")
	value, found := strings.CutPrefix(line, draftMarkerPrefix)
	start, err := strconv.ParseUint(value, 10, 64)
	if !found || err != nil || start == 0 {
		return 0, errors.New("draft .gitignore has no Highbay draft marker; the folder was left unchanged")
	}
	return start, nil
}

// removeUnmarkedDroppedDraft removes only the real, still-unmarked old folder
// inspected for an unmaterialized Drop. Drop already discarded its draft edits.
func removeUnmarkedDroppedDraft(project *os.Root, before fs.FileInfo) error {
	root, err := openDraftFolder(project, draftFolderName)
	if err != nil {
		return err
	}
	info, statErr := root.Stat(".")
	_, markerErr := designeval.ReadRegularFile(root, ".gitignore", maxLayoutFileBytes)
	if err := errors.Join(statErr, root.Close()); err != nil {
		return err
	}
	if !os.SameFile(before, info) || !errors.Is(markerErr, fs.ErrNotExist) {
		return genhighbay.MakeUnprocessable(errors.New("draft changed before its remake; call refresh_story again"))
	}
	return project.RemoveAll(draftFolderName)
}

// removeOwnedDraft removes only a real folder with Highbay's first-written
// marker. An unrelated directory, link or special file is never replaced.
func removeOwnedDraft(project *os.Root, name string) error {
	root, err := openDraftFolder(project, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	marker, readErr := designeval.ReadRegularFile(root, ".gitignore", maxLayoutFileBytes)
	if name == draftStagingName && errors.Is(readErr, fs.ErrNotExist) {
		if err := root.Close(); err != nil {
			return err
		}
		// Mkdir can succeed just before the first marker write is interrupted.
		// Remove is nonrecursive: any unmarked data, even added concurrently,
		// prevents recovery from deleting the folder.
		if err := project.Remove(name); err != nil {
			return fmt.Errorf("refuse replacing unowned folder %s: %w", name, err)
		}
		return nil
	}
	if readErr == nil {
		_, readErr = draftMarkerStart(string(marker))
	}
	if err := errors.Join(readErr, root.Close()); err != nil {
		return fmt.Errorf("refuse replacing unowned folder %s: %w", name, err)
	}
	return project.RemoveAll(name)
}

// draftEntryAt reopens the same selection from the draft's starting commit.
func draftEntryAt(ctx context.Context, repo, prefix, commit string) (_ string, retErr error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	entries, err := listCommittedDesignEntries(ctx, repo, prefix, commit)
	if err != nil {
		return "", err
	}
	blobs := gitread.NewBlobReader(ctx, repo)
	defer func() { retErr = errors.Join(retErr, blobs.Close()) }()
	return committedGoaEntry(entries, blobs, nil)
}

// currentProjectCommit reads HEAD without interpreting any project file. An
// uninitialized or unborn repository has no commit; other failures remain errors.
func currentProjectCommit(ctx context.Context, dir string) (string, string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, prefix, err := resolveStarterRepo(ctx, dir)
	if errors.Is(err, errNoRepository) {
		return "", "", "", nil
	}
	if err != nil {
		return "", "", "", err
	}
	head, err := runGitRead(ctx, repo, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		// An unborn repository has no S. Other query failures must not hide a
		// broken repository or a canceled request.
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return "", "", "", nil
		}
		return "", "", "", err
	}
	commit := strings.TrimSpace(string(head))
	return repo, prefix, commit, nil
}

// committedDesignAt applies the canonical design walk to any immutable commit.
func committedDesignAt(ctx context.Context, dir, repo, prefix, commit string) (map[string]string, string, error) {
	files, entryDir, err := committedDesignInputs(ctx, repo, prefix, commit)
	if err != nil {
		return nil, "", err
	}
	if err := canonicalizeCommittedDesign(dir, files); err != nil {
		return nil, "", err
	}
	return files, entryDir, nil
}

// canonicalizeCommittedDesign checks the bytes before they enter a draft.
func canonicalizeCommittedDesign(dir string, files map[string]string) error {
	for file, text := range files {
		canonical, err := designversion.Canonical(filepath.Join(dir, file), text)
		if err != nil {
			return &committedDesignCanonicalError{file: file, cause: err}
		}
		files[file] = canonical
	}
	return nil
}

// committedDesignFiles reads the authored inputs from an immutable commit.
// Source views and recorded drafts use the same entry selection as generation.
func committedDesignFiles(ctx context.Context, repo, prefix, commit string) (map[string]string, error) {
	files, _, err := committedDesignInputs(ctx, repo, prefix, commit)
	return files, err
}

// committedDesignInputs finds the entry and reads its source from the same
// commit. The caller carries the entry through processing that uses these
// inputs. Repositories with no Goa design retain the conventional source walk.
func committedDesignInputs(
	ctx context.Context, repo, prefix, commit string,
) (design map[string]string, entryDir string, retErr error) {
	entries, err := listCommittedDesignEntries(ctx, repo, prefix, commit)
	if err != nil {
		return nil, "", fmt.Errorf("list committed design files at commit %s: %w", commit, err)
	}
	selected, err := conventionalCommittedDesignPaths(entries)
	if err != nil {
		return nil, "", err
	}
	blobs := gitread.NewBlobReader(ctx, repo)
	defer func() {
		retErr = errors.Join(retErr, blobs.Close())
		if retErr != nil {
			design, entryDir = nil, ""
			if err := ctx.Err(); err != nil {
				retErr = fmt.Errorf("read %d committed design files at commit %s: %w", len(selected), commit, err)
			}
		}
	}()
	design = make(map[string]string, len(selected))
	for _, name := range selected {
		raw, err := readGitBlobByID(blobs, entries[name].oid)
		if err != nil {
			return nil, "", fmt.Errorf("read committed design file %q at commit %s: %w", name, commit, err)
		}
		design[name] = string(raw)
	}
	entryDir, err = committedGoaEntry(entries, blobs, design)
	if err != nil {
		return nil, "", fmt.Errorf("select the Goa entry at commit %s: %w", commit, err)
	}
	if entryDir != repoclass.StandardDesignDir {
		for _, name := range slices.Sorted(maps.Keys(entries)) {
			if !designeval.IsGoaEntrySourcePath(name, entryDir) {
				continue
			}
			entry := entries[name]
			if !entry.regular() {
				return nil, "", fmt.Errorf("committed design %s %w", name, errCommittedDesignNotRegular)
			}
			if _, read := design[name]; read {
				continue
			}
			raw, err := readGitBlobByID(blobs, entry.oid)
			if err != nil {
				return nil, "", fmt.Errorf("read committed design %s: %w", name, err)
			}
			design[name] = string(raw)
		}
	}
	return design, entryDir, nil
}

// listCommittedDesignEntries keeps the metadata needed to identify the entry
// and existing authored trees. Application files outside those trees supply
// only Go package names and module boundaries.
func listCommittedDesignEntries(
	ctx context.Context, repo, prefix, commit string,
) (map[string]committedTreeEntry, error) {
	directory := strings.TrimSuffix(prefix, "/")
	if directory == "." {
		directory = ""
	}
	entries := make(map[string]committedTreeEntry)
	err := gitread.WalkTree(ctx, repo, commit, directory, func(entry gitread.TreeEntry) {
		name := entry.Path
		if conventionalCommittedDesignPath(name) || strings.HasSuffix(name, ".go") || path.Base(name) == "go.mod" {
			entries[name] = committedTreeEntry{mode: entry.Mode, oid: entry.ObjectID}
		}
	})
	return entries, err
}

// committedGoaEntry selects the Goa package with one Git tree and blob reader.
// Authored text already read by the caller can supply the same file here.
func committedGoaEntry(
	entries map[string]committedTreeEntry, blobs *gitread.BlobReader, design map[string]string,
) (string, error) {
	var names []string
	for name, file := range entries {
		if file.regular() && strings.HasSuffix(name, ".go") && !insideCommittedSubmodule(name, entries) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	entryDir, err := repoclass.GoaDesignEntryFromPaths(names, func(name string) (string, error) {
		if text, read := design[name]; read {
			return text, nil
		}
		raw, err := readGitBlobByID(blobs, entries[name].oid)
		return string(raw), err
	})
	if errors.Is(err, repoclass.ErrNoGoaDesignEntry) {
		return repoclass.StandardDesignDir, nil
	}
	return entryDir, err
}

// conventionalCommittedDesignPaths admits regular files from the four authored
// trees and preserves the link refusals at their boundaries.
func conventionalCommittedDesignPaths(entries map[string]committedTreeEntry) ([]string, error) {
	var selected []string
	for _, file := range slices.Sorted(maps.Keys(entries)) {
		if !conventionalCommittedDesignPath(file) || insideCommittedSubmodule(file, entries) {
			continue
		}
		parts := strings.Split(file, "/")
		skip := false
		for i := 1; i < len(parts)-1; i++ {
			if strings.HasPrefix(parts[i], ".") ||
				parts[i] == "vendor" || parts[i] == "testdata" {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		entry := entries[file]
		if entry.mode == "120000" || entry.mode == "160000" {
			return nil, fmt.Errorf("committed design %s %w", file, errCommittedDesignNotRegular)
		}
		if validProvenancePath(file) {
			if !entry.regular() {
				return nil, fmt.Errorf("committed design %s is not a regular file", file)
			}
			selected = append(selected, file)
		}
	}

	return selected, nil
}

// conventionalCommittedDesignPath includes the directory entries where the
// authored walk must detect links and submodules as well as its source files.
func conventionalCommittedDesignPath(name string) bool {
	parts := strings.Split(name, "/")
	switch parts[0] {
	case "design", "diagram":
		return true
	case "docs":
		return len(parts) >= 2 && parts[1] == "design"
	case "services":
		return len(parts) >= 4 && parts[2] == "design"
	default:
		return false
	}
}

// insideCommittedSubmodule excludes another Go module below the bound module.
func insideCommittedSubmodule(name string, entries map[string]committedTreeEntry) bool {
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		if _, found := entries[path.Join(dir, "go.mod")]; found {
			return true
		}
	}
	return false
}
