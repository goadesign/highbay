// This test opens the owner's live copy review through the same reads as Build.
package controlplane

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// TestBuilderWorkingCopyFileReads proves that paths beyond the saved summary
// open, staged and unstaged changes both survive, unresolved merge stages
// report no comparison, and stale reads are refused.
func TestBuilderWorkingCopyFileReads(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{CardsDir: t.TempDir()})
	const owner = "alice@example.com"
	user, builder := asCaller(owner, CallerUser), asCaller(owner, CallerBuilder)
	change := buildableChange(t, cp, "refunds")
	saved := numberedTargetFixture(t, cp, change, 1)
	base := writeAssignmentInventoryFixture(t, cp, saved.Base, shopInventoryFixture)
	saved.BaseCommits[0], saved.Targets[0].BaseCommit = base, base
	// The project still lists a set-aside agreement whose Change Card is absent.
	// Build has no title for it and withholds Rebuild from scratch.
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

	list := &genhighbay.ListBuildWorkingCopyFilesPayload{TargetID: target, ReviewID: review.ID}
	_, err = cp.ListBuildWorkingCopyFiles(builder, list)
	assertRefused(t, err, "forbidden")
	before, err := cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	// Moving the copy away leaves the review open, but neither list nor
	// file reads can proceed. Rechecking the review also stops here.
	moved := filepath.Join(t.TempDir(), "moved-working-copy")
	require.NoError(t, os.Rename(dir, moved))
	_, err = cp.ListBuildWorkingCopyFiles(user, list)
	assertRefused(t, err, "not_found")
	assert.ErrorContains(t, err, "The Builder's current working copy is missing.")
	_, err = cp.GetBuildWorkingCopyFile(user, &genhighbay.GetBuildWorkingCopyFilePayload{
		TargetID: target, ReviewID: review.ID, Revision: before.Revision, File: workingCopyFileKey("rate.txt"),
	})
	assertRefused(t, err, "not_found")
	_, err = cp.CheckBuildWorkingCopy(user, &genhighbay.CheckBuildWorkingCopyPayload{TargetID: target, ReviewID: review.ID})
	assertRefused(t, err, "unavailable")
	assert.ErrorContains(t, err, "Restore the copy, then check it again.")
	require.NoError(t, os.Rename(moved, dir))

	// Last-check matches use exact path bytes even when search would find a
	// case variant, the same basename in another directory, or the placeholder.
	require.NoError(t, os.Remove(filepath.Join(dir, "gone.txt")))
	writeWorkspaceFiles(t, dir, map[string]string{"GONE.txt": "a different path\n", "other/gone.txt": "same basename\n"})
	lastCheck, err := cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.WorkingCopyPathMatch{
		{Name: "rate.txt", Key: workingCopyFileKey("rate.txt")},
		{Name: "untracked.txt", Key: workingCopyFileKey("untracked.txt")},
	}, lastCheck.LastCheckMatches)
	for _, path := range []string{"GONE.txt", "other/gone.txt", testwriter.UnshownName} {
		require.NoError(t, os.Remove(filepath.Join(dir, path)))
	}
	filesToSave := []string{"rate.txt", "renamed.txt", "link.txt", "removed.txt"}
	for i := range workingCopyPageSize {
		name := fmt.Sprintf("entry%02d.txt", i)
		filesToSave = append(filesToSave, name)
		writeWorkspaceFiles(t, dir, map[string]string{name: "current\n"})
	}
	first, err := cp.ListBuildWorkingCopyFiles(user, list)
	require.NoError(t, err)
	assert.Equal(t, workingCopyPageSize+2, first.Total)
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
	assert.Equal(t, "M", second.Files[0].IndexStatus)
	assert.Equal(t, "M", second.Files[0].WorktreeStatus)
	open := &genhighbay.GetBuildWorkingCopyFilePayload{
		TargetID: target, ReviewID: review.ID, Revision: second.Revision, File: second.Files[0].Key,
	}
	file, err := cp.GetBuildWorkingCopyFile(user, open)
	require.NoError(t, err)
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
	_, err = cp.GetBuildWorkingCopyFile(user, open)
	assertRefused(t, err, "not_found")
	_, err = cp.ListBuildWorkingCopyFiles(user, list)
	assertRefused(t, err, "not_found")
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
	read := workingCopyFilesRead{revision: "r", paths: []testwriter.CopyPathChange{{Path: "internal/bad\xff.go"}}}
	for _, search := range []struct {
		query string
		total int
	}{{`bad\xff`, 1}, {"bad\ufffd", 0}} {
		page, err := read.page(&search.query, nil)
		require.NoError(t, err)
		assert.Equal(t, search.total, page.Total, "%q", search.query)
	}
}
