// These tests keep Go's verdict when a checked service file does not parse,
// and refuse a passing check whose service imports could not be read.
package controlplane

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/verify/candidate"
)

// unparsableShopTest is an owned service test file whose import header does
// not parse. Discover's repository inspection reads only non-test files, so
// the check still starts and Go reports the file.
const (
	unparsableShopTest     = "package shop\n\nimport (\n"
	unparsableShopTestFile = "services/shop/shop_test.go"
)

// TestBaselineKeepsGoVerdictForUnparsableServiceFile checks a commit whose
// owned service test file does not parse. When Go fails to compile it, the
// baseline reports failed tests so the owner can fix them. When Go passes,
// because the file is excluded from the build, the baseline is not a pass.
func TestBaselineKeepsGoVerdictForUnparsableServiceFile(t *testing.T) {
	for _, tc := range []struct {
		name  string
		exit  int
		state string
		next  genhighbay.WorkspaceNextAction
	}{
		{name: "compile failure", exit: 1, state: "tests_failed", next: "fix_tests"},
		{name: "tests pass", exit: 0, state: "setup_failed", next: "run_baseline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			startFakeGoTests(t, "", tc.exit)
			repo := unparsableShopRepository(t)
			team := testTeamBinding()
			cp := newControlPlane(t, Options{
				CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
				Checker: candidate.NewContainerRunner(), CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
			})
			user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
			commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
			_, err := cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: commit})
			require.NoError(t, err)
			cp.work.wait(checkWork)
			view, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			require.NotNil(t, view.Adoption)
			require.NotNil(t, view.Adoption.Baseline)
			assert.Equal(t, tc.state, view.Adoption.Baseline.State)
			assert.Equal(t, tc.next, view.Adoption.NextAction)
			if tc.state == "setup_failed" {
				require.NotNil(t, view.Adoption.Baseline.Message)
				assert.Contains(t, *view.Adoption.Baseline.Message, "could not check this commit's service imports")
				assert.Contains(t, *view.Adoption.Baseline.Message, unparsableShopTestFile)
			}
		})
	}
}

// TestRepairCandidateKeepsGoVerdictForUnparsableServiceFile checks a Test
// repair candidate whose owned service test file does not parse, as the baseline
// test does: a build failure stays a build failure, and a pass is refused.
func TestRepairCandidateKeepsGoVerdictForUnparsableServiceFile(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events string
		exit   int
		state  string
	}{
		{
			name:   "compile failure",
			events: `{"Action":"fail","Package":"example.com/repair/services/shop","FailedBuild":"example.com/repair/services/shop"}`,
			exit:   1, state: "build_failed",
		},
		{name: "tests pass", events: `{"Action":"pass","Package":"example.com/repair"}`, exit: 0, state: "setup_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			startFakeGoTests(t, tc.events+"\n", tc.exit)
			repo := realTempDir(t)
			writeTree(t, repo, map[string]string{
				"go.mod":                   "module example.com/repair\n\ngo 1.27\n",
				"gen/highbay_imports.json": shopInventoryFixture,
				"services/shop/shop.go":    "package shop\n",
			})
			adoptionTestGit(t, repo, "init", "--initial-branch=main")
			adoptionTestGit(t, repo, "add", ".")
			adoptionTestGit(t, repo, "commit", "-m", "Starting module")
			team := testTeamBinding()
			cp := newControlPlane(t, Options{
				CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
				Checker: candidate.NewContainerRunner(), CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
			})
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
			writeTree(t, worktree, map[string]string{unparsableShopTestFile: unparsableShopTest})
			adoptionTestGit(t, worktree, "add", unparsableShopTestFile)
			adoptionTestGit(t, worktree, "commit", "-m", "Repair candidate")
			require.NoError(t, cp.cards.saveTestRepair(repair))
			worker := WithPrincipal(t.Context(), Principal{
				ID: team.Owner, CallerID: repair.workerHandle(), Kind: CallerTestRepair,
			})
			_, err = cp.CheckTestRepair(worker)
			require.NoError(t, err)
			cp.work.wait(checkWork)
			view, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			require.NotNil(t, view.TestRepair)
			require.NotNil(t, view.TestRepair.Candidate)
			check := view.TestRepair.Candidate.CandidateCheck
			require.NotNil(t, check)
			assert.Equal(t, tc.state, check.State)
			if tc.state == "setup_failed" {
				require.NotNil(t, check.Message)
				assert.Contains(t, *check.Message, unparsableShopTestFile)
			}
			_, available := view.TestRepair.Approval.AsAvailable()
			assert.False(t, available)
		})
	}
}

// TestApprovalCompletesLegacyCandidateImports approves a repair candidate that
// an earlier Highbay checked without recording service imports. Approval scans
// the exact candidate before any Git write and reuses that scan after the merge.
// A file it cannot parse keeps the branch still and returns the repair to its
// worker; a candidate that already landed stays merged; a project branch that
// another actor moved, before approval or while its scan runs, is refused
// before anything is recorded or the worker is disturbed.
func TestApprovalCompletesLegacyCandidateImports(t *testing.T) {
	for _, tc := range []struct {
		name, file, source        string
		landed, moved, duringScan bool
	}{
		{name: "unparsable candidate stays unmerged", file: unparsableShopTestFile, source: unparsableShopTest},
		{name: "clean candidate merges with its scan", file: "services/shop/extra.go", source: "package shop\n"},
		{name: "landed candidate stays merged", file: unparsableShopTestFile, source: unparsableShopTest, landed: true},
		{name: "moved branch is refused", file: "services/shop/extra.go", source: "package shop\n", moved: true},
		{
			name: "branch moved during a clean scan", file: "services/shop/extra.go", source: "package shop\n",
			moved: true, duringScan: true,
		},
		{
			name: "branch moved during an unparsable scan", file: unparsableShopTestFile, source: unparsableShopTest,
			moved: true, duringScan: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := realTempDir(t)
			writeTree(t, repo, map[string]string{
				"go.mod":                   "module example.com/repair\n\ngo 1.27\n",
				"gen/highbay_imports.json": shopInventoryFixture,
				"services/shop/shop.go":    "package shop\n",
			})
			adoptionTestGit(t, repo, "init", "--initial-branch=trunk")
			adoptionTestGit(t, repo, "add", ".")
			adoptionTestGit(t, repo, "commit", "-m", "Starting module")
			team := testTeamBinding()
			cp := newControlPlane(t, Options{
				CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
				Checker: candidate.NewContainerRunner(), CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
			})
			user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
			_, target, err := cp.inspectAdoption(user)
			require.NoError(t, err)
			repair := testRepairRecord{
				ID: genhighbay.TestRepairID(newOperationID()), Repo: repo, Target: target,
				TargetRef: "refs/heads/trunk", State: "merging",
				Baseline: &genhighbay.BaselineCheck{
					OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "tests_failed",
				},
			}
			require.NoError(t, repair.checkout(cp.cards.dir).create(user, string(target.Commit)))
			worktree := repair.worktree(cp.cards.dir)
			writeTree(t, worktree, map[string]string{tc.file: tc.source})
			adoptionTestGit(t, worktree, "add", tc.file)
			adoptionTestGit(t, worktree, "commit", "-m", "Repair candidate")
			commit := genhighbay.RepositoryCommit(adoptionTestGit(t, worktree, "rev-parse", "HEAD"))
			// The earlier server saved a passing check and its output, but no import scan.
			category := "production"
			if strings.HasSuffix(tc.file, "_test.go") {
				category = "test"
			}
			repair.Candidate = &genhighbay.RepairCandidate{
				Commit: commit,
				ChangedFiles: []*genhighbay.RepairFileChange{{
					Path: tc.file, Change: "added", Category: category,
				}},
				CandidateCheck: &genhighbay.RepairCheck{
					OpID: newOperationID(), State: "passed",
					FailedPackages: []*genhighbay.TestPackageFailure{}, BuildFailedPackages: []string{},
				},
				OriginalTestProof: &genhighbay.RepairCheck{
					OpID: newOperationID(), State: "failed",
					FailedPackages: []*genhighbay.TestPackageFailure{}, BuildFailedPackages: []string{},
				},
			}
			dir := filepath.Join(cp.checkWorkDir, repair.Candidate.CandidateCheck.OpID)
			require.NoError(t, os.Mkdir(dir, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, outputFile), []byte("candidate output\n"), 0o600))
			require.NoError(t, cp.cards.saveTestRepair(repair))
			if tc.landed {
				adoptionTestGit(t, repo, "merge", "--ff-only", "--quiet", string(commit))
			}
			fixture := team.Service.(*teamServiceFixture)
			if tc.moved {
				moveBranch := func() { adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Another actor's commit") }
				if tc.duringScan {
					cp.candidateImportsScanned = moveBranch
				} else {
					moveBranch()
				}
				_, err := cp.applyTestRepair(user, repair, false)
				require.ErrorContains(t, err, "the project branch moved since this repair started")
				moved := adoptionTestGit(t, repo, "rev-parse", "refs/heads/trunk")
				assert.NotEqual(t, string(target.Commit), moved)
				assert.NotContains(t, fixture.calls, "stop-repair:"+repair.workerHandle())
				scan, scanErr := readServiceImports(dir)
				require.NoError(t, scanErr)
				assert.Empty(t, scan.Outcome, "a refused approval records no scan")
				saved, _, loadErr := cp.cards.loadTestRepair()
				require.NoError(t, loadErr)
				assert.Equal(t, repair, saved, "the refusal blames nothing on the candidate")
				// Approval settles the refusal, so the owner can discard the repair.
				cp.settleRepairMergeError(user, repair, err)
				saved, _, loadErr = cp.cards.loadTestRepair()
				require.NoError(t, loadErr)
				assert.Equal(t, genhighbay.TestRepairState("ready_for_approval"), saved.State)
				assert.Equal(t, err.Error(), saved.Message)
				discarded, err := cp.DiscardTestRepair(user, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID})
				require.NoError(t, err)
				assert.Equal(t, genhighbay.TestRepairState("discarded"), discarded.State)
				assert.Equal(t, moved, adoptionTestGit(t, repo, "rev-parse", "refs/heads/trunk"))
				return
			}

			result, err := cp.applyTestRepair(user, repair, tc.landed)
			require.NoError(t, err)
			saved, found, err := cp.cards.loadTestRepair()
			require.NoError(t, err)
			require.True(t, found)
			assert.Equal(t, result, saved)
			tip := adoptionTestGit(t, repo, "rev-parse", "refs/heads/trunk")
			output, err := os.ReadFile(filepath.Join(dir, outputFile))
			require.NoError(t, err)
			assert.Equal(t, "candidate output\n", string(output), "the earlier output stays as it was")
			assert.Equal(t, repair.Candidate.OriginalTestProof, result.Candidate.OriginalTestProof)
			if tc.file == unparsableShopTestFile && !tc.landed {
				assert.Equal(t, genhighbay.TestRepairState("working"), result.State)
				assert.Equal(t, string(target.Commit), tip, "the branch stays at its starting commit")
				assert.NotContains(t, fixture.calls, "stop-repair:"+repair.workerHandle())
				check := result.Candidate.CandidateCheck
				assert.Equal(t, "setup_failed", check.State)
				require.NotNil(t, check.Message)
				assert.Contains(t, *check.Message, "could not check this commit's service imports")
				assert.Contains(t, *check.Message, unparsableShopTestFile)
				assert.Equal(t, "Approval stopped before changing trunk, which still points to its starting commit. "+
					"Highbay could not check the service imports in "+unparsableShopTestFile+". In Project channel, ask "+
					"Test repair to fix that file and check the repair again. If Test repair has stopped, resume it first.",
					result.Message)
				return
			}
			assert.Equal(t, genhighbay.TestRepairState("merged"), result.State)
			assert.Equal(t, string(commit), tip)
			adoption, err := cp.cards.loadAdoption()
			require.NoError(t, err)
			require.NotNil(t, adoption.Baseline)
			assert.Equal(t, repair.Candidate.CandidateCheck.OpID, adoption.Baseline.OpID)
			if tc.landed {
				// A repair that already reached the branch is never undone.
				assert.Equal(t, "setup_failed", adoption.Baseline.State)
				require.NotNil(t, adoption.Baseline.Message)
				assert.Contains(t, *adoption.Baseline.Message, unparsableShopTestFile)
				return
			}
			assert.Equal(t, "passed", adoption.Baseline.State)
			scan, err := readServiceImports(dir)
			require.NoError(t, err)
			assert.Equal(t, importsChecked, scan.Outcome)
		})
	}
}

// startFakeGoTests answers every container with success except `go test`,
// which prints output and exits with exit.
func startFakeGoTests(t *testing.T, output string, exit int) {
	t.Helper()
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	daemon.setOnStart(func(container *recordedContainer) (string, string, int) {
		if container.Args[0] != "test" {
			return "", "", 0
		}
		return output, "", exit
	})
}

// unparsableShopRepository commits a Go module whose generated inventory
// declares the shop service and whose shop test file does not parse.
func unparsableShopRepository(t *testing.T) string {
	t.Helper()
	repo := realTempDir(t)
	writeTree(t, repo, map[string]string{
		"go.mod":                   "module example.com/shop\n\ngo 1.27\n",
		"main.go":                  "package main\nfunc main() {}\n",
		"gen/highbay_imports.json": shopInventoryFixture,
		"services/shop/shop.go":    "package shop\n",
		unparsableShopTestFile:     unparsableShopTest,
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", ".")
	adoptionTestGit(t, repo, "commit", "-m", "Existing service")
	return repo
}
