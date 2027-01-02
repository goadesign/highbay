// These tests own progress milestone derivation: server-recorded rows (tests
// accepted, a passed slice check, verification state, a submitted review, a
// taken design update) compose onto role checklists from saved state, bound
// to the exact assignment they belong to, with no report required.
package controlplane

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// milestoneView projects a derived row for exact table comparison.
type milestoneView struct {
	Kind   string
	Title  string
	Status string
	Detail string
}

// milestoneViews projects derived rows, preserving order.
func milestoneViews(rows []*genhighbay.ProgressMilestone) []milestoneView {
	views := make([]milestoneView, 0, len(rows))
	for _, row := range rows {
		view := milestoneView{Kind: row.Kind, Title: row.Title, Status: row.Status}
		if row.Detail != nil {
			view.Detail = *row.Detail
		}
		views = append(views, view)
	}
	return views
}

// TestDerivedMilestonesBindTesterReportCycle proves the Tests accepted row
// belongs to the current test report only: a stale report number from an
// earlier cycle derives nothing.
func TestDerivedMilestonesBindTesterReportCycle(t *testing.T) {
	t.Parallel()
	cp := &ControlPlane{}
	accepted := milestoneContext{
		build: buildFile{
			ReportNumber: 2,
			TestWriter:   testWriterAssignment{State: testsAccepted},
		},
		buildFound: true, records: map[string]storedChangeCard{},
	}
	want := []milestoneView{{Kind: "tests_accepted", Title: "Tests accepted", Status: "done"}}
	assert.Equal(t, want, milestoneViews(cp.derivedProgressMilestones(
		string(CallerTestWriter), "tester-1", "chg", nil, accepted)))
	assert.Equal(t, want, milestoneViews(cp.derivedProgressMilestones(
		string(CallerTestWriter), "tester-1", "chg", &BuildWork{ReportNumber: 2}, accepted)))
	assert.Empty(t, cp.derivedProgressMilestones(
		string(CallerTestWriter), "tester-1", "chg", &BuildWork{ReportNumber: 1}, accepted),
		"an earlier report cycle must not show the accepted row")

	reported := accepted
	reported.build.TestWriter.State = testsReported
	assert.Empty(t, cp.derivedProgressMilestones(
		string(CallerTestWriter), "tester-1", "chg", nil, reported))
	assert.Empty(t, cp.derivedProgressMilestones(
		string(CallerTestWriter), "tester-1", "chg", nil, milestoneContext{records: map[string]storedChangeCard{}}),
		"no open build derives no tester row")
}

// TestDerivedMilestonesBindBuilderSlices proves the Slice check passed row
// belongs to the slot's own current slice: a replaced target's pass, a slot
// with newer active work, and a handle owning no slot derive nothing.
func TestDerivedMilestonesBindBuilderSlices(t *testing.T) {
	t.Parallel()
	cp := &ControlPlane{}
	yes := true
	studio := buildFile{
		ChangeID: "chg", BaseGeneration: 2,
		WorkerSlots: []savedBuilderWorkerSlot{{Slot: 0, Handle: "builder-1"}},
		Slices: []sliceAssignment{{
			ServiceKey: "shop", State: "checked", WorkerSlot: 0,
			BaseGeneration: 2, LastCheckPassed: &yes,
		}},
	}
	facts := milestoneContext{build: studio, buildFound: true, records: map[string]storedChangeCard{}}
	assert.Equal(t, []milestoneView{{Kind: "slice_check_passed", Title: "Slice check passed", Status: "done"}},
		milestoneViews(cp.derivedProgressMilestones(string(CallerBuilder), "builder-1", "chg", nil, facts)))
	assert.Empty(t, cp.derivedProgressMilestones(string(CallerBuilder), "builder-2", "chg", nil, facts),
		"a handle owning no current slot has no current assignment")

	replaced := studio
	replaced.Slices = []sliceAssignment{{
		ServiceKey: "shop", State: "checked", WorkerSlot: 0,
		BaseGeneration: 1, LastCheckPassed: &yes,
	}}
	assert.Empty(t, cp.derivedProgressMilestones(string(CallerBuilder), "builder-1", "chg", nil,
		milestoneContext{build: replaced, buildFound: true, records: map[string]storedChangeCard{}}),
		"a pass at a replaced base generation must not show")

	active := studio
	active.Slices = append([]sliceAssignment{{}}, studio.Slices...)
	active.Slices[0] = sliceAssignment{ServiceKey: "shop", State: "active", WorkerSlot: 0}
	assert.Empty(t, cp.derivedProgressMilestones(string(CallerBuilder), "builder-1", "chg", nil,
		milestoneContext{build: active, buildFound: true, records: map[string]storedChangeCard{}}),
		"a working slice supersedes the earlier checked slice")

}

// TestDerivedMilestonesSkepticAndGuide proves review and design-update rows
// bind to the bound change's latest revision: a waiting proposal supersedes
// an earlier review, and an update applied to an older revision derives
// nothing.
func TestDerivedMilestonesSkepticAndGuide(t *testing.T) {
	t.Parallel()
	cp := &ControlPlane{}
	card := func(revision string) *genhighbay.ChangeCard {
		return &genhighbay.ChangeCard{ChangeID: "chg", RequestRevision: revision}
	}
	reviewed := storedChangeCard{card: card("rev-1"), skepticStatus: skepticStatusReviewed}
	facts := func(record storedChangeCard) milestoneContext {
		return milestoneContext{records: map[string]storedChangeCard{"chg": record}}
	}
	assert.Equal(t, []milestoneView{{Kind: "review_submitted", Title: "Review submitted", Status: "done"}},
		milestoneViews(cp.derivedProgressMilestones(string(CallerSkeptic), "skeptic-1", "chg", nil, facts(reviewed))))

	superseded := reviewed
	superseded.proposed = &storedRevision{card: card("rev-2")}
	assert.Empty(t, cp.derivedProgressMilestones(string(CallerSkeptic), "skeptic-1", "chg", nil, facts(superseded)),
		"a newer waiting proposal is a different assignment than the reviewed revision")

	early := storedChangeCard{
		card: card("rev-1"),
		earlyAgreementReview: savedEarlyAgreementReview{
			ProposalRevision: "rev-1", ReportDigest: "digest-1",
		},
	}
	assert.Equal(t, []milestoneView{{Kind: "review_submitted", Title: "Review submitted", Status: "done"}},
		milestoneViews(cp.derivedProgressMilestones(string(CallerSkeptic), "skeptic-1", "chg", nil, facts(early))))

	applied := func(revision string) savedDesignUpdate {
		return savedDesignUpdate{Item: genhighbay.DesignUpdate{
			Status: genhighbay.NewDesignUpdateStateApplied(
				&genhighbay.DesignUpdateStateBranchApplied{RequestRevision: revision}),
		}}
	}
	guide := storedChangeCard{card: card("rev-2"), designUpdates: []savedDesignUpdate{applied("rev-2")}}
	assert.Equal(t, []milestoneView{{Kind: "design_update_taken", Title: "Design update taken", Status: "done"}},
		milestoneViews(cp.derivedProgressMilestones(string(CallerGuide), "guide-1", "chg", nil, facts(guide))))
	declined := applied("rev-2")
	result, _ := declined.Item.Status.AsApplied()
	result.ProposalOutcome = proposalDeclined
	guide.designUpdates = []savedDesignUpdate{applied("rev-1"), declined}
	assert.Empty(t, cp.derivedProgressMilestones(string(CallerGuide), "guide-1", "chg", nil, facts(guide)),
		"an update applied to an older revision must not show on the latest revision")
	assert.Empty(t, cp.derivedProgressMilestones(string(CallerGuide), "guide-1", "chg-other", nil, facts(guide)),
		"rows bind to the bound change only")
}

// writeMilestoneRun leaves one verification run on disk the way its
// supervisor does: a request always, and a report result only when finished.
// A nil report leaves a running run: it holds the run lock exclusively and
// returns the held lock file, which the caller releases to finish the run.
func writeMilestoneRun(t *testing.T, runsDir, runID string, req verifyrun.Request, report *verify.Report) *os.File {
	t.Helper()
	dir := filepath.Join(runsDir, runID)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "request.json"), raw, 0o600))
	lockPath := filepath.Join(dir, "lock")
	require.NoError(t, os.WriteFile(lockPath, nil, 0o600))
	if report == nil {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "progress.json"), []byte(`{"stage":"checkout"}`), 0o600))
		lock, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
		require.NoError(t, err)
		require.NoError(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
		return lock
	}
	reportDir := filepath.Join(runsDir, "reports")
	require.NoError(t, os.MkdirAll(reportDir, 0o700))
	raw, err = json.Marshal(report)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(reportDir, report.Digest+".json"), raw, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "result.json"),
		[]byte(`{"kind":"report","report_digest":"`+report.Digest+`"}`), 0o600))
	return nil
}

// releaseMilestoneRun finishes a held running run so its saved result reads.
func releaseMilestoneRun(t *testing.T, lock *os.File) {
	t.Helper()
	if lock == nil {
		return
	}
	require.NoError(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_UN))
	require.NoError(t, lock.Close())
}

// TestProgressMilestonesComposeFromSavedState proves readers compose the
// same rows a report result carries, from saved state alone: a Tester with
// no report still shows Tests accepted beside the view the count opens, the
// Builder shows only the newest current-input verification attempt, and a
// fresh control plane over the same directories derives the same rows.
func TestProgressMilestonesComposeFromSavedState(t *testing.T) {
	t.Parallel()
	runsDir := t.TempDir()
	workspaceDir := t.TempDir()
	cardsDir := t.TempDir()
	writtenRuns := &WrittenTestRuns{ReportDir: t.TempDir(), Timeout: time.Minute}
	cp := newBuildControlPlane(t, Options{
		WorkspaceDir: workspaceDir, CardsDir: cardsDir,
		RunsDir: runsDir, WrittenTestRuns: writtenRuns,
	})
	card := buildableChange(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, card)
	build, story := checkedBaseStoryFixture(t, cp)
	commit := strings.Repeat("3", 40)
	saveListedTestState(t, cp, card.ChangeID, testsAccepted, commit)

	spec := reportSpec{
		SuiteID: "orders_acceptance", SuiteCommit: commit,
		Environment: "sim", Artifacts: map[string]string{"orders": strings.Repeat("a", 64)},
	}
	failedReport := failingReport(t, card.RequestRevision, build.AssembledCommit, spec)
	passedReport := passingReport(t, card.RequestRevision, build.AssembledCommit, spec)
	runRequest := func(runID string, accepted time.Time) verifyrun.Request {
		return verifyrun.Request{
			RunID: runID, Owner: "alice@example.com", ChangeID: card.ChangeID,
			AcceptedAt: accepted, Timeout: time.Minute,
			StoryContext: story,
			Plan: verify.Plan{
				CandidateCommit: build.AssembledCommit, RequestRevision: card.RequestRevision,
				BaseCommit:  build.testsBaseCommit(),
				SuiteCommit: commit, Tests: verify.TestsWritten,
				ReportDir: filepath.Join(runsDir, "reports"),
				WorkDir:   filepath.Join(runsDir, runID, "work"),
			},
		}
	}
	olderID, newerID := strings.Repeat("1", 32), strings.Repeat("2", 32)
	writeMilestoneRun(t, runsDir, olderID, runRequest(olderID, build.StartedAt.Add(time.Minute)), &failedReport)
	heldRun := writeMilestoneRun(t, runsDir, newerID, runRequest(newerID, build.StartedAt.Add(2*time.Minute)), nil)
	t.Cleanup(func() { releaseMilestoneRun(t, heldRun) })

	compose := func(cp *ControlPlane) *genhighbay.TeamSnapshot {
		cp.mu.RLock()
		loaded, found, err := cp.cards.loadOpenBuild()
		require.NoError(t, err)
		require.True(t, found)
		facts := cp.progressMilestoneFacts(t.Context(), loaded, found, card.ChangeID)
		cp.mu.RUnlock()
		snapshot := &genhighbay.TeamSnapshot{Roles: []*genhighbay.TeamRoleState{
			{Role: string(CallerTestWriter), Handle: "tester-1"},
			{Role: string(CallerBuilder), Handle: build.WorkerSlots[0].Handle, Progress: &genhighbay.TeamRoleProgress{
				Stage: "building", Headline: "Building the shop service",
			}},
		}}
		cp.composeProgressMilestoneEntries(WorkspaceTeam{Snapshot: snapshot}, facts)
		return snapshot
	}
	testsAccepted := []milestoneView{{Kind: "tests_accepted", Title: "Tests accepted", Status: "done"}}

	snapshot := compose(cp)
	tester, builder := snapshot.Roles[0], snapshot.Roles[1]
	assert.Equal(t, testsAccepted, milestoneViews(tester.Milestones),
		"a Tester who never reported still shows the accepted row on the role entry")
	assert.Nil(t, tester.Progress)
	assert.Equal(t, []milestoneView{{Kind: "verification", Title: "Verification", Status: "in_progress", Detail: "Running"}},
		milestoneViews(builder.Milestones),
		"only the newest current-input attempt shows; the earlier failed attempt is superseded")
	require.NotNil(t, builder.Progress)
	assert.Equal(t, milestoneViews(builder.Milestones), milestoneViews(builder.Progress.Milestones))

	// A fresh control plane over the same saved directories derives the same
	// rows: nothing milestone-shaped is stored anywhere.
	require.NoError(t, cp.Close())
	cp = newBuildControlPlane(t, Options{
		WorkspaceDir: workspaceDir, CardsDir: cardsDir,
		RunsDir: runsDir, WrittenTestRuns: writtenRuns,
	})
	snapshot = compose(cp)
	assert.Equal(t, testsAccepted, milestoneViews(snapshot.Roles[0].Milestones))
	assert.Equal(t, []milestoneView{{Kind: "verification", Title: "Verification", Status: "in_progress", Detail: "Running"}},
		milestoneViews(snapshot.Roles[1].Milestones))

	// The running attempt finishes passed.
	releaseMilestoneRun(t, heldRun)
	heldRun = nil
	writeMilestoneRun(t, runsDir, newerID, runRequest(newerID, build.StartedAt.Add(2*time.Minute)), &passedReport)
	snapshot = compose(cp)
	assert.Equal(t, []milestoneView{{Kind: "verification", Title: "Verification", Status: "done", Detail: "Passed"}},
		milestoneViews(snapshot.Roles[1].Milestones))

	// The newest attempt's inputs go stale: it drops out, and the earlier
	// current-input failed attempt becomes the current one.
	stale := runRequest(newerID, build.StartedAt.Add(2*time.Minute))
	spec.SuiteCommit = strings.Repeat("9", 40)
	stale.Plan.SuiteCommit = spec.SuiteCommit
	staleReport := passingReport(t, card.RequestRevision, build.AssembledCommit, spec)
	writeMilestoneRun(t, runsDir, newerID, stale, &staleReport)
	snapshot = compose(cp)
	assert.Equal(t, []milestoneView{{Kind: "verification", Title: "Verification", Status: "failed", Detail: "Did not pass"}},
		milestoneViews(snapshot.Roles[1].Milestones))

	// A new test report cycle clears the accepted row, and with no accepted
	// suite commit the written runs are no longer current inputs either.
	saveListedTestState(t, cp, card.ChangeID, testsReported, "")
	snapshot = compose(cp)
	assert.Empty(t, snapshot.Roles[0].Milestones)
	assert.Empty(t, snapshot.Roles[1].Milestones)
}

// TestSkepticReviewRetiresChecklist proves the workspace read a person sees
// through GetWorkspace: once saved state records the Skeptic's submitted
// review, the role entry carries no checklist of its own (whatever its steps
// say) and still carries the derived "Review submitted" row — including for
// a Skeptic that never reported progress, and after the control plane
// reopens over the same saved directories.
func TestSkepticReviewRetiresChecklist(t *testing.T) {
	t.Parallel()
	workspaceDir := t.TempDir()
	cardsDir := t.TempDir()
	team := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{}}
	open := func() *ControlPlane {
		return newBuildControlPlane(t, Options{
			WorkspaceDir: workspaceDir, CardsDir: cardsDir,
			Team: &TeamBinding{Owner: "alice@example.com", Service: team},
		})
	}
	cp := open()
	// The reviewed proposal still awaits the person's confirmation, so the
	// settled-design branch alone would keep the Skeptic's labels; only the
	// review-complete retirement clears them.
	proposed := saveProposedCardFixture(t, cp, "alice@example.com", "chg-skeptic-review",
		"Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant."))
	cardID := proposed.ChangeID

	record := loadMetadataRecord(t, cp, cardID)
	record.skepticStatus = skepticStatusReviewed
	if record.proposed != nil {
		record.proposed.skepticStatus = skepticStatusReviewed
	}
	saveMetadataRecord(t, cp, record)

	updatedAt := time.Now().UTC().Format(time.RFC3339)
	skepticActivity := "Reviewing the design"
	skepticActivitySince := "2026-12-12T00:00:00Z"
	skepticRole := func(progress *genhighbay.TeamRoleProgress) *genhighbay.TeamRoleState {
		return &genhighbay.TeamRoleState{
			Role: string(CallerSkeptic), Handle: "skeptic-1", Availability: "unknown",
			State: "waiting", Attention: "none", Assignment: "no_work",
			ActiveChangeID: &cardID, Activity: &skepticActivity, ActivitySince: &skepticActivitySince,
			Progress: progress,
		}
	}
	unfinished := &genhighbay.TeamRoleProgress{
		ChangeID: &cardID, Stage: "reviewing", Headline: "Reviewing the design",
		Steps:     []*genhighbay.ProgressStep{{Title: "Review the design", Status: "in_progress"}},
		UpdatedAt: updatedAt,
	}
	readSkeptic := func(cp *ControlPlane, progress *genhighbay.TeamRoleProgress) *genhighbay.TeamRoleState {
		team.snapshot.Roles = []*genhighbay.TeamRoleState{skepticRole(progress)}
		ws, err := cp.GetWorkspace(asCaller("alice@example.com", CallerUser))
		require.NoError(t, err)
		for _, role := range ws.Team.Roles {
			if role.Role == string(CallerSkeptic) {
				return role
			}
		}
		t.Fatal("workspace read has no Skeptic role")
		return nil
	}
	wantRow := []milestoneView{{Kind: "review_submitted", Title: "Review submitted", Status: "done"}}
	assertRetired := func(role *genhighbay.TeamRoleState) {
		t.Helper()
		assert.Nil(t, role.Progress, "a submitted review retires the unfinished checklist")
		assert.Nil(t, role.Activity, "the reviewing label retires with the checklist")
		assert.Nil(t, role.ActivitySince)
		assert.Equal(t, &cardID, role.ActiveChangeID,
			"the entry stays grouped under the change its review belongs to")
		assert.Equal(t, wantRow, milestoneViews(role.Milestones))
	}

	assertRetired(readSkeptic(cp, unfinished))

	role := readSkeptic(cp, nil)
	assertRetired(role)
	assert.Equal(t, wantRow, milestoneViews(role.Milestones),
		"a Skeptic that never reported progress still binds the row from the saved review")

	require.NoError(t, cp.Close())
	cp = open()
	assertRetired(readSkeptic(cp, unfinished))
}

// TestSkepticPanelBindingFollowsChecklistThenLatestReview proves which
// Change Card the Skeptic panel entry is about: the saved checklist's own
// change when a checklist exists, else the change of the latest complete
// review. The server-observed active change is never the source, and the
// oldest owed review (the work read's selection) is a different fact: a
// completed review on an older card retires its checklist even while a
// newer review is owed, and a checklist on the owed card is judged
// against that card alone.
func TestSkepticPanelBindingFollowsChecklistThenLatestReview(t *testing.T) {
	t.Parallel()
	workspaceDir := t.TempDir()
	cardsDir := t.TempDir()
	team := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{}}
	cp := newBuildControlPlane(t, Options{
		WorkspaceDir: workspaceDir, CardsDir: cardsDir,
		Team: &TeamBinding{Owner: "alice@example.com", Service: team},
	})
	owner := "alice@example.com"
	// Card A: its review is complete (draft sequence 3).
	a := saveProposedCardFixture(t, cp, owner, "chg-panel-a",
		"Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant."))
	aID := a.ChangeID
	recordA := loadMetadataRecord(t, cp, aID)
	recordA.skepticStatus = skepticStatusReviewed
	recordA.draftSeq = 3
	if recordA.proposed != nil {
		recordA.proposed.skepticStatus = skepticStatusReviewed
		recordA.proposed.draftSeq = 3
	}
	saveMetadataRecord(t, cp, recordA)
	// Card B: a newer proposal whose review is still owed (draft sequence 9).
	b := saveProposedCardFixture(t, cp, owner, "chg-panel-b",
		"Refunds over $50 need a manager.", refundAnalysis("Refunds over $50 need a manager."))
	bID := b.ChangeID
	recordB := loadMetadataRecord(t, cp, bID)
	recordB.systemEval = baseStudioSystemEval()
	recordB.skepticStatus = skepticStatusPending
	recordB.skepticPass = savedSkepticPass{DraftSeq: 9}
	recordB.draftSeq = 9
	saveMetadataRecord(t, cp, recordB)

	updatedAt := time.Now().UTC().Format(time.RFC3339)
	skepticActivity := "Reviewing the design"
	skepticActivitySince := "2026-12-12T00:00:00Z"
	readSkeptic := func(progressChangeID, active *string) *genhighbay.TeamRoleState {
		t.Helper()
		var progress *genhighbay.TeamRoleProgress
		if progressChangeID != nil {
			progress = &genhighbay.TeamRoleProgress{
				ChangeID: progressChangeID, Stage: "reviewing", Headline: "Reviewing the design",
				Steps:     []*genhighbay.ProgressStep{{Title: "Review the design", Status: "in_progress"}},
				UpdatedAt: updatedAt,
			}
		}
		team.snapshot.Roles = []*genhighbay.TeamRoleState{{
			Role: string(CallerSkeptic), Handle: "skeptic-1", Availability: "unknown",
			State: "waiting", Attention: "none", Assignment: "no_work",
			ActiveChangeID: active, Activity: &skepticActivity, ActivitySince: &skepticActivitySince,
			Progress: progress,
		}}
		ws, err := cp.GetWorkspace(asCaller(owner, CallerUser))
		require.NoError(t, err)
		for _, role := range ws.Team.Roles {
			if role.Role == string(CallerSkeptic) {
				return role
			}
		}
		t.Fatal("workspace read has no Skeptic role")
		return nil
	}
	wantRow := []milestoneView{{Kind: "review_submitted", Title: "Review submitted", Status: "done"}}

	// Checklist on A (complete), active change B (owed): A's checklist
	// retires and the submitted row sits under A. Binding to the owed
	// change B, or to the active change B, would leave the checklist.
	role := readSkeptic(&aID, &bID)
	assert.Nil(t, role.Progress, "the checklist on the completed card retires")
	assert.Equal(t, wantRow, milestoneViews(role.Milestones))
	assert.Equal(t, &bID, role.ActiveChangeID, "the active change is observed activity, not the binding")

	// Checklist on B (owed) while A's review is complete: B's checklist
	// stays, judged against B alone.
	role = readSkeptic(&bID, &aID)
	require.NotNil(t, role.Progress, "the checklist on the owed card stays")
	assert.Equal(t, &bID, role.Progress.ChangeID)
	assert.NotEqual(t, wantRow, milestoneViews(role.Milestones),
		"no submitted row binds to the incomplete checklist card")

	// No checklist: the row binds to the latest complete review (A),
	// even though the active change is the owed B.
	role = readSkeptic(nil, &bID)
	assert.Nil(t, role.Progress)
	assert.Equal(t, wantRow, milestoneViews(role.Milestones),
		"with no checklist the row sits under the latest complete review")
	// The fallback-bound entry groups under the reviewed card A in the
	// workspace activity, not under Project.
	readActivity := func() (string, *genhighbay.WorkspaceAgentActivity, *genhighbay.TeamRoleState) {
		t.Helper()
		ws, err := cp.GetWorkspace(asCaller(owner, CallerUser))
		require.NoError(t, err)
		for _, entry := range ws.Activity {
			for _, item := range entry.Work {
				if agent, ok := item.Actor.AsAgent(); ok && agent.Handle == "skeptic-1" {
					change, _ := entry.Subject.AsChange()
					return string(change), agent, ws.Team.Roles[0]
				}
			}
		}
		t.Fatal("workspace read has no Skeptic activity")
		return "", nil, nil
	}
	subject, agent, _ := readActivity()
	assert.Equal(t, aID, subject, "the submitted row groups under the reviewed card, not Project")
	_, idle := agent.State.AsIdle()
	assert.True(t, idle)

	// A different change's Highbay operation still runs even if the last read
	// found no review due. Its row describes B's operation and A keeps the review.
	fixtureRole := team.snapshot.Roles[0]
	fixtureRole.State, fixtureRole.Availability = "working", "running"
	fixtureRole.HasTerminal = true
	fixtureRole.ObservedActivity = new("Working")
	team.pendingActivities = map[string]bool{RoleActivityKey(fixtureRole.Role, fixtureRole.Handle): true}
	subject, agent, role = readActivity()
	assert.Equal(t, bID, subject)
	current, ok := agent.State.AsCurrent()
	require.True(t, ok)
	assert.Equal(t, "working", current.Status)
	assert.Equal(t, &skepticActivity, current.Headline)
	assert.Empty(t, role.Milestones, "the completed review of A is not work on B")
	teamSnapshot, err := cp.GetTeam(asCaller(owner, CallerUser))
	require.NoError(t, err)
	require.Len(t, teamSnapshot.Roles, 1)
	assert.Empty(t, teamSnapshot.Roles[0].Milestones, "a separate team read agrees with Activity")
	assert.Equal(t, "working", teamSnapshot.Roles[0].State, "the raw terminal observation remains available")

	// The terminal may need the person independently of a saved review.
	team.pendingActivities = nil
	fixtureRole.State, fixtureRole.Attention = "needs_you", "permission"
	subject, agent, role = readActivity()
	assert.Equal(t, bID, subject)
	current, ok = agent.State.AsCurrent()
	require.True(t, ok)
	assert.Equal(t, "permission", current.Status)
	assert.Empty(t, role.Milestones, "the completed review of A is not the attention request for B")

	// A terminal that has given no current status leaves the completed review
	// as the visible result.
	fixtureRole.State, fixtureRole.Attention = "unknown", "none"
	subject, agent, role = readActivity()
	assert.Equal(t, aID, subject)
	_, idle = agent.State.AsIdle()
	assert.True(t, idle)
	assert.Equal(t, wantRow, milestoneViews(role.Milestones))

	// Agreement settles A's reviewed proposal: the fallback stops
	// binding it, so the idle Skeptic entry stays silent instead of
	// showing the submitted row under a long-agreed change forever.
	recordA = loadMetadataRecord(t, cp, aID)
	recordA.card.Status = StatusConfirmed
	agreedRevision, err := computeCanonicalRevision(recordA.card, owner, "")
	require.NoError(t, err)
	recordA.card.RequestRevision = agreedRevision
	saveMetadataRecord(t, cp, recordA)
	role = readSkeptic(nil, &bID)
	assert.Empty(t, role.Milestones,
		"an agreed complete review no longer binds the fallback row")
}

// TestReportProgressResultCarriesMilestones proves the report_progress
// result carries the caller's derived rows while the stored report handed
// to the team observer stays the agent's own steps only.
func TestReportProgressResultCarriesMilestones(t *testing.T) {
	t.Parallel()
	var gotProgress *genhighbay.TeamRoleProgress
	team := &teamServiceFixture{}
	team.recordProgress = func(_, _ string, progress *genhighbay.TeamRoleProgress, _ *BuildWork) {
		gotProgress = progress
	}
	cp := newBuildControlPlane(t, Options{
		Team:            &TeamBinding{Owner: "alice@example.com", Service: team},
		RunsDir:         t.TempDir(),
		WrittenTestRuns: &WrittenTestRuns{ReportDir: t.TempDir(), Timeout: time.Minute},
	})
	card := buildableChange(t, cp, "chg-progress")
	_ = saveAssignedBuildFixture(t, cp, card)
	saveListedTestState(t, cp, card.ChangeID, testsAccepted, strings.Repeat("3", 40))

	ctx := WithPrincipal(t.Context(), Principal{
		ID: "alice@example.com", CallerID: "tester-1", Kind: CallerTestWriter,
	})
	res, err := cp.ReportProgress(ctx, &genhighbay.ReportProgressPayload{
		Stage:    "testing",
		Headline: "Writing acceptance tests",
		Steps:    []*genhighbay.ProgressStep{{Title: "Cover refunds", Status: "in_progress"}},
	})
	require.NoError(t, err)
	assert.Equal(t, []milestoneView{{Kind: "tests_accepted", Title: "Tests accepted", Status: "done"}},
		milestoneViews(res.Milestones))
	require.NotNil(t, gotProgress)
	assert.Empty(t, gotProgress.Milestones,
		"the stored report carries only the agent's own steps, never derived rows")
	assert.Len(t, gotProgress.Steps, 1)
}
