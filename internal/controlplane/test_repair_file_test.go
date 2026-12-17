package controlplane

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayclient "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
)

// TestGetTestRepairFileReadsSavedLeaves opens listed files from the saved
// revisions after the original checkout no longer contains the module.
func TestGetTestRepairFileReadsSavedLeaves(t *testing.T) {
	repo := realTempDir(t)
	module := filepath.Join(repo, "backend")
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Empty repository")
	empty := adoptionTestGit(t, repo, "rev-parse", "HEAD")
	writeTree(t, repo, map[string]string{
		"README.md":               "unlisted sibling\n",
		"backend/go.mod":          "module example.com/service\n",
		"backend/weird [file].go": "package service\n// before\n",
		"backend/weird f.go":      "package service\n",
		"backend/replaced":        "old leaf\n",
		"backend/mode":            "same text\n",
		"backend/patch-limit":     strings.Repeat("short line\n", maxCheckMessageBytes/8),
	})
	adoptionTestGit(t, repo, "add", "README.md", "backend")
	adoptionTestGit(t, repo, "commit", "-m", "Starting module")
	base := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	adoptionTestGit(t, repo, "rm", "backend/replaced")
	writeTree(t, module, map[string]string{
		"weird [file].go": "package service\n// after\n",
		"replaced/child":  "new leaf",
		"binary":          "text\x00and more",
		"large":           strings.Repeat("L", gitReadMaxOutput+1),
		"patch-limit":     strings.Repeat("changed line\n", maxCheckMessageBytes/8),
	})
	require.NoError(t, os.Symlink("weird f.go", filepath.Join(module, "link")))
	adoptionTestGit(t, repo, "--literal-pathspecs", "add",
		"backend/weird [file].go", "backend/replaced/child", "backend/binary", "backend/large",
		"backend/patch-limit", "backend/link")
	require.NoError(t, os.Chmod(filepath.Join(module, "mode"), 0o755))
	adoptionTestGit(t, repo, "update-index", "--chmod=+x", "backend/mode")
	adoptionTestGit(t, repo, "commit", "-m", "Candidate module")
	candidate := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	files, err := isolatedCommitChanges(t.Context(), repo, "backend", base, candidate)
	require.NoError(t, err)
	adoptionTestGit(t, repo, "switch", "--detach", empty)
	require.NoDirExists(t, module)

	cp := newControlPlane(t, Options{})
	cp.checkWorkDir = t.TempDir()
	repair := testRepairRecord{
		ID: genhighbay.TestRepairID(newOperationID()), Repo: repo, Prefix: "backend",
		TargetRef: "refs/heads/main", State: "working",
		Target: adoptionTarget{
			Directory: module, Device: 1, Inode: 1, Commit: base, Module: "example.com/service",
		},
		Baseline: &genhighbay.BaselineCheck{
			OpID: newOperationID(), State: "tests_failed", Commit: base, ModulePath: "example.com/service",
		},
	}
	repair = repair.withCandidateCheck(candidate, files)
	repair.State, repair.Candidate.CandidateCheck.State = "ready_for_approval", "passed"
	require.NoError(t, cp.cards.saveTestRepair(repair))
	principal := Principal{ID: cp.team.Owner, Kind: CallerUser}
	owner := WithPrincipal(t.Context(), principal)
	server := httptest.NewServer(NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
		return principal, nil
	}))
	defer server.Close()
	transport := genhighbayclient.NewClient("http", strings.TrimPrefix(server.URL, "http://"),
		server.Client(), goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	client := &genhighbay.Client{GetTestRepairFileEndpoint: transport.GetTestRepairFile()}

	for _, tt := range []struct {
		path, change, before, after, lines, omission string
	}{
		{"weird [file].go", "modified", "regular", "regular", "-// before\n+// after\n", ""},
		{"replaced", "deleted", "regular", "absent", "-old leaf\n", ""},
		{"replaced/child", "added", "absent", "regular", "+new leaf\n\\ No newline at end of file\n", ""},
		{"mode", "modified", "regular", "executable", "", "metadata_only"},
		{"binary", "added", "absent", "regular", "", "non_text"},
		{"link", "added", "absent", "symlink", "", "non_text"},
		{"large", "added", "absent", "regular", "", "too_large"},
		{"patch-limit", "modified", "regular", "regular", "", "too_large"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			result, err := client.GetTestRepairFile(owner, &genhighbay.GetTestRepairFilePayload{
				RepairID: repair.ID, CandidateCommit: candidate, Path: tt.path,
			})
			require.NoError(t, err)
			assert.Equal(t, repair.ID, result.RepairID)
			assert.Equal(t, base, result.BaseCommit)
			assert.Equal(t, candidate, result.CandidateCommit)
			assert.Equal(t, tt.path, result.Path)
			assert.Equal(t, tt.change, result.Change)
			assert.Equal(t, tt.before, string(result.BeforeKind))
			assert.Equal(t, tt.after, string(result.AfterKind))
			if tt.omission != "" {
				omission, ok := result.Content.AsOmitted()
				assert.True(t, ok)
				assert.Equal(t, tt.omission, string(omission))
				return
			}
			patch, ok := result.Content.AsPatch()
			require.True(t, ok)
			assert.True(t, strings.HasPrefix(string(patch), "@@ "))
			assert.Contains(t, string(patch), tt.lines)
			assert.NotContains(t, string(patch), "unlisted sibling")
			if tt.path == "replaced" {
				assert.NotContains(t, string(patch), "new leaf")
			}
		})
	}
	for _, tt := range []struct {
		path    string
		commit  genhighbay.RepositoryCommit
		refusal string
	}{
		{"go.mod", candidate, "not_found"},
		{"weird f.go", candidate, "not_found"},
		{"../README.md", candidate, "unprocessable"},
		{"replaced", base, "conflict"},
	} {
		result, err := cp.GetTestRepairFile(owner, &genhighbay.GetTestRepairFilePayload{
			RepairID: repair.ID, CandidateCommit: tt.commit, Path: tt.path,
		})
		assert.Nil(t, result)
		assert.Equal(t, tt.refusal, goaErrorName(err), tt.path)
	}
	worker := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerTestRepair})
	result, err := cp.GetTestRepairFile(worker, &genhighbay.GetTestRepairFilePayload{
		RepairID: repair.ID, CandidateCommit: candidate, Path: "replaced",
	})
	assert.Nil(t, result)
	assert.Equal(t, "forbidden", goaErrorName(err))

	// Losing the repository prevents direct access while the check's saved
	// output is still readable. The checkout was already absent on success.
	checkDir := filepath.Join(cp.checkWorkDir, repair.Candidate.CandidateCheck.OpID)
	require.NoError(t, os.MkdirAll(checkDir, 0o700))
	require.NoError(t, captureRepositoryDiff(t.Context(), repo, string(base), string(candidate), checkDir))
	require.NoError(t, os.Rename(repo, filepath.Join(realTempDir(t), "repository")))
	result, err = client.GetTestRepairFile(owner, &genhighbay.GetTestRepairFilePayload{
		RepairID: repair.ID, CandidateCommit: candidate, Path: "replaced",
	})
	assert.Nil(t, result)
	assert.Equal(t, "unavailable", goaErrorName(err))
	diff, err := cp.GetTestRepairDiff(owner, &genhighbay.GetTestRepairDiffPayload{RepairID: repair.ID})
	require.NoError(t, err)
	assert.Equal(t, candidate, diff.CandidateCommit)
	assert.NotEmpty(t, diff.Text)
}

// TestRepositoryDiffRefusesCursorFromReplacedCheck keeps a retry of the same
// commit from attaching a new artifact's bytes to an already opened diff.
func TestRepositoryDiffRefusesCursorFromReplacedCheck(t *testing.T) {
	cp := newControlPlane(t, Options{})
	cp.checkWorkDir = t.TempDir()
	firstOp, secondOp := newOperationID(), newOperationID()
	for op, line := range map[string]string{firstOp: "-before\n", secondOp: "+after\n"} {
		evidence := filepath.Join(cp.checkWorkDir, op)
		writeTree(t, evidence, map[string]string{testRepairDiffFile: strings.Repeat(line, maxCheckMessageBytes)})
	}
	commit := genhighbay.RepositoryCommit(strings.Repeat("a", 40))
	key := newOperationID() + "-" + string(commit)
	first, err := cp.readRepositoryDiff(firstOp, key, commit, nil)
	require.NoError(t, err)
	require.NotNil(t, first.NextCursor)
	assert.True(t, strings.HasPrefix(first.Text, "-before\n"))
	next, err := cp.readRepositoryDiff(firstOp, key, commit, first.NextCursor)
	require.NoError(t, err)
	assert.NotEmpty(t, next.Text)

	stale, err := cp.readRepositoryDiff(secondOp, key, commit, first.NextCursor)
	assert.Nil(t, stale)
	assert.Equal(t, "unprocessable", goaErrorName(err))
	savedWithoutCheck := encodeCursor(key, int64(len(first.Text)))
	stale, err = cp.readRepositoryDiff(secondOp, key, commit, &savedWithoutCheck)
	assert.Nil(t, stale)
	assert.Equal(t, "unprocessable", goaErrorName(err))

	reopened, err := cp.readRepositoryDiff(secondOp, key, commit, nil)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(reopened.Text, "+after\n"))
}
