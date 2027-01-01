// This file transfers the saved changes from an evaluated Design update into the Architect's ordinary draft.
package controlplane

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designversion"
)

// requestDraftFile holds one file's exact bytes. Absence is distinct from an
// empty manifest or embedded file.
type requestDraftFile struct {
	text  string
	found bool
}

// requestDraftEdit is a planned update and the draft bytes it observed.
type requestDraftEdit struct {
	file              string
	local, next       requestDraftFile
	observed, outside string
	version, problem  string
	write, merged     bool
}

// stageDraftRequest records which save may change the shared draft. The card
// write comes next. Until it succeeds, recovery cannot write any draft file.
// The returned write number orders this handoff against draft evaluations.
// The caller holds the draft and card locks.
func (c *ControlPlane) stageDraftRequest(request pendingDraftRequest) (uint64, error) {
	list, _, err := c.cards.loadMadeFrom()
	if err != nil {
		return 0, err
	}
	if list.Request != nil || list.Pending != nil {
		return 0, genhighbay.MakeConflict(errors.New("call update_draft to finish the saved draft update before publishing this Design update"))
	}
	list.Write++
	list.Request = &request
	return list.Write, c.cards.saveMadeFrom(list)
}

// finishDraftRequestSave retires ordinary evaluations when the staged edit
// becomes visible. A directory sync can fail after the card is renamed, so an
// error requires an exact readback. Preserve evaluations when it proves the
// card was not published. The caller holds the workspace, draft and card locks.
func (c *ControlPlane) finishDraftRequestSave(
	request pendingDraftRequest, write uint64, saveErr error,
) error {
	if saveErr != nil {
		_, published, readErr := c.requestDraftCommits(request)
		if readErr == nil && published == "" {
			return saveErr
		}
		saveErr = errors.Join(saveErr, readErr)
	}
	c.retireOrdinaryDraftRefreshes(write)
	return saveErr
}

// finishPriorDraftRequest completes a clean handoff before another request
// publishes. A merge that needs the Architect's input is left for UpdateDraft.
func (c *ControlPlane) finishPriorDraftRequest(ctx context.Context) error {
	c.draftMu.Lock()
	list, _, err := c.cards.loadMadeFrom()
	c.draftMu.Unlock()
	if err != nil || list.Request == nil {
		return err
	}
	workspace, err := c.currentDraftWorkspace(ctx)
	if err != nil {
		return err
	}
	return c.withDraftSnapshot(ctx, workspace, func(project, draft *os.Root, current madeFromRecord, entryDir string) error {
		if err := c.applyDraftRequest(ctx, project, draft, &current, entryDir, nil); err != nil {
			return err
		}
		if current.Request != nil {
			return genhighbay.MakeConflict(errors.New("call update_draft to correct the saved draft update before publishing this Design update"))
		}
		return nil
	})
}

// requestDraftCommits reads the result this handoff owns. A failed card save
// or a declined proposal has no live applied revision to transfer.
// The caller holds the card lock.
func (c *ControlPlane) requestDraftCommits(request pendingDraftRequest) (base, next string, err error) {
	record, exists, err := c.cards.load(request.ChangeID)
	if err != nil || !exists {
		return "", "", err
	}
	update := record.designUpdate(request.UpdateID)
	if update == nil {
		return "", "", nil
	}
	applied, ok := update.Item.Status.AsApplied()
	if !ok || applied.RequestRevision != request.Revision ||
		(record.latest().card.RequestRevision != request.Revision && !slices.Contains(record.revisionOrder, request.Revision)) {
		return "", "", nil
	}
	base = record.designAtRevision(update.AppliedFrom)
	next = record.designAtRevision(request.Revision)
	if base == "" || next == "" {
		return "", "", errors.New("the saved Design update has no exact before and after design")
	}
	return base, next, nil
}

// applyDraftRequest transfers only the saved proposal's delta. Git reads and
// merges run without the draft lock. Before writing, it verifies the original
// folder, provenance, card and affected draft files under their owners' locks.
func (c *ControlPlane) applyDraftRequest(
	ctx context.Context, project, draft *os.Root, list *madeFromRecord, entryDir string,
	result *genhighbay.DraftUpdateResult,
) error {
	if list.Request == nil {
		return nil
	}
	request := *list.Request
	c.mu.RLock()
	base, next, err := c.requestDraftCommits(request)
	c.mu.RUnlock()
	if err != nil {
		return err
	}
	info, err := draft.Stat(".")
	if err != nil {
		return err
	}
	marker, err := designeval.ReadRegularFile(draft, ".gitignore", maxLayoutFileBytes)
	if err != nil {
		return err
	}
	c.draftMu.Unlock()
	edits, planErr := c.cards.planDraftRequest(ctx, draft, request, list.Pending, base, next, entryDir)
	c.draftMu.Lock()
	if planErr != nil {
		return planErr
	}
	if result == nil && slices.ContainsFunc(edits, func(edit requestDraftEdit) bool { return edit.problem != "" }) {
		return nil
	}
	current, exists, err := c.cards.loadMadeFrom()
	if err != nil {
		return err
	}
	_, verified, err := openModuleRootWithIdentity(project.Name(), c.boundWorkspaceDev, c.boundWorkspaceIno)
	if err != nil {
		return err
	}
	if err := verified.Close(); err != nil {
		return err
	}
	same, err := draftStateMatches(project, info, marker, false)
	if err != nil {
		return err
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	currentBase, currentNext, err := c.requestDraftCommits(request)
	if err != nil {
		return err
	}
	if !same || !exists || !reflect.DeepEqual(current, *list) || currentBase != base || currentNext != next {
		return genhighbay.MakeConflict(errors.New("the Design update or draft changed while preparing the saved edits; call update_draft again"))
	}
	for _, edit := range edits {
		local, err := readRequestDraftFile(draft, edit.file)
		if err != nil {
			return err
		}
		if local != edit.local {
			return genhighbay.MakeConflict(fmt.Errorf("%s changed while preparing the saved Design update; call update_draft again", edit.file))
		}
	}
	for _, edit := range edits {
		if err := c.writeDraftRequestEdit(draft, list, edit, entryDir, result); err != nil {
			return err
		}
	}
	list.Write++
	list.Pending = nil
	list.Request = nil
	return c.cards.saveMadeFrom(*list)
}

// planDraftRequest identifies the precise files changed by one applied
// request. The proposal tree owns authored text, manifests, assets and tests.
func (s *cardStore) planDraftRequest(
	ctx context.Context, draft *os.Root, request pendingDraftRequest,
	pending *pendingDraftWrite, base, next, entryDir string,
) ([]requestDraftEdit, error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo := filepath.Join(s.dir, designRepoName)
	names, err := requestDraftEditPaths(ctx, repo, base, next, "")
	if err != nil {
		return nil, err
	}
	edits := make([]requestDraftEdit, 0, len(names))
	for _, name := range names {
		if name <= request.Through {
			continue
		}
		if !validRequestDraftPath(name, entryDir) {
			return nil, fmt.Errorf("the saved Design update contains an invalid draft path %q", name)
		}
		before, after, err := readRequestDraftEditSides(ctx, repo, name, base, next)
		if err != nil {
			return nil, err
		}
		local, err := readRequestDraftFile(draft, name)
		if err != nil {
			return nil, err
		}
		var resume *pendingDraftWrite
		if pending != nil && pending.File == name {
			resume = pending
		}
		edit, err := prepareRequestDraftEdit(ctx, name, entryDir, local, before, after, resume)
		if err != nil {
			return nil, err
		}
		edits = append(edits, edit)
	}
	return edits, nil
}

// requestDraftEditPaths lists the changed paths in a saved design delta. A
// file review supplies its exact path so it need not walk other changed files.
func requestDraftEditPaths(ctx context.Context, repo, base, next, file string) ([]string, error) {
	if base == next {
		return nil, nil
	}
	args := []string{"diff-tree", "-r", "-z", "--name-only", "--no-renames", base, next, "--"}
	if file != "" {
		args = append(args, file)
	}
	raw, err := runGitRead(ctx, repo, args...)
	if err != nil {
		return nil, err
	}
	var names []string
	for name := range strings.SplitSeq(string(raw), "\x00") {
		if name != "" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// readRequestDraftEditSides reads the two exact file versions, including absence.
func readRequestDraftEditSides(ctx context.Context, repo, name, base, next string) (requestDraftFile, requestDraftFile, error) {
	before, hadBefore, err := readGitBlob(ctx, repo, base, name)
	if err != nil {
		return requestDraftFile{}, requestDraftFile{}, err
	}
	after, hadAfter, err := readGitBlob(ctx, repo, next, name)
	return requestDraftFile{string(before), hadBefore}, requestDraftFile{string(after), hadAfter}, err
}

// prepareRequestDraftEdit preserves an already completed write or a later
// manual edit. A new overlapping text edit uses the ordinary three-way merge.
func prepareRequestDraftEdit(
	ctx context.Context, file, entryDir string, local, before, after requestDraftFile, pending *pendingDraftWrite,
) (requestDraftEdit, error) {
	authored := validScopedProvenancePath(file, entryDir)
	actual := requestDraftVersion(file, local, authored)
	incoming := requestDraftVersion(file, after, authored)
	edit := requestDraftEdit{file: file, local: local, next: after, observed: actual, outside: incoming, version: incoming}
	if pending != nil && pending.OutsideVersion != incoming {
		return requestDraftEdit{}, errors.New("the saved Design update no longer matches the interrupted draft write")
	}
	if pending != nil && actual != pending.Before {
		edit.version = actual
		if actual != pending.Result {
			edit.problem = "The draft changed after Highbay began copying the saved Design update. Check which changes belong in this file."
		}
		return edit, nil
	}
	switch {
	case actual == incoming:
	case actual == requestDraftVersion(file, before, authored):
		edit.write = true
	case authored && local.found && before.found && after.found:
		var conflict bool
		var err error
		edit.next.text, conflict, err = mergeRequestDraftText(ctx, file, local.text, before.text, after.text)
		if err != nil {
			return requestDraftEdit{}, err
		}
		edit.write, edit.merged = true, true
		if conflict {
			edit.problem = "The draft and saved Design update changed the same lines. Resolve the conflict markers in the draft."
		}
	default:
		edit.version = actual
		edit.problem = "The draft and saved Design update both changed this file. Highbay kept the draft copy. Compare it with the saved proposal."
	}
	if edit.write && edit.next.found && authored && edit.problem == "" {
		if strings.HasSuffix(file, ".md") && local.found {
			carried, err := designversion.CarryGeneratedMarkdown(edit.next.text, local.text)
			if err != nil {
				return requestDraftEdit{}, err
			}
			edit.next.text = carried
		}
		if canonical, err := designversion.Canonical(file, edit.next.text); err == nil {
			edit.next.text = canonical
		} else {
			edit.problem = err.Error()
		}
	}
	if edit.write {
		edit.version = requestDraftVersion(file, edit.next, authored)
	}
	if pending != nil && pending.Result != edit.version {
		return requestDraftEdit{}, errors.New("the interrupted draft write no longer reproduces the saved Design update")
	}
	return edit, nil
}

// mergeRequestDraftText merges authored Markdown and leaves generated
// sections to the same carry operation used for ordinary draft updates.
func mergeRequestDraftText(ctx context.Context, file, local, base, incoming string) (string, bool, error) {
	if !strings.HasSuffix(file, ".md") {
		return designversion.MergeSavedProposal(ctx, local, base, incoming)
	}
	text := []string{local, base, incoming}
	for i, source := range text {
		authored, err := designversion.AuthoredText(file, source)
		if err != nil {
			return "", false, err
		}
		text[i] = authored
	}
	merged, conflict, err := designversion.MergeSavedProposal(ctx, text[0], text[1], text[2])
	if err == nil && !conflict {
		merged, err = designversion.CarryGeneratedMarkdown(merged, incoming)
	}
	return merged, conflict, err
}

// writeDraftRequestEdit uses the same write-ahead record and durable file
// replacement as ordinary draft updates. An authored proposal never changes
// Taken, which establishes the merge base for changes from the project.
func (c *ControlPlane) writeDraftRequestEdit(
	draft *os.Root, list *madeFromRecord, edit requestDraftEdit, entryDir string,
	result *genhighbay.DraftUpdateResult,
) error {
	if err := c.persistRequestDraftFile(draft, list, edit); err != nil {
		return err
	}
	list.Write++
	if validScopedProvenancePath(edit.file, entryDir) && edit.problem == "" {
		versions := slices.DeleteFunc(list.Entries[edit.file], func(v madeFromVersion) bool { return v.Version == edit.outside })
		if list.Entries == nil {
			list.Entries = make(map[string][]madeFromVersion)
		}
		list.Entries[edit.file] = append(versions, madeFromVersion{Version: edit.outside, Entered: list.Write})
	}
	list.Request.Through = edit.file
	list.Pending = nil
	if result != nil {
		switch {
		case edit.problem != "":
			addDraftCorrection(result, correctInDraft, edit.file, edit.problem)
		case edit.merged:
			result.Merged = append(result.Merged, edit.file)
		case edit.write:
			result.Taken = append(result.Taken, edit.file)
		}
	}
	return c.cards.saveMadeFrom(*list)
}

// persistRequestDraftFile records and writes a prepared replacement or
// finishes syncing a write that was already visible when Highbay stopped.
func (c *ControlPlane) persistRequestDraftFile(draft *os.Root, list *madeFromRecord, edit requestDraftEdit) error {
	if !edit.write {
		if list.Pending != nil && list.Pending.File == edit.file && edit.problem == "" {
			return syncDraftUpdateParent(draft, edit.file)
		}
		return nil
	}
	list.Write++
	list.Pending = &pendingDraftWrite{File: edit.file, OutsideVersion: edit.outside, Before: edit.observed, Result: edit.version}
	if err := c.cards.saveMadeFrom(*list); err != nil {
		return err
	}
	return writeUpdatedDraftFile(draft, edit.file, edit.next.text, edit.version)
}

// readRequestDraftFile admits only a regular file in the draft opened by its
// owner. Git paths and live paths have the same bounded content size.
func readRequestDraftFile(draft *os.Root, file string) (requestDraftFile, error) {
	data, err := designeval.ReadRegularFile(draft, file, gitReadMaxOutput)
	if errors.Is(err, fs.ErrNotExist) {
		return requestDraftFile{}, nil
	}
	return requestDraftFile{string(data), err == nil}, err
}

// requestDraftVersion hashes ordinary authored content by its canonical
// form and every other input by its exact bytes.
func requestDraftVersion(file string, value requestDraftFile, authored bool) string {
	if !value.found {
		return absentDesignVersion
	}
	if authored {
		if canonical, err := designversion.Canonical(file, value.text); err == nil {
			value.text = canonical
		}
		return designversion.Version(file, value.text)
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(value.text)))
}

// validRequestDraftPath admits exactly the kinds stored with an evaluated design.
func validRequestDraftPath(file, entryDir string) bool {
	return file == "go.mod" || file == "go.sum" || validScopedProvenancePath(file, entryDir) ||
		validScopedEmbeddedPath(file, entryDir) || isDraftSuitePath(file)
}
