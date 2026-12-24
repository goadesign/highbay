// This file proves Discover can page and open only files from its current finding.
package controlplane

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayclient "github.com/goadesign/highbay/gen/http/highbay/client"
)

// TestCommittedRepositoryFindingFiles exercises the same view, listing and
// read operations as Discover, against a nested selected module.
func TestCommittedRepositoryFindingFiles(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	module := filepath.Join(repo, "backend")
	files := map[string]string{
		"go.work":                   "go 1.27\nuse ./backend\n",
		"go.work.sum":               "",
		"backend/go.mod":            "module example.com/shop\n",
		"backend/shop.go":           "package shop\n",
		"backend/go.work":           "go 1.27\nuse .\n",
		"backend/go.work.sum":       "\x00",
		"backend/large/go.work.sum": strings.Repeat("a", gitReadMaxOutput+1),
	}
	warnings := make([]*genhighbay.RepositoryFindingPath, 0, 43)
	for i := range 43 {
		name := fmt.Sprintf("backend/gen/manual/source-%02d.go", i)
		files[name] = "package manual\n"
		warnings = append(warnings, &genhighbay.RepositoryFindingPath{
			Path: genhighbay.RepositoryFindingFilePath(name), Regular: true,
		})
	}
	writeTree(t, repo, files)
	require.NoError(t, os.Mkdir(filepath.Join(module, "link"), 0o700))
	require.NoError(t, os.Symlink("../shop.go", filepath.Join(module, "link", "go.work")))
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", ".")
	adoptionTestGit(t, repo, "commit", "-m", "Repository findings")
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))

	cp := newControlPlane(t, Options{WorkspaceDir: module, ObserveWorkspace: ObserveLocalWorkspace})
	principal := Principal{ID: cp.team.Owner, Kind: CallerUser}
	owner := WithPrincipal(t.Context(), principal)
	server := httptest.NewServer(NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
		return principal, nil
	}))
	t.Cleanup(server.Close)
	transport := genhighbayclient.NewClient(
		"http", strings.TrimPrefix(server.URL, "http://"), server.Client(),
		goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil,
	)
	client := &genhighbay.Client{
		GetWorkspaceEndpoint:               transport.GetWorkspace(),
		ListRepositoryFindingFilesEndpoint: transport.ListRepositoryFindingFiles(),
		GetRepositoryFindingFileEndpoint:   transport.GetRepositoryFindingFile(),
	}

	// The advisory and blocking files retain the exact order the UI previews.
	view, err := client.GetWorkspace(owner)
	require.NoError(t, err)
	workspace := findingFileSummary(t, view, "go_work_present")
	assert.Equal(t, []*genhighbay.RepositoryFindingPath{
		{Path: "backend/go.work", Regular: true},
		{Path: "backend/go.work.sum", Regular: true},
		{Path: "backend/large/go.work.sum", Regular: true},
		{Path: "backend/link/go.work", Regular: false},
		{Path: "go.work", Regular: true},
	}, workspace.Preview)
	assert.Equal(t, 6, workspace.Total)
	fullWorkspace, err := client.ListRepositoryFindingFiles(owner, &genhighbay.ListRepositoryFindingFilesPayload{
		Selection: workspace.Selection,
	})
	require.NoError(t, err)
	require.Len(t, fullWorkspace.Files, 6)
	assert.Equal(t, workspace.Preview, fullWorkspace.Files[:5])
	assert.Equal(t, &genhighbay.RepositoryFindingPath{Path: "go.work.sum", Regular: true}, fullWorkspace.Files[5])
	warning := findingFileSummary(t, view, "unmarked_gen_files")
	assert.Equal(t, warnings[:5], warning.Preview)
	assert.Equal(t, len(warnings), warning.Total)
	first, err := client.ListRepositoryFindingFiles(owner, &genhighbay.ListRepositoryFindingFilesPayload{
		Selection: warning.Selection,
	})
	require.NoError(t, err)
	require.NotNil(t, first.NextCursor)
	assert.Equal(t, warnings[:adoptionFilePageSize], first.Files)
	assert.Equal(t, len(warnings), first.Total)
	assert.Zero(t, first.Offset)
	assert.Nil(t, first.PreviousCursor)
	second, err := client.ListRepositoryFindingFiles(owner, &genhighbay.ListRepositoryFindingFilesPayload{
		Selection: warning.Selection, Cursor: first.NextCursor,
	})
	require.NoError(t, err)
	assert.Equal(t, adoptionFilePageSize, second.Offset)
	assert.Equal(t, warnings[adoptionFilePageSize:2*adoptionFilePageSize], second.Files)
	back, err := client.ListRepositoryFindingFiles(owner, &genhighbay.ListRepositoryFindingFilesPayload{
		Selection: warning.Selection, Cursor: second.PreviousCursor,
	})
	require.NoError(t, err)
	assert.Equal(t, first, back)
	match, err := client.ListRepositoryFindingFiles(owner, &genhighbay.ListRepositoryFindingFilesPayload{
		Selection: warning.Selection, Query: new("SOURCE-42.GO"),
	})
	require.NoError(t, err)
	assert.Equal(t, &genhighbay.RepositoryFindingFilePage{Files: warnings[42:], Total: 1}, match)
	empty, err := client.ListRepositoryFindingFiles(owner, &genhighbay.ListRepositoryFindingFilesPayload{
		Selection: warning.Selection, Query: new("absent"),
	})
	require.NoError(t, err)
	assert.Equal(t, &genhighbay.RepositoryFindingFilePage{Files: []*genhighbay.RepositoryFindingPath{}}, empty)
	link, err := client.ListRepositoryFindingFiles(owner, &genhighbay.ListRepositoryFindingFilesPayload{
		Selection: workspace.Selection, Query: new("LINK/GO.WORK"),
	})
	require.NoError(t, err)
	assert.Equal(t, &genhighbay.RepositoryFindingFilePage{Files: workspace.Preview[3:4], Total: 1}, link)
	manual, err := client.GetRepositoryFindingFile(owner, &genhighbay.GetRepositoryFindingFilePayload{
		Selection: warning.Selection, Path: warnings[42].Path,
	})
	require.NoError(t, err)
	manualText, ok := manual.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, "package manual\n", string(manualText))
	_, err = client.ListRepositoryFindingFiles(owner, &genhighbay.ListRepositoryFindingFilesPayload{
		Selection: workspace.Selection, Cursor: first.NextCursor,
	})
	assert.Equal(t, "unprocessable", goaErrorName(err))
	_, err = client.ListRepositoryFindingFiles(owner, &genhighbay.ListRepositoryFindingFilesPayload{
		Selection: warning.Selection, Query: new("manual"), Cursor: first.NextCursor,
	})
	assert.Equal(t, "unprocessable", goaErrorName(err))

	// Edited local copies and a committed symlink never supply committed text.
	writeTree(t, repo, map[string]string{"go.work": "local copy\n", "backend/go.work": "other local copy\n"})
	for _, path := range []genhighbay.RepositoryFindingFilePath{"go.work", "backend/go.work", "go.work.sum"} {
		file, err := client.GetRepositoryFindingFile(owner, &genhighbay.GetRepositoryFindingFilePayload{
			Selection: workspace.Selection, Path: path,
		})
		require.NoError(t, err)
		version, ok := file.Version.AsCommitted()
		require.True(t, ok)
		assert.Equal(t, commit, version)
		text, ok := file.Content.AsText()
		require.True(t, ok)
		assert.Equal(t, files[string(path)], string(text))
	}
	for path, reason := range map[genhighbay.RepositoryFindingFilePath]genhighbay.SourceTextOmission{
		"backend/go.work.sum": "non_text", "backend/large/go.work.sum": "too_large",
	} {
		file, err := client.GetRepositoryFindingFile(owner, &genhighbay.GetRepositoryFindingFilePayload{
			Selection: workspace.Selection, Path: path,
		})
		require.NoError(t, err)
		omitted, ok := file.Content.AsOmitted()
		assert.True(t, ok)
		assert.Equal(t, reason, omitted)
	}
	for _, path := range []genhighbay.RepositoryFindingFilePath{"backend/link/go.work", warnings[0].Path} {
		_, err := client.GetRepositoryFindingFile(owner, &genhighbay.GetRepositoryFindingFilePayload{
			Selection: workspace.Selection, Path: path,
		})
		require.ErrorContains(t, err, "does not name")
	}
	_, err = client.GetRepositoryFindingFile(owner, &genhighbay.GetRepositoryFindingFilePayload{
		Selection: workspace.Selection, Path: "../go.work",
	})
	require.ErrorContains(t, err, "valid repository finding file path")

	adoptionTestGit(t, repo, "add", "go.work")
	adoptionTestGit(t, repo, "commit", "-m", "Change workspace file")
	_, err = client.GetRepositoryFindingFile(owner, &genhighbay.GetRepositoryFindingFilePayload{
		Selection: workspace.Selection, Path: "go.work",
	})
	require.ErrorContains(t, err, "select Check again")
	_, err = client.ListRepositoryFindingFiles(owner, &genhighbay.ListRepositoryFindingFilesPayload{
		Selection: warning.Selection, Cursor: first.NextCursor,
	})
	require.ErrorContains(t, err, "select Check again")
}

// TestLocalRepositoryFindingFiles checks that the pre-commit reader cannot
// leave the selected folder even when an authorized entry changes during a read.
func TestLocalRepositoryFindingFiles(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	module := filepath.Join(repo, "backend")
	writeTree(t, repo, map[string]string{
		"go.work":                "outside the selected module\n",
		"backend/go.mod":         "module example.com/shop\n",
		"backend/shop.go":        "package shop\n",
		"backend/go.work":        "go 1.27\n",
		"backend/go.work.sum":    "",
		"backend/nested/go.work": "go 1.27\n",
		"backend/vendor/go.work": "unrelated local file\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	var replaceFile bool
	cp := newControlPlane(t, Options{
		WorkspaceDir: module,
		ObserveWorkspace: func(ctx context.Context, dir string) (WorkspaceObservation, error) {
			observation, err := ObserveLocalWorkspace(ctx, dir)
			if err == nil && replaceFile {
				replaceFile = false
				dir := filepath.Join(module, "nested")
				require.NoError(t, os.Rename(dir, filepath.Join(repo, "nested.saved")))
				require.NoError(t, os.Symlink("vendor", dir))
			}
			return observation, err
		},
	})
	owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	files := findingFileSummary(t, view, "go_work_present")
	assert.Equal(t, []*genhighbay.RepositoryFindingPath{
		{Path: "go.work", Regular: true}, {Path: "go.work.sum", Regular: true},
		{Path: "nested/go.work", Regular: true},
	}, files.Preview)
	writeTree(t, module, map[string]string{"go.work": "go 1.27\nuse .\n"})
	read, err := cp.GetRepositoryFindingFile(owner, &genhighbay.GetRepositoryFindingFilePayload{
		Selection: files.Selection, Path: "go.work",
	})
	require.NoError(t, err)
	_, local := read.Version.AsLocal()
	assert.True(t, local)
	text, ok := read.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, "go 1.27\nuse .\n", string(text))

	replaceFile = true
	_, err = cp.GetRepositoryFindingFile(owner, &genhighbay.GetRepositoryFindingFilePayload{
		Selection: files.Selection, Path: "nested/go.work",
	})
	require.ErrorContains(t, err, "could not read the selected file")
	view, err = cp.GetWorkspace(owner)
	require.NoError(t, err)
	current := findingFileSummary(t, view, "go_work_present")
	assert.Equal(t, []*genhighbay.RepositoryFindingPath{
		{Path: "go.work", Regular: true}, {Path: "go.work.sum", Regular: true},
	}, current.Preview)
	read, err = cp.GetRepositoryFindingFile(owner, &genhighbay.GetRepositoryFindingFilePayload{
		Selection: current.Selection, Path: "go.work.sum",
	})
	require.NoError(t, err)
	text, ok = read.Content.AsText()
	assert.True(t, ok)
	assert.Empty(t, text)

	// A leaf changing kind invalidates its old selection and stays visible as text.
	leaf := filepath.Join(module, "go.work")
	require.NoError(t, os.Remove(leaf))
	require.NoError(t, os.Symlink("go.work.sum", leaf))
	_, err = cp.GetRepositoryFindingFile(owner, &genhighbay.GetRepositoryFindingFilePayload{
		Selection: current.Selection, Path: "go.work",
	})
	require.ErrorContains(t, err, "select Check again")
	view, err = cp.GetWorkspace(owner)
	require.NoError(t, err)
	current = findingFileSummary(t, view, "go_work_present")
	assert.Equal(t, []*genhighbay.RepositoryFindingPath{
		{Path: "go.work", Regular: false}, {Path: "go.work.sum", Regular: true},
	}, current.Preview)
	_, err = cp.GetRepositoryFindingFile(owner, &genhighbay.GetRepositoryFindingFilePayload{
		Selection: current.Selection, Path: "go.work",
	})
	require.ErrorContains(t, err, "does not name a regular file")

	adoptionTestGit(t, repo, "add", ".")
	adoptionTestGit(t, repo, "commit", "-m", "Record first commit")
	_, err = cp.GetRepositoryFindingFile(owner, &genhighbay.GetRepositoryFindingFilePayload{
		Selection: current.Selection, Path: "go.work.sum",
	})
	require.ErrorContains(t, err, "select Check again")
}

// findingFileSummary gets the selection exactly as the Discover page does.
func findingFileSummary(
	t *testing.T, view *genhighbay.WorkspaceOverview, code string,
) *genhighbay.RepositoryFindingFileSummary {
	t.Helper()
	require.NotNil(t, view.Adoption)
	findings := view.Adoption.Repository.Findings
	index := slices.IndexFunc(findings, func(f *genhighbay.RepositoryFinding) bool {
		return string(f.Code) == code
	})
	require.NotEqual(t, -1, index, "missing repository finding %s", code)
	files, ok := findings[index].Files.AsListed()
	require.True(t, ok, "repository finding %s supplies files", code)
	return files
}
