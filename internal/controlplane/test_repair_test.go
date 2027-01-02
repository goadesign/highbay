package controlplane

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/server"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
)

// TestTestRepairIgnoresRemovedFields proves a saved test-repair record
// carrying a field a later build removed still loads: the record is
// written only by the control plane. Restoring DisallowUnknownFields in
// decodeObject makes this fail.
func TestTestRepairIgnoresRemovedFields(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	commit := genhighbay.RepositoryCommit(strings.Repeat("a", 40))
	repair := testRepairRecord{
		ID:     genhighbay.TestRepairID(strings.Repeat("ab", 16)),
		Target: adoptionTarget{Directory: "/repo/services/shop", Device: 1, Inode: 2, Commit: commit, Module: "example.com/shop"},
		Baseline: &genhighbay.BaselineCheck{
			OpID: strings.Repeat("cd", 16), Commit: commit, ModulePath: "example.com/shop", State: "tests_failed",
		},
		Repo: "/repo", TargetRef: "refs/heads/main", State: genhighbay.TestRepairState("working"),
	}
	raw, err := json.Marshal(repair)
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	doc["removed_field"] = true
	raw, err = json.Marshal(doc)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cp.cards.dir, testRepairFile), raw, 0o600))
	got, found, err := cp.cards.loadTestRepair()
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, repair.ID, got.ID)
}

// TestTestRepairAssignmentReturnsPendingProgress proves that a worker can
// read saved progress while the server owns a longer preparation or check.
func TestTestRepairAssignmentReturnsPendingProgress(t *testing.T) {
	const wait = 10 * time.Second
	for _, state := range []genhighbay.TestRepairState{"preparing", "checking"} {
		t.Run(string(state), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cards, err := openCardStore(t.TempDir())
				require.NoError(t, err)
				t.Cleanup(func() { assert.NoError(t, cards.files.Close()) })
				serverCtx, stopServer := context.WithCancel(t.Context())
				cp := &ControlPlane{
					cards: cards, team: *testTeamBinding(), serverCtx: serverCtx, assignmentWait: wait,
				}
				defer func() {
					stopServer()
					cp.work.wait(checkWork)
				}()
				commit := genhighbay.RepositoryCommit(strings.Repeat("a", 40))
				repair := testRepairRecord{
					ID:     genhighbay.TestRepairID(strings.Repeat("ab", 16)),
					Target: adoptionTarget{Directory: "/repo", Device: 1, Inode: 2, Commit: commit, Module: "example.com/shop"},
					Baseline: &genhighbay.BaselineCheck{
						OpID: strings.Repeat("cd", 16), Commit: commit, ModulePath: "example.com/shop", State: "tests_failed",
					},
					Repo: "/repo", TargetRef: "refs/heads/main", State: state,
				}
				if state == "checking" {
					repair = repair.withCandidateCheck(genhighbay.RepositoryCommit(strings.Repeat("b", 40)),
						[]*genhighbay.RepairFileChange{{Path: "service.go", Change: "modified", Category: "production"}})
				}
				require.NoError(t, cards.saveTestRepair(repair))
				worker := WithPrincipal(t.Context(), Principal{
					ID: cp.team.Owner, CallerID: repair.workerHandle(), Kind: CallerTestRepair,
				})
				finish := make(chan struct{})
				proofID := strings.Repeat("ef", 16)
				cp.mu.Lock()
				cp.startRepositoryWork(worker, string(repair.ID), func(ctx context.Context) {
					time.Sleep(wait / 2)
					if state == "checking" {
						cp.updateTestRepair(repair.ID, state, func(current *testRepairRecord) {
							current.Candidate.CandidateCheck.State = "passed"
							proof := repairSetupFailure(proofID, "Checking the original tests.")
							proof.State = "running"
							current.Candidate.OriginalTestProof = proof
						})
					}
					select {
					case <-ctx.Done():
						return
					case <-finish:
						cp.updateTestRepair(repair.ID, state, func(current *testRepairRecord) {
							current.State = "working"
							if state == "checking" {
								current.Candidate.OriginalTestProof.State = "failed"
							}
						})
					}
				})
				cp.mu.Unlock()

				short, cancelShort := context.WithTimeout(worker, wait/4)
				_, err = cp.GetTestRepairAssignment(short)
				cancelShort()
				require.ErrorIs(t, err, context.DeadlineExceeded)

				call, cancel := context.WithTimeout(worker, 2*wait)
				defer cancel()
				start := time.Now()
				assignment, err := cp.GetTestRepairAssignment(call)
				require.NoError(t, err)
				assert.Equal(t, wait, time.Since(start))
				assert.Equal(t, state, assignment.Progress.State)
				if state == "checking" {
					require.NotNil(t, assignment.Progress.OriginalTestProof)
					assert.Equal(t, proofID, assignment.Progress.OriginalTestProof.OpID)
					assert.Equal(t, "running", assignment.Progress.OriginalTestProof.State)
					assert.Equal(t, repair.Candidate.CandidateCheck.OpID, assignment.Progress.CandidateCheck.OpID)
					assert.Equal(t, "passed", assignment.Progress.CandidateCheck.State)
				}

				go func() {
					time.Sleep(wait / 4)
					close(finish)
				}()
				start = time.Now()
				assignment, err = cp.GetTestRepairAssignment(call)
				require.NoError(t, err)
				assert.Equal(t, wait/4, time.Since(start))
				assert.Equal(t, genhighbay.TestRepairState("working"), assignment.Progress.State)
				if state == "checking" {
					require.NotNil(t, assignment.Progress.OriginalTestProof)
					assert.Equal(t, "failed", assignment.Progress.OriginalTestProof.State)
				}
			})
		})
	}
}

// TestTestRepairChecksOriginalTestsAndApprovesOneCommit follows the owner
// from a failed baseline through repair, recheck, and exact local approval.
func TestTestRepairChecksOriginalTestsAndApprovesOneCommit(t *testing.T) {

	daemon := newFakeCheckGo(t)

	repo := realTempDir(t)
	module := filepath.Join(repo, "backend")
	require.NoError(t, os.MkdirAll(filepath.Join(module, "testdata"), 0o700))
	const baseManifest = "module example.com/service\n\ngo 1.27\n"
	const candidateManifest = baseManifest + "\n// Candidate module manifest.\n"
	const fixtureDir = "testdata/fixture"
	const fixtureManifest = "module example.com/fixture\n\ngo 1.27\nreplace example.com/service => ../..\n"
	writeTree(t, module, map[string]string{
		"go.mod": baseManifest, testModuleList: fixtureDir + "\n",
		fixtureDir + "/go.mod": fixtureManifest,
	})
	require.NoError(t, os.WriteFile(filepath.Join(module, "service.go"), []byte("package service\n"), 0o600))
	const startingTest = "package service\nimport \"testing\"\nfunc TestStartingBehavior(t *testing.T) {}\n"
	require.NoError(t, os.WriteFile(filepath.Join(module, "starting_test.go"), []byte(startingTest), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(module, "testdata", "starting.txt"), []byte("starting fixture"), 0o700))
	writeTree(t, module, map[string]string{"tools/go.mod": "module example.com/tools\n\ngo 1.27\n", "tools/tool.go": "package tools\n"})
	const serviceFile = "services/orders/orders.go"
	const serviceTest = "services/orders/extra_test.go"
	const source = "package orders\nimport _ \"example.com/service\"\n"
	writeTree(t, module, map[string]string{
		importguard.InventoryPath: `{"orders":{"composition":"highbay","implementation_dir":"services/orders",
			"command_dir":"services/orders/cmd/orders","service_package":"gen/orders","generated":[],"clients":[]}}`,
		serviceFile: source,
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Initial repository")
	earlier := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	adoptionTestGit(t, repo, "add", "backend/go.mod", "backend/service.go", "backend/starting_test.go", "backend/testdata/starting.txt",
		"backend/tools/go.mod", "backend/tools/tool.go", "backend/"+importguard.InventoryPath, "backend/"+serviceFile,
		"backend/"+testModuleList, "backend/"+fixtureDir+"/go.mod")
	adoptionTestGit(t, repo, "commit", "-m", "Starting Go module")
	base := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))

	// The Go command fixture distinguishes the baseline, candidate, and hybrid
	// trees. The original test proves the exact source and fixtures it receives.
	var originalProof atomic.Int32
	var unchangedTests atomic.Bool
	var repairRuns atomic.Int32
	var candidateDownloads, fixtureMetadataDownloads atomic.Int32
	var holdRepairTests atomic.Bool
	heldModule := make(chan string, 1)
	releaseModule := make(chan struct{})
	defer close(releaseModule)
	proxy := realTempDir(t)
	t.Setenv("GOPROXY", "file://"+proxy)
	daemon.setOnRun(func(command *checkGoCommand) (string, string, int) {
		if filepath.Base(command.Dir) == "fixture" {
			assert.Contains(t, command.Env, "GOPROXY=file://"+proxy)
			assert.Equal(t, filepath.Join(filepath.Dir(command.source()), testModuleManifests, fixtureDir), command.Dir)
			rootMod, rootErr := os.ReadFile(filepath.Join(command.Dir, "..", "..", "go.mod"))
			retainedMod, fixtureErr := os.ReadFile(filepath.Join(command.Dir, "go.mod"))
			assert.NoError(t, rootErr)
			assert.NoError(t, fixtureErr)
			assert.Equal(t, baseManifest, string(rootMod))
			assert.Equal(t, fixtureManifest, string(retainedMod))
			if command.Args[0] == "list" {
				assert.Equal(t, []string{"list", "-mod=readonly", "-m", "-json", "all"}, command.Args)
				fixtureMetadataDownloads.Add(1)
				return "fixture module graph JSON\n", "fixture module metadata diagnostic\n", 0
			}
			assert.Equal(t, []string{"mod", "download"}, command.Args)
			return "", "", 0
		}
		if command.Args[0] != "mod" {
			assert.Contains(t, command.Env, "GOPROXY=off")
		}
		switch command.Args[0] {
		case "mod":
			assert.Equal(t, []string{"mod", "download"}, command.Args)
			assert.Contains(t, command.Env, "GOPROXY=file://"+proxy)
			assert.NotEqual(t, command.source(), command.Dir)
			assert.FileExists(t, filepath.Join(command.Dir, "go.mod"))
			manifest, err := os.ReadFile(filepath.Join(command.Dir, "go.mod"))
			assert.NoError(t, err)
			if string(manifest) == candidateManifest {
				candidateDownloads.Add(1)
			}
			return "", "", 0
		case "list":
			module := filepath.Base(command.Dir)
			allowed := []string{"base", "hybrid"}
			if unchangedTests.Load() {
				allowed = append(allowed, "candidate")
			}
			assert.Contains(t, allowed, module)
			if originalProof.Load() == 1 && module != "base" {
				return fmt.Sprintf(`{"Dir":%q,"ImportPath":"example.com/service"}`, command.Dir) + "\n", "", 0
			}
			if originalProof.Load() == 3 && module == "hybrid" {
				return fmt.Sprintf(`{"Dir":%q,"ImportPath":"example.com/service","TestGoFiles":["starting_test.go"]}`, filepath.Join(command.source(), "base")) + "\n", "", 0
			}
			return fmt.Sprintf(`{"Dir":%q,"ImportPath":"example.com/service","TestGoFiles":["starting_test.go"]}`,
				command.Dir) + "\n", "", 0
		case "test":
			const begin = "{\"Action\":\"start\",\"Package\":\"example.com/service\"}\n"
			assert.Contains(t, command.Args, "-json")
			if command.Dir == command.source() {
				const original = `{"Action":"output","Package":"example.com/service","Test":"TestStartingBehavior","Output":"the original baseline failed\n"}
{"Action":"fail","Package":"example.com/service","Test":"TestStartingBehavior"}
{"Action":"fail","Package":"example.com/service"}
`
				return begin + original, "", 1
			}
			repairRuns.Add(1)
			module := filepath.Base(command.Dir)
			if holdRepairTests.Load() {
				heldModule <- module
				<-releaseModule
			}
			src := command.Dir
			if unchangedTests.Load() {
				assert.Equal(t, "candidate", module)
				if _, err := os.Stat(filepath.Join(src, "starting_test.go")); err != nil {
					return "missing starting test", "", 1
				}
				return begin + "{\"Action\":\"pass\",\"Package\":\"example.com/service\"}\n", "", 0
			}
			if module == "hybrid" {
				assert.NoFileExists(t, filepath.Join(command.source(), "test-scratch"))
				fixture, err := os.ReadFile(filepath.Join(src, "testdata", "starting.txt"))
				info, infoErr := os.Stat(filepath.Join(src, "testdata", "starting.txt"))
				_, originalErr := os.Stat(filepath.Join(src, "starting_test.go"))
				_, addedErr := os.Stat(filepath.Join(src, "candidate_test.go"))
				if err != nil || string(fixture) != "starting fixture" || infoErr != nil ||
					info.Mode().Perm()&0o100 == 0 || originalErr != nil || !os.IsNotExist(addedErr) {
					return "wrong original test snapshot", "", 1
				}
				if originalProof.Load() == 2 {
					return "{\"Action\":\"pass\",\"Package\":\"example.com/another\"}\n", "", 0
				}
				return begin + "{\"Action\":\"fail\",\"Package\":\"example.com/service\",\"Test\":\"TestStartingBehavior\"}\n" +
					"{\"Action\":\"fail\",\"Package\":\"example.com/service\"}\n", "", 1
			}
			if _, err := os.Stat(filepath.Join(src, "candidate_test.go")); err != nil {
				return "missing candidate test", "", 1
			}
			if err := os.WriteFile(filepath.Join(command.source(), "test-scratch"), []byte("candidate test output"), 0o600); err != nil {
				return "", err.Error(), 1
			}
			output := fmt.Sprintf("{\"Action\":\"output\",\"Package\":\"example.com/service\",\"Output\":%q}\n",
				strings.Repeat("Candidate test log. ", maxCheckMessageBytes/16))
			return begin + output + "{\"Action\":\"pass\",\"Package\":\"example.com/service\"}\n", "", 0
		default:
			return "unexpected Go operation", "", 1
		}
	})

	team := testTeamBinding()
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	startCheck := daemon.checkHelper(t)
	var holdCheckIn atomic.Int32
	options := Options{
		CardsDir: t.TempDir(), WorkspaceDir: module, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckTimeout: time.Minute, checkRecoveryRetry: 20 * time.Millisecond,
		CheckHelper: func() *exec.Cmd {
			cmd := startCheck()
			if holdCheckIn.Load() > 0 && holdCheckIn.Add(-1) == 0 {
				cmd.Env = append(cmd.Env, checkHelperScratchFaultEnv+"="+checkScratchFaultReceiptRemoved)
			}
			return cmd
		},
	}
	cp := newControlPlane(t, options)
	shortScratch := checkClaimsShortScratch(t, cp.checkWorkDir)
	request := &genhighbay.StartTestRepairPayload{Commit: base}
	_, err := cp.StartTestRepair(user, request)
	require.ErrorContains(t, err, "run the current commit's baseline")
	submission := &genhighbay.StartRepositoryBriefPayload{
		Progress:      "start",
		SubmissionKey: "e2f7a2f7-42e9-4e4c-b4c2-ff6e5c3d7ebb",
		Commit:        base,
		Strategy:      new(genhighbay.RepositoryStrategy("migrate_first")),
		Brief:         "Add exports once the service has moved.",
		Service:       genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{}),
		Attachments: []*genhighbay.TeamMessageAttachment{
			{Name: "scope.txt", MediaType: "text/plain", Data: []byte("Keep the existing export formats.")},
		},
	}
	feature, err := cp.StartRepositoryBrief(user, submission)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	cp.mu.RLock()
	baseline, loadErr := cp.cards.loadAdoption()
	cp.mu.RUnlock()
	require.NoError(t, loadErr)
	require.NotNil(t, baseline.Baseline)
	passed := *baseline.Baseline
	passed.State = "passed"
	cp.mu.Lock()
	saveErr := cp.cards.saveAdoption(savedAdoption{BaselineTarget: baseline.BaselineTarget, Baseline: &passed})
	cp.mu.Unlock()
	require.NoError(t, saveErr)
	_, err = cp.StartTestRepair(user, request)
	require.ErrorContains(t, err, "run the current commit's baseline")
	cp.mu.Lock()
	saveErr = cp.cards.saveAdoption(baseline)
	cp.mu.Unlock()
	require.NoError(t, saveErr)

	browser, cancel := context.WithCancel(user)
	started, err := cp.StartTestRepair(browser, request)
	cancel()
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestRepairState("preparing"), started.State)
	cp.work.wait(checkWork)
	worker := WithPrincipal(t.Context(), Principal{
		ID: team.Owner, CallerID: "repair-" + string(started.RepairID[:24]), Kind: CallerTestRepair,
	})
	stale := WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: "repair-old", Kind: CallerTestRepair})
	_, err = cp.GetTestRepairAssignment(stale)
	require.ErrorContains(t, err, "no active test repair")
	assignment, err := cp.GetTestRepairAssignment(worker)
	require.NoError(t, err)
	assignedBaseline, ok := assignment.Reason.AsFailedBaseline()
	require.True(t, ok)
	require.Equal(t, "tests_failed", assignedBaseline.State)
	_, err = cp.ReadCheckOutput(worker, &genhighbay.ReadCheckOutputPayload{OpID: new(strings.Repeat("4", 32))})
	require.ErrorContains(t, err, "no check with the requested operation ID")
	baselinePage, err := cp.ReadCheckOutput(worker, &genhighbay.ReadCheckOutputPayload{OpID: new(assignedBaseline.OpID)})
	require.NoError(t, err)
	assert.Contains(t, baselinePage.Text, "the original baseline failed")
	assert.NotContains(t, baselinePage.Text, `"Action":"fail"`)
	evidenceRequest := &genhighbay.GetBaselineTestFailuresPayload{OpID: assignedBaseline.OpID}
	evidence, err := cp.GetBaselineTestFailures(user, evidenceRequest)
	require.NoError(t, err)
	assert.Equal(t, base, evidence.Commit)
	assert.Equal(t, "complete", evidence.Capture)
	require.Len(t, evidence.Failures, 1)
	assert.Equal(t, "TestStartingBehavior", evidence.Failures[0].Test)
	require.NotNil(t, evidence.Failures[0].OutputCursor)
	anchored, err := cp.ReadCheckOutput(user, &genhighbay.ReadCheckOutputPayload{Cursor: evidence.Failures[0].OutputCursor})
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(anchored.Text, "the original baseline failed\n"))
	sourceEvidence, err := cp.GetBaselineTestSource(user, &genhighbay.GetBaselineTestSourcePayload{
		OpID: assignedBaseline.OpID, Package: evidence.Failures[0].Package, Test: evidence.Failures[0].Test,
	})
	require.NoError(t, err)
	require.Len(t, sourceEvidence.Files, 1)
	assert.Equal(t, startingTest, sourceEvidence.Files[0].Text)
	const issue = "imports module package example.com/service"
	assert.Contains(t, baselinePage.Text, serviceFile)
	assert.Equal(t, 1, strings.Count(baselinePage.Text, issue))
	_, err = cp.CheckTestRepair(worker)
	require.ErrorContains(t, err, "one commit directly on the starting commit")

	worktree := filepath.Dir(assignment.Folder)
	idle, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, idle.TestRepair)
	assert.Equal(t, genhighbay.RepairWorkerAction("none"), idle.TestRepair.WorkerAction)
	fixture := team.Service.(*teamServiceFixture)
	fixture.mu.Lock()
	fixture.stoppedRepositoryWorker = "repair-" + string(started.RepairID[:24])
	fixture.mu.Unlock()
	stopped, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, stopped.TestRepair)
	assert.Equal(t, genhighbay.RepairWorkerAction("resume"), stopped.TestRepair.WorkerAction)
	assert.NotEqual(t, idle.Version, stopped.Version)
	adoptionTestGit(t, repo, "switch", "-c", "different-start")
	different, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, different.TestRepair)
	assert.Equal(t, genhighbay.RepairWorkerAction("none"), different.TestRepair.WorkerAction)
	_, err = cp.StartTestRepair(user, request)
	require.ErrorContains(t, err, "check out the branch")
	adoptionTestGit(t, repo, "switch", "main")
	resumeNote := filepath.Join(worktree, "worker-note.txt")
	require.NoError(t, os.WriteFile(resumeNote, []byte("keep this draft"), 0o600))
	resumed, err := cp.StartTestRepair(user, request)
	require.NoError(t, err)
	assert.Equal(t, started.RepairID, resumed.RepairID)
	assert.Equal(t, genhighbay.TestRepairState("preparing"), resumed.State)
	cp.work.wait(checkWork)
	noteBeforeCheck, err := os.ReadFile(resumeNote)
	require.NoError(t, err)
	assert.Equal(t, "keep this draft", string(noteBeforeCheck))
	require.NoError(t, os.Remove(resumeNote))

	require.NoError(t, os.WriteFile(filepath.Join(worktree, "outside.txt"), []byte("out of scope"), 0o600))
	adoptionTestGit(t, worktree, "add", "outside.txt")
	adoptionTestGit(t, worktree, "commit", "-m", "Out of scope attempt")
	_, err = cp.CheckTestRepair(worker)
	require.ErrorContains(t, err, "outside the selected module")
	adoptionTestGit(t, worktree, "rm", "outside.txt")
	writeTree(t, assignment.Folder, map[string]string{
		"service.go": "package service\n\nconst repaired = true\n", "go.mod": candidateManifest,
		"testdata/.gitattributes": "*.txt -text\n",
	})
	adoptionTestGit(t, worktree, "add", "backend/service.go", "backend/go.mod", "backend/testdata/.gitattributes")
	adoptionTestGit(t, worktree, "commit", "--amend", "-m", "Repair with a checkout rule")
	_, err = cp.CheckTestRepair(worker)
	require.ErrorContains(t, err, `"testdata/.gitattributes"`)
	assertServiceError(t, err, "unprocessable")
	assert.Contains(t, err.Error(), "Amend the repair commit")
	assignmentAfterRefusal, err := cp.GetTestRepairAssignment(worker)
	require.NoError(t, err)
	assert.EqualValues(t, "working", assignmentAfterRefusal.Progress.State)
	assert.Nil(t, assignmentAfterRefusal.Progress.CandidateCheck)
	assert.Equal(t, string(base), adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	adoptionTestGit(t, worktree, "rm", "backend/testdata/.gitattributes")
	adoptionTestGit(t, worktree, "add", "backend/service.go", "backend/go.mod")
	adoptionTestGit(t, worktree, "commit", "--amend", "-m", "Repair production only")
	unchangedTests.Store(true)
	originalProof.Store(1)
	// A new check waits for every repository check, such as one whose Go
	// commands may still run until the owner confirms.
	holdCheckSlot := func(op string) {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		cp.activeAdoptionBaseline = op
	}
	holdCheckSlot(newOperationID())
	_, err = cp.CheckTestRepair(worker)
	assertRefusalSays(t, err, "conflict", "another repository check is running or waits for the project owner")
	holdCheckSlot("")
	_, err = cp.CheckTestRepair(worker)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	incomplete, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Equal(t, "passed", incomplete.TestRepair.Candidate.CandidateCheck.State, incomplete.TestRepair.Candidate.CandidateCheck.Message)
	require.NotNil(t, incomplete.TestRepair.Candidate.OriginalTestProof)
	assert.Equal(t, "setup_failed", incomplete.TestRepair.Candidate.OriginalTestProof.State)
	assert.Equal(t, genhighbay.TestRepairState("working"), incomplete.TestRepair.State)
	_, incompleteAvailable := incomplete.TestRepair.Approval.AsAvailable()
	assert.False(t, incompleteAvailable, "one test run cannot hide a missing starting test package")
	originalProof.Store(0)
	checkHeldRepair := func() *genhighbay.TestRepair {
		t.Helper()
		view, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		held := view.TestRepair
		require.NotNil(t, held)
		assert.EqualValues(t, "working", held.State)
		require.NotNil(t, held.Message)
		assert.Contains(t, *held.Message, "could not verify removal")
		assert.Contains(t, *held.Message, "The repair worker needs to run a fresh check")
		_, available := held.Approval.AsAvailable()
		assert.False(t, available)
		workerView, err := cp.GetTestRepairAssignment(worker)
		require.NoError(t, err)
		proof := workerView.Progress.OriginalTestProof
		require.NotNil(t, proof)
		require.NotNil(t, proof.Message)
		assert.Contains(t, *proof.Message, "Run a fresh check")
		assert.Equal(t, held.Candidate.OriginalTestProof.OpID, proof.OpID)
		return held
	}
	if shortScratch {
		repairRuns.Store(0)
		holdCheckIn.Store(1)
		check, err := cp.CheckTestRepair(worker)
		require.NoError(t, err)
		scratch := ownHeldCheckScratch(t, check.CandidateCheck.OpID)
		cp.work.wait(checkWork)
		require.DirExists(t, scratch)
		held := checkHeldRepair()
		proof := held.Candidate.OriginalTestProof
		require.NotNil(t, proof)
		assert.EqualValues(t, "passed", held.Candidate.CandidateCheck.State)
		assert.EqualValues(t, "passed", proof.State)
		assert.Equal(t, check.CandidateCheck.OpID, proof.OpID)
		assert.EqualValues(t, 1, repairRuns.Load(), "the held shared result never starts another check")
		require.NoError(t, cp.Close())
		cp = newControlPlane(t, options)
		cp.work.wait(checkWork)
		assert.Equal(t, held.Candidate, checkHeldRepair().Candidate)
	}
	repairRuns.Store(0)
	_, err = cp.CheckTestRepair(worker)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	shared, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, shared.TestRepair.Candidate.OriginalTestProof)
	assert.Equal(t, genhighbay.TestRepairState("ready_for_approval"), shared.TestRepair.State)
	assert.Nil(t, shared.TestRepair.Message, "a fresh check replaces the cleanup warning")
	assert.Equal(t, shared.TestRepair.Candidate.CandidateCheck.OpID, shared.TestRepair.Candidate.OriginalTestProof.OpID)
	assert.EqualValues(t, 1, repairRuns.Load(), "identical inputs require one actual test invocation")
	assert.Positive(t, candidateDownloads.Load())
	assert.Positive(t, fixtureMetadataDownloads.Load())
	// Reading the checked candidate again starts no check.
	holdCheckSlot(newOperationID())
	again, err := cp.CheckTestRepair(worker)
	require.NoError(t, err)
	assert.Equal(t, shared.TestRepair.Candidate.CandidateCheck.OpID, again.CandidateCheck.OpID)
	holdCheckSlot("")
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, options)
	reopenedShared, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, reopenedShared.TestRepair)
	assert.Equal(t, shared.TestRepair.Candidate, reopenedShared.TestRepair.Candidate)
	_, reopenedAvailable := reopenedShared.TestRepair.Approval.AsAvailable()
	assert.True(t, reopenedAvailable)
	sharedOutput, err := cp.ReadCheckOutput(worker, &genhighbay.ReadCheckOutputPayload{
		OpID: &shared.TestRepair.Candidate.OriginalTestProof.OpID,
	})
	require.NoError(t, err)
	assert.Contains(t, sharedOutput.Text, "example.com/service")
	assert.Contains(t, sharedOutput.Text, "fixture module metadata diagnostic")
	assert.NotContains(t, sharedOutput.Text, "fixture module graph JSON")
	unchangedTests.Store(false)

	adoptionTestGit(t, worktree, "rm", "backend/starting_test.go", "backend/testdata/starting.txt")
	require.NoError(t, os.WriteFile(filepath.Join(assignment.Folder, "candidate_test.go"), []byte("package service\n"), 0o600))
	long := "package service\n" + strings.Repeat("// Candidate changed production behavior.\n", 16000)
	require.NoError(t, os.WriteFile(filepath.Join(assignment.Folder, "service.go"), []byte(long), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(assignment.Folder, "zz_service.go"),
		[]byte(long+"// End of the large reviewed diff.\n"), 0o600))
	writeTree(t, assignment.Folder, map[string]string{serviceTest: source})
	adoptionTestGit(t, worktree, "add", "backend/candidate_test.go", "backend/service.go", "backend/zz_service.go", "backend/"+serviceTest)
	adoptionTestGit(t, worktree, "commit", "--amend", "-m", "Repair module")
	var priorCheckID string
	for _, failed := range []struct {
		fault   int32
		message string
	}{
		{1, "no longer discovers an original test package"},
		{2, "did not report a result for every original test package"},
		{3, "Go did not resolve a test package inside the selected module"},
	} {
		originalProof.Store(failed.fault)
		_, err = cp.CheckTestRepair(worker)
		require.NoError(t, err)
		cp.work.wait(checkWork)
		view, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		require.NotNil(t, view.TestRepair)
		require.Equal(t, genhighbay.TestRepairState("working"), view.TestRepair.State)
		require.NotNil(t, view.TestRepair.Candidate.OriginalTestProof)
		priorCheckID = view.TestRepair.Candidate.CandidateCheck.OpID
		assert.Equal(t, "setup_failed", view.TestRepair.Candidate.OriginalTestProof.State)
		require.NotNil(t, view.TestRepair.Candidate.OriginalTestProof.Message)
		assert.Contains(t, *view.TestRepair.Candidate.OriginalTestProof.Message, failed.message)
		_, available := view.TestRepair.Approval.AsAvailable()
		assert.False(t, available)
	}
	originalProof.Store(0)
	if shortScratch {
		holdCheckIn.Store(2)
		_, err = cp.CheckTestRepair(worker)
		require.NoError(t, err)
		cp.work.wait(checkWork)
		held := checkHeldRepair()
		proof := held.Candidate.OriginalTestProof
		require.NotNil(t, proof)
		require.DirExists(t, ownHeldCheckScratch(t, proof.OpID))
		assert.NotEqual(t, held.Candidate.CandidateCheck.OpID, proof.OpID)
		assert.EqualValues(t, "passed", held.Candidate.CandidateCheck.State)
		assert.EqualValues(t, "failed", proof.State)
		require.Len(t, proof.FailedPackages, 1)
		assert.Equal(t, []string{"TestStartingBehavior"}, proof.FailedPackages[0].FailedTests)
	}
	repairRuns.Store(0)
	holdRepairTests.Store(true)
	initialCheck, err := cp.CheckTestRepair(worker)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestRepairState("checking"), initialCheck.State)
	var observedVersions []string
	staging := filepath.Join(options.CardsDir, testRepairFile+".tmp")
	var originalID string
	for _, module := range []string{"candidate", "hybrid"} {
		select {
		case arrived := <-heldModule:
			require.Equal(t, module, arrived)
		case <-time.After(15 * time.Second):
			t.Fatalf("the %s test command did not start", module)
		}
		require.EventuallyWithT(t, func(try *assert.CollectT) {
			shown, err := cp.GetWorkspace(user)
			if !assert.NoError(try, err) || !assert.NotNil(try, shown.TestRepair) ||
				!assert.NotNil(try, shown.TestRepair.RunningCheck) {
				return
			}
			check := shown.TestRepair.Candidate.CandidateCheck
			if module == "hybrid" {
				check = shown.TestRepair.Candidate.OriginalTestProof
			}
			running := shown.TestRepair.RunningCheck
			counts, testing := running.Progress.AsTesting()
			if !assert.True(try, testing) || !assert.NotNil(try, check) || !assert.Equal(try, check.OpID, running.OpID) {
				return
			}
			if !assert.Equal(try, 0, counts.Finished, "an execution starts its own count") ||
				!assert.True(try, slices.ContainsFunc(shown.Activity, func(row *genhighbay.WorkspaceActivity) bool {
					return slices.ContainsFunc(row.Work, func(work *genhighbay.WorkspaceActivityWork) bool {
						kind, highbay := work.Actor.AsHighbay()
						return highbay && kind == "repair_check"
					})
				})) {
				return
			}
			observedVersions = append(observedVersions, shown.Version)
			if module == "hybrid" {
				originalID = running.OpID
			}
		}, 5*time.Second, 20*time.Millisecond)

		// Leave the earlier record readable while the check finishes. Its
		// helper must exit before either a retry or an original test execution.
		require.NoError(t, os.Mkdir(staging, 0o700))
		releaseModule <- struct{}{}
		opID, executions := initialCheck.CandidateCheck.OpID, int32(1)
		if module == "hybrid" {
			opID, executions = originalID, 2
		}
		require.EventuallyWithT(t, func(try *assert.CollectT) {
			view, err := cp.GetWorkspace(user)
			if !assert.NoError(try, err) || !assert.NotNil(try, view.TestRepair) ||
				!assert.NotNil(try, view.TestRepair.RunningCheck) {
				return
			}
			running := view.TestRepair.RunningCheck
			save, unsaved := running.Progress.AsUnsaved()
			if !assert.True(try, unsaved, "show the failed write after the Go command ends") {
				return
			}
			assert.Equal(try, genhighbay.RepositoryCheckSaveFailure("storage"), save.Reason)
			assert.Equal(try, opID, running.OpID)
			assert.NotEqual(try, observedVersions[len(observedVersions)-1], view.Version)
		}, 5*time.Second, 20*time.Millisecond)
		waiting, err := cp.CheckTestRepair(worker)
		require.NoError(t, err)
		assert.EqualValues(t, "checking", waiting.State)
		assert.Equal(t, initialCheck.CandidateCheck.OpID, waiting.CandidateCheck.OpID)
		if module == "candidate" {
			assert.Nil(t, waiting.OriginalTestProof, "the original ID is issued only after its checkpoint is saved")
		} else {
			require.NotNil(t, waiting.OriginalTestProof)
			assert.Equal(t, originalID, waiting.OriginalTestProof.OpID)
			assert.Equal(t, "running", waiting.OriginalTestProof.State)
		}
		assert.Equal(t, executions, repairRuns.Load(), "a pending save cannot start another execution")
		require.NoError(t, os.Remove(staging))
	}
	holdRepairTests.Store(false)
	require.Len(t, observedVersions, 2)
	assert.NotEqual(t, observedVersions[0], observedVersions[1])
	cp.work.wait(checkWork)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.TestRepair)
	require.Equal(t, genhighbay.TestRepairState("ready_for_approval"), view.TestRepair.State)
	assert.Nil(t, view.TestRepair.RunningCheck, "only the saved verdicts remain")
	assert.Equal(t, originalID, view.TestRepair.Candidate.OriginalTestProof.OpID)
	assert.EqualValues(t, 2, repairRuns.Load(), "changed tests require a distinct original execution")

	// A cursor for retained output does not grant the repair worker access
	// after a newer check replaces that operation in its assignment.
	priorPage, err := cp.ReadCheckOutput(user, &genhighbay.ReadCheckOutputPayload{OpID: &priorCheckID})
	require.NoError(t, err)
	require.NotNil(t, priorPage.NextCursor)
	priorContinuation := &genhighbay.ReadCheckOutputPayload{Cursor: priorPage.NextCursor}
	_, err = cp.ReadCheckOutput(user, priorContinuation)
	require.NoError(t, err, "the previous operation's output is still readable by the owner")
	_, err = cp.ReadCheckOutput(worker, priorContinuation)
	assertServiceError(t, err, "not_found")
	currentPage, err := cp.ReadCheckOutput(worker, &genhighbay.ReadCheckOutputPayload{
		OpID: new(view.TestRepair.Candidate.CandidateCheck.OpID),
	})
	require.NoError(t, err)
	require.NotNil(t, currentPage.NextCursor)
	beforeDownload, _, found := strings.Cut(currentPage.Text, "==> download")
	require.True(t, found)
	assert.Equal(t, 2, strings.Count(beforeDownload, issue))
	assert.Contains(t, beforeDownload, serviceTest)
	_, err = cp.ReadCheckOutput(worker, &genhighbay.ReadCheckOutputPayload{Cursor: currentPage.NextCursor})
	require.NoError(t, err)

	_, approved := view.TestRepair.Approval.AsAvailable()
	assert.True(t, approved)
	proof := view.TestRepair.Candidate.OriginalTestProof
	require.NotNil(t, proof)
	proofPage, err := cp.ReadCheckOutput(worker, &genhighbay.ReadCheckOutputPayload{OpID: &proof.OpID})
	require.NoError(t, err)
	assert.NotContains(t, proofPage.Text, issue)
	assert.Equal(t, "failed", proof.State)
	originalImports, err := cp.checkedServiceImports(proof.OpID)
	require.NoError(t, err)
	assert.Nil(t, originalImports)
	assert.Equal(t, []*genhighbay.TestPackageFailure{{
		Package: "example.com/service", FailedTests: []string{"TestStartingBehavior"},
	}}, proof.FailedPackages)
	assert.Contains(t, view.TestRepair.Candidate.ChangedFiles, &genhighbay.RepairFileChange{
		Path: "testdata/starting.txt", Change: "deleted", Category: "test",
	})
	diff, err := cp.GetTestRepairDiff(user, &genhighbay.GetTestRepairDiffPayload{RepairID: started.RepairID})
	require.NoError(t, err)
	require.NotNil(t, diff.NextCursor)
	var received strings.Builder
	received.WriteString(diff.Text)
	for page, pages := diff, 0; page.NextCursor != nil; pages++ {
		require.Less(t, pages, 128, "the diff cursor must advance")
		page, err = cp.GetTestRepairDiff(user, &genhighbay.GetTestRepairDiffPayload{
			RepairID: started.RepairID, Cursor: page.NextCursor,
		})
		require.NoError(t, err)
		require.Equal(t, diff.CandidateCommit, page.CandidateCommit)
		received.WriteString(page.Text)
	}
	require.Greater(t, received.Len(), gitReadMaxOutput)
	assert.Contains(t, received.String()[received.Len()-120:], "// End of the large reviewed diff.")

	approval := &genhighbay.ApproveTestRepairPayload{
		RepairID: started.RepairID, CandidateCommit: diff.CandidateCommit, CheckOpID: diff.CheckOpID,
	}
	recovery := &genhighbay.RecoverRepositoryDiffPayload{
		Review:          genhighbay.NewRepositoryReviewRepair(started.RepairID),
		CandidateCommit: diff.CandidateCommit, CheckOpID: diff.CheckOpID,
	}
	assertServiceError(t, cp.RecoverRepositoryDiff(worker, recovery), "forbidden")
	staleRecovery := *recovery
	staleRecovery.CheckOpID = priorCheckID
	assertServiceError(t, cp.RecoverRepositoryDiff(user, &staleRecovery), "conflict")
	staleApproval := *approval
	staleApproval.CheckOpID = priorCheckID
	_, err = cp.ApproveTestRepair(user, &staleApproval)
	assertServiceError(t, err, "conflict")

	// A same-length change is still damaged evidence. Only an explicit
	// recovery rebuilds it, with a new cursor and the original check results.
	patchName := filepath.Join(cp.checkWorkDir, diff.CheckOpID, repositoryDiffFile)
	initialBytes, err := os.ReadFile(patchName)
	require.NoError(t, err)
	damaged := slices.Clone(initialBytes)
	damaged[repositoryDiffHeaderSize] ^= 1
	require.NoError(t, os.WriteFile(patchName, damaged, 0o600))
	_, err = cp.GetTestRepairDiff(user, &genhighbay.GetTestRepairDiffPayload{RepairID: started.RepairID})
	assertServiceError(t, err, "unavailable")
	_, err = cp.ApproveTestRepair(user, approval)
	assertServiceError(t, err, "unavailable")
	assert.Equal(t, string(base), adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	require.NoError(t, cp.RecoverRepositoryDiff(user, recovery))
	restoredBytes, err := os.ReadFile(patchName)
	require.NoError(t, err)
	assert.Equal(t, initialBytes[repositoryDiffHeaderSize:], restoredBytes[repositoryDiffHeaderSize:])
	require.NoError(t, cp.RecoverRepositoryDiff(user, recovery))
	replayedBytes, err := os.ReadFile(patchName)
	require.NoError(t, err)
	assert.Equal(t, restoredBytes, replayedBytes)
	_, err = cp.GetTestRepairDiff(user, &genhighbay.GetTestRepairDiffPayload{
		RepairID: started.RepairID, Cursor: diff.NextCursor,
	})
	assertServiceError(t, err, "unprocessable")
	diff, err = cp.GetTestRepairDiff(user, &genhighbay.GetTestRepairDiffPayload{RepairID: started.RepairID})
	require.NoError(t, err)
	require.NotNil(t, diff.NextCursor)
	assert.Equal(t, recovery.CheckOpID, diff.CheckOpID)
	restored, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, view.TestRepair.Candidate, restored.TestRepair.Candidate)
	assert.EqualValues(t, 2, repairRuns.Load(), "restoring a diff does not run Go tests")

	// The owner can keep reading the candidate on another branch, but cannot
	// apply it there, even if the other branch happens to have the same tip.
	adoptionTestGit(t, repo, "switch", "-c", "other")
	_, err = cp.ApproveTestRepair(user, approval)
	require.ErrorContains(t, err, "check out the branch")
	moved, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	blocked, ok := moved.TestRepair.Approval.AsUnavailable()
	require.True(t, ok)
	assert.Contains(t, blocked.Reason, "check out the branch")
	assert.Equal(t, proof, moved.TestRepair.Candidate.OriginalTestProof)
	assert.NotEqual(t, view.Version, moved.Version)
	adoptionTestGit(t, repo, "switch", "main")

	require.NoError(t, os.WriteFile(filepath.Join(assignment.Folder, "service.go"), []byte(long+"// Reviewed candidate.\n"), 0o600))
	adoptionTestGit(t, worktree, "add", "backend/service.go")
	adoptionTestGit(t, worktree, "commit", "--amend", "-m", "Refine repair")
	_, err = cp.ApproveTestRepair(user, approval)
	require.ErrorContains(t, err, "repair branch has a newer commit")
	_, err = cp.CheckTestRepair(worker)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	_, err = cp.GetTestRepairDiff(user, &genhighbay.GetTestRepairDiffPayload{
		RepairID: started.RepairID, Cursor: diff.NextCursor,
	})
	require.ErrorContains(t, err, "earlier commit or check")
	_, err = cp.ApproveTestRepair(user, approval)
	assertServiceError(t, err, "conflict")
	require.ErrorContains(t, err, "The version you reviewed changed. Choose Review files before approving.")
	approval.CandidateCommit = genhighbay.RepositoryCommit(adoptionTestGit(t, worktree, "rev-parse", "HEAD"))
	currentDiff, err := cp.GetTestRepairDiff(user, &genhighbay.GetTestRepairDiffPayload{RepairID: started.RepairID})
	require.NoError(t, err)
	approval.CheckOpID = currentDiff.CheckOpID

	// A saved review can list a separate module's file the commit never changed.
	// The approval control and the action refuse it the same way, and the
	// candidate and its diff stay until the owner discards the repair.
	cp.mu.Lock()
	checked, found, err := cp.cards.loadTestRepair()
	require.NoError(t, err)
	require.True(t, found)
	checkedCandidate := *checked.Candidate
	widened := checkedCandidate
	widened.ChangedFiles = append(slices.Clone(checkedCandidate.ChangedFiles),
		&genhighbay.RepairFileChange{Path: "tools/tool.go", Change: "modified", Category: "production"})
	checked.Candidate = &widened
	require.NoError(t, cp.cards.saveTestRepair(checked))
	cp.mu.Unlock()
	const mismatch = `entry for "tools/tool.go" does not match the checked commit`
	widenedView, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	unavailable, ok := widenedView.TestRepair.Approval.AsUnavailable()
	require.True(t, ok)
	assert.Contains(t, unavailable.Reason, mismatch)
	assert.Contains(t, unavailable.Reason, "discard it and start again")
	_, err = cp.ApproveTestRepair(user, approval)
	require.ErrorContains(t, err, mismatch)
	_, err = cp.GetTestRepairDiff(user, &genhighbay.GetTestRepairDiffPayload{RepairID: started.RepairID})
	require.NoError(t, err)
	assert.Equal(t, string(base), adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	// Missing, malformed or duplicate entries cannot authorize a merge.
	// The page still reads the candidate and explains the refusal.
	for _, corrupt := range []struct {
		files  []*genhighbay.RepairFileChange
		reason string
	}{
		{append(slices.Clone(checkedCandidate.ChangedFiles), nil),
			fmt.Sprintf("cannot read 1 of the %d changed files", len(checkedCandidate.ChangedFiles)+1)},
		{[]*genhighbay.RepairFileChange{}, "lists no changed files"},
		{checkedCandidate.ChangedFiles[1:], "does not match the checked commit"},
		{append(slices.Clone(checkedCandidate.ChangedFiles), checkedCandidate.ChangedFiles[0]), "does not match the checked commit"},
		{[]*genhighbay.RepairFileChange{{Path: "../outside.go", Change: "added", Category: "production"}},
			`entry for "../outside.go" does not match the checked commit`},
		// An earlier build accepted a new nested module in another letter case.
		{append(slices.Clone(checkedCandidate.ChangedFiles),
			&genhighbay.RepairFileChange{Path: "extra/Go.Mod", Change: "added", Category: "manifest"},
			&genhighbay.RepairFileChange{Path: "extra/new.go", Change: "added", Category: "production"}),
			`entry for "extra/Go.Mod" does not match the checked commit`},
	} {
		cp.mu.Lock()
		saved := checkedCandidate
		saved.ChangedFiles = corrupt.files
		checked.Candidate = &saved
		require.NoError(t, cp.cards.saveTestRepair(checked))
		cp.mu.Unlock()
		corruptView, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		assert.NotContains(t, corruptView.TestRepair.Candidate.ChangedFiles, (*genhighbay.RepairFileChange)(nil))
		unavailable, ok := corruptView.TestRepair.Approval.AsUnavailable()
		require.True(t, ok)
		assert.Contains(t, unavailable.Reason, corrupt.reason)
		assert.Contains(t, unavailable.Reason, "discard it and start again")
		_, err = cp.ApproveTestRepair(user, approval)
		require.ErrorContains(t, err, corrupt.reason)
	}
	// A restart before Git moved cannot apply an incomplete saved review.
	cp.mu.Lock()
	missing := checkedCandidate
	missing.ChangedFiles = checkedCandidate.ChangedFiles[1:]
	checked.Candidate, checked.State = &missing, "merging"
	require.NoError(t, cp.cards.saveTestRepair(checked))
	cp.mu.Unlock()
	cp.reconcileRepairWrite(checked)
	assert.Equal(t, string(base), adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	cp.mu.Lock()
	checked, found, err = cp.cards.loadTestRepair()
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, genhighbay.TestRepairState("ready_for_approval"), checked.State)
	assert.Contains(t, checked.Message, "does not match the checked commit")
	checked.Candidate = &checkedCandidate
	require.NoError(t, cp.cards.saveTestRepair(checked))
	cp.mu.Unlock()

	ready, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Nil(t, ready.TestRepair.Message, "an unrelated error from the earlier review is not a Git refusal")

	// An already saved review may have reached approval with a checkout rule.
	// Its evidence stays readable, but it must not stop the worker or write Git.
	writeTree(t, assignment.Folder, map[string]string{"testdata/.GITATTRIBUTES": "*.txt -text\n"})
	adoptionTestGit(t, worktree, "add", "backend/testdata/.GITATTRIBUTES")
	adoptionTestGit(t, worktree, "commit", "--amend", "-m", "Previously reviewed checkout rule")
	oldReview := checkedCandidate
	oldReview.Commit = genhighbay.RepositoryCommit(adoptionTestGit(t, worktree, "rev-parse", "HEAD"))
	oldReview.ChangedFiles, err = isolatedCommitChanges(t.Context(), repo, "backend", base, oldReview.Commit)
	require.NoError(t, err)
	oldCheck := *oldReview.CandidateCheck
	oldCheck.OpID = newOperationID()
	oldReview.CandidateCheck = &oldCheck
	oldEvidence := filepath.Join(cp.checkWorkDir, oldCheck.OpID)
	require.NoError(t, os.Mkdir(oldEvidence, 0o700))
	require.NoError(t, captureRepositoryDiff(t.Context(), repo, string(base), string(oldReview.Commit),
		openTestEvidenceRoot(t, oldEvidence)))
	cp.mu.Lock()
	checked.Candidate = &oldReview
	saveOldReview := cp.cards.saveTestRepair(checked)
	cp.mu.Unlock()
	require.NoError(t, saveOldReview)
	oldReviewView, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	oldApproval, ok := oldReviewView.TestRepair.Approval.AsUnavailable()
	require.True(t, ok)
	assert.Contains(t, oldApproval.Reason, `"testdata/.GITATTRIBUTES"`)
	assert.Contains(t, oldApproval.Reason, "discard it and start again")
	assert.True(t, oldReviewView.TestRepair.DiffAvailable)
	oldDiff, err := cp.GetTestRepairDiff(user, &genhighbay.GetTestRepairDiffPayload{RepairID: started.RepairID})
	require.NoError(t, err)
	assert.Equal(t, oldReview.Commit, oldDiff.CandidateCommit)
	assert.Equal(t, oldCheck.OpID, oldDiff.CheckOpID)
	oldApply := *approval
	oldApply.CandidateCommit = oldReview.Commit
	oldApply.CheckOpID = oldCheck.OpID
	_, err = cp.ApproveTestRepair(user, &oldApply)
	require.ErrorContains(t, err, oldApproval.Reason)
	assert.Equal(t, string(base), adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	adoptionTestGit(t, worktree, "switch", "-C", checked.branch(), string(approval.CandidateCommit))
	cp.mu.Lock()
	checked.Candidate = &checkedCandidate
	restoreReview := cp.cards.saveTestRepair(checked)
	cp.mu.Unlock()
	require.NoError(t, restoreReview)

	attributes := filepath.Join(repo, ".git", "info", "attributes")
	require.NoError(t, os.WriteFile(attributes, nil, 0o600))
	refusal := postRepositoryApproval(t, cp, user, genhighbayhttp.ApproveTestRepairHighbayPath(string(approval.RepairID)),
		string(approval.CandidateCommit), approval.CheckOpID)
	assert.Contains(t, refusal.Message, "Git's local info/attributes file")
	assert.Contains(t, refusal.Message, "even if it is empty")
	assert.NotContains(t, refusal.Message, "manually")
	refused, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.EqualValues(t, "ready_for_approval", refused.TestRepair.State)
	assert.Equal(t, approval.CheckOpID, refused.TestRepair.Candidate.CandidateCheck.OpID)
	assert.Equal(t, &refusal.Message, refused.TestRepair.Message)
	assert.Equal(t, string(base), adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	require.NoError(t, os.Remove(attributes))

	adoptionTestGit(t, repo, "switch", "-c", "newer-tip")
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Advance the project")
	newerTip := adoptionTestGit(t, repo, "rev-parse", "HEAD")
	_, err = cp.ApproveTestRepair(user, approval)
	require.ErrorContains(t, err, "Expected commit "+string(base))
	require.ErrorContains(t, err, "Found commit "+newerTip)
	adoptionTestGit(t, repo, "switch", "main")

	_, err = cp.DiscardTestRepair(user, &genhighbay.DiscardTestRepairPayload{RepairID: approval.RepairID})
	require.NoError(t, err)
	keptView, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, keptView.DiscardedRepairs, 1)
	kept := keptView.DiscardedRepairs[0]
	require.NoError(t, cp.ReopenDiscardedRepair(user, &genhighbay.ReopenDiscardedRepairPayload{ID: kept.ID, RetentionID: kept.RetentionID}))
	originalCopy := worktree + "-original"
	require.NoError(t, os.Rename(worktree, originalCopy))
	require.NoError(t, os.CopyFS(worktree, os.DirFS(originalCopy)))
	require.NoError(t, checked.checkout(cp.cards.dir).inspect(user))
	_, err = cp.ApproveTestRepair(user, approval)
	require.ErrorContains(t, err, "original repair copy")
	assert.Equal(t, string(base), adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	require.NoError(t, os.Rename(worktree, worktree+"-replacement"))
	require.NoError(t, os.Rename(originalCopy, worktree))

	notes := filepath.Join(repo, "notes.txt")
	require.NoError(t, os.WriteFile(notes, []byte("untracked project notes"), 0o600))
	merged, err := cp.ApproveTestRepair(user, approval)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestRepairState("merged"), merged.State)
	assert.Equal(t, string(approval.CandidateCommit), adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	note, err := os.ReadFile(notes)
	require.NoError(t, err)
	assert.Equal(t, "untracked project notes", string(note))
	// A clean working copy goes with its branch and leaves nothing to report.
	assert.Nil(t, merged.Message)
	_, err = os.Stat(worktree)
	require.ErrorIs(t, err, os.ErrNotExist)
	repairBranch := "highbay/fix-" + string(started.RepairID)
	assert.Empty(t, adoptionTestGit(t, repo, "branch", "--list", repairBranch))
	_, err = cp.GetTestRepairAssignment(worker)
	require.ErrorContains(t, err, "no active test repair")
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Adoption)
	assert.Equal(t, "passed", workspace.Adoption.Baseline.State)
	assert.Equal(t, merged.Candidate.CandidateCheck.OpID, workspace.Adoption.Baseline.OpID)
	startingEvidence, err := cp.GetBaselineTestFailures(user, evidenceRequest)
	require.NoError(t, err)
	assert.Equal(t, evidence, startingEvidence)
	require.NotNil(t, workspace.Migration)
	assert.Equal(t, "restart", workspace.Migration.State)
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "start")

	// Recreate the saved records from the window after Git changed and
	// before the server wrote the new baseline and repair completion.
	cp.mu.Lock()
	saved, found, loadErr := cp.cards.loadTestRepair()
	saved.State = "merging"
	if saved.Target.VolumeID != "" {
		// Keep the recorded APFS volume and inode while simulating the old
		// mount's device number in both records that recovery reads.
		saved.Target.Device++
	}
	repairErr := cp.cards.saveTestRepair(saved)
	baselineErr := cp.cards.saveAdoption(savedAdoption{BaselineTarget: saved.Target, Baseline: saved.Baseline})
	cp.mu.Unlock()
	require.NoError(t, loadErr)
	require.True(t, found)
	require.NoError(t, repairErr)
	require.NoError(t, baselineErr)
	// In that window the working copy was still there, and its branch
	// gained a commit before the server came back.
	adoptionTestGit(t, repo, "worktree", "add", "--quiet", "-b", repairBranch, "--", worktree, string(approval.CandidateCommit))
	require.NoError(t, os.WriteFile(filepath.Join(worktree, "later.txt"), []byte("later work"), 0o600))
	adoptionTestGit(t, worktree, "add", "later.txt")
	adoptionTestGit(t, worktree, "commit", "-m", "Later work")
	laterTip := adoptionTestGit(t, worktree, "rev-parse", "HEAD")
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, options)
	cp.work.wait(checkWork)
	reopened, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, reopened.TestRepair)
	require.NotNil(t, reopened.Adoption)
	assert.Equal(t, genhighbay.TestRepairState("merged"), reopened.TestRepair.State)
	assert.Equal(t, new("Highbay kept this working copy and branch "+repairBranch+
		" because the branch changed after the approval. Check both for work you want to keep.\n"+worktree),
		reopened.TestRepair.Message)
	assert.Equal(t, laterTip, adoptionTestGit(t, repo, "rev-parse", "refs/heads/"+repairBranch))
	assert.FileExists(t, filepath.Join(worktree, "later.txt"))
	assert.Equal(t, workspace.Adoption.Baseline, reopened.Adoption.Baseline)
	// Recovery keeps the original operation's typed evidence outside the
	// mounted module, even after the repair checkout is gone.
	findings, err := cp.checkedServiceImports(reopened.Adoption.Baseline.OpID)
	require.NoError(t, err)
	require.Len(t, findings, 2)
	for i, file := range []string{serviceTest, serviceFile} {
		assert.Equal(t, importguard.SourceIssue{
			Rule: importguard.RuleModulePackage, Service: "orders", File: file, Imported: "example.com/service",
		}, findings[i].SourceIssue)
		assert.Contains(t, findings[i].Message, issue)
	}
	assert.Equal(t, string(approval.CandidateCommit), adoptionTestGit(t, repo, "rev-parse", "refs/heads/main"))
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "start")

	restart := &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		ChangeID: feature.ChangeID, Commit: approval.CandidateCommit, Service: submission.Service,
	}
	outdated := *restart
	outdated.Commit = earlier
	_, err = cp.StartSavedRepositoryBrief(user, &outdated)
	require.ErrorContains(t, err, "current commit that passed its baseline")
	adoptionTestGit(t, repo, "switch", "-c", "same-tip")
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "none")
	_, err = cp.StartSavedRepositoryBrief(user, restart)
	require.ErrorIs(t, err, errMigrationCheckoutMoved)
	adoptionTestGit(t, repo, "switch", "main")
	restarted, err := cp.StartSavedRepositoryBrief(user, restart)
	require.NoError(t, err)
	assert.Equal(t, feature.ChangeID, restarted.ChangeID)
	assert.Equal(t, feature.Brief, restarted.Brief)
	assert.Equal(t, feature.Attachments, restarted.Attachments)
	assert.Equal(t, approval.CandidateCommit, restarted.Delivery.Commit)
	assert.Equal(t, submission.Strategy, restarted.Delivery.Strategy)
	cp.work.wait(checkWork)
	replayed, err := cp.StartRepositoryBrief(user, submission)
	require.NoError(t, err)
	assert.Equal(t, restarted.ChangeID, replayed.ChangeID)
	assert.Equal(t, restarted.Delivery.Commit, replayed.Delivery.Commit)
	_, err = cp.StartSavedRepositoryBrief(user, restart)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	migrationWakes := 0
	for _, call := range fixture.calls {
		if call == "wake-migration" {
			migrationWakes++
		}
	}
	assert.Equal(t, 1, migrationWakes)
	assert.NotContains(t, fixture.calls, "wake:"+feature.ChangeID)

	guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerGuide, CallerID: "architect"})
	changes, err := cp.ListChanges(guide)
	require.NoError(t, err)
	require.NotNil(t, changes.MigrationToFrame)
	migration, err := testchange.OpenedRequest(cp.BeginMigrationChange(guide, &genhighbay.BeginMigrationChangePayload{
		ChangeID: changes.MigrationToFrame.ChangeID, StartingCommit: changes.MigrationToFrame.StartingCommit,
		Brief: "Move the existing service without changing its behavior.",
	}))
	require.NoError(t, err)
	opened, err := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: migration.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, approval.CandidateCommit, opened.RepositoryScope.Commit)
	staleRestart := *restart
	staleRestart.Commit = base
	_, err = cp.StartSavedRepositoryBrief(user, &staleRestart)
	require.ErrorContains(t, err, "the separate migration has already started")
}

// postRepositoryApproval exercises the browser's generated approval route.
func postRepositoryApproval(
	t *testing.T, cp *ControlPlane, user context.Context, path, commit, check string,
) goahttp.ErrorResponse {
	t.Helper()
	principal, ok := PrincipalFromContext(user)
	require.True(t, ok)
	body := fmt.Sprintf("{\"candidate_commit\":%q,\"check_op_id\":%q}", commit, check)
	req := httptest.NewRequestWithContext(user, http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(BrowserBuildHeader, ViewsPageScriptSHA256)
	out := httptest.NewRecorder()
	NewHTTPHandler(cp, func(*http.Request) (Principal, error) { return principal, nil }).ServeHTTP(out, req)
	assert.Equal(t, http.StatusConflict, out.Code, out.Body.String())
	assert.Equal(t, "conflict", out.Header().Get("goa-error"))
	var refusal goahttp.ErrorResponse
	require.NoError(t, json.Unmarshal(out.Body.Bytes(), &refusal))
	assert.Equal(t, "conflict", refusal.Name)
	return refusal
}

// TestTestRepairStartsWithTheReasonDiscoverShows verifies that a repair on a
// checkout Highbay has not adopted takes the reason Discover offers from the
// saved checks without running Go again: the saved dependency update, which
// Discover shows before a failed baseline, or the failed baseline's tests.
func TestTestRepairStartsWithTheReasonDiscoverShows(t *testing.T) {
	block := &genhighbay.DependencyFloorBlock{Modules: []*genhighbay.ModuleFloorBlock{
		{Module: "goa.design/goa/v3", ResolvedVersion: "v3.20.0", Floor: "v3.21.0"},
	}}
	for _, tc := range []struct {
		name, dependencies string
		block              *genhighbay.DependencyFloorBlock
		baseline, next     string
		reason, refusal    string
	}{
		{name: "failed baseline", dependencies: "passed", baseline: "tests_failed", next: "fix_tests", reason: "failed_baseline"},
		{name: "dependency update and a failed baseline", dependencies: "update", block: block,
			baseline: "tests_failed", next: "prepare_dependency_update", reason: "dependency_floor"},
		{name: "recoverable baseline cleanup", dependencies: "passed", baseline: "cleanup_pending",
			next: "retry_check_cleanup", refusal: "retry cleanup or run a fresh check in Discover"},
		{name: "unverified baseline cleanup", dependencies: "passed", baseline: "cleanup_unverified",
			next: "rerun_baseline", refusal: "run a fresh check in Discover"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSavedDependencyCheck(t, testCheckHelper(t))
			bin := realTempDir(t)
			ran := filepath.Join(bin, "ran")
			require.NoError(t, os.WriteFile(filepath.Join(bin, "go"),
				[]byte("#!/bin/sh\n: > "+shellQuoteForTest(ran)+"\nexit 1\n"), 0o700))
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			saved := s.load(t)
			saved.Dependencies.State, saved.Dependencies.Block = tc.dependencies, tc.block
			saved.BaselineTarget = s.target
			saved.Baseline = &genhighbay.BaselineCheck{
				OpID: newOperationID(), Commit: s.target.Commit, ModulePath: s.target.Module, State: tc.baseline,
			}
			if tc.refusal != "" {
				saved.Baseline.Verdict = new(genhighbay.BaselineVerdict("tests_failed"))
			}
			require.NoError(t, s.cp.cards.saveAdoption(saved))
			overview, err := s.cp.GetWorkspace(s.user)
			require.NoError(t, err)
			require.EqualValues(t, tc.next, overview.Adoption.NextAction)
			if tc.refusal != "" {
				_, err = s.cp.StartTestRepair(s.user, &genhighbay.StartTestRepairPayload{Commit: s.target.Commit})
				assertRefusalSays(t, err, "unprocessable", tc.refusal)
				assert.NoFileExists(t, ran, "a stale Prepare a fix action runs no Go command")
				return
			}

			if tc.block != nil {
				// The saved dependency failure is readable again before
				// the server's next recovery pass releases its slot.
				s.opts.checkRecoveryRetry = time.Hour
				path := s.unreadableRestart(t)
				require.NoError(t, os.Chmod(path, 0o600))
				waiting, err := s.cp.GetWorkspace(s.user)
				require.NoError(t, err)
				assert.EqualValues(t, "wait_for_repository_check", waiting.Adoption.NextAction)
				require.NotNil(t, waiting.Adoption.RepositoryCheckWait)
				assert.Equal(t, tc.next, waiting.Adoption.RepositoryCheckWait.BlockedStep)
				assert.Equal(t, tc.block, waiting.Adoption.Repository.DependencyFloorBlock)
				_, err = s.cp.StartTestRepair(s.user, &genhighbay.StartTestRepairPayload{Commit: s.target.Commit})
				assertRefusalSays(t, err, "conflict", "wait for the repository check shown in Discover")
				settled, err := s.cp.settleSavedDependencyCheck()
				require.NoError(t, err)
				require.True(t, settled)
				resumed, err := s.cp.GetWorkspace(s.user)
				require.NoError(t, err)
				assert.EqualValues(t, tc.next, resumed.Adoption.NextAction)
				// Stop the startup recovery timer before waiting for
				// the repair's background work below.
				s.restart(t)
			}

			repair, err := s.cp.StartTestRepair(s.user, &genhighbay.StartTestRepairPayload{Commit: s.target.Commit})
			require.NoError(t, err)
			s.cp.work.wait(checkWork)
			assert.EqualValues(t, tc.reason, repair.Reason.Kind())
			if floor, ok := repair.Reason.AsDependencyFloor(); ok {
				assert.Equal(t, tc.block, floor)
			}
			if baseline, ok := repair.Reason.AsFailedBaseline(); ok {
				assert.Equal(t, saved.Baseline, baseline)
			}
			assert.NoFileExists(t, ran, "the repair Discover offers runs no Go command")
		})
	}
}
