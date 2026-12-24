package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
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
		name                 string
		state                genhighbay.TestRepairState
		want                 genhighbay.TestRepairState
		restart              bool
		replaced             bool
		blockInterruptedSave bool
	}{
		{"preparation restarts", "preparing", "working", true, false, false},
		{"working agent restarts", "working", "working", true, false, false},
		{"unfinished check becomes interrupted", "checking", "interrupted", true, false, false},
		{"shutdown while the original result cannot be saved", "checking", "interrupted", true, false, true},
		{"recorded discard completes", "discarding", "discarded", true, false, false},
		{"owner discards the working copy", "working", "discarded", false, false, false},
		{"replacement checkout direct discard", "working", "discarded", false, true, false},
		{"replacement checkout recovered discard", "discarding", "discarded", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := realTempDir(t)
			repo := filepath.Join(parent, "checkout")
			require.NoError(t, os.Mkdir(repo, 0o700))
			original := filepath.Join(parent, "original")
			require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/repair\n\ngo 1.27\n"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(repo, "service.go"), []byte("package repair\n"), 0o600))
			adoptionTestGit(t, repo, "init", "--initial-branch=main")
			adoptionTestGit(t, repo, "add", "go.mod", "service.go")
			adoptionTestGit(t, repo, "commit", "-m", "Starting Go module")
			team := &teamServiceFixture{}
			options := Options{
				CardsDir: t.TempDir(), WorkspaceDir: repo, ObserveWorkspace: ObserveLocalWorkspace,
				CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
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
				commit := genhighbay.RepositoryCommit(adoptionTestGit(t, worktree, "rev-parse", "HEAD"))
				repair = repair.withCandidateCheck(commit, []*genhighbay.RepairFileChange{{
					Path: "worker-notes.txt", Change: "added", Category: "production",
				}})
				if tc.blockInterruptedSave {
					repair.Candidate.CandidateCheck.State = "passed"
					proof := repairSetupFailure(newOperationID(), "Checking the original tests.")
					proof.State = "running"
					repair.Candidate.OriginalTestProof = proof
				}
			}
			cp.mu.Lock()
			err = cp.cards.saveTestRepair(repair)
			cp.mu.Unlock()
			require.NoError(t, err)

			if tc.replaced {
				require.NoError(t, os.Rename(repo, original))
				adoptionTestGit(t, parent, "clone", "--quiet", "--no-local", "--", original, repo)
				adoptionTestGit(t, repo, "branch", "--", repair.branch(), string(target.Commit))
				require.Error(t, repair.checkout(cp.cards.dir).inspect(user), "the existing folder points at the old Git administrative directory")
				canceled, cancel := context.WithCancel(user)
				cancel()
				message, err := cp.discardRepositoryCheckout(canceled, repair.checkout(cp.cards.dir), target)
				require.ErrorIs(t, err, context.Canceled)
				assert.Empty(t, message)
			}
			discard := &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID}
			staging := filepath.Join(options.CardsDir, testRepairFile+".tmp")
			if tc.restart {
				if tc.blockInterruptedSave {
					require.NoError(t, os.Mkdir(staging, 0o700))
					running := newRunningRepairCheck(repair.Candidate.OriginalTestProof.OpID)
					closing := cp
					closing.mu.Lock()
					task := closing.startRepositoryWork(user, string(repair.ID), func(ctx context.Context) {
						closing.publishRepairCheck(ctx, repair.ID, running, nil, func(current *testRepairRecord) {
							current.State = "ready_for_approval"
							current.Candidate.OriginalTestProof.State = "passed"
						})
					})
					task.repairCheck = running
					closing.mu.Unlock()
					require.EventuallyWithT(t, func(try *assert.CollectT) {
						view, err := closing.GetWorkspace(user)
						if !assert.NoError(try, err) || !assert.NotNil(try, view.TestRepair) ||
							!assert.NotNil(try, view.TestRepair.RunningCheck) {
							return
						}
						_, unsaved := view.TestRepair.RunningCheck.Progress.AsUnsaved()
						assert.True(try, unsaved)
					}, 5*time.Second, 20*time.Millisecond)

					closed := make(chan error, 1)
					go func() { closed <- closing.Close() }()
					select {
					case err := <-closed:
						require.NoError(t, err)
					case <-time.After(5 * time.Second):
						t.Fatal("closing the server did not cancel its wait to retry the save")
					}
				} else {
					require.NoError(t, cp.Close())
				}
				cp = newControlPlane(t, options)
				cp.work.wait(checkWork)
			} else {
				if !tc.replaced {
					// A failed Git read alone must leave the discard pending.
					link := filepath.Join(worktree, ".git")
					require.NoError(t, os.Rename(link, link+".saved"))
					_, err = cp.DiscardTestRepair(user, discard)
					require.Error(t, err)
					view, err := cp.GetWorkspace(user)
					require.NoError(t, err)
					require.NotNil(t, view.TestRepair)
					assert.Equal(t, genhighbay.TestRepairState("discarding"), view.TestRepair.State)
					assert.FileExists(t, notes)
					require.NoError(t, os.Rename(link+".saved", link))
				}
				result, err := cp.DiscardTestRepair(user, discard)
				require.NoError(t, err)
				assert.Equal(t, tc.want, result.State)
				if tc.replaced {
					require.NotNil(t, result.Message)
					assert.Contains(t, *result.Message, worktree)
					// This server is still bound to the moved directory. Reopen
					// the project on the replacement to read the saved result.
					require.NoError(t, cp.Close())
					cp = newControlPlane(t, options)
				} else {
					assert.Nil(t, result.Message)
				}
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
				assert.Nil(t, view.TestRepair.RunningCheck)
				assert.EqualValues(t, "resume", view.TestRepair.WorkerAction)
				worker := WithPrincipal(t.Context(), Principal{
					ID: "owner", CallerID: repair.workerHandle(), Kind: CallerTestRepair,
				})
				assigned, err := cp.GetTestRepairAssignment(worker)
				require.NoError(t, err)
				assert.Equal(t, view.TestRepair.State, assigned.Progress.State)
				if !tc.blockInterruptedSave {
					assert.Equal(t, "interrupted", view.TestRepair.Candidate.CandidateCheck.State)
					assert.Equal(t, "interrupted", assigned.Progress.CandidateCheck.State)
					return
				}
				assert.Equal(t, repair.Candidate.CandidateCheck, view.TestRepair.Candidate.CandidateCheck)
				assert.Equal(t, "passed", assigned.Progress.CandidateCheck.State)
				require.NotNil(t, assigned.Progress.OriginalTestProof)
				assert.Equal(t, repair.Candidate.OriginalTestProof.OpID, assigned.Progress.OriginalTestProof.OpID)
				assert.Equal(t, "interrupted", assigned.Progress.OriginalTestProof.State)
				saved, found, err := cp.cards.loadTestRepair()
				require.NoError(t, err)
				require.True(t, found)
				assert.EqualValues(t, "checking", saved.State, "the startup write was blocked")

				require.NoError(t, os.Remove(staging))
				resumed, err := cp.StartTestRepair(user, &genhighbay.StartTestRepairPayload{Commit: target.Commit})
				require.NoError(t, err)
				assert.Equal(t, repair.ID, resumed.RepairID)
				assert.EqualValues(t, "preparing", resumed.State)
				cp.work.wait(checkWork)
			case "discarded":
				assert.Contains(t, team.calls, "stop-repair:"+repair.workerHandle())
				if tc.replaced {
					require.NotNil(t, view.TestRepair.Message)
					assert.Contains(t, *view.TestRepair.Message, worktree)
					assert.NotContains(t, *view.TestRepair.Message, repair.branch())
					callCount := len(team.calls)
					repeated, err := cp.DiscardTestRepair(user, discard)
					require.NoError(t, err)
					assert.Equal(t, view.TestRepair.Message, repeated.Message)
					assert.Len(t, team.calls, callCount)

					_, replacement, err := cp.inspectAdoption(user)
					require.NoError(t, err)
					require.NoError(t, cp.cards.saveAdoption(savedAdoption{Baseline: repair.Baseline, BaselineTarget: replacement}))
					next, err := cp.StartTestRepair(user, &genhighbay.StartTestRepairPayload{Commit: replacement.Commit})
					require.NoError(t, err)
					cp.work.wait(checkWork)
					assert.NotEqual(t, repair.ID, next.RepairID)
					newRepair := testRepairRecord{ID: next.RepairID}
					assert.DirExists(t, newRepair.worktree(cp.cards.dir))
					assert.Equal(t, string(target.Commit), adoptionTestGit(t, repo, "rev-parse", "refs/heads/"+newRepair.branch()))

					data, err := os.ReadFile(notes)
					require.NoError(t, err)
					assert.Equal(t, "worker notes", string(data))
					assert.Equal(t, string(target.Commit), adoptionTestGit(t, repo, "rev-parse", "refs/heads/"+repair.branch()))
					assert.Equal(t, string(target.Commit), adoptionTestGit(t, original, "rev-parse", "refs/heads/"+repair.branch()))
					return
				}
				assert.Nil(t, view.TestRepair.Message)
				_, err := os.Stat(worktree)
				assert.ErrorIs(t, err, os.ErrNotExist)
				ref, err := runGitRead(user, repo, "for-each-ref", "--format=%(refname)", "refs/heads/"+repair.branch())
				require.NoError(t, err)
				assert.Empty(t, ref)
			}
		})
	}
}

// checkRepairRetainsFindings interrupts a native test command after it writes
// findings, then reopens the project and reads the saved result and output.
func checkRepairRetainsFindings(t *testing.T, shutdown bool) {
	t.Helper()
	goCommand := filepath.Join(t.TempDir(), "check-go")
	testStarted := goCommand + ".test-started"
	require.NoError(t, os.WriteFile(goCommand, []byte(`#!/bin/sh
set -eu
if [ "$1" != test ]; then
    exit 0
fi
printf '%s\n' \
    '{"Action":"fail","Package":"example.com/repair","Test":"TestCandidate"}' \
    '{"Action":"fail","Package":"example.com/repair"}' \
    '{"Action":"start","Package":"example.com/remaining"}'
: > "${0}.test-started"
exec sleep 60
`), 0o700))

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
		CheckHelper: goCheckHelper(t, goCommand), CheckTimeout: 3 * time.Second,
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
		require.Eventually(t, func() bool {
			_, err := os.Stat(testStarted)
			return err == nil
		}, 10*time.Second, 10*time.Millisecond, "the test command must write findings before shutdown")
	} else {
		cp.work.wait(checkWork)
		require.FileExists(t, testStarted, "the check deadline must stop the test, not setup")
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
		RepairID: repair.ID, CandidateCommit: view.TestRepair.Candidate.Commit, CheckOpID: check.OpID,
	})
	assert.ErrorContains(t, err, "passing tests on the fix and a complete original test proof")
	assert.Equal(t, string(target.Commit), adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	output, err := cp.ReadCheckOutput(user, &genhighbay.ReadCheckOutputPayload{OpID: &opID})
	require.NoError(t, err)
	assert.Contains(t, output.Text, "TestCandidate")
}
