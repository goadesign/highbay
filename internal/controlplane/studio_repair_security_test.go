// This file tests security, concurrency, and fail-closed repair invariants on
// Studio verification runs:
//   - pass and running-run preservation across the unlocked preflight window of
//     reopenStudioSlicesForRepair;
//   - no mutation of dropped Studio builds by repair reopening;
//   - path-free error redaction on real *os.PathError failures across
//     GetBuilderAssignment, GetBuild, ProjectStatus, latestCurrentStudioFailedRun,
//     and ApproveMerge;
//   - non-deadlocking workspaceMu handling when a writer is queued during
//     reopenStudioSlicesForRepair and GetBuilderAssignment;
//   - fail-closed narrowing on SuiteError/abnormal SuiteExit, non-identifier
//     boundary checks on services/<svc>/ paths, unresolved Area/Dispatch/Process
//     step targets, and !buildInForce Studio runs.
package controlplane

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/eval"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	suitecmd "github.com/goadesign/highbay/verify/suite"
)

// TestStudioRepairPreservesLatePassAndRunningRunAcrossLockWindow proves that
// reopenStudioSlicesForRepair re-checks durable runs under studioRunMu and
// c.mu.Lock so neither a late-finishing passing run nor a concurrently started
// running verification run can be erased by reopening slices from an older failure.
func TestStudioRepairPreservesLatePassAndRunningRunAcrossLockWindow(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		injectState string
	}{
		{name: "late_pass_written_before_lock", injectState: "passed"},
		{name: "concurrent_running_run_started_before_lock", injectState: "running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runsDir := t.TempDir()
			reportDir := t.TempDir()
			cp := newBuildControlPlane(t, Options{
				BuildCacheDir:   t.TempDir(),
				RunsDir:         runsDir,
				WrittenTestRuns: &WrittenTestRuns{ReportDir: reportDir, Timeout: time.Minute},
			})
			card := buildableChange(t, cp, "chg-race-"+tc.injectState)
			g0 := strings.Repeat("1", 40)
			assembled := strings.Repeat("2", 40)
			testsCommit := strings.Repeat("3", 40)
			startedAt := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
			t1 := startedAt.Add(1 * time.Minute)
			t2 := startedAt.Add(2 * time.Minute)

			cp.mu.RLock()
			rec, found, err := cp.cards.load(card.ChangeID)
			cp.mu.RUnlock()
			require.NoError(t, err)
			require.True(t, found)

			madeFrom := madeFromSnapshot{Start: madeFromStart{Write: 1, ProjectCommit: g0}}
			if rec.madeFrom != nil {
				madeFrom = *rec.madeFrom
			}
			saved := buildFile{
				ChangeID:           card.ChangeID,
				RequestRevision:    card.RequestRevision,
				StartedAt:          startedAt,
				Number:             1,
				Base:               g0,
				DesignCommit:       rec.designCommit,
				MadeFrom:           madeFrom,
				Answers:            []*genhighbay.ConfirmedAnswer{},
				Examples:           []*genhighbay.AcceptanceExample{},
				PreservedBehaviors: []string{},
				Roles:              buildRolesBuilderAndTestWriter,
				AttemptID:          "attempt-race-1",
				BaseGeneration:     0,
				BaseCommits:        map[int]string{0: g0},
				AssembledCommit:    assembled,
				WorkerSlots: []savedBuilderWorkerSlot{
					{Slot: 1, Handle: "builder-1"},
					{Slot: 2, Handle: "builder-2"},
				},
				Slices: []sliceAssignment{
					{
						ServiceKey: "intake", State: "checked", WorkerSlot: 1, WorkerHandle: "builder-1",
						BaseGeneration: 0, SliceCommit: strings.Repeat("a", 40), TreeDigest: strings.Repeat("b", 40),
						ProofDigest: strings.Repeat("c", 64), LastCheckAt: &t1, Read: true,
					},
					{
						ServiceKey: "triage", State: "checked", WorkerSlot: 2, WorkerHandle: "builder-2",
						BaseGeneration: 0, SliceCommit: strings.Repeat("d", 40), TreeDigest: strings.Repeat("e", 40),
						ProofDigest: strings.Repeat("f", 64), LastCheckAt: &t2, Read: true,
					},
				},
				ReportNumber: 1,
				TestWriter:   testWriterAssignment{State: testsAccepted, Commit: testsCommit, CheckedAt: startedAt, Read: true},
			}
			targetID := addVerificationTargetFixture(t, &saved)
			cp.mu.Lock()
			saveErr := cp.cards.saveOpenBuild(saved)
			cp.mu.Unlock()
			require.NoError(t, saveErr)

			gen0 := 0
			makeReq := func(runID string, acceptedAt time.Time) verifyrun.Request {
				return verifyrun.Request{
					RunID: runID, Owner: "alice@example.com", ChangeID: card.ChangeID,
					AcceptedAt: acceptedAt, Timeout: time.Minute,
					Plan: verify.Plan{
						Tests:           verify.TestsWritten,
						BaseCommit:      g0,
						CandidateCommit: assembled,
						RequestRevision: card.RequestRevision,
						SuiteCommit:     testsCommit,
						ReportDir:       reportDir,
					},
					StoryContext: verifyrun.StoryContext{
						State: verifyrun.StoryRecorded, BuildNumber: 1, BuildStartedAt: startedAt,
						TargetID: targetID, BaseGeneration: &gen0,
					},
				}
			}
			makeCompleted := func(runID string, acceptedAt time.Time, passed bool) verifyrun.Run {
				art := []eval.Artifact{
					{Name: "candidate:intake", URI: "sha256:aaa"},
					{Name: "candidate:triage", URI: "sha256:bbb"},
				}
				exitCode := suitecmd.ExitFailed
				if passed {
					exitCode = suitecmd.ExitPassed
				}
				rep, rErr := verify.Assemble(
					verify.Binding{
						CandidateCommit: assembled, RequestRevision: card.RequestRevision,
						SuiteID: "race_suite", SuiteCommit: testsCommit,
						Artifacts: map[string]string{"intake": "aaa", "triage": "bbb"}, Environment: "sim",
					},
					verify.Suite{
						ID: "race_suite", Environment: "sim",
						Scenarios: []verify.Scenario{{ID: "public_check", Holdout: false}},
					},
					eval.Report{
						SuiteID: "race_suite", Passed: passed,
						Scenarios: []eval.ScenarioReport{{
							ID: "public_check", StartedAt: acceptedAt, Passed: passed,
							Result: &eval.Result{
								Artifacts: art,
								Checks:    []eval.Check{{Name: "services/intake/handler.go", Passed: passed}},
							},
						}},
					},
					exitCode,
				)
				require.NoError(t, rErr)
				return verifyrun.Run{
					Request: makeReq(runID, acceptedAt),
					State:   verifyrun.State{Kind: verifyrun.StateCompleted, Report: rep},
				}
			}

			// Initial failed run exists on disk before reopenStudioSlicesForRepair runs.
			failedRun := makeCompleted(strings.Repeat("1", 32), startedAt.Add(3*time.Minute), false)
			writeStudioRunOnDisk(t, runsDir, reportDir, failedRun)

			hookCalled := false
			cp.studioRepairBeforeLock = func() {
				hookCalled = true
				switch tc.injectState {
				case "passed":
					passRun := makeCompleted(strings.Repeat("2", 32), startedAt.Add(4*time.Minute), true)
					writeStudioRunOnDisk(t, runsDir, reportDir, passRun)
				case "running":
					runReq := makeReq(strings.Repeat("3", 32), startedAt.Add(4*time.Minute))
					runDir := filepath.Join(runsDir, runReq.RunID)
					require.NoError(t, os.MkdirAll(runDir, 0o700))
					lockFile, lErr := os.OpenFile(filepath.Join(runDir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
					require.NoError(t, lErr)
					t.Cleanup(func() {
						assert.NoError(t, lockFile.Close())
					})
					require.NoError(t, syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
					require.NoError(t, os.WriteFile(filepath.Join(runDir, "progress.json"),
						[]byte(`{"stage":"checkout"}`), 0o600))
					raw, mErr := json.Marshal(runReq)
					require.NoError(t, mErr)
					require.NoError(t, os.WriteFile(filepath.Join(runDir, "request.json"), raw, 0o600))
				}
			}

			owner := Principal{ID: "alice@example.com", CallerID: "builder-1", Kind: CallerBuilder}
			require.NoError(t, reopenBuilderRepairForTest(cp, t.Context(), owner, card.ChangeID, cp.activeWorkspaceDir))
			require.True(t, hookCalled, "preflight must have observed the failed run before lock")

			cp.mu.RLock()
			after, stillFound, loadErr := cp.cards.loadOpenBuild()
			cp.mu.RUnlock()
			require.NoError(t, loadErr)
			require.True(t, stillFound)
			assert.Equal(t, assembled, after.AssembledCommit, "late %s run must preserve AssembledCommit", tc.injectState)
			assert.Empty(t, after.LastRepairedRunID, "late %s run must not record LastRepairedRunID", tc.injectState)
			for _, sl := range after.Slices {
				assert.Equal(t, "checked", sl.State, "slice %s must stay checked", sl.ServiceKey)
			}
		})
	}
}

// TestStudioRepairNeverMutatesDroppedBuild proves that once made_from.json marks
// an open Studio build dropped, reopenStudioSlicesForRepair leaves
// build.json untouched even when an unrepaired failed run exists on disk.
func TestStudioRepairNeverMutatesDroppedBuild(t *testing.T) {
	t.Parallel()

	runsDir := t.TempDir()
	reportDir := t.TempDir()
	cp := newBuildControlPlane(t, Options{
		BuildCacheDir:   t.TempDir(),
		RunsDir:         runsDir,
		WrittenTestRuns: &WrittenTestRuns{ReportDir: reportDir, Timeout: time.Minute},
	})
	card := buildableChange(t, cp, "chg-dropped-repair")
	g0 := strings.Repeat("1", 40)
	assembled := strings.Repeat("2", 40)
	testsCommit := strings.Repeat("3", 40)
	startedAt := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	t1 := startedAt.Add(time.Minute)

	cp.mu.RLock()
	rec, found, err := cp.cards.load(card.ChangeID)
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)

	madeFrom := madeFromSnapshot{Start: madeFromStart{Write: 1, ProjectCommit: g0}}
	if rec.madeFrom != nil {
		madeFrom = *rec.madeFrom
	}
	saved := buildFile{
		ChangeID:           card.ChangeID,
		RequestRevision:    card.RequestRevision,
		StartedAt:          startedAt,
		Number:             1,
		Base:               g0,
		DesignCommit:       rec.designCommit,
		MadeFrom:           madeFrom,
		Answers:            []*genhighbay.ConfirmedAnswer{},
		Examples:           []*genhighbay.AcceptanceExample{},
		PreservedBehaviors: []string{},
		Roles:              buildRolesBuilderAndTestWriter,
		AttemptID:          "attempt-drop-1",
		BaseGeneration:     0,
		BaseCommits:        map[int]string{0: g0},
		AssembledCommit:    assembled,
		WorkerSlots:        []savedBuilderWorkerSlot{{Slot: 1, Handle: "builder-1"}},
		Slices: []sliceAssignment{{
			ServiceKey: "intake", State: "checked", WorkerSlot: 1, WorkerHandle: "builder-1",
			BaseGeneration: 0, SliceCommit: strings.Repeat("a", 40), TreeDigest: strings.Repeat("b", 40),
			ProofDigest: strings.Repeat("c", 64), LastCheckAt: &t1, Read: true,
		}},
		ReportNumber: 1,
		TestWriter:   testWriterAssignment{State: testsAccepted, Commit: testsCommit, CheckedAt: startedAt, Read: true},
	}
	targetID := addVerificationTargetFixture(t, &saved)
	cp.mu.Lock()
	saveErr := cp.cards.saveOpenBuild(saved)
	cp.mu.Unlock()
	require.NoError(t, saveErr)

	gen0 := 0
	rep, err := verify.Assemble(
		verify.Binding{
			CandidateCommit: assembled, RequestRevision: card.RequestRevision,
			SuiteID: "drop_suite", SuiteCommit: testsCommit,
			Artifacts: map[string]string{"intake": "aaa"}, Environment: "sim",
		},
		verify.Suite{
			ID: "drop_suite", Environment: "sim",
			Scenarios: []verify.Scenario{{ID: "public_check", Holdout: false}},
		},
		eval.Report{
			SuiteID: "drop_suite", Passed: false,
			Scenarios: []eval.ScenarioReport{{
				ID: "public_check", StartedAt: startedAt.Add(2 * time.Minute), Passed: false,
				Result: &eval.Result{
					Artifacts: []eval.Artifact{{Name: "candidate:intake", URI: "sha256:aaa"}},
					Checks:    []eval.Check{{Name: "services/intake/handler.go", Passed: false}},
				},
			}},
		},
		suitecmd.ExitFailed,
	)
	require.NoError(t, err)
	writeStudioRunOnDisk(t, runsDir, reportDir, verifyrun.Run{
		Request: verifyrun.Request{
			RunID: strings.Repeat("4", 32), Owner: "alice@example.com", ChangeID: card.ChangeID,
			AcceptedAt: startedAt.Add(2 * time.Minute), Timeout: time.Minute,
			Plan: verify.Plan{
				Tests: verify.TestsWritten, BaseCommit: g0, CandidateCommit: assembled,
				RequestRevision: card.RequestRevision, SuiteCommit: testsCommit, ReportDir: reportDir,
			},
			StoryContext: verifyrun.StoryContext{
				State: verifyrun.StoryRecorded, BuildNumber: 1, BuildStartedAt: startedAt,
				TargetID: targetID, BaseGeneration: &gen0,
			},
		},
		State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: rep},
	})

	// Drop the build between unlocked preflight and studioRunMu/c.mu.Lock (exact
	// concurrent DropBuild race), confirming the locked activeBuildFound guard
	// prevents mutating build.json.
	hookCalled := false
	cp.studioRepairBeforeLock = func() {
		hookCalled = true
		cp.mu.Lock()
		prov, hasProv, provErr := cp.cards.loadMadeFrom()
		if provErr == nil {
			if !hasProv {
				prov = madeFromRecord{Start: saved.MadeFrom.Start}
			}
			prov.Write = max(prov.Write, saved.MadeFrom.Start.Write) + 1
			prov.Start.Write = prov.Write
			prov.Start.Dropped = &droppedBuild{
				ChangeID:  saved.ChangeID,
				StartedAt: saved.StartedAt,
				Number:    saved.Number,
			}
			provErr = cp.cards.saveMadeFrom(prov)
		}
		cp.mu.Unlock()
		require.NoError(t, provErr)
	}

	owner := Principal{ID: "alice@example.com", CallerID: "builder-1", Kind: CallerBuilder}
	require.NoError(t, reopenBuilderRepairForTest(cp, t.Context(), owner, card.ChangeID, cp.activeWorkspaceDir))
	require.True(t, hookCalled)

	cp.mu.RLock()
	after, stillFound, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, stillFound)
	assert.Equal(t, assembled, after.AssembledCommit, "dropped build must not lose AssembledCommit")
	assert.Empty(t, after.LastRepairedRunID, "dropped build must not record LastRepairedRunID")
	assert.Equal(t, "checked", after.Slices[0].State, "dropped build slice must remain checked")
}

// TestStudioVerificationRunsPathRedactionOnRealOSError creates a genuine
// *os.PathError inside runsDir (request.json created as a directory) and proves
// no MCP or control-plane boundary leaks the private runsDir path in its error.
func TestStudioVerificationRunsPathRedactionOnRealOSError(t *testing.T) {
	t.Parallel()

	f := newReviewFixture(t)
	cp := f.cp
	user := asCaller("alice@example.com", CallerUser)
	builder := WithPrincipal(t.Context(), Principal{
		ID: "alice@example.com", CallerID: "builder-1", Kind: CallerBuilder,
	})
	commit := f.req.Plan.CandidateCommit

	cp.mu.Lock()
	build, found, err := cp.cards.loadOpenBuild()
	if err == nil && found {
		build.Answers = nonNilSlice(build.Answers)
		build.Examples = nonNilSlice(build.Examples)
		build.PreservedBehaviors = nonNilSlice(build.PreservedBehaviors)
		build.BaseCommits = map[int]string{0: build.Base}
		build.AssembledCommit = commit
		build.WorkerSlots = []savedBuilderWorkerSlot{{Slot: 1, Handle: "builder-1"}}
		now := time.Now().UTC()
		build.Slices = []sliceAssignment{{
			ServiceKey: "orders", State: "checked", WorkerSlot: 1, WorkerHandle: "builder-1",
			SliceCommit: commit, TreeDigest: strings.Repeat("a", 40),
			ProofDigest: strings.Repeat("b", 64), LastCheckAt: &now, Read: true,
		}}
		err = cp.cards.saveOpenBuild(build)
	}
	cp.mu.Unlock()
	require.NoError(t, err)
	require.True(t, found)
	approval := reviewApprovalPayload(f)
	approved, err := cp.ApproveMerge(user, approval)
	require.NoError(t, err)
	require.NotNil(t, approved.Approval)
	rec := loadMetadataRecord(t, cp, f.card.ChangeID)

	// Replacing the exact request file with a directory produces a real
	// os.PathError when the server tries to reopen the saved approval.
	requestFile := filepath.Join(f.cfg.RunsDir, approval.RunID, "request.json")
	require.NoError(t, os.Remove(requestFile))
	require.NoError(t, os.Mkdir(requestFile, 0o700))

	// The unreadable record names no target, so the Builder waits for
	// verification without receiving a private path. A pending answer lets
	// the public assignment read return that same outcome immediately.
	seedPersonAnswers(t, cp, "builder-1", fixturePersonAnswer("q-1", "Which package?", "Use the orders package."))
	outcome, err := cp.GetBuilderAssignment(builder)
	require.NoError(t, err)
	waiting, ok := outcome.Work.AsWaiting()
	require.True(t, ok, "builder assignment waits while its evidence cannot be read")
	assert.Equal(t, "verification", waiting.Reason)

	// GetBuild never drops the recorded approval silently: it stands,
	// marked unverified with the reason, and names no private path.
	built, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: f.card.ChangeID})
	require.NoError(t, err)
	started, ok := built.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, "evidence_unreadable", started.Approval, "the approval stays on record")
	rawBuilt, err := json.Marshal(built)
	require.NoError(t, err)
	assert.NotContains(t, string(rawBuilt), f.cfg.RunsDir, "GetBuild must not leak runsDir")

	// No readable failed run remains to repair, and the stage stays at
	// the build step: the torn record names nothing to hold them.
	failed, err := cp.latestCurrentStudioFailedRun(t.Context(), build, rec, "alice@example.com")
	require.NoError(t, err)
	assert.Nil(t, failed)
	selected := projectStatusSelection{record: rec, builds: projectBuilds{Current: &build}, build: &build}
	require.NoError(t, cp.observeProjectStatusBuild(t.Context(), &selected))
	stage, _, err := cp.projectChangeStage(t.Context(), selected)
	require.NoError(t, err)
	assert.Equal(t, "build", stage)

	_, approveErr := cp.ApproveMerge(user, reviewApprovalPayload(f))
	require.Error(t, approveErr)
	assert.NotContains(t, approveErr.Error(), f.cfg.RunsDir, "ApproveMerge must not leak runsDir")

	card := mustGetChange(t, cp, user, f.card.ChangeID)
	assert.Nil(t, card.Approval)
	require.NotNil(t, card.UnverifiedApproval)
	assert.Equal(t, approval.RunID, card.UnverifiedApproval.Approval.RunID)
	assert.Contains(t, card.UnverifiedApproval.Reason, "could not be read")
	assert.NotContains(t, card.UnverifiedApproval.Reason, f.cfg.RunsDir, "GetChange must not leak runsDir")
}

// TestStudioRepairDoesNotDeadlockWorkspaceMuWithQueuedWriter proves that
// reopenStudioSlicesForRepair never recursively acquires workspaceMu.RLock
// when its caller (GetBuilderAssignment) already holds workspaceMu.RLock and a
// writer goroutine is queued on workspaceMu.Lock.
func TestStudioRepairDoesNotDeadlockWorkspaceMuWithQueuedWriter(t *testing.T) {
	t.Parallel()

	runsDir := t.TempDir()
	reportDir := t.TempDir()
	cp := newBuildControlPlane(t, Options{
		BuildCacheDir:   t.TempDir(),
		RunsDir:         runsDir,
		WrittenTestRuns: &WrittenTestRuns{ReportDir: reportDir, Timeout: time.Minute},
	})
	card := buildableChange(t, cp, "chg-wsmu-nodeadlock")
	g0 := strings.Repeat("1", 40)
	assembled := strings.Repeat("2", 40)
	testsCommit := strings.Repeat("3", 40)
	startedAt := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	t1 := startedAt.Add(time.Minute)

	cp.mu.RLock()
	rec, found, err := cp.cards.load(card.ChangeID)
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)

	madeFrom := madeFromSnapshot{Start: madeFromStart{Write: 1, ProjectCommit: g0}}
	if rec.madeFrom != nil {
		madeFrom = *rec.madeFrom
	}
	saved := buildFile{
		ChangeID:           card.ChangeID,
		RequestRevision:    card.RequestRevision,
		StartedAt:          startedAt,
		Number:             1,
		Base:               g0,
		DesignCommit:       rec.designCommit,
		MadeFrom:           madeFrom,
		Answers:            []*genhighbay.ConfirmedAnswer{},
		Examples:           []*genhighbay.AcceptanceExample{},
		PreservedBehaviors: []string{},
		Roles:              buildRolesBuilderAndTestWriter,
		AttemptID:          "attempt-lock-1",
		BaseGeneration:     0,
		BaseCommits:        map[int]string{0: g0},
		AssembledCommit:    assembled,
		WorkerSlots:        []savedBuilderWorkerSlot{{Slot: 1, Handle: "builder-1"}},
		Slices: []sliceAssignment{{
			ServiceKey: "intake", State: "checked", WorkerSlot: 1, WorkerHandle: "builder-1",
			BaseGeneration: 0, SliceCommit: strings.Repeat("a", 40), TreeDigest: strings.Repeat("b", 40),
			ProofDigest: strings.Repeat("c", 64), LastCheckAt: &t1, Read: true,
		}},
		ReportNumber: 1,
		TestWriter:   testWriterAssignment{State: testsAccepted, Commit: testsCommit, CheckedAt: startedAt, Read: true},
	}
	targetID := addVerificationTargetFixture(t, &saved)
	cp.mu.Lock()
	saveErr := cp.cards.saveOpenBuild(saved)
	cp.mu.Unlock()
	require.NoError(t, saveErr)

	gen0 := 0
	rep, err := verify.Assemble(
		verify.Binding{
			CandidateCommit: assembled, RequestRevision: card.RequestRevision,
			SuiteID: "lock_suite", SuiteCommit: testsCommit,
			Artifacts: map[string]string{"intake": "aaa"}, Environment: "sim",
		},
		verify.Suite{
			ID: "lock_suite", Environment: "sim",
			Scenarios: []verify.Scenario{{ID: "public_check", Holdout: false}},
		},
		eval.Report{
			SuiteID: "lock_suite", Passed: false,
			Scenarios: []eval.ScenarioReport{{
				ID: "public_check", StartedAt: startedAt.Add(2 * time.Minute), Passed: false,
				Result: &eval.Result{
					Artifacts: []eval.Artifact{{Name: "candidate:intake", URI: "sha256:aaa"}},
					Checks:    []eval.Check{{Name: "services/intake/handler.go", Passed: false}},
				},
			}},
		},
		suitecmd.ExitFailed,
	)
	require.NoError(t, err)
	writeStudioRunOnDisk(t, runsDir, reportDir, verifyrun.Run{
		Request: verifyrun.Request{
			RunID: strings.Repeat("5", 32), Owner: "alice@example.com", ChangeID: card.ChangeID,
			AcceptedAt: startedAt.Add(2 * time.Minute), Timeout: time.Minute,
			Plan: verify.Plan{
				Tests: verify.TestsWritten, BaseCommit: g0, CandidateCommit: assembled,
				RequestRevision: card.RequestRevision, SuiteCommit: testsCommit, ReportDir: reportDir,
			},
			StoryContext: verifyrun.StoryContext{
				State: verifyrun.StoryRecorded, BuildNumber: 1, BuildStartedAt: startedAt,
				TargetID: targetID, BaseGeneration: &gen0,
			},
		},
		State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: rep},
	})

	// Hold workspaceMu.RLock (exactly as GetBuilderAssignment does) and queue a
	// writer on workspaceMu.Lock before invoking reopenStudioSlicesForRepair.
	// Any recursive workspaceMu.RLock inside reopenStudioSlicesForRepair
	// would deadlock immediately under Go's writer-preferring sync.RWMutex.
	cp.workspaceMu.RLock()
	workspace := cp.activeWorkspaceDir
	writerStarted := make(chan struct{})
	writerDone := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		close(writerStarted)
		cp.workspaceMu.Lock()
		cp.workspaceMu.Unlock()
		close(writerDone)
	}()
	<-writerStarted
	runtime.Gosched()
	time.Sleep(15 * time.Millisecond)

	done := make(chan error, 1)
	go func() {
		owner := Principal{ID: "alice@example.com", CallerID: "builder-1", Kind: CallerBuilder}
		done <- reopenBuilderRepairForTest(cp, t.Context(), owner, card.ChangeID, workspace)
	}()

	select {
	case repairErr := <-done:
		cp.workspaceMu.RUnlock()
		require.NoError(t, repairErr)
	case <-time.After(5 * time.Second):
		cp.workspaceMu.RUnlock()
		t.Fatal("reopenStudioSlicesForRepair deadlocked while workspaceMu.RLock was held with a queued writer")
	}
	select {
	case <-writerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("queued workspaceMu writer never acquired lock after RUnlock")
	}
	wg.Wait()

	cp.mu.RLock()
	reopened, stillFound, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, stillFound)
	assert.Empty(t, reopened.AssembledCommit)
	assert.Equal(t, "active", reopened.Slices[0].State)
}

// TestStudioRepairRoutingSuiteErrorPathBoundaryAndStepFailClosed verifies:
//   - SuiteError != "" or abnormal SuiteExit (e.g. 2) refuses narrowing and wakes
//     all slices with NoticeVerificationRepair (even when only holdout or one
//     public slice failed);
//   - scanSliceServicePaths rejects identifier-prefixed names such as
//     external_services/intake/ while still matching /repo/services/intake/;
//   - studioScenarioServices fails closed on unknown Area container keys,
//     unresolved Dispatches/Processes pool jobs, and empty Publishes topics;
//   - verificationInputsCurrent returns false on Studio builds when !buildInForce.
func TestStudioRepairRoutingSuiteErrorPathBoundaryAndStepFailClosed(t *testing.T) {
	t.Parallel()

	cp := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir()})
	card := buildableChange(t, cp, "chg-routing-edge")
	g0 := strings.Repeat("1", 40)
	assembled := strings.Repeat("2", 40)
	testsCommit := strings.Repeat("3", 40)
	startedAt := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)

	cp.mu.RLock()
	rec, found, err := cp.cards.load(card.ChangeID)
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)

	intakeArea := "area-intake"
	unknownArea := "area-unknown"
	stories := []designeval.StorySummary{{
		Name:   "Edge",
		Actors: []designeval.StoryActor{{Key: "caller", Title: "Caller"}},
		Flows: []designeval.StoryFlow{
			{
				Key: "unknown-area-flow", Title: "Unknown area container", Complete: true,
				Steps: []designeval.StoryStep{{Key: "s1", Summary: "S1", Kind: "step"}},
			},
			{
				Key: "unresolved-dispatch-flow", Title: "Unresolved dispatch", Complete: true,
				Steps: []designeval.StoryStep{{Key: "s1", Summary: "S1", Kind: "step"}},
			},
			{
				Key: "empty-publish-flow", Title: "Empty publish topic", Complete: true,
				Steps: []designeval.StoryStep{{Key: "s1", Summary: "S1", Kind: "step"}},
			},
		},
	}}
	intakeContainer := "intake-svc"
	triageContainer := "triage-svc"
	rec.systemEval = &designeval.SystemEvaluation{
		ServiceContracts: []*genhighbay.StudioServiceContract{
			{ServiceKey: "intake", ContainerKey: &intakeContainer},
			{ServiceKey: "triage", ContainerKey: &triageContainer},
		},
		Bindings: designeval.CrossLayerBindings{
			AreaContainers: map[string]string{
				intakeArea:  intakeContainer,
				unknownArea: "ghost-container",
			},
			Containers: map[string]bool{intakeContainer: true, triageContainer: true},
		},
		Flows: []*genhighbay.StudioFlow{
			{
				Key:   "unknown-area-flow",
				Story: "Incident triage",
				Steps: []*genhighbay.StudioFlowStep{
					{Key: "s1", Kind: "step", AreaKey: &unknownArea, UsesTools: []string{}},
				},
			},
			{
				Key:   "unresolved-dispatch-flow",
				Story: "Incident triage",
				Steps: []*genhighbay.StudioFlowStep{
					{
						Key: "s1", Kind: "step", AreaKey: &intakeArea,
						Dispatches: []*genhighbay.StudioFlowPoolJob{{PoolKey: "jobs", JobType: "orphan"}},
						UsesTools:  []string{},
					},
				},
			},
			{
				Key:   "empty-publish-flow",
				Story: "Incident triage",
				Steps: []*genhighbay.StudioFlowStep{
					{
						Key: "s1", Kind: "step", AreaKey: &intakeArea,
						Publishes: []*genhighbay.StudioFlowStreamEvent{{StreamKey: "events", Topic: ""}},
						UsesTools: []string{},
					},
				},
			},
		},
	}

	saved := buildFile{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
		StartedAt:       startedAt,
		Number:          1,
		Base:            g0,
		Stories:         stories,
		Roles:           buildRolesBuilderAndTestWriter,
		AttemptID:       "attempt-edge",
		BaseGeneration:  0,
		AssembledCommit: assembled,
		WorkerSlots: []savedBuilderWorkerSlot{
			{Slot: 1, Handle: "builder-1"},
			{Slot: 2, Handle: "builder-2"},
		},
		Slices: []sliceAssignment{
			{ServiceKey: "intake", State: "checked", WorkerSlot: 1, WorkerHandle: "builder-1"},
			{ServiceKey: "triage", State: "checked", WorkerSlot: 2, WorkerHandle: "builder-2"},
		},
		TestWriter: testWriterAssignment{State: testsAccepted, Commit: testsCommit},
	}
	targetID := addVerificationTargetFixture(t, &saved)

	// 1. SuiteError != "" or abnormal SuiteExit (2) disables narrowing and
	// uses NoticeVerificationRepair across every slice and slot.
	makeSuiteRun := func(suiteErr string, suiteExit int, scenarios []verify.Scenario, reports []eval.ScenarioReport) verifyrun.Run {
		rep, rErr := verify.Assemble(
			verify.Binding{
				CandidateCommit: assembled, RequestRevision: card.RequestRevision,
				SuiteID: "edge", SuiteCommit: testsCommit,
				Artifacts: map[string]string{"intake": "aaa", "triage": "bbb"}, Environment: "sim",
			},
			verify.Suite{ID: "edge", Environment: "sim", Scenarios: scenarios},
			eval.Report{SuiteID: "edge", Passed: false, Error: suiteErr, Scenarios: reports},
			suiteExit,
		)
		require.NoError(t, rErr)
		return verifyrun.Run{State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: rep}}
	}
	art := []eval.Artifact{
		{Name: "candidate:intake", URI: "sha256:aaa"},
		{Name: "candidate:triage", URI: "sha256:bbb"},
	}
	pubScenario := []verify.Scenario{{ID: "unmapped_pub", Holdout: false}}
	pubReport := []eval.ScenarioReport{{
		ID: "unmapped_pub", StartedAt: startedAt, Passed: false,
		Result: &eval.Result{
			Artifacts: art,
			Checks:    []eval.Check{{Name: "services/intake/handler.go", Passed: false}},
		},
	}}

	kindErr, svcsErr, slotsErr := studioFailedRepairTargets(saved, rec.systemEval, makeSuiteRun("judge calibration error", suitecmd.ExitFailed, pubScenario, pubReport))
	assert.Equal(t, NoticeVerificationRepair, kindErr)
	assert.ElementsMatch(t, []string{"intake", "triage"}, svcsErr, "SuiteError must disable narrowing")
	assert.Len(t, slotsErr, 2)

	kindExit2, svcsExit2, slotsExit2 := studioFailedRepairTargets(saved, rec.systemEval, makeSuiteRun("", 2, pubScenario, pubReport))
	assert.Equal(t, NoticeVerificationRepair, kindExit2)
	assert.ElementsMatch(t, []string{"intake", "triage"}, svcsExit2, "abnormal SuiteExit must disable narrowing")
	assert.Len(t, slotsExit2, 2)

	holdScenario := []verify.Scenario{{ID: "secret_holdout", Holdout: true}}
	holdReport := []eval.ScenarioReport{{
		ID: "secret_holdout", StartedAt: startedAt, Passed: false,
		Result: &eval.Result{Artifacts: art, Checks: []eval.Check{{Name: "hold", Passed: false}}},
	}}
	kindHoldErr, svcsHoldErr, _ := studioFailedRepairTargets(saved, rec.systemEval, makeSuiteRun("teardown crashed", 2, holdScenario, holdReport))
	assert.Equal(t, NoticeVerificationRepair, kindHoldErr, "SuiteError with holdout failure uses general repair notice")
	assert.ElementsMatch(t, []string{"intake", "triage"}, svcsHoldErr)

	// 2. scanSliceServicePaths non-identifier prefix boundary check (including
	// overlapping self-prefix when serviceKey itself is "services").
	locations := map[string]importguard.ServiceLocation{
		"intake":   importguard.HighbayServiceLocation("intake"),
		"triage":   importguard.HighbayServiceLocation("triage"),
		"services": importguard.HighbayServiceLocation("services"),
	}
	assert.Empty(t, scanSliceServicePaths(saved.Slices, locations, "external_services/intake/stub.go", "my-services/triage/mock.go"))
	assert.Equal(t, map[string]bool{"intake": true}, scanSliceServicePaths(saved.Slices, locations, "/repo/services/intake/handler.go"))
	assert.Equal(t, map[string]bool{"intake": true}, scanSliceServicePaths(saved.Slices, locations, "external_services/intake/x and services/intake/handler.go"))
	assert.Equal(t, map[string]bool{"services": true}, scanSliceServicePaths([]sliceAssignment{{ServiceKey: "services"}}, locations, "external_services/services/services/handler.go"))

	// 3. Unknown Area container, unresolved Dispatch pool job, and empty Publish
	// topic all fail closed (fall back to all slices).
	scList, _, err := designeval.StoryScenarios(stories)
	require.NoError(t, err)
	require.Len(t, scList, 3)
	for _, sc := range scList {
		run := makeSuiteRun("", suitecmd.ExitFailed,
			[]verify.Scenario{{ID: sc.Scenario, Holdout: false}},
			[]eval.ScenarioReport{{
				ID: sc.Scenario, StartedAt: startedAt, Passed: false,
				Result: &eval.Result{Artifacts: art, Checks: []eval.Check{{Name: "failed", Passed: false}}},
			}},
		)
		_, svcs, slots := studioFailedRepairTargets(saved, rec.systemEval, run)
		assert.ElementsMatch(t, []string{"intake", "triage"}, svcs, "flow %s must fail closed to all slices", sc.Key)
		assert.Len(t, slots, 2)
	}

	// 4. !buildInForce Studio build must fail verificationInputsCurrent.
	gen0 := 0
	staleBuild := saved
	staleBuild.RequestRevision = strings.Repeat("9", 64)
	req := verifyrun.Request{
		RunID: strings.Repeat("6", 32), Owner: "alice@example.com", ChangeID: card.ChangeID,
		AcceptedAt: startedAt.Add(time.Minute), Timeout: time.Minute,
		Plan: verify.Plan{
			Tests: verify.TestsWritten, BaseCommit: g0, CandidateCommit: assembled,
			RequestRevision: card.RequestRevision, SuiteCommit: testsCommit,
		},
		StoryContext: verifyrun.StoryContext{
			State: verifyrun.StoryRecorded, BuildNumber: 1, BuildStartedAt: startedAt,
			TargetID: targetID, BaseGeneration: &gen0,
		},
	}
	assert.False(t, cp.verificationInputsCurrent(rec, staleBuild, true, req), "!buildInForce Studio build must fail verificationInputsCurrent")
}
