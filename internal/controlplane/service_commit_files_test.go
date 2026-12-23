// These tests read a finished service's commits through the same reads as Build.
package controlplane

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// TestServiceCommitFileReads proves that a checked service lists and opens
// the paths its checked commit changed since the commit it started from, read
// from the project's objects: later commits, uncommitted files and the
// removal of the Builder's copy change nothing it shows. A newer check, a
// missing commit, unfinished work and other callers are refused by name.
func TestServiceCommitFileReads(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{CardsDir: t.TempDir()})
	user := asCaller("alice@example.com", CallerUser)
	change := buildableChange(t, cp, "refunds")
	saved := numberedTargetFixture(t, cp, change, 1)
	base := writeAssignmentInventoryFixture(t, cp, saved.Base, shopInventoryFixture)
	saved.BaseCommits[0], saved.Targets[0].BaseCommit = base, base
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	copy, err := testwriter.MakeCopy(user, cp.currentWorkspaceDir(), testwriter.BuilderSlotRole(0),
		testwriter.SliceBranch(1, "shop"), base)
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
	commit := productionBuildGit(t, dir, "rev-parse", "HEAD")
	tree := productionBuildGit(t, dir, "rev-parse", "HEAD^{tree}")
	target := genhighbay.BuildTargetID(saved.AttemptID)
	list := &genhighbay.ListServiceCommitFilesPayload{TargetID: target, ServiceKey: "shop"}

	// A service a Builder still works on has no checked commit to read.
	_, err = cp.ListServiceCommitFiles(user, list)
	assertRefused(t, err, "service_not_checked")

	// Highbay checks the commit. The copy then moves on and is removed.
	checked := saved
	checked.Slices = []sliceAssignment{{
		ServiceKey: "shop", State: "checked", WorkerSlot: 0, WorkerHandle: "builder",
		SliceCommit: commit, TreeDigest: tree, ProofDigest: "proof",
	}}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &checked})
	writeWorkspaceFiles(t, dir, map[string]string{"added.txt": "second\n", "later.txt": "later\n"})
	productionBuildGit(t, dir, "add", "--", "added.txt", "later.txt")
	productionBuildGit(t, dir, "commit", "-m", "Later work")
	writeWorkspaceFiles(t, dir, map[string]string{"notes.txt": "draft\n"})
	require.NoError(t, os.RemoveAll(dir))

	listed, err := cp.ListServiceCommitFiles(user, list)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.RepositoryCommit(base), listed.Base)
	assert.Equal(t, genhighbay.RepositoryCommit(commit), listed.Commit)
	assert.Equal(t, 3, listed.Total)
	assert.Nil(t, listed.NextCursor)
	rows := map[string]string{}
	for _, file := range listed.Files {
		rows[file.Name] = file.Status
		assert.Equal(t, gitPathKey(file.Name), file.Key)
	}
	assert.Equal(t, map[string]string{"added.txt": "A", edited: "M", removed: "D"}, rows)
	searched, err := cp.ListServiceCommitFiles(user, &genhighbay.ListServiceCommitFilesPayload{
		TargetID: target, ServiceKey: "shop", Query: new("ADDED"),
	})
	require.NoError(t, err)
	assert.Equal(t, 1, searched.Total)

	open := &genhighbay.GetServiceCommitFilePayload{
		TargetID: target, ServiceKey: "shop", Commit: listed.Commit, File: gitPathKey("added.txt"),
	}
	detail, err := cp.GetServiceCommitFile(user, open)
	require.NoError(t, err)
	_, absent := detail.Before.Content.AsAbsent()
	assert.True(t, absent, "the file did not exist when the service started")
	after, ok := detail.After.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, "first\n", string(after), "the checked commit's version, not the copy's later one")
	patch, ok := detail.Patch.Content.AsPatch()
	require.True(t, ok)
	assert.Contains(t, string(patch), "+first\n")

	// Each refusal names what the owner can do next.
	for _, refused := range []struct {
		name string
		open genhighbay.GetServiceCommitFilePayload
		want string
	}{
		{"unchanged path", genhighbay.GetServiceCommitFilePayload{File: gitPathKey("later.txt")}, "service_commit_file_missing"},
		{"private path", genhighbay.GetServiceCommitFilePayload{File: gitPathKey(".git/config")}, "unprocessable"},
		{"earlier listing", genhighbay.GetServiceCommitFilePayload{Commit: genhighbay.RepositoryCommit(base)}, "conflict"},
	} {
		payload := *open
		if refused.open.File != "" {
			payload.File = refused.open.File
		}
		if refused.open.Commit != "" {
			payload.Commit = refused.open.Commit
		}
		_, err = cp.GetServiceCommitFile(user, &payload)
		assertRefused(t, err, refused.want)
	}
	_, err = cp.ListServiceCommitFiles(asCaller("other@example.com", CallerUser), list)
	assertRefused(t, err, "forbidden")
	_, err = cp.ListServiceCommitFiles(user, &genhighbay.ListServiceCommitFilesPayload{
		TargetID: target, ServiceKey: "billing",
	})
	assertRefused(t, err, "not_found")
	_, err = cp.ListServiceCommitFiles(user, &genhighbay.ListServiceCommitFilesPayload{
		TargetID: genhighbay.BuildTargetID(strings.Repeat("f", 32)), ServiceKey: "shop",
	})
	var changed *genhighbay.BuildTargetChanged
	assert.ErrorAs(t, err, &changed)

	// A missing commit is named, the checked one or the one the service started from.
	missing := strings.Repeat("e", len(commit))
	for _, gone := range []struct {
		name         string
		commit, base string
		want         string
	}{
		{"checked commit", missing, base, "checked commit " + missing[:12] + "."},
		{"start", commit, missing, "the commit shop started from, " + missing[:12] + "."},
		{"both", missing, missing, "checked commit " + missing[:12] + " or the commit it started from"},
	} {
		unavailable := checked
		unavailable.Slices = slices.Clone(checked.Slices)
		unavailable.Slices[0].SliceCommit = gone.commit
		unavailable.BaseCommits = map[int]string{0: gone.base}
		saveProjectTargetFixture(t, cp, projectBuilds{Current: &unavailable})
		_, err = cp.ListServiceCommitFiles(user, list)
		assertRefused(t, err, "commit_unavailable")
		assert.ErrorContains(t, err, gone.want, gone.name)
	}
}
