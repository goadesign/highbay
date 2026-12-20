// These tests open committed Markdown through the browser and Architect APIs.
package controlplane

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbaytools "github.com/goadesign/highbay/gen/highbay/toolsets/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
)

// TestRepositoryDocuments reads the same committed names through Current design
// and the Architect's first tool call for a nested project with an invalid design.
func TestRepositoryDocuments(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	productionBuildGit(t, repo, "init", "--initial-branch=main")
	const prefix = "services/shop/"
	project := filepath.Join(repo, prefix)
	files := map[string]string{
		"ARCHITECTURE.md":            "# Repository architecture\n\nThe queue owns its entries.\n",
		"docs/overview.md":           "# Orders project overview\n",
		"docs/design/index.md":       "# Managed design\n",
		"internal/implementation.md": "# Outside the catalog\n",
		"design/broken.go":           "package design\nfunc (\n",
		"go.mod":                     "module example.com/orders\n\ngo 1.27\n",
	}
	for i := range 45 {
		files[fmt.Sprintf("docs/adr/%02d.md", i)] = "# Architecture decision\n"
	}
	staged := []string{"add", "--"}
	for name, text := range files {
		file := filepath.Join(project, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
		require.NoError(t, os.WriteFile(file, []byte(text), 0o600))
		staged = append(staged, prefix+name)
	}
	require.NoError(t, os.Mkdir(filepath.Join(repo, "docs"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "README.md"), []byte("# Repository readme\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs/overview.md"), []byte("# Repository overview\n"), 0o600))
	require.NoError(t, os.Symlink("../ARCHITECTURE.md", filepath.Join(project, "docs/link.md")))
	productionBuildGit(t, repo, append(staged, "README.md", "docs/overview.md", prefix+"docs/link.md")...)
	productionBuildGit(t, repo, "commit", "-m", "Commit existing docs and an invalid Goa design")
	require.NoError(t, os.WriteFile(filepath.Join(project, "ARCHITECTURE.md"), []byte("# Uncommitted words\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(project, "docs/new.md"), []byte("# Untracked\n"), 0o600))

	cp := newControlPlane(t, Options{WorkspaceDir: project})
	user := Principal{ID: cp.team.Owner, CallerID: "browser", Kind: CallerUser}
	guide := Principal{ID: cp.team.Owner, CallerID: "architect", Kind: CallerGuide}
	auth := fixtureCredentials(map[string]Principal{"user": user, "guide": guide})
	handler := NewHTTPHandler(cp, auth)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	snapshot, err := cp.GetStudioSnapshot(WithPrincipal(t.Context(), user), &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	assert.Equal(t, "failed", snapshot.RefreshState)
	require.NotNil(t, snapshot.RepositoryDocuments)
	paths := snapshot.RepositoryDocuments.Paths
	require.Len(t, paths, 47)
	assert.Equal(t, []string{"ARCHITECTURE.md", "docs/overview.md"}, paths[:2])
	assert.Equal(t, "listed", snapshot.RepositoryDocuments.State)
	assert.NotContains(t, snapshot.DesignDocs.MarkdownFiles, "ARCHITECTURE.md")
	require.NotNil(t, snapshot.RepositoryDocuments.Commit)
	commit := *snapshot.RepositoryDocuments.Commit
	review, err := cp.GetStudioSnapshot(WithPrincipal(t.Context(), guide), &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	assert.Nil(t, review.RepositoryDocuments, "the Architect gets its bounded list through get_brief")

	// Use the same first get_brief call the managed Architect receives.
	require.NoError(t, cp.cards.saveBrief(briefRecord{
		ChangeID: "change-docs", Owner: guide.ID, SubmissionKey: "change-docs",
		Brief: "Explain order delivery.", Attachments: []briefAttachment{}, SubmittedAt: time.Now().UTC(),
		Delivery: &briefDelivery{briefRepositoryScope: briefRepositoryScope{Commit: commit}, State: "queued"},
	}, nil))
	toolErr, raw := mcpToolCall(t, srv.URL, "guide", "get_brief", `{"change_id":"change-docs"}`)
	require.Empty(t, toolErr)
	brief, err := genhighbaytools.UnmarshalGetBriefResult(raw)
	require.NoError(t, err)
	require.NotNil(t, brief.RepositoryDocuments)
	window := brief.RepositoryDocuments
	require.NotNil(t, window.Catalog)
	require.NotNil(t, window.Catalog.Commit)
	assert.Equal(t, paths[:40], window.Catalog.Paths)
	assert.EqualValues(t, commit, *window.Catalog.Commit)
	assert.Equal(t, 7, window.Remaining)
	require.Len(t, window.Folders, 1)
	assert.Equal(t, "docs/adr", window.Folders[0].Folder)
	assert.Equal(t, 7, window.Folders[0].Count)
	assert.NotContains(t, string(raw), "The queue owns its entries.")

	read := func(token, commit, file string) *httptest.ResponseRecorder {
		t.Helper()
		query := url.Values{"commit": {commit}, "path": {file}}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/studio/repository-document?"+query.Encode(), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	response := read("user", string(commit), "ARCHITECTURE.md")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), "The queue owns its entries.")
	assert.NotContains(t, response.Body.String(), "Uncommitted words")
	overview := read("user", string(commit), "docs/overview.md")
	require.Equal(t, http.StatusOK, overview.Code, overview.Body.String())
	assert.Contains(t, overview.Body.String(), "Orders project overview")
	for _, file := range []string{"README.md", "go.mod", "internal/implementation.md", "docs/design/index.md", "docs/link.md", "docs/new.md"} {
		rejected := read("user", string(commit), file)
		assert.Equal(t, http.StatusNotFound, rejected.Code, "%s: %s", file, rejected.Body.String())
	}
	forbidden := read("guide", string(commit), "ARCHITECTURE.md")
	assert.Equal(t, http.StatusForbidden, forbidden.Code)
	require.NoError(t, os.WriteFile(filepath.Join(project, "docs/not-text.md"), []byte{0xff}, 0o600))
	productionBuildGit(t, repo, "add", "--", prefix+"ARCHITECTURE.md", prefix+"docs/not-text.md")
	productionBuildGit(t, repo, "commit", "-m", "Update architecture reference")
	assert.Equal(t, http.StatusConflict, read("user", string(commit), "ARCHITECTURE.md").Code)
	_, _, newer, err := currentProjectCommit(t.Context(), repo)
	require.NoError(t, err)
	assert.Equal(t, http.StatusUnprocessableEntity, read("user", newer, "docs/not-text.md").Code)
	toolErr, after := mcpToolCall(t, srv.URL, "guide", "get_brief", `{"change_id":"change-docs"}`)
	require.Empty(t, toolErr)
	reopened, err := genhighbaytools.UnmarshalGetBriefResult(after)
	require.NoError(t, err)
	assert.Equal(t, window, reopened.RepositoryDocuments, "the brief's saved scope pins the documents when HEAD moves")
}

// TestRevisionRepositoryDocument follows the exact saved baseline even after
// HEAD moves, and refuses a stale expected commit if the same revision's
// metadata changes. The nested project cannot read its parent's Markdown.
func TestRevisionRepositoryDocument(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	const nested = "services/shop/"
	project := filepath.Join(repo, nested)
	writeWorkspaceFiles(t, repo, map[string]string{
		"docs/guide.md":          "# Parent repository\n",
		nested + "docs/guide.md": "# First baseline\n",
		nested + "docs/bad.md":   string([]byte{0xff}),
		nested + "docs/large.md": strings.Repeat("a", 1024*1024+1),
		nested + "go.mod":        "module example.com/shop\n\ngo 1.27\n",
	})
	require.NoError(t, os.Symlink("guide.md", filepath.Join(project, "docs/link.md")))
	productionBuildGit(t, repo, "init", "--initial-branch=main")
	productionBuildGit(t, repo, "add", "--all")
	productionBuildGit(t, repo, "commit", "-m", "Commit the first repository reference")
	first := productionBuildGit(t, repo, "rev-parse", "HEAD")

	cp := newControlPlane(t, Options{WorkspaceDir: project})
	user := Principal{ID: cp.team.Owner, CallerID: "browser", Kind: CallerUser}
	guide := Principal{ID: cp.team.Owner, CallerID: "architect", Kind: CallerGuide}
	handler := NewHTTPHandler(cp, fixtureCredentials(map[string]Principal{"user": user, "guide": guide}))
	const change = "change-linked-docs"
	card := saveDraftSourceCardFixture(t, cp, change, map[string]string{
		"docs/design/index.md": "# Orders\n\n[Order guide](../guide.md)\n",
	})
	record, found, err := cp.cards.loadWorkflow(change)
	require.NoError(t, err)
	require.True(t, found)
	saveBaseline := func(commit string) {
		t.Helper()
		record.baselineCommit = commit
		record.madeFrom = &madeFromSnapshot{Start: madeFromStart{Write: 1, ProjectCommit: commit}}
		require.NoError(t, cp.cards.save(record))
	}
	read := func(token, revision, expected, file string) *httptest.ResponseRecorder {
		t.Helper()
		query := url.Values{"request_revision": {revision}, "expected_commit": {expected}, "path": {file}}
		req := httptest.NewRequestWithContext(
			t.Context(), http.MethodGet, "/changes/"+change+"/studio/repository-document?"+query.Encode(), nil,
		)
		req.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	readGuide := func(expected string) *httptest.ResponseRecorder {
		t.Helper()
		return read("user", card.RequestRevision, expected, "docs/guide.md")
	}
	assert.Equal(t, http.StatusNotFound, readGuide(first).Code, "an unpublished baseline cannot be requested by hash")
	saveBaseline(first)
	snapshot, err := cp.GetStudioSnapshot(WithPrincipal(t.Context(), user), &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &card.ChangeID, RequestRevision: &card.RequestRevision,
	})
	require.NoError(t, err)
	require.NotNil(t, snapshot.RepositoryDocumentCommit)
	assert.EqualValues(t, first, *snapshot.RepositoryDocumentCommit)
	assert.Nil(t, snapshot.RepositoryDocuments, "a saved design reads one linked file at a time")
	guideSnapshot, err := cp.GetStudioSnapshot(WithPrincipal(t.Context(), guide), &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &card.ChangeID, RequestRevision: &card.RequestRevision,
	})
	require.NoError(t, err)
	assert.Nil(t, guideSnapshot.RepositoryDocumentCommit)
	writeWorkspaceFiles(t, project, map[string]string{"docs/guide.md": "# Second baseline\n"})
	productionBuildGit(t, repo, "add", "--", nested+"docs/guide.md")
	productionBuildGit(t, repo, "commit", "-m", "Update the repository reference")
	second := productionBuildGit(t, repo, "rev-parse", "HEAD")
	firstRead := readGuide(first)
	require.Equal(t, http.StatusOK, firstRead.Code, firstRead.Body.String())
	assert.Contains(t, firstRead.Body.String(), "First baseline")
	assert.NotContains(t, firstRead.Body.String(), "Parent repository")
	assert.Equal(t, http.StatusConflict, readGuide(second).Code, "an expected commit cannot select a different object")
	assert.Equal(t, http.StatusForbidden, read("guide", card.RequestRevision, first, "docs/guide.md").Code)
	assert.Equal(t, http.StatusConflict, read("user", strings.Repeat("1", 64), first, "docs/guide.md").Code)
	for _, file := range []string{"docs/link.md", "docs/missing.md", "docs/design/index.md", "../README.md"} {
		assert.Equal(t, http.StatusNotFound, read("user", card.RequestRevision, first, file).Code, "%s", file)
	}
	for _, file := range []string{"docs/bad.md", "docs/large.md"} {
		assert.Equal(t, http.StatusUnprocessableEntity, read("user", card.RequestRevision, first, file).Code, "%s", file)
	}
	saveBaseline(second)
	assert.Equal(t, http.StatusConflict, readGuide(first).Code, "the same revision can have a refreshed baseline")
	secondRead := readGuide(second)
	require.Equal(t, http.StatusOK, secondRead.Code, secondRead.Body.String())
	assert.Contains(t, secondRead.Body.String(), "Second baseline")

	prior := record.revisionInForce()
	next := *record.card
	next.Summary = "Describe the second queue"
	next.RequestRevision, err = computeCanonicalRevision(&next, record.owner, record.designCommit)
	require.NoError(t, err)
	record.card = &next
	record.rememberDesign(prior)
	missing := strings.Repeat("a", 40)
	saveBaseline(missing)
	assert.Equal(t, http.StatusNotFound, read("user", next.RequestRevision, missing, "docs/guide.md").Code,
		"a missing saved object cannot fall back to HEAD")
	archived := readGuide(second)
	require.Equal(t, http.StatusOK, archived.Code, archived.Body.String())
	assert.Contains(t, archived.Body.String(), "Second baseline", "an archived revision keeps its own repository baseline")

	brief, found, err := cp.cards.loadBrief(change)
	require.NoError(t, err)
	require.True(t, found)
	parent, dev, ino, volume, err := openWorkspaceRootAndStat(repo)
	require.NoError(t, err)
	brief.Delivery = &briefDelivery{
		briefRepositoryScope: briefRepositoryScope{Commit: genhighbay.RepositoryCommit(second)},
		State:                "queued",
		DesignTarget: &adoptionTarget{
			Directory: parent, Device: dev, Inode: ino, VolumeID: volume,
			Class: repoclass.ClassGo, Commit: genhighbay.RepositoryCommit(second), Module: "example.com/gateway",
		},
	}
	require.NoError(t, cp.cards.replaceBriefManifest(brief))
	assert.Equal(t, http.StatusNotFound, readGuide(second).Code, "the same commit cannot authorize a different project folder")
}

// TestRepositoryDocumentWindowBounds checks both display budgets against JSON size.
func TestRepositoryDocumentWindowBounds(t *testing.T) {
	t.Parallel()
	full := &genhighbay.RepositoryDocumentCatalog{State: "listed"}
	for i := range 42 {
		full.Paths = append(full.Paths, fmt.Sprintf("docs/%02d-%s/doc.md", i, strings.Repeat("&", 110)))
	}
	window, err := repositoryDocumentWindow(full)
	require.NoError(t, err)
	assert.Equal(t, full.Paths[:6], window.Catalog.Paths)
	assert.Equal(t, 36, window.Remaining)
	require.Len(t, window.Folders, 2)
	assert.Equal(t, 34, window.RemainingFolders)
	paths, err := json.Marshal(window.Catalog.Paths)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(paths), briefDocumentPathBytes)
	folders, err := json.Marshal(window.Folders)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(folders), briefDocumentFolderBytes)
}
