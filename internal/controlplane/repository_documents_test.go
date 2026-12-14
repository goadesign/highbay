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
