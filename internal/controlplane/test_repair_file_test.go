package controlplane

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	const laterLines = "// unchanged 1\n// unchanged 2\n// unchanged 3\n// unchanged 4\n// far from the change\n"
	writeTree(t, repo, map[string]string{
		"README.md":               "unlisted sibling\n",
		"backend/go.mod":          "module example.com/service\n",
		"backend/weird [file].go": "package service\n// before\n" + laterLines,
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
		"weird [file].go": "package service\n// after\n" + laterLines,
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
	client := &genhighbay.Client{
		GetWorkspaceEndpoint:            transport.GetWorkspace(),
		GetTestRepairDiffEndpoint:       transport.GetTestRepairDiff(),
		GetTestRepairFileEndpoint:       transport.GetTestRepairFile(),
		GetTestRepairFileSourceEndpoint: transport.GetTestRepairFileSource(),
	}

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
			assert.NotContains(t, string(patch), "far from the change")
			if tt.path == "replaced" {
				assert.NotContains(t, string(patch), "new leaf")
			}
		})
	}
	t.Run("complete source at the recorded version", func(t *testing.T) {
		for _, item := range []struct {
			path, text, omitted string
			commit              genhighbay.RepositoryCommit
		}{
			{"weird [file].go", "package service\n// after\n" + laterLines, "", candidate},
			{"replaced", "old leaf\n", "", base},
			{"replaced/child", "new leaf", "", candidate},
			{"binary", "", "non_text", candidate},
			{"link", "", "non_text", candidate},
			{"large", "", "too_large", candidate},
		} {
			result, err := client.GetTestRepairFileSource(owner, &genhighbay.GetTestRepairFileSourcePayload{
				RepairID: repair.ID, CandidateCommit: candidate, Path: item.path,
			})
			require.NoError(t, err, item.path)
			assert.Equal(t, item.commit, result.Commit, item.path)
			assert.Equal(t, item.path, result.Path)
			if item.omitted != "" {
				omitted, ok := result.Content.AsOmitted()
				assert.True(t, ok, item.path)
				assert.Equal(t, item.omitted, string(omitted), item.path)
				continue
			}
			body, ok := result.Content.AsText()
			assert.True(t, ok, item.path)
			assert.Equal(t, item.text, string(body), item.path)
		}
	})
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
		source, err := cp.GetTestRepairFileSource(owner, &genhighbay.GetTestRepairFileSourcePayload{
			RepairID: repair.ID, CandidateCommit: tt.commit, Path: tt.path,
		})
		assert.Nil(t, source)
		assert.Equal(t, tt.refusal, goaErrorName(err), tt.path)
	}
	worker := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerTestRepair})
	result, err := cp.GetTestRepairFile(worker, &genhighbay.GetTestRepairFilePayload{
		RepairID: repair.ID, CandidateCommit: candidate, Path: "replaced",
	})
	assert.Nil(t, result)
	assert.Equal(t, "forbidden", goaErrorName(err))
	source, err := cp.GetTestRepairFileSource(worker, &genhighbay.GetTestRepairFileSourcePayload{
		RepairID: repair.ID, CandidateCommit: candidate, Path: "replaced",
	})
	assert.Nil(t, source)
	assert.Equal(t, "forbidden", goaErrorName(err))

	t.Run("timeout before metadata", func(t *testing.T) {
		ready := blockRepairFileGit(t, "rev-parse")
		result, err := cp.readSavedRepairFile(owner, &genhighbay.GetTestRepairFilePayload{
			RepairID: repair.ID, CandidateCommit: candidate, Path: "replaced",
		}, 2*time.Second)
		require.FileExists(t, ready, "the repository lookup must begin before the deadline")
		assert.Nil(t, result)
		assert.Equal(t, "unavailable", goaErrorName(err))
		require.ErrorContains(t, err, "lookup timed out; open the saved diff")
	})
	t.Run("timeout after metadata", func(t *testing.T) {
		ready := blockRepairFileGit(t, "cat-file")
		result, err := cp.readSavedRepairFile(owner, &genhighbay.GetTestRepairFilePayload{
			RepairID: repair.ID, CandidateCommit: candidate, Path: "replaced",
		}, 2*time.Second)
		require.FileExists(t, ready, "the content read must begin after resolving both file versions")
		require.NoError(t, err)
		assert.Equal(t, genhighbay.RepairFileKind("regular"), result.BeforeKind)
		assert.Equal(t, genhighbay.RepairFileKind("absent"), result.AfterKind)
		omission, ok := result.Content.AsOmitted()
		require.True(t, ok)
		assert.Equal(t, genhighbay.RepairDiffOmission("timed_out"), omission)
	})

	// The owner can read the whole patch as soon as its capture completes.
	// Publishing it changes the workspace version even while the check runs.
	repair.State, repair.Candidate.CandidateCheck.State = "checking", "running"
	require.NoError(t, cp.cards.saveTestRepair(repair))
	before, err := client.GetWorkspace(owner, &genhighbay.GetWorkspacePayload{})
	require.NoError(t, err)
	require.NotNil(t, before.TestRepair)
	assert.False(t, before.TestRepair.DiffAvailable)
	diffRequest := &genhighbay.GetTestRepairDiffPayload{RepairID: repair.ID}
	_, err = client.GetTestRepairDiff(owner, diffRequest)
	assert.Equal(t, "unavailable", goaErrorName(err))
	checkDir := filepath.Join(cp.checkWorkDir, repair.Candidate.CandidateCheck.OpID)
	require.NoError(t, os.MkdirAll(checkDir, 0o700))
	require.NoError(t, captureRepositoryDiff(t.Context(), repo, string(base), string(candidate), openTestEvidenceRoot(t, checkDir)))
	wait, err := cp.WaitForChanges(owner, &genhighbay.WaitForChangesPayload{Since: before.Version})
	require.NoError(t, err)
	assert.NotEqual(t, before.Version, wait.Version)
	view, err := client.GetWorkspace(owner, &genhighbay.GetWorkspacePayload{})
	require.NoError(t, err)
	assert.Equal(t, wait.Version, view.Version)
	require.NotNil(t, view.TestRepair)
	assert.True(t, view.TestRepair.DiffAvailable)
	assert.Equal(t, "running", view.TestRepair.Candidate.CandidateCheck.State)
	_, approvable := view.TestRepair.Approval.AsAvailable()
	assert.False(t, approvable)

	// Losing the repository prevents individual reads while the saved patch
	// remains available. The checkout was already absent before this read.
	require.NoError(t, os.Rename(repo, filepath.Join(realTempDir(t), "repository")))
	result, err = client.GetTestRepairFile(owner, &genhighbay.GetTestRepairFilePayload{
		RepairID: repair.ID, CandidateCommit: candidate, Path: "replaced",
	})
	assert.Nil(t, result)
	assert.Equal(t, "unavailable", goaErrorName(err))
	source, err = client.GetTestRepairFileSource(owner, &genhighbay.GetTestRepairFileSourcePayload{
		RepairID: repair.ID, CandidateCommit: candidate, Path: "replaced",
	})
	assert.Nil(t, source)
	assert.Equal(t, "unavailable", goaErrorName(err))
	diff, err := client.GetTestRepairDiff(owner, diffRequest)
	require.NoError(t, err)
	assert.Equal(t, candidate, diff.CandidateCommit)
	assert.Equal(t, repair.Candidate.CandidateCheck.OpID, diff.CheckOpID)
	assert.Equal(t, "backend", diff.ModuleDirectory, "the owner's view strips this folder from the diff's repository paths")
	assert.Equal(t, "exact", diff.FileHeadings)
	assert.NotEmpty(t, diff.Text)
	// The page names a saved module folder exactly as Git does.
	repair.Prefix = `back\end`
	require.NoError(t, cp.cards.saveTestRepair(repair))
	diff, err = client.GetTestRepairDiff(owner, diffRequest)
	require.NoError(t, err)
	assert.Equal(t, `back\end`, diff.ModuleDirectory)

	repair.State = "discarding"
	require.NoError(t, cp.cards.saveTestRepair(repair))
	_, err = client.GetTestRepairDiff(owner, diffRequest)
	assert.Equal(t, "not_found", goaErrorName(err))
}

// blockRepairFileGit stalls only the given Git subcommand so the read reaches
// the chosen phase before its operation deadline stops the process.
func blockRepairFileGit(t *testing.T, subcommand string) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)
	stub := t.TempDir()
	ready := filepath.Join(stub, "started")
	script := `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "$HIGHBAY_TEST_REPAIR_GIT_SUBCOMMAND" ]; then
    : > "$HIGHBAY_TEST_REPAIR_GIT_STARTED"
    exec sleep 30
  fi
done
exec "$HIGHBAY_TEST_REPAIR_REAL_GIT" "$@"
`
	require.NoError(t, os.WriteFile(filepath.Join(stub, "git"), []byte(script), 0o700))
	t.Setenv("HIGHBAY_TEST_REPAIR_REAL_GIT", realGit)
	t.Setenv("HIGHBAY_TEST_REPAIR_GIT_SUBCOMMAND", subcommand)
	t.Setenv("HIGHBAY_TEST_REPAIR_GIT_STARTED", ready)
	t.Setenv("PATH", stub+string(os.PathListSeparator)+os.Getenv("PATH"))
	return ready
}

// TestRepositoryDiffRefusesCursorFromReplacedCheck keeps a retry of the same
// commit from attaching a new artifact's bytes to an already opened diff.
func TestRepositoryDiffRefusesCursorFromReplacedCheck(t *testing.T) {
	cp := newControlPlane(t, Options{})
	cp.checkWorkDir = t.TempDir()
	firstOp, secondOp := newOperationID(), newOperationID()
	for op, line := range map[string]string{firstOp: "-before\n", secondOp: "+after\n"} {
		evidence := filepath.Join(cp.checkWorkDir, op)
		writeTree(t, evidence, map[string]string{repositoryDiffFile: strings.Repeat(line, maxCheckMessageBytes)})
	}
	commit := genhighbay.RepositoryCommit(strings.Repeat("a", 40))
	key := newOperationID() + "-" + string(commit)
	first, err := cp.readRepositoryDiff(firstOp, key, "", commit, nil)
	require.NoError(t, err)
	require.NotNil(t, first.NextCursor)
	assert.True(t, strings.HasPrefix(first.Text, "-before\n"))
	assert.Equal(t, firstOp, first.CheckOpID)
	next, err := cp.readRepositoryDiff(firstOp, key, "", commit, first.NextCursor)
	require.NoError(t, err)
	assert.NotEmpty(t, next.Text)
	assert.Equal(t, first.CheckOpID, next.CheckOpID)

	stale, err := cp.readRepositoryDiff(secondOp, key, "", commit, first.NextCursor)
	assert.Nil(t, stale)
	assert.Equal(t, "unprocessable", goaErrorName(err))
	savedWithoutCheck := encodeCursor(key, int64(len(first.Text)))
	stale, err = cp.readRepositoryDiff(secondOp, key, "", commit, &savedWithoutCheck)
	assert.Nil(t, stale)
	assert.Equal(t, "unprocessable", goaErrorName(err))

	reopened, err := cp.readRepositoryDiff(secondOp, key, "", commit, nil)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(reopened.Text, "+after\n"))
	assert.Equal(t, secondOp, reopened.CheckOpID)
}

// TestRepositoryDiffNamesItsFormatAndModuleFolder keeps a diff an earlier
// build saved readable while only the fixed format's headings name files,
// and names the saved module folder exactly as Git does, a backslash included.
func TestRepositoryDiffNamesItsFormatAndModuleFolder(t *testing.T) {
	cp := newControlPlane(t, Options{})
	cp.checkWorkDir = t.TempDir()
	commit := genhighbay.RepositoryCommit(strings.Repeat("a", 40))
	for _, tc := range []struct {
		name, prefix, module, headings, text string
		saved                                map[string]string
	}{
		{"fixed format at the repository root", "", ".", "exact", "fixed\n",
			map[string]string{repositoryDiffFile: "fixed\n"}},
		{"earlier build's diff in a folder with a backslash", `svc\v2`, `svc\v2`, "unproven", "earlier\n",
			map[string]string{unprovenDiffFile: "earlier\n"}},
		{"fixed format beside an earlier diff", "svc", "svc", "exact", "fixed\n",
			map[string]string{repositoryDiffFile: "fixed\n", unprovenDiffFile: "earlier\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := newOperationID()
			writeTree(t, filepath.Join(cp.checkWorkDir, op), tc.saved)
			page, err := cp.readRepositoryDiff(op, newOperationID()+"-"+string(commit), tc.prefix, commit, nil)
			require.NoError(t, err)
			assert.Equal(t, tc.module, page.ModuleDirectory)
			assert.Equal(t, tc.headings, page.FileHeadings)
			assert.Equal(t, tc.text, page.Text)
		})
	}
}
