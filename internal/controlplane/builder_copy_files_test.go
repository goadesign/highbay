// These tests read the Builder's copy for one service through the same reads as Build.
package controlplane

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// TestBuilderWorkingCopyFileReads proves that paths beyond the saved summary
// open, staged and unstaged changes both survive, unresolved merge stages
// report no comparison, and stale reads are refused. A missing copy, an entry
// Highbay cannot verify as the copy and a copy Git cannot read are each
// answered with the role's folder and the control that repeats the read; only
// the unreadable copy's span records Git's error. The copy is on a branch the
// person switched to, so commits are not compared but every uncommitted file
// is listed, before and after a successful check.
func TestBuilderWorkingCopyFileReads(t *testing.T) {
	t.Parallel()
	spans := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	t.Cleanup(func() { assert.NoError(t, tracer.Shutdown(context.Background())) })
	cp := newBuildControlPlane(t, Options{CardsDir: t.TempDir(), TracerProvider: tracer})
	const owner = "alice@example.com"
	user, builder := asCaller(owner, CallerUser), asCaller(owner, CallerBuilder)
	change := buildableChange(t, cp, "refunds")
	saved := numberedTargetFixture(t, cp, change, 1)
	base := writeAssignmentInventoryFixture(t, cp, saved.Base, shopInventoryFixture)
	saved.BaseCommits[0], saved.Targets[0].BaseCommit = base, base
	// The project still lists a set-aside agreement whose Change Card is absent.
	// Build has no title for it and offers to retry reading request titles.
	untitled := buildAgreement{ChangeID: "separate-request", RequestRevision: change.RequestRevision}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved, SetAside: []buildAgreement{untitled}})
	copy, err := testwriter.MakeCopy(user, cp.currentWorkspaceDir(), testwriter.BuilderSlotRole(0),
		testwriter.SliceBranch(1, "shop"), base)
	require.NoError(t, err)
	dir := copy.Dir()
	productionBuildGit(t, dir, "switch", "-c", "keep-local-work")
	writeWorkspaceFiles(t, dir, map[string]string{"rate.txt": "7\n", "removed.txt": "previous text\n"})
	productionBuildGit(t, dir, "add", "--", "rate.txt", "removed.txt")
	productionBuildGit(t, dir, "commit", "-m", "Record original rate")
	writeWorkspaceFiles(t, dir, map[string]string{"rate.txt": "8\n"})
	productionBuildGit(t, dir, "add", "--", "rate.txt")
	writeWorkspaceFiles(t, dir, map[string]string{
		"rate.txt": "7\n", "untracked.txt": "current version\n",
		"gone.txt": "previous change\n", testwriter.UnshownName: "a literal name\n",
	})
	target := genhighbay.BuildTargetID(saved.AttemptID)
	_, err = getBuilderMaterial(cp, builder)
	var blocked *genhighbay.CopyOffBranch
	require.ErrorAs(t, err, &blocked)
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.BuildAgreement{untitled.reference()}, workspace.SetAsideAgreements)
	for _, summary := range workspace.AgreementSummaries {
		assert.NotEqual(t, untitled.ChangeID, summary.ChangeID)
	}
	require.Len(t, workspace.OpenBuild.TargetProgress.WorkerBlockers, 1)
	review, ok := workspace.OpenBuild.TargetProgress.WorkerBlockers[0].Blocker.AsWorkingCopyReview()
	require.True(t, ok)

	list := &genhighbay.ListBuildWorkingCopyFilesPayload{TargetID: target, ServiceKey: "shop"}
	_, err = cp.ListBuildWorkingCopyFiles(builder, list)
	assertRefused(t, err, "forbidden")
	before, err := cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	assert.Equal(t, "builder", before.Builder)
	assert.Equal(t, testwriter.SliceBranch(1, "shop"), before.Branch)
	assert.Equal(t, genhighbay.RepositoryCommit(base), before.Base)
	assert.Equal(t, genhighbay.RepositoryCommit(productionBuildGit(t, dir, "rev-parse", "HEAD")), before.Head)
	other, ok := before.Committed.State.AsOtherBranch()
	require.True(t, ok, "the copy is on the person's branch")
	assert.Equal(t, "keep-local-work", other.Name)
	// Every read from Build answers with the role's folder in the project and
	// a step the page still offers, never an absolute path or Git's text. A
	// missing copy leaves the review's Check again and the ignored list's
	// Reopen current paths in place; for file reads it is not_found, and the
	// file pane keeps only the way back to Build.
	check := &genhighbay.CheckBuildWorkingCopyPayload{TargetID: target, ReviewID: review.ID}
	reads := []struct {
		span, control, missing, missingStep string
		read                                func() error
	}{{
		span: "highbay.controlplane.working_copy_review.check", control: "Check again",
		missing: "unavailable", missingStep: "select Check again",
		read: func() error {
			_, err := cp.CheckBuildWorkingCopy(user, check)
			return err
		},
	}, {
		span: "highbay.controlplane.ignored_collision_paths.list", control: "Reopen current paths",
		missing: "unavailable", missingStep: "select Reopen current paths",
		read: func() error {
			_, err := cp.ListBuildIgnoredCollisionPaths(user, &genhighbay.ListBuildIgnoredCollisionPathsPayload{
				TargetID: target, ReviewID: review.ID,
			})
			return err
		},
	}, {
		span: "highbay.controlplane.working_copy_files.list", control: "Refresh",
		missing: "not_found", missingStep: "reopen the files from Build",
		read: func() error {
			_, err := cp.ListBuildWorkingCopyFiles(user, list)
			return err
		},
	}, {
		span: "highbay.controlplane.working_copy_files.open", control: "Back to files and open this file again",
		missing: "not_found", missingStep: "reopen the files from Build",
		read: func() error {
			_, err := cp.GetBuildWorkingCopyFile(user, &genhighbay.GetBuildWorkingCopyFilePayload{
				TargetID: target, ServiceKey: "shop", Revision: before.Revision, File: gitPathKey("rate.txt"),
			})
			return err
		},
	}}
	// Moving the copy away with Git leaves the review open, but no read can
	// proceed. Each refusal asks for a moved folder back and records no failure.
	project := cp.currentWorkspaceDir()
	moved := filepath.Join(t.TempDir(), "moved-working-copy")
	productionBuildGit(t, project, "worktree", "move", dir, moved)
	for _, missing := range reads {
		seen := len(spans.Ended())
		err := missing.read()
		assertRefused(t, err, missing.missing)
		assert.EqualError(t, err, "Highbay can't find the Builder's working copy at .highbay-build in the project. "+
			"If you moved that folder, return it there, then "+missing.missingStep+".", missing.span)
		if ended := endedSpans(spans.Ended()[seen:], missing.span); assert.Len(t, ended, 1, missing.span) {
			assert.NotEqual(t, codes.Error, ended[0].Status().Code, missing.span)
		}
	}
	// Highbay cannot verify a file, or a folder Git no longer lists, as the
	// copy. Each refusal asks the owner to keep what is there, and the read's
	// span keeps what testwriter found.
	for _, occupant := range []struct {
		reason string
		place  func() error
	}{{
		reason: "is not a folder",
		place:  func() error { return os.WriteFile(dir, []byte("a file\n"), 0o600) },
	}, {
		reason: "is not a linked working copy of the project's repository",
		place:  func() error { return os.Mkdir(dir, 0o700) },
	}} {
		require.NoError(t, occupant.place())
		for _, occupied := range reads {
			seen := len(spans.Ended())
			err := occupied.read()
			assertRefused(t, err, "unavailable")
			assert.EqualError(t, err, "Highbay can't verify that .highbay-build in the project is the Builder's working copy. "+
				"Check what it holds and keep anything you need. "+
				"If you have the original folder, return it there, then select "+occupied.control+".", occupied.span)
			if ended := endedSpans(spans.Ended()[seen:], occupied.span); assert.Len(t, ended, 1, occupied.span) {
				assert.NotEqual(t, codes.Error, ended[0].Status().Code, occupied.span)
				var reasons []string
				for _, event := range ended[0].Events() {
					for _, attr := range event.Attributes {
						if event.Name == "working_copy_unverified" && attr.Key == "highbay.working_copy.reason" {
							reasons = append(reasons, attr.Value.AsString())
						}
					}
				}
				if assert.Len(t, reasons, 1, occupied.span) {
					assert.Contains(t, reasons[0], occupant.reason, occupied.span)
				}
			}
		}
		require.NoError(t, os.Remove(dir))
	}
	productionBuildGit(t, project, "worktree", "move", moved, dir)

	// Git cannot read a damaged index. Each read's span keeps Git's error,
	// which names absolute paths and Git's arguments. Restoring the index
	// restores its time too, so Git still checks the contents of files the
	// fixture changed within the index's last second.
	gitIndex := productionBuildGit(t, dir, "rev-parse", "--path-format=absolute", "--git-path", "index")
	intact, err := os.ReadFile(gitIndex)
	require.NoError(t, err)
	written, err := os.Stat(gitIndex)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(gitIndex, []byte("not a Git index\n"), 0o600))
	for _, unreadable := range reads {
		seen := len(spans.Ended())
		err := unreadable.read()
		assertRefused(t, err, "unavailable")
		assert.EqualError(t, err, "Highbay couldn't read the Builder's working copy in .highbay-build. "+
			"Check that the folder is accessible, then select "+unreadable.control+".", unreadable.span)
		failed := endedSpans(spans.Ended()[seen:], unreadable.span)
		if assert.Len(t, failed, 1, unreadable.span) {
			assert.Equal(t, codes.Error, failed[0].Status().Code, unreadable.span)
			assert.Contains(t, strings.Join(exceptionMessages(failed[0]), "\n"), "index file", unreadable.span)
		}
	}
	require.NoError(t, os.WriteFile(gitIndex, intact, 0o600))
	require.NoError(t, os.Chtimes(gitIndex, written.ModTime(), written.ModTime()))

	// Last-check matches use exact path bytes even when search would find a
	// case variant, the same basename in another directory, or the placeholder.
	require.NoError(t, os.Remove(filepath.Join(dir, "gone.txt")))
	writeWorkspaceFiles(t, dir, map[string]string{"GONE.txt": "a different path\n", "other/gone.txt": "same basename\n"})
	lastCheck, err := cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.WorkingCopyPathMatch{
		{Name: "rate.txt", Key: gitPathKey("rate.txt")},
		{Name: "untracked.txt", Key: gitPathKey("untracked.txt")},
	}, lastCheck.LastCheckMatches)
	for _, path := range []string{"GONE.txt", "other/gone.txt", testwriter.UnshownName} {
		require.NoError(t, os.Remove(filepath.Join(dir, path)))
	}
	filesToSave := []string{"rate.txt", "renamed.txt", "link.txt", "removed.txt"}
	for i := range filePageSize {
		name := fmt.Sprintf("entry%02d.txt", i)
		filesToSave = append(filesToSave, name)
		writeWorkspaceFiles(t, dir, map[string]string{name: "current\n"})
	}
	first, err := cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	assert.Equal(t, filePageSize+2, first.Total)
	require.NotNil(t, first.NextCursor)
	list.Cursor = first.NextCursor
	second, err := cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	require.Len(t, second.Files, 2)
	assert.Nil(t, second.NextCursor)
	assert.Equal(t, first.Revision, second.Revision)
	assert.Empty(t, second.LastCheckMatches)
	require.Len(t, first.LastCheckMatches, 2)
	assert.Equal(t, second.Files[0].Key, first.LastCheckMatches[0].Key)
	assert.Equal(t, "rate.txt", second.Files[0].Name)
	assert.Equal(t, " ", second.Files[0].CommittedStatus)
	assert.Equal(t, "M", second.Files[0].IndexStatus)
	assert.Equal(t, "M", second.Files[0].WorktreeStatus)
	open := &genhighbay.GetBuildWorkingCopyFilePayload{
		TargetID: target, ServiceKey: "shop", Revision: second.Revision, File: second.Files[0].Key,
	}
	file, err := cp.GetBuildWorkingCopyFile(user, open)
	require.NoError(t, err)
	_, ok = file.Committed.Content.AsNotCompared()
	assert.True(t, ok, "a copy on another branch compares no commits")
	current, ok := file.Current.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, "7\n", string(current))
	index, ok := file.Index.AsResolved()
	require.True(t, ok)
	staged, ok := index.Staged.Content.AsPatch()
	require.True(t, ok)
	assert.Contains(t, string(staged), "-7\n+8\n")
	unstaged, ok := index.Unstaged.Content.AsPatch()
	require.True(t, ok)
	assert.Contains(t, string(unstaged), "-8\n+7\n")
	assert.Equal(t, "8", productionBuildGit(t, dir, "show", ":rate.txt"))
	scratchFiles, err := filepath.Glob(filepath.Join(cp.cards.dir, "working-copy-diff-*"))
	require.NoError(t, err)
	assert.Empty(t, scratchFiles)

	open.File = second.Files[1].Key
	writeWorkspaceFiles(t, dir, map[string]string{"untracked.txt": "new current text\n"})
	file, err = cp.GetBuildWorkingCopyFile(user, open)
	require.NoError(t, err)
	current, ok = file.Current.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, "new current text\n", string(current))

	require.NoError(t, os.Rename(filepath.Join(dir, "untracked.txt"), filepath.Join(dir, "renamed.txt")))
	_, err = cp.GetBuildWorkingCopyFile(user, open)
	assertRefused(t, err, "conflict")
	_, err = cp.ListBuildWorkingCopyFiles(user, list)
	assertRefused(t, err, "conflict")
	list.Cursor = nil
	search := "renamed"
	list.Query = &search
	updated, err := cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	assert.Equal(t, 1, updated.Total)
	require.Len(t, updated.Files, 1)
	assert.NotEqual(t, open.File, updated.Files[0].Key)
	open.Revision = updated.Revision
	_, err = cp.GetBuildWorkingCopyFile(user, open)
	assertRefused(t, err, "working_copy_file_missing")
	_, err = cp.ListBuildWorkingCopyFiles(asCaller("other@example.com", CallerUser), list)
	assertRefused(t, err, "forbidden")

	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(dir, "link.txt")))
	search = "link.txt"
	listed, err := cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	require.Len(t, listed.Files, 1)
	open.Revision, open.File = listed.Revision, listed.Files[0].Key
	file, err = cp.GetBuildWorkingCopyFile(user, open)
	require.NoError(t, err)
	why, ok := file.Current.Content.AsOmitted()
	require.True(t, ok)
	assert.Equal(t, genhighbay.FileTextOmission("non_regular"), why)

	// A typed backslash-t finds both the file named with one and the tab file
	// whose label shows one. Their rows differ, and each key opens its own file.
	tabLabel, slashLabel := `notes\tone.txt`, `notes\\tone.txt`
	writeWorkspaceFiles(t, dir, map[string]string{"notes\tone.txt": "tab\n", `notes\tone.txt`: "backslash\n"})
	for _, query := range []struct {
		text  string
		names []string
	}{
		{`notes\tone`, []string{tabLabel, slashLabel}},
		{"notes\tone", []string{tabLabel}},
		{`notes\\tone`, []string{slashLabel}},
	} {
		search = query.text
		listed, err = cp.ListBuildWorkingCopyFiles(user, list)
		require.NoError(t, err)
		names := []string{}
		for _, item := range listed.Files {
			names = append(names, item.Name)
		}
		assert.Equal(t, query.names, names, "%q", query.text)
	}
	search = `notes\tone`
	listed, err = cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	require.Len(t, listed.Files, 2)
	for _, item := range listed.Files {
		open.Revision, open.File = listed.Revision, item.Key
		file, err = cp.GetBuildWorkingCopyFile(user, open)
		require.NoError(t, err)
		current, ok = file.Current.Content.AsText()
		require.True(t, ok)
		assert.Equal(t, map[string]string{tabLabel: "tab\n", slashLabel: "backslash\n"}[item.Name], string(current))
	}
	for _, name := range []string{"notes\tone.txt", `notes\tone.txt`} {
		require.NoError(t, os.Remove(filepath.Join(dir, name)))
	}

	require.NoError(t, os.Remove(filepath.Join(dir, "removed.txt")))
	search = "removed.txt"
	listed, err = cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	require.Len(t, listed.Files, 1)
	open.Revision, open.File = listed.Revision, listed.Files[0].Key
	file, err = cp.GetBuildWorkingCopyFile(user, open)
	require.NoError(t, err)
	_, ok = file.Current.Content.AsAbsent()
	assert.True(t, ok)
	index, ok = file.Index.AsResolved()
	require.True(t, ok)
	unstaged, ok = index.Unstaged.Content.AsPatch()
	require.True(t, ok)
	assert.Contains(t, string(unstaged), "-previous text\n")

	// Unresolved merge stages have no single index version: the file keeps its
	// current text and reports the unresolved index instead of any comparison.
	writeWorkspaceFiles(t, dir, map[string]string{"merged.txt": "ours\n"})
	var stages strings.Builder
	for stage, text := range []string{"base\n", "ours\n", "theirs\n"} {
		blob := filepath.Join(t.TempDir(), "stage")
		require.NoError(t, os.WriteFile(blob, []byte(text), 0o600))
		object := productionBuildGit(t, dir, "hash-object", "-w", "--", blob)
		fmt.Fprintf(&stages, "100644 %s %d\tmerged.txt\n", object, stage+1)
	}
	record := exec.CommandContext(t.Context(), "git", "-C", dir, "update-index", "--index-info")
	record.Stdin = strings.NewReader(stages.String())
	out, err := record.CombinedOutput()
	require.NoError(t, err, string(out))
	search = "merged.txt"
	listed, err = cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	require.Len(t, listed.Files, 1)
	assert.Equal(t, "U", listed.Files[0].IndexStatus)
	open.Revision, open.File = listed.Revision, listed.Files[0].Key
	file, err = cp.GetBuildWorkingCopyFile(user, open)
	require.NoError(t, err)
	current, ok = file.Current.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, "ours\n", string(current))
	_, ok = file.Index.AsUnresolved()
	assert.True(t, ok)
	productionBuildGit(t, dir, "update-index", "--force-remove", "--", "merged.txt")
	require.NoError(t, os.Remove(filepath.Join(dir, "merged.txt")))

	productionBuildGit(t, dir, append([]string{"add", "--"}, filesToSave...)...)
	productionBuildGit(t, dir, "commit", "-m", "Preserve the person's files")
	_, err = cp.CheckBuildWorkingCopy(user, &genhighbay.CheckBuildWorkingCopyPayload{TargetID: target, ReviewID: review.ID})
	require.NoError(t, err)
	// The check clears the review, but the service's Builder still works in
	// this copy: its files stay readable with no last-check matches.
	_, err = cp.GetBuildWorkingCopyFile(user, open)
	assertRefused(t, err, "conflict")
	list.Query = nil
	writeWorkspaceFiles(t, dir, map[string]string{"rate.txt": "9\n"})
	checked, err := cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	assert.Equal(t, 1, checked.Total)
	assert.Empty(t, checked.LastCheckMatches, "a cleared review's paths are no longer last-check matches")
	_, ok = checked.Committed.State.AsOtherBranch()
	assert.True(t, ok)
}

// TestBuilderWorkingCopyCommittedChanges proves that a copy on its assigned
// branch lists the Builder's commits since the base beside its uncommitted
// changes, that each state where commits cannot be compared names why and
// still lists the uncommitted files, and that reads never follow the slot to
// a different Builder or to finished work.
func TestBuilderWorkingCopyCommittedChanges(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{CardsDir: t.TempDir()})
	user := asCaller("alice@example.com", CallerUser)
	change := buildableChange(t, cp, "refunds")
	saved := numberedTargetFixture(t, cp, change, 1)
	base := writeAssignmentInventoryFixture(t, cp, saved.Base, shopInventoryFixture)
	saved.BaseCommits[0], saved.Targets[0].BaseCommit = base, base
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	branch := testwriter.SliceBranch(1, "shop")
	copy, err := testwriter.MakeCopy(user, cp.currentWorkspaceDir(), testwriter.BuilderSlotRole(0), branch, base)
	require.NoError(t, err)
	dir := copy.Dir()
	baseFiles := strings.Split(productionBuildGit(t, dir, "ls-tree", "-r", "--name-only", base), "\n")
	require.GreaterOrEqual(t, len(baseFiles), 2)
	edited, removed := baseFiles[0], baseFiles[1]
	original, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(edited)))
	require.NoError(t, err)
	writeWorkspaceFiles(t, dir, map[string]string{edited: string(original) + "\n// edited\n", "added.txt": "first\n"})
	productionBuildGit(t, dir, "rm", "-q", "--", removed)
	productionBuildGit(t, dir, "add", "--", edited, "added.txt")
	productionBuildGit(t, dir, "commit", "-m", "Builder work")
	writeWorkspaceFiles(t, dir, map[string]string{"added.txt": "second\n", "notes.txt": "draft\n"})
	target := genhighbay.BuildTargetID(saved.AttemptID)
	list := &genhighbay.ListBuildWorkingCopyFilesPayload{TargetID: target, ServiceKey: "shop"}
	statuses := func(page *genhighbay.WorkingCopyFiles) map[string]string {
		rows := map[string]string{}
		for _, file := range page.Files {
			rows[file.Name] = file.CommittedStatus + file.IndexStatus + file.WorktreeStatus
		}
		return rows
	}
	open := func(page *genhighbay.WorkingCopyFiles, name string) *genhighbay.WorkingCopyFileDetail {
		t.Helper()
		for _, file := range page.Files {
			if file.Name == name {
				detail, err := cp.GetBuildWorkingCopyFile(user, &genhighbay.GetBuildWorkingCopyFilePayload{
					TargetID: target, ServiceKey: "shop", Revision: page.Revision, File: file.Key,
				})
				require.NoError(t, err)
				return detail
			}
		}
		require.Failf(t, "file not listed", "%s", name)
		return nil
	}

	// On its branch, the copy lists committed, unstaged and untracked rows.
	listed, err := cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	_, ok := listed.Committed.State.AsCompared()
	require.True(t, ok)
	assert.Equal(t, map[string]string{
		"added.txt": "A M", edited: "M  ", removed: "D  ", "notes.txt": " ??",
	}, statuses(listed))
	added := open(listed, "added.txt")
	committed, ok := added.Committed.Content.AsCompared()
	require.True(t, ok)
	committedPatch, ok := committed.Content.AsPatch()
	require.True(t, ok)
	assert.Contains(t, string(committedPatch), "+first\n")
	index, ok := added.Index.AsResolved()
	require.True(t, ok)
	unstaged, ok := index.Unstaged.Content.AsPatch()
	require.True(t, ok)
	assert.Contains(t, string(unstaged), "-first\n+second\n")
	committed, ok = open(listed, removed).Committed.Content.AsCompared()
	require.True(t, ok)
	_, ok = committed.Content.AsPatch()
	assert.True(t, ok, "a removed file shows the removed text")
	committed, ok = open(listed, "notes.txt").Committed.Content.AsCompared()
	require.True(t, ok)
	_, ok = committed.Content.AsUnchanged()
	assert.True(t, ok, "an untracked file has no committed change")

	// Without a comparable branch and base, the listing says why and still
	// lists every uncommitted file.
	uncommitted := map[string]string{"added.txt": "  M", "notes.txt": " ??"}
	productionBuildGit(t, dir, "switch", "-q", "--detach")
	listed, err = cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	_, ok = listed.Committed.State.AsDetached()
	assert.True(t, ok)
	assert.Equal(t, uncommitted, statuses(listed))
	_, ok = open(listed, "added.txt").Committed.Content.AsNotCompared()
	assert.True(t, ok)
	unrelated := productionBuildGit(t, dir, "commit-tree", "-m", "Unrelated history", "HEAD^{tree}")
	productionBuildGit(t, dir, "branch", "-f", branch, unrelated)
	productionBuildGit(t, dir, "switch", "-q", branch)
	listed, err = cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	_, ok = listed.Committed.State.AsBaseNotContained()
	assert.True(t, ok)
	assert.Equal(t, uncommitted, statuses(listed))
	missingBase := saved
	missingBase.BaseCommits = map[int]string{0: strings.Repeat("e", len(base))}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &missingBase})
	listed, err = cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	_, ok = listed.Committed.State.AsBaseMissing()
	assert.True(t, ok)
	assert.Equal(t, uncommitted, statuses(listed))
	assert.Equal(t, genhighbay.RepositoryCommit(missingBase.BaseCommits[0]), listed.Base)
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})

	// Reads name one service's working assignment and never follow its slot.
	_, err = cp.ListBuildWorkingCopyFiles(user, &genhighbay.ListBuildWorkingCopyFilesPayload{
		TargetID: target, ServiceKey: "billing",
	})
	assertRefused(t, err, "not_found")
	cp.builderSlotTurns[0] <- struct{}{}
	_, err = cp.ListBuildWorkingCopyFiles(user, list)
	<-cp.builderSlotTurns[0]
	assertRefused(t, err, "working_copy_busy")
	before, err := cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	replaced := saved
	replaced.Slices = slices.Clone(saved.Slices)
	replaced.Slices[0].WorkerHandle = "builder-2"
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &replaced})
	_, err = cp.GetBuildWorkingCopyFile(user, &genhighbay.GetBuildWorkingCopyFilePayload{
		TargetID: target, ServiceKey: "shop", Revision: before.Revision, File: before.Files[0].Key,
	})
	assertRefused(t, err, "conflict")
	err = cp.readWorkingCopyFiles(user, string(target), "shop", "list", "", func(context.Context, workingCopyFilesRead) error {
		saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
		return nil
	})
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, "The service's Builder or its copy changed.")
	queued, checked := saved, saved
	queued.Slices = []sliceAssignment{{ServiceKey: "shop", State: "queued", WorkerSlot: -1}}
	checked.Slices = []sliceAssignment{{
		ServiceKey: "shop", State: "checked", WorkerSlot: 0, WorkerHandle: "builder",
		SliceCommit: productionBuildGit(t, dir, "rev-parse", "HEAD"),
		TreeDigest:  productionBuildGit(t, dir, "rev-parse", "HEAD^{tree}"), ProofDigest: "proof",
	}}
	for _, waiting := range []buildFile{queued, checked} {
		saveProjectTargetFixture(t, cp, projectBuilds{Current: &waiting})
		_, err = cp.ListBuildWorkingCopyFiles(user, list)
		assertRefused(t, err, "service_not_in_progress")
	}
}

// TestWorkingCopyDisplayNameMatchesTheBrowserRule checks the server's labels
// against the cases the browser's displayFilePath test reads, plus bytes that
// are not UTF-8, which only the server sees, and how search treats them.
func TestWorkingCopyDisplayNameMatchesTheBrowserRule(t *testing.T) {
	t.Parallel()
	type labelCase struct {
		Path  string `json:"path"`
		Label string `json:"label"`
	}
	raw, err := os.ReadFile("../../ui/testing/file_path_labels.json")
	require.NoError(t, err)
	var shared struct {
		Cases []labelCase `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &shared))
	require.NotEmpty(t, shared.Cases)
	cases := append(shared.Cases,
		labelCase{Path: "internal/bad\xff.go", Label: `internal/bad\xff.go`},
		labelCase{Path: `internal/bad\xff.go`, Label: `internal/bad\\xff.go`},
		labelCase{Path: "internal/bad\ufffd.go", Label: "internal/bad\ufffd.go"},
	)
	for _, c := range cases {
		assert.Equal(t, c.Label, workingCopyDisplayName(c.Path), "%q", c.Path)
	}
	// A path that is not UTF-8 is found by its label, never by a typed U+FFFD.
	read := workingCopyFilesRead{revision: "r", paths: []workingCopyPath{{path: "internal/bad\xff.go", committed: ' '}}}
	for _, search := range []struct {
		query string
		total int
	}{{`bad\xff`, 1}, {"bad\ufffd", 0}} {
		page, err := read.page(&search.query, nil)
		require.NoError(t, err)
		assert.Equal(t, search.total, page.Total, "%q", search.query)
	}
}
