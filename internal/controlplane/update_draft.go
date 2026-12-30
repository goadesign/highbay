// This file brings outside design edits into the guide's owned draft.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"go/scanner"
	"go/version"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/repoclass"
	"go.opentelemetry.io/otel/codes"
	"golang.org/x/mod/modfile"
	"golang.org/x/sys/unix"
)

// draftFileUpdate is a prepared write or completion of an interrupted write.
// The actual list and file owner applies it only after revalidation.
type draftFileUpdate struct {
	pending pendingDraftWrite
	outside string
	text    string
	write   bool
	kind    string
}

const (
	// correctInDraft is DraftCorrection.Folder for a file of the guide's
	// draft, which the guide corrects itself.
	correctInDraft = "draft_folder"
	// correctInProject is DraftCorrection.Folder for a file of the user's
	// project folder, which only the user corrects.
	correctInProject = "project_folder"
)

// UpdateDraft brings outside changes into the draft, preserving conflicts for
// the guide. During first use, the person's Start supplies the project commit.
// Evaluation remains a separate refresh action.
func (c *ControlPlane) UpdateDraft(ctx context.Context) (*genhighbay.DraftUpdateResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	workspace, err := c.currentDraftWorkspace(ctx)
	if err != nil {
		return nil, err
	}
	wsDir, dev, ino := workspace.directory, workspace.device, workspace.inode
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.update_draft")
	defer span.End()
	result := &genhighbay.DraftUpdateResult{DraftFolder: filepath.Join(wsDir, draftFolderName), Taken: []string{}, Merged: []string{}, ToCorrect: []*genhighbay.DraftCorrection{}}
	err = c.withDraftSnapshot(ctx, workspace, func(project, draft *os.Root, list madeFromRecord, entryDir string) (retErr error) {
		if err := c.applyDraftRequest(ctx, project, draft, &list, entryDir, result); err != nil {
			return err
		}
		if len(result.ToCorrect) > 0 {
			return nil
		}
		draftFiles, err := readUpdateFolder(correctInDraft, result.DraftFolder, draft, entryDir)
		if err != nil {
			return err
		}
		var projectFiles map[string]string
		if workspace.started == "" {
			projectFiles, err = readUpdateFolder(correctInProject, wsDir, project, entryDir)
			if err != nil {
				return err
			}
		}
		info, err := draft.Stat(".")
		if err != nil {
			return err
		}
		marker, err := designeval.ReadRegularFile(draft, ".gitignore", maxLayoutFileBytes)
		if err != nil {
			return err
		}
		// Git and merge-file never run under either state lock. Captured Go
		// text is rechecked together with the list before the first effect.
		c.draftMu.Unlock()
		revision, readErr := workspace.projectRevision(ctx)
		head := revision.commit
		var approved *gitread.ModuleSource
		if readErr == nil && workspace.started != "" {
			approved = gitread.NewModuleSource(ctx, revision.repo, revision.prefix, head)
			defer func() { retErr = errors.Join(retErr, approved.Close()) }()
		}
		var updates []draftFileUpdate
		if readErr == nil {
			updates, projectFiles, readErr = c.planDraftUpdates(ctx, wsDir, head, list,
				draftFiles, projectFiles, entryDir, approved, result)
		}
		if readErr == nil && workspace.started == "" {
			_, _, after, err := currentProjectCommit(ctx, wsDir)
			readErr = err
			if err == nil && after != head {
				readErr = genhighbay.MakeConflict(errors.New("The project's commit changed while preparing the draft update; call update_draft again."))
			}
		}
		c.draftMu.Lock()
		if readErr != nil {
			return readErr
		}
		_, verified, err := openModuleRootWithIdentity(wsDir, dev, ino)
		if err != nil {
			return err
		}
		if err := verified.Close(); err != nil {
			return err
		}
		current, found, err := c.cards.loadMadeFrom()
		if err != nil {
			return err
		}
		same, err := draftStateMatches(project, info, marker, false)
		if err != nil {
			// The draft folder or its marker stopped being readable while Git
			// ran: the next call refuses the same state before reading it.
			return genhighbay.MakeUnprocessable(fmt.Errorf(
				"draft %s could no longer be read while preparing the update: %w; restore it or move it aside, then call update_draft again",
				result.DraftFolder, err,
			))
		}
		nowDraft, err := readUpdateFolder(correctInDraft, result.DraftFolder, draft, entryDir)
		if err != nil {
			return err
		}
		nowProject := projectFiles
		var projectChanged bool
		if approved == nil {
			nowProject, err = readUpdateFolder(correctInProject, wsDir, project, entryDir)
			if err != nil {
				return err
			}
			projectChanged = !maps.Equal(nowProject, projectFiles)
		}
		if !found || !same || !reflect.DeepEqual(current, list) || !maps.Equal(nowDraft, draftFiles) || projectChanged {
			return genhighbay.MakeConflict(errors.New("The draft, project files or design provenance changed while preparing the update; call update_draft again."))
		}
		for _, update := range updates {
			if err := c.applyDraftUpdate(draft, &list, update); err != nil {
				return err
			}
			if update.write {
				setUpdateText(nowDraft, update.pending.File, update.text, update.pending.Result)
			}
		}
		embeddedChanged, err := updateDraftEmbedded(ctx, project, draft, approved, nowProject, nowDraft, &list, entryDir, result)
		if err != nil {
			return err
		}
		reconciled := head
		if reconciled == list.Start.ProjectCommit {
			reconciled = ""
		}
		commitChanged := len(result.ToCorrect) == 0 && list.ProjectCommit != reconciled
		if commitChanged {
			list.ProjectCommit = reconciled
		}
		if embeddedChanged || commitChanged {
			list.Write++
			if err := c.cards.saveMadeFrom(list); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if !expectedRequestRefusal(err) {
			span.RecordError(err)
			span.SetStatus(codes.Error, "update draft")
		}
		return nil, err
	}
	owner := principal.ID
	c.draftOwner.Store(&owner)
	slices.Sort(result.Taken)
	slices.Sort(result.Merged)
	slices.SortStableFunc(result.ToCorrect, func(a, b *genhighbay.DraftCorrection) int { return strings.Compare(a.Path, b.Path) })
	return result, nil
}

// planDraftUpdates performs immutable reads and single merges outside the lock.
func (c *ControlPlane) planDraftUpdates(
	ctx context.Context, dir, head string, original madeFromRecord, draft, project map[string]string,
	entryDir string, approved *gitread.ModuleSource, result *genhighbay.DraftUpdateResult,
) ([]draftFileUpdate, map[string]string, error) {
	list := cloneDraftRecord(original)
	design := maps.Clone(draft)
	var updates []draftFileUpdate
	skip := map[string]bool{}
	if pending := list.Pending; pending != nil {
		file := pending.File
		version := updateFileVersion(design, file)
		update := draftFileUpdate{pending: *pending}
		if version == pending.Before && version != pending.Result {
			outside, _, err := c.cards.loadDesignVersionForPath(file, pending.OutsideVersion)
			if err != nil {
				return nil, nil, err
			}
			oldHistory, err := readDesignHistory(ctx, dir, pending.ProjectCommit,
				madeFromSnapshot{Start: list.Start, Entries: list.Entries}, list.Taken)
			if err != nil {
				return nil, nil, err
			}
			prepared, problem, err := c.mergeDraftFile(ctx, file, design, outside, pending.OutsideVersion, pending.ProjectCommit, list, oldHistory)
			if err != nil {
				return nil, nil, err
			}
			if prepared == nil || prepared.pending.Result != pending.Result {
				return nil, nil, errors.New("interrupted draft write no longer reproduces its saved result")
			}
			update = *prepared
			if problem != "" {
				addDraftCorrection(result, correctInDraft, file, problem)
			}
		} else if version != pending.Result {
			addDraftCorrection(result, correctInDraft, file, "Highbay stopped while bringing the project folder's change into your draft, and the draft changed since: make sure it holds that change once.")
			skip[file] = true
		}
		updates = append(updates, update)
		if update.write {
			setUpdateText(design, file, update.text, update.pending.Result)
			list.Write++
		}
		completeDraftTake(&list, update.pending)
	}
	history, err := readDesignHistory(ctx, dir, head, madeFromSnapshot{Start: list.Start, Entries: list.Entries}, list.Taken)
	if err != nil {
		return nil, nil, committedDesignRefusal(head, err)
	}
	if head != "" && head != list.snapshot().projectCommit() && history.entryDir != entryDir {
		return nil, nil, genhighbay.MakeConflict(fmt.Errorf(
			"the committed Goa design entry changed from %q to %q. Return to the commit this draft was created from to continue editing it",
			entryDir, history.entryDir,
		))
	}
	projectModule := project["go.mod"]
	if approved != nil {
		project = history.design
		projectModule, err = readGitManifest(approved, "go.mod")
		if err != nil {
			return nil, nil, genhighbay.MakeUnprocessable(err)
		}
	}
	for _, file := range designPaths(list.Entries, draftDesignFiles(design, entryDir), draftDesignFiles(project, entryDir)) {
		if skip[file] {
			continue
		}
		if text, found := design[file]; found {
			canonical, err := designversion.Canonical(file, text)
			if err != nil {
				addDraftCorrection(result, correctInDraft, file, err.Error())
				continue
			}
			design[file] = canonical
		}
		outside := project[file]
		outsideVersion := absentDesignVersion
		if text, found := project[file]; found {
			canonical, err := designversion.Canonical(file, text)
			if err != nil {
				// The draft holds nothing to correct here: the user's own
				// file must parse before its change can be compared.
				addDraftCorrection(result, correctInProject, file, err.Error())
				continue
			}
			outside, outsideVersion = canonical, designversion.Version(file, canonical)
		}
		if outsideVersion == history.base(file, list) || history.current(file, outsideVersion, list.Entries[file]) {
			continue
		}
		update, problem, err := c.mergeDraftFile(ctx, file, design, outside, outsideVersion, head, list, history)
		if err != nil {
			return nil, nil, err
		}
		if problem != "" {
			addDraftCorrection(result, correctInDraft, file, problem)
		}
		if update == nil {
			continue
		}
		updates = append(updates, *update)
		setUpdateText(design, file, update.text, update.pending.Result)
		// Reserve the pending write and its completion in the same order as
		// the persistence owner. Only completed takes enter provenance.
		list.Write++
		completeDraftTake(&list, update.pending)
		switch update.kind {
		case "taken":
			result.Taken = append(result.Taken, file)
		case "merged":
			result.Merged = append(result.Merged, file)
		}
	}
	// Check committed module directives before recording the newer basis. In an
	// established project the live go.mod may differ from the pinned commit.
	var previousMod, currentMod string
	if basis := list.snapshot().projectCommit(); head != "" && head != basis {
		before, err := readCommittedGoMod(ctx, history.repo, history.prefix, basis)
		if err != nil {
			return nil, nil, genhighbay.MakeUnprocessable(err)
		}
		previousMod = before.text
		currentMod = projectModule
		if approved == nil {
			after, err := readCommittedGoMod(ctx, history.repo, history.prefix, head)
			if err != nil {
				return nil, nil, genhighbay.MakeUnprocessable(err)
			}
			currentMod = after.text
		}
	}
	if err := compareDraftModules(projectModule, draft["go.mod"], previousMod, currentMod, result); err != nil {
		return nil, nil, genhighbay.MakeUnprocessable(err)
	}
	return updates, project, nil
}

// mergeDraftFile chooses one base and never merges a possibly incorporated edit twice.
func (c *ControlPlane) mergeDraftFile(
	ctx context.Context, file string, draft map[string]string, outside, outsideVersion, commit string,
	list madeFromRecord, history designHistory,
) (*draftFileUpdate, string, error) {
	baseVersion := history.base(file, list)
	base, _, err := c.cards.loadDesignVersionForPath(file, baseVersion)
	if err != nil {
		return nil, "", err
	}
	before := updateFileVersion(draft, file)
	text, kind, problem := outside, "taken", ""
	if history.gained[file] && baseVersion == list.Taken[file].Version {
		kind, problem = "correct", "The project's history gained design changes from another line after this file was taken. Highbay took the live project file without merging; check that it holds your intended draft edits once."
	} else if before == outsideVersion {
		kind = "merged"
	} else if before != baseVersion {
		if before == absentDesignVersion || outsideVersion == absentDesignVersion {
			return nil, "One side removed this file while the other changed it; correct the draft to keep the intended design.", nil
		}
		var conflict bool
		mergeDraft, mergeOutside := draft[file], outside
		if strings.HasSuffix(file, ".md") {
			authoredDraft, authErr := designversion.AuthoredText(file, draft[file])
			if authErr != nil {
				return nil, authErr.Error(), nil
			}
			authoredOutside, authErr := designversion.AuthoredText(file, outside)
			if authErr != nil {
				return nil, "", authErr
			}
			mergeDraft, mergeOutside = authoredDraft, authoredOutside
		}
		text, conflict, err = designversion.MergeFile(ctx, mergeDraft, base, mergeOutside)
		if err != nil {
			return nil, "", err
		}
		kind = "merged"
		if conflict {
			kind, problem = "correct", "The draft and project folder changed the same lines; resolve the conflict markers in this draft file."
		} else {
			if strings.HasSuffix(file, ".md") {
				carried, carryErr := designversion.CarryGeneratedMarkdown(text, draft[file])
				if carryErr != nil {
					kind, problem = "correct", carryErr.Error()
				} else {
					carried, carryErr = designversion.CarryGeneratedMarkdown(carried, outside)
					if carryErr != nil {
						kind, problem = "correct", carryErr.Error()
					} else {
						text = carried
					}
				}
			}
			if problem == "" {
				canonical, parseErr := designversion.Canonical(file, text)
				if parseErr != nil {
					kind, problem = "correct", parseErr.Error()
				} else {
					text = canonical
				}
			}
		}
	}
	version := absentDesignVersion
	if text != "" {
		version = designversion.Version(file, text)
	}
	return &draftFileUpdate{pending: pendingDraftWrite{File: file, OutsideVersion: outsideVersion, Before: before, Result: version, ProjectCommit: commit}, outside: outside, text: text, write: true, kind: kind}, problem, nil
}

// applyDraftUpdate saves the write-ahead entry, replaces the file once, and
// completes the take. A stop at any boundary leaves enough state for recovery.
func (c *ControlPlane) applyDraftUpdate(draft *os.Root, list *madeFromRecord, update draftFileUpdate) error {
	if update.write {
		if update.pending.OutsideVersion != absentDesignVersion {
			version, err := c.cards.saveDesignVersionForPath(update.pending.File, update.outside)
			if err != nil {
				return err
			}
			if version != update.pending.OutsideVersion {
				return errors.New("prepared outside version changed")
			}
		}
		list.Write++
		list.Pending = &update.pending
		if err := c.cards.saveMadeFrom(*list); err != nil {
			return err
		}
		if err := writeUpdatedDraftFile(draft, update.pending.File, update.text, update.pending.Result); err != nil {
			return err
		}
	}
	// A previous attempt may have renamed the file but failed its directory
	// sync. Completion-only recovery must establish durability again.
	if !update.write {
		if err := syncDraftUpdateParent(draft, update.pending.File); err != nil {
			return err
		}
	}
	completeDraftTake(list, update.pending)
	return c.cards.saveMadeFrom(*list)
}

// completeDraftTake enters only the outside version after its file write.
func completeDraftTake(list *madeFromRecord, pending pendingDraftWrite) {
	list.Write++
	if list.Entries == nil {
		list.Entries = map[string][]madeFromVersion{}
	}
	entries := slices.DeleteFunc(list.Entries[pending.File], func(v madeFromVersion) bool { return v.Version == pending.OutsideVersion })
	list.Entries[pending.File] = append(entries, madeFromVersion{Version: pending.OutsideVersion, Entered: list.Write})
	if list.Taken == nil {
		list.Taken = map[string]madeFromTake{}
	}
	list.Taken[pending.File] = madeFromTake{Version: pending.OutsideVersion, Entered: list.Write, ProjectCommit: pending.ProjectCommit}
	list.Pending = nil
}

// writeUpdatedDraftFile reuses the existing no-follow atomic/fsync owner.
// Every file or directory effect is durable before Pending can be completed.
func writeUpdatedDraftFile(root *os.Root, file, text, version string) (retErr error) {
	base, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, base.Close()) }()
	dir, err := draftUpdateDirectory(int(base.Fd()), path.Dir(file), version != absentDesignVersion)
	if errors.Is(err, unix.ENOENT) && version == absentDesignVersion {
		return syncDraftUpdateParent(root, file)
	}
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(dir)) }()
	if version == absentDesignVersion {
		if err := unix.Unlinkat(dir, path.Base(file), 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return err
		}
		return fsyncDir(dir)
	}
	_, exists, err := readAtNoFollow(dir, path.Base(file))
	if err != nil {
		return err
	}
	_, err = writeAtomic(dir, path.Base(file), []byte(text), !exists)
	return err
}

// draftUpdateDirectory creates each missing parent without following links,
// syncing its parent before descending. Existing parents are synced too: a
// prior attempt may have created them and stopped before that sync completed.
func draftUpdateDirectory(base int, rel string, create bool) (int, error) {
	current, err := openDirAt(base, ".")
	if err != nil {
		return -1, err
	}
	if rel == "." {
		return current, nil
	}
	for _, part := range strings.Split(rel, "/") {
		next, err := unix.Openat(current, part, openDirFlags, 0)
		if errors.Is(err, unix.ENOENT) && create {
			err = unix.Mkdirat(current, part, 0o700)
			if err == nil || errors.Is(err, unix.EEXIST) {
				next, err = unix.Openat(current, part, openDirFlags, 0)
			}
		}
		if err != nil {
			return -1, errors.Join(err, unix.Close(current))
		}
		syncErr := fsyncDir(current)
		closeErr := unix.Close(current)
		if err := errors.Join(syncErr, closeErr); err != nil {
			return -1, errors.Join(err, unix.Close(next))
		}
		current = next
	}
	return current, nil
}

// syncDraftUpdateParent makes a visible recovered result durable before its
// take is completed, without rewriting the guide's file or merging it again.
func syncDraftUpdateParent(root *os.Root, file string) (retErr error) {
	base, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, base.Close()) }()
	rel := path.Dir(file)
	dir, err := draftUpdateDirectory(int(base.Fd()), rel, false)
	for errors.Is(err, unix.ENOENT) && rel != "." {
		rel = path.Dir(rel)
		dir, err = draftUpdateDirectory(int(base.Fd()), rel, false)
	}
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(dir)) }()
	return fsyncDir(dir)
}

// readUpdateFolder reads the files update_draft compares in dir, the guide's
// draft (correctInDraft) or the project folder (correctInProject). A file
// there that is missing, not a regular file, unreadable or not valid UTF-8
// is the declared unprocessable refusal, as it is when refresh_story reads
// the draft: its message names the folder and the file, and says who
// corrects it, because the guide never edits the project folder.
func readUpdateFolder(folder, dir string, root *os.Root, entryDir string) (map[string]string, error) {
	files, err := readDraftUpdateFiles(dir, root, entryDir)
	switch {
	case err == nil:
		return files, nil
	case folder == correctInProject:
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
			"project folder %s: %w; ask the user to restore or correct it in the project folder, then call update_draft again", dir, err,
		))
	default:
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
			"draft %s: %w; restore or correct it in the draft, then call update_draft again", dir, err,
		))
	}
}

// committedDesignRefusal classifies a failed read of the design at commit,
// the project's current commit. A design file there that Go cannot parse, or
// that is a link or submodule, is the user's to correct and commit, so it is
// the declared unprocessable refusal naming the file and the commit. Every
// other failure (Git could not run or read the repository) is returned as it
// is and stays a fault.
func committedDesignRefusal(commit string, err error) error {
	const next = "ask the user to correct it in the project folder and commit, then call update_draft again"
	var syntax scanner.ErrorList
	var source *committedDesignCanonicalError
	switch {
	case errors.As(err, &syntax) && errors.As(err, &source):
		return genhighbay.MakeUnprocessable(fmt.Errorf(
			"%s in the project's commit %s cannot be parsed as Go: %w; %s", source.file, commit, err, next,
		))
	case errors.Is(err, designversion.ErrInvalidGeneratedMarkdown) && errors.As(err, &source):
		return genhighbay.MakeUnprocessable(fmt.Errorf(
			"%s in the project's commit %s has invalid generated Markdown markers: %w; %s", source.file, commit, err, next,
		))
	case errors.Is(err, errCommittedDesignNotRegular):
		return genhighbay.MakeUnprocessable(fmt.Errorf("the project's commit %s: %w; %s", commit, err, next))
	default:
		return err
	}
}

// readDraftUpdateFiles reuses the canonical walk's safety without requiring Go
// to parse: malformed draft files belong in the result's correction list.
func readDraftUpdateFiles(dir string, root *os.Root, entryDir string) (map[string]string, error) {
	files, err := designeval.ReadDesignFilesFromRoot(dir, root, entryDir)
	if err != nil {
		return nil, err
	}
	if files == nil {
		files = map[string]string{}
	}
	authoredExtra, _, err := designeval.ReadSystemDesignFromRoot(root, "design")
	if err != nil {
		return nil, err
	}
	for rel, content := range authoredExtra {
		if (entryDir == repoclass.StandardDesignDir && strings.HasPrefix(rel, "design/")) ||
			!validProvenancePath(rel) {
			continue
		}
		files[rel] = content
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		data, err := designeval.ReadRegularFile(root, name, maxLayoutFileBytes)
		if name == "go.sum" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files[name] = string(data)
	}
	return files, designeval.ValidateUTF8Snapshot(files)
}

// updateFileVersion compares canonical Go when possible and raw conflict text otherwise.
func updateFileVersion(files map[string]string, file string) string {
	text, found := files[file]
	if !found {
		return absentDesignVersion
	}
	if canonical, err := designversion.Canonical(file, text); err == nil {
		text = canonical
	}
	return designversion.Version(file, text)
}

// setUpdateText mirrors one prepared file replacement in the local plan only.
func setUpdateText(files map[string]string, file, text, version string) {
	if version == absentDesignVersion {
		delete(files, file)
	} else {
		files[file] = text
	}
}

// cloneDraftRecord separates the planning simulation from captured persisted state.
func cloneDraftRecord(saved madeFromRecord) madeFromRecord {
	copy := saved
	copy.Entries = cloneMadeFromSnapshot(&madeFromSnapshot{Start: saved.Start, Entries: saved.Entries}).Entries
	copy.Embedded = maps.Clone(saved.Embedded)
	copy.Taken = maps.Clone(saved.Taken)
	if saved.Pending != nil {
		pending := *saved.Pending
		copy.Pending = &pending
	}
	return copy
}

// addDraftCorrection lists a file once even when recovery also found invalid
// Go. folder is correctInDraft or correctInProject: the folder holding the
// file whose text has the problem, which decides who corrects it.
func addDraftCorrection(result *genhighbay.DraftUpdateResult, folder, file, problem string) {
	for _, correction := range result.ToCorrect {
		if correction.Path == file {
			return
		}
	}
	result.ToCorrect = append(result.ToCorrect, &genhighbay.DraftCorrection{Path: file, Folder: folder, Problem: problem})
}

// compareDraftModules reports requirements, replacements and committed
// module directive changes the guide needs to reconcile before recording a
// newer basis.
// Highbay leaves both manifests in their owners' folders.
func compareDraftModules(
	project, draft, previous, current string, result *genhighbay.DraftUpdateResult,
) error {
	p, err := modfile.Parse("project go.mod", []byte(project), nil)
	if err != nil {
		addDraftCorrection(result, correctInProject, "go.mod", err.Error())
		return nil
	}
	if p.Module == nil {
		addDraftCorrection(result, correctInProject, "go.mod", "The project's go.mod declares no module.")
		return nil
	}
	d, err := modfile.Parse("draft go.mod", []byte(draft), nil)
	if err != nil {
		addDraftCorrection(result, correctInDraft, "go.mod", err.Error())
		return nil
	}
	if d.Module == nil || p.Module.Mod.Path != d.Module.Mod.Path {
		addDraftCorrection(result, correctInDraft, "go.mod", "The project and draft must declare the same module.")
		return nil
	}
	required := map[string]string{}
	for _, r := range d.Require {
		required[r.Mod.Path] = r.Mod.Version
	}
	var problems []string
	for _, r := range p.Require {
		if required[r.Mod.Path] != r.Mod.Version {
			problems = append(problems, fmt.Sprintf("The project requires %s %s; the draft requires %s.", r.Mod.Path, r.Mod.Version, required[r.Mod.Path]))
		}
	}
	replaces := func(file *modfile.File) map[string]string {
		out := map[string]string{}
		for _, r := range file.Replace {
			out[r.Old.String()] = r.New.String()
		}
		return out
	}
	if !maps.Equal(replaces(p), replaces(d)) {
		problems = append(problems, "The project and draft go.mod have differing replace directives; correct the draft's replacements.")
	}
	if previous != current {
		before, err := modfile.Parse("previous project go.mod", []byte(previous), nil)
		if err != nil {
			return err
		}
		after := p
		if current != project {
			after, err = modfile.Parse("committed project go.mod", []byte(current), nil)
			if err != nil {
				return err
			}
		}
		if problem := committedToolchainProblem(before, after, d); problem != "" {
			addDraftCorrection(result, correctInProject, "go.mod", problem)
			return nil
		}
		problems = append(problems, committedModuleProblems(before, after, d)...)
	}
	if len(problems) > 0 {
		addDraftCorrection(result, correctInDraft, "go.mod", strings.Join(problems, " "))
	}
	return nil
}

// committedToolchainProblem returns the owner's choice when committed Go
// settings would lose a toolchain choice during the read-only design check.
func committedToolchainProblem(before, after, draft *modfile.File) string {
	name := toolchainName(after)
	projectRaisedGo := after.Go != nil &&
		(before.Go == nil || compareGoVersions(after.Go.Version, before.Go.Version) > 0)
	if name == "" || name == toolchainName(before) && !projectRaisedGo {
		return ""
	}
	var goVersion, draftGoStep string
	if draft.Go != nil {
		goVersion = draft.Go.Version
	}
	if after.Go != nil && (goVersion == "" || compareGoVersions(goVersion, after.Go.Version) < 0) {
		goVersion = after.Go.Version
		draftGoStep = " Use at least go " + goVersion + " in the draft."
	}
	if goVersion == "" {
		return ""
	}
	if name != "default" && name != "go"+goVersion &&
		(!version.IsValid(name) || compareGoVersions(name, goVersion) >= 0) {
		return ""
	}
	if keepsToolchainChoice(after, &modfile.File{Go: &modfile.Go{Version: goVersion}}) {
		return ""
	}

	choice := "a standard toolchain newer than go " + goVersion
	if isCustomToolchain(name) {
		choice = "a custom toolchain for go " + goVersion + " or newer"
	}
	effect := "Changing or deleting the line can change which toolchain Go selects."
	if name == "default" {
		effect = "Changing or deleting toolchain default can allow Go to switch toolchains."
	} else if after.Go != nil && compareGoVersions(name, after.Go.Version) < 0 {
		effect = "The project's go line already overrides this toolchain, so deleting the line keeps the current selection."
	}
	return fmt.Sprintf(
		"The project's go.mod names toolchain %s, which the design check can't load with go %s. "+
			"Ask the user to delete the line or choose %s in the project's go.mod and commit it. %s%s "+
			"After the commit, remove any copy of a deleted line from the draft or copy the replacement before refreshing the design.",
		name, goVersion, choice, effect, draftGoStep,
	)
}

// committedModuleProblems names each go.mod setting the project changed
// between two commits that the draft does not hold. Settings the project left
// alone stay the draft's own choice. A draft may keep a Go version above the
// project's, which a dependency can require. The proposal's go.mod comparison
// shows that version before Agreement. The draft must hold no toolchain line
// that its go line makes redundant, even when the project's go.mod has one.
func committedModuleProblems(before, after, draft *modfile.File) []string {
	var problems []string
	keep := func(text string) {
		problems = append(problems, "Keep the project's "+text+" line in go.mod.")
	}
	remove := func(old, drafted string) {
		problems = append(problems, fmt.Sprintf(
			"The project removed its %s line; remove the %s line from the draft.", old, drafted,
		))
	}
	// resultGo is the draft's go line once the guide follows this result.
	resultGo := draft.Go
	projectChangedGo := after.Go != nil && (before.Go == nil || before.Go.Version != after.Go.Version)
	if projectChangedGo && (draft.Go == nil || compareGoVersions(draft.Go.Version, after.Go.Version) < 0) {
		keep("go " + after.Go.Version)
		resultGo = after.Go
	}
	oldToolchain, toolchain, draftToolchain := toolchainName(before), toolchainName(after), toolchainName(draft)
	resultToolchain := draftToolchain
	if oldToolchain != toolchain && !keepsToolchainChoice(after, draft) {
		resultToolchain = toolchain
	}
	switch {
	case (projectChangedGo || oldToolchain != toolchain) && resultToolchain != "" && keepsToolchainChoice(
		&modfile.File{Toolchain: &modfile.Toolchain{Name: resultToolchain}}, &modfile.File{Go: resultGo},
	):
		// The go line alone selects this toolchain. Go would delete the line,
		// so the read-only design check refuses a draft that holds it.
		if draftToolchain != "" {
			problems = append(problems, fmt.Sprintf(
				"With go %s, a toolchain %s line has no effect and the design check can't load it. "+
					"Remove the toolchain %s line from the draft; don't replace it.",
				resultGo.Version, resultToolchain, draftToolchain,
			))
		}
	case resultToolchain == draftToolchain:
	case toolchain == "":
		remove("toolchain "+oldToolchain, "toolchain "+draftToolchain)
	default:
		keep("toolchain " + toolchain)
	}
	// A version range can be retracted more than once, with different reasons.
	directives := func(file *modfile.File) map[string]string {
		lines := make(map[string][]string)
		for _, directive := range moduleDirectives(file) {
			if !slices.Contains(lines[directive.key], directive.text) {
				lines[directive.key] = append(lines[directive.key], directive.text)
			}
		}
		texts := make(map[string]string, len(lines))
		for key, repeated := range lines {
			texts[key] = strings.Join(repeated, ", then ")
		}
		return texts
	}
	old, current, drafted := directives(before), directives(after), directives(draft)
	for _, key := range slices.Sorted(maps.Keys(current)) {
		if current[key] != old[key] && current[key] != drafted[key] {
			keep(current[key])
		}
	}
	for _, key := range slices.Sorted(maps.Keys(old)) {
		if current[key] == "" && drafted[key] != "" {
			remove(old[key], drafted[key])
		}
	}
	return problems
}
