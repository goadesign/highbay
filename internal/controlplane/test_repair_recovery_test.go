package controlplane

import (
	"os"
	"path/filepath"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRepairRecoversAcceptedWork checks the saved decisions that span a
// shutdown, including cleanup of a discarded copy with edits of its own.
func TestRepairRecoversAcceptedWork(t *testing.T) {
	for _, tc := range []struct {
		name    string
		state   genhighbay.TestRepairState
		want    genhighbay.TestRepairState
		restart bool
	}{
		{"preparation restarts", "preparing", "working", true},
		{"working agent restarts", "working", "working", true},
		{"unfinished check becomes interrupted", "checking", "interrupted", true},
		{"recorded discard completes", "discarding", "discarded", true},
		{"owner discards the working copy", "working", "discarded", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := realTempDir(t)
			require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/repair\n\ngo 1.27\n"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(repo, "service.go"), []byte("package repair\n"), 0o600))
			adoptionTestGit(t, repo, "init", "--initial-branch=main")
			adoptionTestGit(t, repo, "add", "go.mod", "service.go")
			adoptionTestGit(t, repo, "commit", "-m", "Starting Go module")
			team := &teamServiceFixture{}
			options := Options{
				CardsDir: t.TempDir(), WorkspaceDir: repo, ObserveWorkspace: ObserveLocalWorkspace,
				Team: &TeamBinding{Owner: "owner", Service: team},
			}
			cp := newControlPlane(t, options)
			user := WithPrincipal(t.Context(), Principal{ID: "owner", Kind: CallerUser})
			_, target, err := cp.inspectAdoption(user)
			require.NoError(t, err)
			repair := testRepairRecord{
				ID: genhighbay.TestRepairID(newOperationID()), Repo: repo, Target: target,
				TargetRef: "refs/heads/main", State: tc.state,
				Baseline: &genhighbay.BaselineCheck{
					OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "tests_failed",
				},
			}
			worktree := repair.worktree(cp.cards.dir)
			notes := filepath.Join(worktree, "worker-notes.txt")
			if tc.state != "preparing" {
				require.NoError(t, repair.checkout(cp.cards.dir).create(user, string(repair.Target.Commit)))
				require.NoError(t, os.WriteFile(notes, []byte("worker notes"), 0o600))
			}
			if tc.state == "checking" {
				adoptionTestGit(t, worktree, "add", "worker-notes.txt")
				adoptionTestGit(t, worktree, "commit", "-m", "One candidate")
				repair.Candidate = &genhighbay.RepairCandidate{
					Commit: genhighbay.RepositoryCommit(adoptionTestGit(t, worktree, "rev-parse", "HEAD")),
					ChangedFiles: []*genhighbay.RepairFileChange{{
						Path: "worker-notes.txt", Change: "added", Category: "production",
					}},
					CandidateCheck: &genhighbay.RepairCheck{
						OpID: newOperationID(), State: "running",
						FailedPackages: []*genhighbay.TestPackageFailure{}, BuildFailedPackages: []string{},
					},
				}
			}
			cp.mu.Lock()
			err = cp.cards.saveTestRepair(repair)
			cp.mu.Unlock()
			require.NoError(t, err)

			if tc.restart {
				require.NoError(t, cp.Close())
				cp = newControlPlane(t, options)
				cp.work.wait(checkWork)
			} else {
				_, err = cp.DiscardTestRepair(user, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID})
				require.NoError(t, err)
			}
			view, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			require.NotNil(t, view.TestRepair)
			assert.Equal(t, repair.ID, view.TestRepair.RepairID)
			assert.Equal(t, tc.want, view.TestRepair.State)
			assert.Equal(t, string(target.Commit), adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))

			switch tc.want {
			case "working":
				assert.Contains(t, team.calls, "start-repair:"+repair.workerHandle()+":"+worktree)
				if tc.state == "working" {
					raw, err := os.ReadFile(notes)
					require.NoError(t, err)
					assert.Equal(t, "worker notes", string(raw))
				}
			case "interrupted":
				require.NotNil(t, view.TestRepair.Candidate)
				assert.Equal(t, repair.Candidate.Commit, view.TestRepair.Candidate.Commit)
				assert.Equal(t, "interrupted", view.TestRepair.Candidate.CandidateCheck.State)
			case "discarded":
				assert.Contains(t, team.calls, "stop-repair:"+repair.workerHandle())
				_, err := os.Stat(worktree)
				assert.ErrorIs(t, err, os.ErrNotExist)
				ref, err := runGitRead(user, repo, "for-each-ref", "--format=%(refname)", "refs/heads/"+repair.branch())
				require.NoError(t, err)
				assert.Empty(t, ref)
			}
		})
	}
}
