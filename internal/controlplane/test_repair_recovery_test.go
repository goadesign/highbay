package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/verify/candidate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRepairRetainsFindingsAfterCheckTimeout verifies that an unfinished check
// preserves the tests Go did report, without authorizing approval after reopen.
func TestRepairRetainsFindingsAfterCheckTimeout(t *testing.T) {
	checkRepairRetainsFindings(t, false)
}

// TestRepairRetainsFindingsWhenServerStops verifies that shutdown preserves
// the same evidence and leaves the repair available to resume after reopen.
func TestRepairRetainsFindingsWhenServerStops(t *testing.T) {
	checkRepairRetainsFindings(t, true)
}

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

// checkRepairRetainsFindings compares a check's own deadline with server shutdown
// while the engine has already sent test events but has not sent its exit status.
func checkRepairRetainsFindings(t *testing.T, shutdown bool) {
	t.Helper()
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	var testingStarted atomic.Bool
	daemon.setOnStart(func(container *recordedContainer) (string, string, int) {
		if container.Args[0] != "test" {
			return "", "", 0
		}
		testingStarted.Store(true)
		return `{"Action":"fail","Package":"example.com/repair","Test":"TestCandidate"}` + "\n" +
			`{"Action":"fail","Package":"example.com/repair"}` + "\n" +
			`{"Action":"start","Package":"example.com/remaining"}` + "\n", "", 1
	})
	// The helper has received the events by the time it asks for the exit status.
	waiting := make(chan struct{}, 1)
	daemon.setBeforeCall(func(ctx context.Context, verb string) {
		if verb == "wait" && testingStarted.Load() {
			select {
			case waiting <- struct{}{}:
			default:
			}
			select {
			case <-ctx.Done():
			case <-daemon.stopCh:
			}
		}
	})

	repo := realTempDir(t)
	writeTree(t, repo, map[string]string{
		"go.mod":     "module example.com/repair\n\ngo 1.27\n",
		"service.go": "package repair\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "service.go")
	adoptionTestGit(t, repo, "commit", "-m", "Starting module")
	team := testTeamBinding()
	options := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		Checker: candidate.NewContainerRunner(), CheckHelper: testCheckHelper(t), CheckTimeout: 3 * time.Second,
	}
	if shutdown {
		options.CheckTimeout = time.Minute
	}
	cp := newControlPlane(t, options)
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	_, target, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	repair := testRepairRecord{
		ID: genhighbay.TestRepairID(newOperationID()), Repo: repo, Target: target,
		TargetRef: "refs/heads/main", State: "working",
		Baseline: &genhighbay.BaselineCheck{
			OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "tests_failed",
		},
	}
	require.NoError(t, repair.checkout(cp.cards.dir).create(user, string(target.Commit)))
	worktree := repair.worktree(cp.cards.dir)
	writeTree(t, worktree, map[string]string{"changed.go": "package repair\n"})
	adoptionTestGit(t, worktree, "add", "changed.go")
	adoptionTestGit(t, worktree, "commit", "-m", "Repair candidate")
	require.NoError(t, cp.cards.saveTestRepair(repair))
	worker := WithPrincipal(t.Context(), Principal{
		ID: team.Owner, CallerID: repair.workerHandle(), Kind: CallerTestRepair,
	})
	started, err := cp.CheckTestRepair(worker)
	require.NoError(t, err)
	require.NotNil(t, started.CandidateCheck)
	opID := started.CandidateCheck.OpID
	if shutdown {
		select {
		case <-waiting:
		case <-time.After(10 * time.Second):
			t.Fatal("the test command never reached its exit wait")
		}
	} else {
		cp.work.wait(checkWork)
		require.True(t, testingStarted.Load(), "the check deadline must stop the test, not setup")
	}
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, options)
	cp.work.wait(checkWork)

	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.TestRepair)
	wantState, wantMessage := genhighbay.TestRepairState("working"), "time limit of 3s"
	if shutdown {
		wantState, wantMessage = "interrupted", "The project server stopped"
	}
	assert.Equal(t, wantState, view.TestRepair.State)
	require.NotNil(t, view.TestRepair.Candidate)
	assert.Nil(t, view.TestRepair.Candidate.OriginalTestProof)
	check := view.TestRepair.Candidate.CandidateCheck
	require.NotNil(t, check)
	assert.Equal(t, opID, check.OpID)
	assert.Equal(t, "interrupted", check.State)
	require.NotNil(t, check.Message)
	assert.Contains(t, *check.Message, wantMessage)
	assert.Equal(t, []*genhighbay.TestPackageFailure{{
		Package: "example.com/repair", FailedTests: []string{"TestCandidate"},
	}}, check.FailedPackages)
	_, available := view.TestRepair.Approval.AsAvailable()
	assert.False(t, available)
	_, err = cp.ApproveTestRepair(user, &genhighbay.ApproveTestRepairPayload{
		RepairID: repair.ID, CandidateCommit: view.TestRepair.Candidate.Commit,
	})
	assert.ErrorContains(t, err, "passing tests on the fix and a complete original test proof")
	assert.Equal(t, string(target.Commit), adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	output, err := cp.ReadCheckOutput(user, &genhighbay.ReadCheckOutputPayload{OpID: &opID})
	require.NoError(t, err)
	assert.Contains(t, output.Text, "TestCandidate")
}
