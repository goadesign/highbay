// This file tests two Slice 2B-3 Studio verification contracts:
//   - per-scenario public failure repair routing (mixed path-attributed and
//     unattributed public failures never leave failing slices sealed, while
//     conclusive Story flow service membership narrows unpathed failures); and
//   - Studio report provenance binding on ReviewVerification, ApproveMerge,
//     GetChange, and MergeChange (requiring build number, start time, attempt
//     ID, base generation, candidate commit, and tests binding, rechecked under
//     the control-plane lock at acceptance).
package controlplane

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/eval"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// TestStudioMixedPublicFailureRepairRouting verifies per-scenario attribution:
//  1. A mixed failure with one services/triage/ path failure and one
//     unattributed HTTP 500 failure wakes and reopens EVERY slice (never
//     leaving the unattributed failing slice sealed).
//  2. When the build's design conclusively maps the unpathed Story scenario to
//     intake (and a Pulse subscriber triage when applicable), only participating
//     slices reopen while unrelated audit remains checked.
//  3. When a Story flow has an unbound non-actor step, attribution is
//     inconclusive and repair safely falls back to reopening every slice.
//  4. The notice, the Builder's work, the reopened slice and the reply all name
//     the Builder who owns the flow in the build's own design, also after the
//     user agreed to a newer version that moved the flow.
func TestStudioMixedPublicFailureRepairRouting(t *testing.T) {
	t.Parallel()

	runsDir := t.TempDir()
	reportDir := t.TempDir()
	cp := newBuildControlPlane(t, Options{
		BuildCacheDir:   t.TempDir(),
		RunsDir:         runsDir,
		WrittenTestRuns: &WrittenTestRuns{ReportDir: reportDir, Timeout: time.Minute},
	})
	card := buildableChange(t, cp, "chg-mixed-public-repair")
	repo := cp.currentWorkspaceDir()
	g0 := productionBuildGit(t, repo, "rev-parse", "HEAD")
	const implementation = "services/intake/service.go"
	files := map[string]string{implementation: "package intake\nconst Work = 1\n"}
	branch := testwriter.SliceBranch(1, "intake")
	source := commitStudioMutation(t, repo, g0, branch, files)
	_, err := testwriter.MakeCopy(t.Context(), repo, testwriter.BuilderSlotRole(1), branch, source)
	require.NoError(t, err)
	baseManifest := productionBuildGit(t, repo, "show", g0+":go.mod")
	inventory := make(importguard.Inventory)
	for _, service := range []string{"intake", "triage", "audit"} {
		inventory[service] = importguard.Service{
			ServiceLocation: importguard.HighbayServiceLocation(service),
			ServicePackageOwnership: importguard.ServicePackageOwnership{
				ServicePackage: "gen/" + service,
				Generated:      []string{},
				Clients:        []string{},
			},
		}
	}
	imports, err := json.Marshal(inventory)
	require.NoError(t, err)
	g1 := commitStudioMutation(t, repo, g0, testwriter.BaseBranch(1, 1), map[string]string{
		"go.mod": baseManifest + "\n// first dependency base\n", importguard.InventoryPath: string(imports),
	})
	proof := commitStudioMutation(t, repo, g1, "checked-intake", files)
	assembled := strings.Repeat("2", 40)
	testsCommit := strings.Repeat("3", 40)
	startedAt := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	t1 := startedAt.Add(1 * time.Minute)
	t2 := startedAt.Add(2 * time.Minute)
	t3 := startedAt.Add(3 * time.Minute)

	cp.mu.RLock()
	rec, found, err := cp.cards.load(card.ChangeID)
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)

	madeFrom := madeFromSnapshot{Start: madeFromStart{Write: 1, ProjectCommit: g0}}
	if rec.madeFrom != nil {
		madeFrom = *rec.madeFrom
	}
	stories := []designeval.StorySummary{{
		Name:   "Incidents",
		Actors: []designeval.StoryActor{{Key: "caller", Title: "Caller"}},
		Flows: []designeval.StoryFlow{
			{
				Key: "intake-accepts-alert", Title: "Intake accepts alert", Complete: true,
				Steps: []designeval.StoryStep{
					{Key: "send", ActorKey: "caller", Summary: "Caller sends alert", Kind: "start"},
					{Key: "accepted", ActorKey: "caller", Summary: "Alert accepted", Kind: "outcome"},
				},
			},
			{
				Key: "intake-fans-out", Title: "Intake fans out alert", Complete: true,
				Steps: []designeval.StoryStep{
					{Key: "send", ActorKey: "caller", Summary: "Caller sends alert", Kind: "start"},
					{Key: "queued", ActorKey: "caller", Summary: "Triage receives event", Kind: "outcome"},
				},
			},
			{
				Key: "unbound-flow", Title: "Unbound flow", Complete: true,
				Steps: []designeval.StoryStep{
					{Key: "send", ActorKey: "caller", Summary: "Caller starts", Kind: "start"},
					{Key: "done", ActorKey: "caller", Summary: "Done", Kind: "outcome"},
				},
			},
		},
	}}

	baseSaved := buildFile{
		ChangeID:           card.ChangeID,
		RequestRevision:    card.RequestRevision,
		StartedAt:          startedAt,
		Number:             1,
		Base:               g0,
		DesignCommit:       strings.Repeat("d", 40),
		MadeFrom:           madeFrom,
		Roles:              buildRolesBuilderAndTestWriter,
		Stories:            stories,
		Answers:            []*genhighbay.ConfirmedAnswer{},
		Examples:           []*genhighbay.AcceptanceExample{},
		PreservedBehaviors: []string{},
		Builder:            builderAssignment{Read: true},
		TestWriter:         testWriterAssignment{State: testsAccepted, Commit: testsCommit, CheckedAt: t1, Read: true},
		AttemptID:          "attempt-mixed",
		BaseGeneration:     1,
		BaseCommits:        map[int]string{0: g0, 1: g1},
		AssembledCommit:    assembled,
		WorkerSlots: []savedBuilderWorkerSlot{
			{Slot: 1, Handle: "builder-1"},
			{Slot: 2, Handle: "builder-2"},
			{Slot: 3, Handle: "builder-3"},
		},
		Slices: []sliceAssignment{
			{
				ServiceKey: "intake", State: "checked", WorkerSlot: 1, WorkerHandle: "builder-1",
				BaseGeneration: 1, SliceCommit: proof, TreeDigest: productionBuildGit(t, repo, "rev-parse", proof+"^{tree}"),
				ProofDigest: strings.Repeat("6", 64), LastCheckAt: &t1, Read: true,
				SourceBranch: &checkedSliceSource{Commit: source, BaseGeneration: 0},
			},
			{
				ServiceKey: "triage", State: "checked", WorkerSlot: 2, WorkerHandle: "builder-2",
				BaseGeneration: 1, SliceCommit: strings.Repeat("7", 40), TreeDigest: strings.Repeat("8", 40),
				ProofDigest: strings.Repeat("9", 64), LastCheckAt: &t2, Read: true,
			},
			{
				ServiceKey: "audit", State: "checked", WorkerSlot: 3, WorkerHandle: "builder-3",
				BaseGeneration: 1, SliceCommit: strings.Repeat("a", 40), TreeDigest: strings.Repeat("b", 40),
				ProofDigest: strings.Repeat("c", 64), LastCheckAt: &t3, Read: true,
			},
		},
	}
	targetID := addVerificationTargetFixture(t, &baseSaved)
	firstTargetID, err := newStudioAttemptID()
	require.NoError(t, err)
	firstTarget := baseSaved.Targets[0]
	firstTarget.ID, firstTarget.BaseCommit = firstTargetID, g0
	baseSaved.Targets = append([]publishedBuildTarget{firstTarget}, baseSaved.Targets...)

	strPtr := func(s string) *string { return &s }
	sysEval := &designeval.SystemEvaluation{
		Outcome: designeval.OutcomeSucceeded,
		Bindings: designeval.CrossLayerBindings{
			AreaContainers: map[string]string{
				"intake_area": "intake_ctr",
				"triage_area": "triage_ctr",
				"audit_area":  "audit_ctr",
			},
		},
		ServiceContracts: []*genhighbay.StudioServiceContract{
			{ServiceKey: "intake", ContainerKey: strPtr("intake_ctr"), Title: "Intake"},
			{
				ServiceKey:   "triage",
				ContainerKey: strPtr("triage_ctr"),
				Title:        "Triage",
				Subscribes:   []*genhighbay.StudioFlowStreamEvent{{StreamKey: "alerts", Topic: "created"}},
			},
			{ServiceKey: "audit", ContainerKey: strPtr("audit_ctr"), Title: "Audit"},
		},
		Flows: []*genhighbay.StudioFlow{
			{
				Key: "intake-accepts-alert", Title: "Intake accepts alert", Story: "Incident triage", Complete: true,
				Steps: []*genhighbay.StudioFlowStep{
					{Key: "send", Kind: "trigger", ActorKey: strPtr("caller"), UsesTools: []string{}},
					{Key: "accepted", Kind: "happens", AreaKey: strPtr("intake_area"), IsOutcome: true, UsesTools: []string{}},
				},
			},
			{
				Key: "intake-fans-out", Title: "Intake fans out alert", Story: "Incident triage", Complete: true,
				Steps: []*genhighbay.StudioFlowStep{
					{Key: "send", Kind: "trigger", ActorKey: strPtr("caller"), UsesTools: []string{}},
					{
						Key:       "queued",
						Kind:      "happens",
						AreaKey:   strPtr("intake_area"),
						Publishes: []*genhighbay.StudioFlowStreamEvent{{StreamKey: "alerts", Topic: "created"}},
						IsOutcome: true,
						UsesTools: []string{},
					},
				},
			},
			{
				Key: "unbound-flow", Title: "Unbound flow", Story: "Incident triage", Complete: true,
				Steps: []*genhighbay.StudioFlowStep{
					{Key: "send", Kind: "trigger", ActorKey: strPtr("caller"), UsesTools: []string{}},
					{Key: "done", Kind: "happens", AreaKey: strPtr("missing_area"), IsOutcome: true, UsesTools: []string{}},
				},
			},
		},
	}

	gen1 := 1
	ownerPrincipal := Principal{ID: "alice@example.com", CallerID: "builder-1", Kind: CallerBuilder}
	makeMixedRun := func(runID string, accepted time.Time, scenarios []eval.ScenarioReport) verifyrun.Run {
		t.Helper()
		// Keep the specified failures while the suite still covers every agreed flow.
		for _, required := range []string{"intake_accepts_alert", "intake_fans_out", "unbound_flow"} {
			if slices.ContainsFunc(scenarios, func(scenario eval.ScenarioReport) bool { return scenario.ID == required }) {
				continue
			}
			scenarios = append(scenarios, eval.ScenarioReport{
				ID: required, StartedAt: accepted, Passed: true,
				Result: &eval.Result{Checks: []eval.Check{{Name: "required flow", Passed: true}}},
			})
		}
		art := []eval.Artifact{
			{Name: "candidate:intake", URI: "sha256:a"},
			{Name: "candidate:triage", URI: "sha256:b"},
			{Name: "candidate:audit", URI: "sha256:c"},
		}
		suiteScenarios := make([]verify.Scenario, len(scenarios))
		withArt := make([]eval.ScenarioReport, len(scenarios))
		for i, sc := range scenarios {
			suiteScenarios[i] = verify.Scenario{ID: sc.ID}
			copied := sc
			if copied.Result != nil && len(copied.Result.Artifacts) == 0 {
				res := *copied.Result
				res.Artifacts = art
				copied.Result = &res
			}
			withArt[i] = copied
		}
		rep, rErr := verify.Assemble(
			verify.Binding{
				CandidateCommit: assembled, RequestRevision: card.RequestRevision,
				SuiteID: "mixed_suite", SuiteCommit: testsCommit,
				Artifacts: map[string]string{"intake": "a", "triage": "b", "audit": "c"}, Environment: "sim",
			},
			verify.Suite{ID: "mixed_suite", Environment: "sim", Scenarios: suiteScenarios},
			eval.Report{SuiteID: "mixed_suite", Passed: false, Scenarios: withArt},
			1,
		)
		require.NoError(t, rErr)
		return verifyrun.Run{
			Request: verifyrun.Request{
				RunID: runID, Owner: ownerPrincipal.ID, ChangeID: card.ChangeID, AcceptedAt: accepted,
				Plan: verify.Plan{
					CandidateCommit: assembled, BaseCommit: g1, RequestRevision: card.RequestRevision,
					SuiteCommit: testsCommit, Tests: verify.TestsWritten, ReportDir: reportDir,
				},
				StoryContext: verifyrun.StoryContext{
					State: verifyrun.StoryRecorded, BuildNumber: 1, BuildStartedAt: startedAt,
					TargetID: targetID, BaseGeneration: &gen1, Stories: stories,
					CheckedServices: []string{"intake", "triage", "audit"},
					ServiceLocations: map[string]importguard.ServiceLocation{
						"intake": importguard.HighbayServiceLocation("intake"),
						"triage": {
							Composition: importguard.ProjectComposition, Implementation: "apps/triage-api",
							Command: "cmd/triage",
						},
						"audit": importguard.HighbayServiceLocation("audit"),
					},
				},
			},
			State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: rep},
		}
	}

	saveState := func(b buildFile, evalSnap *designeval.SystemEvaluation) {
		t.Helper()
		cp.mu.Lock()
		r, ok, lErr := cp.cards.load(card.ChangeID)
		require.NoError(t, lErr)
		require.True(t, ok)
		r.systemEval = evalSnap
		saveCardErr := cp.cards.save(r)
		var saveBuildErr error
		if saveCardErr == nil {
			saveBuildErr = cp.cards.saveOpenBuild(b)
		}
		cp.mu.Unlock()
		require.NoError(t, saveCardErr)
		require.NoError(t, saveBuildErr)
	}

	// Case 1: Mixed public failure where Scenario 1 matches services/triage/ and
	// Scenario 2 fails with unattributed "expected HTTP 201, received HTTP 500"
	// (a design without flows / custom scenario ID). Must wake and reopen ALL
	// slices so intake is never stranded in "checked".
	withoutFlows := evaluationFixture()
	saveState(baseSaved, withoutFlows)
	mixedUnattributed := makeMixedRun(strings.Repeat("1", 32), startedAt.Add(4*time.Minute), []eval.ScenarioReport{
		{
			ID: "triage_panic", StartedAt: startedAt.Add(4 * time.Minute), Passed: false,
			Result: &eval.Result{Checks: []eval.Check{{Name: "triage", Passed: false, Diagnostic: "apps/triage-api/service.go returned 500"}}},
		},
		{
			ID: "custom_intake_http", StartedAt: startedAt.Add(4 * time.Minute), Passed: false,
			Result: &eval.Result{Checks: []eval.Check{{Name: "http", Passed: false, Diagnostic: "expected HTTP 201, received HTTP 500"}}},
		},
	})
	writeStudioRunOnDisk(t, runsDir, reportDir, mixedUnattributed)

	unread, err := studioVerificationRepairUnread(baseSaved, withoutFlows, mixedUnattributed)
	require.NoError(t, err)
	require.Len(t, unread, 3, "any unattributed failed public scenario must wake every Builder slot")

	require.NoError(t, reopenBuilderRepairForTest(cp, t.Context(), ownerPrincipal, card.ChangeID, cp.activeWorkspaceDir))
	cp.mu.RLock()
	reopenedAll, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	for _, sl := range reopenedAll.Slices {
		assert.Equal(t, "active", sl.State, "slice %s must reopen on unattributed mixed public failure", sl.ServiceKey)
		assert.Equal(t, NoticeVerificationRepair, sl.RepairNoticeKind)
	}

	// Case 2: Mixed public failure where Scenario 1 names services/triage/ and
	// Scenario 2 (intake_accepts_alert) fails with unpathed HTTP 500 while
	// the build's design conclusively binds intake_accepts_alert ONLY to intake.
	// Both intake and triage reopen; clean unrelated audit stays checked.
	saveState(baseSaved, sysEval)
	checkedFiles, err := cp.ListServiceCommitFiles(asCaller(ownerPrincipal.ID, CallerUser), &genhighbay.ListServiceCommitFilesPayload{
		TargetID: genhighbay.BuildTargetID(targetID), ServiceKey: "intake",
	})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.RepositoryCommit(g1), checkedFiles.Base)
	assert.Equal(t, genhighbay.RepositoryCommit(proof), checkedFiles.Commit)
	mixedConclusive := makeMixedRun(strings.Repeat("2", 32), startedAt.Add(5*time.Minute), []eval.ScenarioReport{
		{
			ID: "triage_panic", StartedAt: startedAt.Add(5 * time.Minute), Passed: false,
			Result: &eval.Result{Checks: []eval.Check{{Name: "triage", Passed: false, Diagnostic: "apps/triage-api/service.go returned 500"}}},
		},
		{
			ID: "intake_accepts_alert", StartedAt: startedAt.Add(5 * time.Minute), Passed: false,
			Result: &eval.Result{Checks: []eval.Check{{Name: "http", Passed: false, Diagnostic: "expected HTTP 201, received HTTP 500"}}},
		},
	})
	writeStudioRunOnDisk(t, runsDir, reportDir, mixedConclusive)

	unreadNarrow, err := studioVerificationRepairUnread(baseSaved, sysEval, mixedConclusive)
	require.NoError(t, err)
	require.Len(t, unreadNarrow, 2, "conclusively attributed mixed failure wakes only intake and triage")
	assert.Equal(t, "builder-1", unreadNarrow[0].Handle)
	assert.Equal(t, "builder-2", unreadNarrow[1].Handle)

	require.NoError(t, reopenBuilderRepairForTest(cp, t.Context(), ownerPrincipal, card.ChangeID, cp.activeWorkspaceDir))
	cp.mu.RLock()
	reopenedNarrow, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "active", reopenedNarrow.Slices[0].State, "intake must reopen via Story flow ownership")
	assert.Nil(t, reopenedNarrow.Slices[0].SourceBranch, "the reopened slice no longer owns a proof")
	require.NotNil(t, reopenedNarrow.Slices[0].PendingBaseGen, "repair must carry the source branch before delivering its assignment")
	assert.Equal(t, reopenedNarrow.BaseGeneration, *reopenedNarrow.Slices[0].PendingBaseGen)
	assert.Nil(t, reopenedNarrow.Slices[1].PendingBaseGen, "a direct check already used the current branch")
	assert.Equal(t, "active", reopenedNarrow.Slices[1].State, "triage must reopen via its recorded implementation path")
	assert.Equal(t, "checked", reopenedNarrow.Slices[2].State, "unrelated clean audit stays checked")

	assertEditingBase := func(t *testing.T, latestTarget string) {
		t.Helper()
		owner := asCaller(ownerPrincipal.ID, CallerUser)
		page, err := cp.ListBuildWorkingCopyFiles(owner, &genhighbay.ListBuildWorkingCopyFilesPayload{
			TargetID: genhighbay.BuildTargetID(latestTarget), ServiceKey: "intake",
		})
		require.NoError(t, err)
		assert.Equal(t, genhighbay.RepositoryCommit(g0), page.Base, "the checkout uses the original editing base")
		assert.Equal(t, genhighbay.RepositoryCommit(source), page.Head)
		_, compared := page.Committed.State.AsCompared()
		assert.True(t, compared, "Build compares the committed files in the open checkout")
		assert.True(t, slices.ContainsFunc(page.Files, func(file *genhighbay.WorkingCopyFile) bool {
			return file.Name == implementation && file.CommittedStatus == "A"
		}), "the work the Builder committed is listed")
		progress := mustStartedBuild(t, cp, owner, card.ChangeID)
		require.NotEmpty(t, progress.Slices)
		assert.Equal(t, 0, progress.Slices[0].BaseGeneration)
		assert.Equal(t, new(genhighbay.BuildTargetID(firstTargetID)), progress.Slices[0].AdoptedTargetID)
		assert.Equal(t, new("waiting"), progress.Slices[0].UpdateState)
	}
	t.Run("repair_keeps_original_editing_base", func(t *testing.T) {
		assertEditingBase(t, targetID)
	})

	t.Run("reply refuses a new repair generation for the same Builder", func(t *testing.T) {
		owner := asCaller(ownerPrincipal.ID, CallerUser)
		builder := &genhighbay.VerificationRepairBuilder{
			Handle: unreadNarrow[0].Handle, ServiceKey: "intake", Generation: unreadNarrow[0].Generation,
		}
		payload := &genhighbay.SendTeamMessagePayload{
			To: "builder", Text: "Please check the response status.",
			Context: genhighbay.NewTeamMessageSubjectVerificationFailure(&genhighbay.VerificationFailureReply{
				RunID:   mixedConclusive.Request.RunID,
				Check:   &genhighbay.VerificationCheckLocation{ScenarioID: "intake_accepts_alert", CheckIndex: 0},
				Builder: builder,
			}),
		}
		posted, err := cp.SendTeamMessage(owner, payload)
		require.NoError(t, err)
		require.Equal(t, payload.Text, posted.Text)

		opened, err := cp.saveSliceBase(reopenedNarrow, 1, "intake", reopenedNarrow.BaseGeneration)
		require.NoError(t, err)
		require.Nil(t, opened.Slices[0].PendingBaseGen)
		opened.Slices[0].Read = true
		saveProjectTargetFixture(t, cp, projectBuilds{Current: &opened})
		posted, err = cp.SendTeamMessage(owner, payload)
		require.NoError(t, err, "adopting the same repair base keeps its reply address before delivery")
		require.Equal(t, payload.Text, posted.Text)

		// A check finishing during a dependency update reissues the work
		// immediately, even while the server is still preparing the new base.
		pending := opened
		pending.Slices = slices.Clone(opened.Slices)
		nextGen := opened.BaseGeneration + 1
		pending.PendingBaseGen = &pendingBaseGeneration{Generation: nextGen, GoMod: baseManifest}
		check := &genhighbay.ProjectCheckCompleted{}
		cp.mu.Lock()
		advanceErr := cp.advanceSlicePendingBaseGenLocked(&pending, 1, "intake", check)
		cp.mu.Unlock()
		require.NoError(t, advanceErr)
		assert.Equal(t, []genhighbay.BuilderNextAction{"check_project"}, check.NextActions)
		waiting, err := studioSliceNotice(pending, pending.Slices[0], builder.Handle)
		require.NoError(t, err)
		assert.True(t, waiting.Unread())
		assert.Empty(t, waiting.NoticeKind)
		assert.NotEqual(t, builder.Generation, waiting.Generation)
		posted, err = cp.SendTeamMessage(owner, payload)
		assertRefused(t, err, "conflict")
		assert.Nil(t, posted)

		// Publishing a new base changes the assignment while keeping the
		// originating failed run, service, and registered handle.
		reassigned := pending
		reassigned.Slices = slices.Clone(pending.Slices)
		reassigned.BaseCommits = maps.Clone(pending.BaseCommits)
		applyCommittedBaseGeneration(&reassigned, nextGen, strings.Repeat("b", 40), nil, nil)
		saveProjectTargetFixture(t, cp, projectBuilds{Current: &reassigned})
		published, err := studioSliceNotice(reassigned, reassigned.Slices[0], builder.Handle)
		require.NoError(t, err)
		assert.True(t, published.Unread())
		assert.Equal(t, waiting.Generation, published.Generation)
		current, err := verificationRepairBuilder(reassigned, ownerPrincipal.ID, sysEval, mixedConclusive, "intake_accepts_alert")
		require.NoError(t, err)
		require.NotNil(t, current)
		assert.Equal(t, builder.Handle, current.Handle)
		assert.Equal(t, builder.ServiceKey, current.ServiceKey)
		assert.NotEqual(t, builder.Generation, current.Generation)

		posted, err = cp.SendTeamMessage(owner, payload)
		assertRefused(t, err, "conflict")
		assert.Nil(t, posted)
		team := cp.team.Service.(*teamServiceFixture)
		team.mu.Lock()
		defer team.mu.Unlock()
		posts := 0
		for _, call := range team.calls {
			if call == "send:builder" {
				posts++
			}
		}
		assert.Equal(t, 2, posts)
	})

	g2 := commitStudioMutation(t, repo, g1, testwriter.BaseBranch(1, 2),
		map[string]string{"go.mod": baseManifest + "\n// second dependency base\n"})
	t.Run("failed_second_carry_keeps_original_editing_base", func(t *testing.T) {
		advanced := baseSaved
		advanced.BaseCommits = maps.Clone(baseSaved.BaseCommits)
		advanced.Slices = slices.Clone(baseSaved.Slices)
		applyCommittedBaseGeneration(&advanced, 2, g2, map[string]transplantedSliceOutcome{
			"intake": {finding: "Intake needs a repair on the second dependency base."},
		}, nil)
		latest := baseSaved.Targets[1]
		id, err := newStudioAttemptID()
		require.NoError(t, err)
		latest.ID, latest.BaseCommit = id, g2
		latest.Cause = buildTargetDependencies
		advanced.Targets = append(slices.Clone(baseSaved.Targets), latest)
		saveState(advanced, sysEval)
		assertEditingBase(t, latest.ID)
	})

	t.Run("a_second_passing_carry_preserves_the_source_when_the_next_one_fails", func(t *testing.T) {
		secondProof := commitStudioMutation(t, repo, g2, "checked-intake-again", files)
		advanced := baseSaved
		advanced.BaseCommits = maps.Clone(baseSaved.BaseCommits)
		advanced.Slices = slices.Clone(baseSaved.Slices)
		g2Proof := transplantedSliceOutcome{
			passed: true, sliceCommit: g2, proofDigest: "second check",
			treeDigest: productionBuildGit(t, repo, "rev-parse", g2+"^{tree}"),
		}
		applyCommittedBaseGeneration(&advanced, 2, g2, map[string]transplantedSliceOutcome{
			"intake": {
				passed: true, sliceCommit: secondProof, proofDigest: "second check",
				treeDigest: productionBuildGit(t, repo, "rev-parse", secondProof+"^{tree}"),
			},
			"triage": g2Proof,
			"audit":  g2Proof,
		}, nil)
		require.NotNil(t, advanced.Slices[0].SourceBranch)
		assert.Equal(t, checkedSliceSource{Commit: source, BaseGeneration: 0}, *advanced.Slices[0].SourceBranch)
		second := baseSaved.Targets[1]
		secondID, err := newStudioAttemptID()
		require.NoError(t, err)
		second.ID, second.BaseCommit, second.Cause = secondID, g2, buildTargetDependencies
		advanced.Targets = append(slices.Clone(baseSaved.Targets), second)
		g3 := commitStudioMutation(t, repo, g2, testwriter.BaseBranch(1, 3),
			map[string]string{"go.mod": baseManifest + "\n// third dependency base\n"})
		g3Proof := transplantedSliceOutcome{
			passed: true, sliceCommit: g3, proofDigest: "third check",
			treeDigest: productionBuildGit(t, repo, "rev-parse", g3+"^{tree}"),
		}
		applyCommittedBaseGeneration(&advanced, 3, g3, map[string]transplantedSliceOutcome{
			"intake": {finding: "Intake needs a repair on the third dependency base."},
			"triage": g3Proof,
			"audit":  g3Proof,
		}, nil)
		latest := baseSaved.Targets[1]
		id, err := newStudioAttemptID()
		require.NoError(t, err)
		latest.ID, latest.BaseCommit = id, g3
		latest.Cause = buildTargetDependencies
		advanced.Targets = append(advanced.Targets, latest)
		saveState(advanced, sysEval)
		assertEditingBase(t, latest.ID)

		assignment, err := getBuilderMaterial(cp, WithPrincipal(t.Context(), ownerPrincipal))
		require.NoError(t, err)
		assert.Equal(t, new(3), assignment.BaseGeneration)
		assert.Equal(t, branch, productionBuildGit(t, assignment.WorkingFolder, "branch", "--show-current"))
		assertFileContent(t, filepath.Join(assignment.WorkingFolder, implementation), files[implementation])
	})

	// Case 3: Unpathed failure on a Story flow that publishes a Pulse event
	// subscribed by triage attributes to BOTH intake and triage, keeping audit checked.
	saveState(baseSaved, sysEval)
	pulseRun := makeMixedRun(strings.Repeat("3", 32), startedAt.Add(6*time.Minute), []eval.ScenarioReport{
		{
			ID: "intake_fans_out", StartedAt: startedAt.Add(6 * time.Minute), Passed: false,
			Result: &eval.Result{Checks: []eval.Check{{Name: "delivery", Passed: false, Diagnostic: "expected triage delivery within 2s"}}},
		},
	})
	writeStudioRunOnDisk(t, runsDir, reportDir, pulseRun)
	noticeKind, targetSvcs, targetSlots := studioFailedRepairTargets(baseSaved, sysEval, pulseRun)
	assert.Equal(t, NoticeVerificationRepair, noticeKind)
	assert.Equal(t, []string{"intake", "triage"}, targetSvcs)
	assert.Len(t, targetSlots, 2)

	// Case 4: Unpathed failure on a Story flow with an unbound Area falls back
	// to reopening every slice rather than dropping the unattributed failure.
	saveState(baseSaved, sysEval)
	unboundRun := makeMixedRun(strings.Repeat("4", 32), startedAt.Add(7*time.Minute), []eval.ScenarioReport{
		{
			ID: "triage_panic", StartedAt: startedAt.Add(7 * time.Minute), Passed: false,
			Result: &eval.Result{Checks: []eval.Check{{Name: "triage", Passed: false, Diagnostic: "apps/triage-api/service.go returned 500"}}},
		},
		{
			ID: "unbound_flow", StartedAt: startedAt.Add(7 * time.Minute), Passed: false,
			Result: &eval.Result{Checks: []eval.Check{{Name: "unbound", Passed: false, Diagnostic: "expected 200, got 500"}}},
		},
	})
	writeStudioRunOnDisk(t, runsDir, reportDir, unboundRun)
	_, unboundSvcs, unboundSlots := studioFailedRepairTargets(baseSaved, sysEval, unboundRun)
	assert.Equal(t, []string{"intake", "triage", "audit"}, unboundSvcs)
	assert.Len(t, unboundSlots, 3)

	// Case 5 (#659): ONE unmapped public scenario with TWO independently failing
	// checks — Check 1 naming services/triage/service.go and Check 2 reporting
	// only HTTP 500 — must NOT drop intake; generic repair scope reopens ALL slices.
	saveState(baseSaved, withoutFlows)
	sameFlowTwoChecks := makeMixedRun(strings.Repeat("5", 32), startedAt.Add(8*time.Minute), []eval.ScenarioReport{
		{
			ID: "end_to_end_http", StartedAt: startedAt.Add(8 * time.Minute), Passed: false,
			Result: &eval.Result{Checks: []eval.Check{
				{Name: "triage check", Passed: false, Diagnostic: "apps/triage-api/service.go returned 500"},
				{Name: "intake check", Passed: false, Diagnostic: "expected HTTP 201, received HTTP 500"},
			}},
		},
	})
	writeStudioRunOnDisk(t, runsDir, reportDir, sameFlowTwoChecks)
	twoCheckUnread, err := studioVerificationRepairUnread(baseSaved, withoutFlows, sameFlowTwoChecks)
	require.NoError(t, err)
	require.Len(t, twoCheckUnread, 3, "an unattributed failed check in the same scenario must keep generic all-slice repair scope")
	require.NoError(t, reopenBuilderRepairForTest(cp, t.Context(), ownerPrincipal, card.ChangeID, cp.activeWorkspaceDir))
	cp.mu.RLock()
	reopenedTwoChecks, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	for _, sl := range reopenedTwoChecks.Slices {
		assert.Equal(t, "active", sl.State, "slice %s must reopen when one check in the scenario is unattributed", sl.ServiceKey)
	}

	// Case 6 (H2): A multi-service Story flow (intake -> triage via Pulse) whose
	// failing check prints only the caller's path (services/intake/client.go)
	// still reopens BOTH intake and downstream triage, keeping clean audit checked.
	callerPathRun := makeMixedRun(strings.Repeat("6", 32), startedAt.Add(9*time.Minute), []eval.ScenarioReport{
		{
			ID: "intake_fans_out", StartedAt: startedAt.Add(9 * time.Minute), Passed: false,
			Result: &eval.Result{Checks: []eval.Check{
				{Name: "caller", Passed: false, Diagnostic: "services/intake/client.go: downstream call returned HTTP 500"},
			}},
		},
	})
	_, callerSvcs, callerSlots := studioFailedRepairTargets(baseSaved, sysEval, callerPathRun)
	assert.Equal(t, []string{"intake", "triage"}, callerSvcs, "caller path must not mask downstream Story participant triage")
	assert.Len(t, callerSlots, 2)

	// Case 7 (H1): Transitive C4 Clients (intake -> triage_ctr) + Pulse chain
	// (triage -> alerts.triaged -> audit) plus ContainerKey-addressed step.Calls
	// pull in all reachable services while keeping isolated billing checked.
	fourSaved := baseSaved
	fourSaved.WorkerSlots = append(append([]savedBuilderWorkerSlot{}, baseSaved.WorkerSlots...), savedBuilderWorkerSlot{Slot: 4, Handle: "builder-4"})
	fourSaved.Slices = append(append([]sliceAssignment{}, baseSaved.Slices...), sliceAssignment{
		ServiceKey: "billing", State: "checked", WorkerSlot: 4, WorkerHandle: "builder-4",
		BaseGeneration: 1, SliceCommit: strings.Repeat("d", 40), TreeDigest: strings.Repeat("e", 40),
		ProofDigest: strings.Repeat("f", 64), LastCheckAt: &t3, Read: true,
	})
	transitiveEval := &designeval.SystemEvaluation{
		Outcome: designeval.OutcomeSucceeded,
		Bindings: designeval.CrossLayerBindings{
			AreaContainers: map[string]string{"intake_area": "intake_ctr"},
		},
		ServiceContracts: []*genhighbay.StudioServiceContract{
			{
				ServiceKey: "intake", ContainerKey: strPtr("intake_ctr"), Title: "Intake",
				Clients: []*genhighbay.StudioClientPackage{{CallerService: "intake", PackageName: "triage", TargetKey: "triage_ctr", Kind: "grpc"}},
			},
			{
				ServiceKey: "triage", ContainerKey: strPtr("triage_ctr"), Title: "Triage",
				Publishes: []*genhighbay.StudioFlowStreamEvent{{StreamKey: "alerts", Topic: "triaged"}},
			},
			{
				ServiceKey: "audit", ContainerKey: strPtr("audit_ctr"), Title: "Audit",
				Subscribes: []*genhighbay.StudioFlowStreamEvent{{StreamKey: "alerts", Topic: "triaged"}},
			},
			{ServiceKey: "billing", ContainerKey: strPtr("billing_ctr"), Title: "Billing"},
		},
		Flows: []*genhighbay.StudioFlow{
			{
				Key: "intake-accepts-alert", Title: "Intake accepts alert", Story: "Incident triage", Complete: true,
				Steps: []*genhighbay.StudioFlowStep{
					{Key: "send", Kind: "trigger", ActorKey: strPtr("caller"), UsesTools: []string{}},
					{Key: "accepted", Kind: "happens", AreaKey: strPtr("intake_area"), IsOutcome: true, UsesTools: []string{}},
				},
			},
		},
	}
	transRun := makeMixedRun(strings.Repeat("7", 32), startedAt.Add(10*time.Minute), []eval.ScenarioReport{
		{
			ID: "intake_accepts_alert", StartedAt: startedAt.Add(10 * time.Minute), Passed: false,
			Result: &eval.Result{Checks: []eval.Check{{Name: "http", Passed: false, Diagnostic: "expected HTTP 201, received HTTP 500"}}},
		},
	})
	_, transSvcs, transSlots := studioFailedRepairTargets(fourSaved, transitiveEval, transRun)
	assert.Equal(t, []string{"intake", "triage", "audit"}, transSvcs, "transitive C4 client + Pulse chain must be included while isolated billing stays checked")
	assert.Len(t, transSlots, 3)

	// Case 7b (M1): Unmapped non-Story public scenario naming only caller path
	// services/intake/client.go expands transitively across C4/Pulse serviceDeps
	// to {intake, triage, audit} while isolated billing stays checked.
	unmappedCallerRun := makeMixedRun(strings.Repeat("8", 32), startedAt.Add(11*time.Minute), []eval.ScenarioReport{
		{
			ID: "smoke_alert_pipeline", StartedAt: startedAt.Add(11 * time.Minute), Passed: false,
			Result: &eval.Result{Checks: []eval.Check{{Name: "caller", Passed: false, Diagnostic: "services/intake/client.go: downstream call returned HTTP 500"}}},
		},
	})
	_, unmappedTransSvcs, unmappedTransSlots := studioFailedRepairTargets(fourSaved, transitiveEval, unmappedCallerRun)
	assert.Equal(t, []string{"intake", "triage", "audit"}, unmappedTransSvcs, "unmapped caller path expands through C4/Pulse deps while isolated billing stays checked")
	assert.Len(t, unmappedTransSlots, 3)

	// Case 7c (L3 + M2): ContainerKey-addressed step.Calls resolves triage via
	// triage_ctr, while an unresolved step.Calls target on a bound-Area step
	// fails closed to reopening all slices.
	containerCallEval := &designeval.SystemEvaluation{
		Outcome:  designeval.OutcomeSucceeded,
		Bindings: designeval.CrossLayerBindings{AreaContainers: map[string]string{"intake_area": "intake_ctr"}},
		ServiceContracts: []*genhighbay.StudioServiceContract{
			{ServiceKey: "intake", ContainerKey: strPtr("intake_ctr"), Title: "Intake"},
			{ServiceKey: "triage", ContainerKey: strPtr("triage_ctr"), Title: "Triage"},
			{ServiceKey: "audit", ContainerKey: strPtr("audit_ctr"), Title: "Audit"},
		},
		Flows: []*genhighbay.StudioFlow{
			{
				Key: "intake-accepts-alert", Title: "Intake accepts alert", Story: "Incident triage", Complete: true,
				Steps: []*genhighbay.StudioFlowStep{
					{Key: "send", Kind: "trigger", ActorKey: strPtr("caller"), UsesTools: []string{}},
					{
						Key: "accepted", Kind: "happens", AreaKey: strPtr("intake_area"), IsOutcome: true,
						Calls:     []*genhighbay.StudioFlowCall{{ServiceKey: "triage_ctr", Operation: "classify"}},
						UsesTools: []string{},
					},
				},
			},
			{
				Key: "unbound-flow", Title: "Unbound call", Story: "Incident triage", Complete: true,
				Steps: []*genhighbay.StudioFlowStep{
					{Key: "send", Kind: "trigger", ActorKey: strPtr("caller")},
					{
						Key: "done", Kind: "happens", AreaKey: strPtr("intake_area"), IsOutcome: true,
						Calls: []*genhighbay.StudioFlowCall{{ServiceKey: "missing_target", Operation: "op"}},
					},
				},
			},
		},
	}
	_, ctrCallSvcs, _ := studioFailedRepairTargets(baseSaved, containerCallEval, transRun)
	assert.Equal(t, []string{"intake", "triage"}, ctrCallSvcs, "ContainerKey-addressed step.Calls must include triage while keeping audit checked")
	badCallRun := makeMixedRun(strings.Repeat("9", 32), startedAt.Add(12*time.Minute), []eval.ScenarioReport{
		{
			ID: "unbound_flow", StartedAt: startedAt.Add(12 * time.Minute), Passed: false,
			Result: &eval.Result{Checks: []eval.Check{{Name: "call", Passed: false, Diagnostic: "expected 200, got 500"}}},
		},
	})
	_, badCallSvcs, _ := studioFailedRepairTargets(baseSaved, containerCallEval, badCallRun)
	assert.Equal(t, []string{"intake", "triage", "audit"}, badCallSvcs, "unresolved step.Calls on a bound-Area step must fall back to all slices")

	// Case 8 (H2): OutcomeNotRun / OutcomeHarnessError on a known Story scenario
	// must NEVER narrow repair scope (a crashing sibling binary can cause not_run).
	notRunRep, nrErr := verify.Assemble(
		verify.Binding{
			CandidateCommit: assembled, RequestRevision: card.RequestRevision,
			SuiteID: "mixed_suite", SuiteCommit: testsCommit,
			Artifacts: map[string]string{"intake": "a", "triage": "b", "audit": "c"}, Environment: "sim",
		},
		verify.Suite{ID: "mixed_suite", Environment: "sim", Scenarios: []verify.Scenario{{ID: "intake_accepts_alert"}}},
		eval.Report{SuiteID: "mixed_suite", Passed: false, Scenarios: []eval.ScenarioReport{}},
		1,
	)
	require.NoError(t, nrErr)
	notRunVerify := verifyrun.Run{
		Request: transRun.Request,
		State:   verifyrun.State{Kind: verifyrun.StateCompleted, Report: notRunRep},
	}
	_, notRunSvcs, notRunSlots := studioFailedRepairTargets(baseSaved, sysEval, notRunVerify)
	assert.Equal(t, []string{"intake", "triage", "audit"}, notRunSvcs, "OutcomeNotRun must reopen every slice")
	assert.Len(t, notRunSlots, 3)

	// Case 9: One failed flow names no file. Only the Builder whose service owns
	// the flow in the build's own design is woken, gets the work and is named
	// beside the failed check. The newer agreement gives the flow to audit,
	// which this build never implemented.
	newerDesign := *sysEval
	newerDesign.Bindings.AreaContainers = map[string]string{
		"intake_area": "audit_ctr", "triage_area": "triage_ctr", "audit_area": "intake_ctr",
	}
	for i, tc := range []struct {
		name  string
		newer bool
	}{
		{name: "the build's version is the newest agreement"},
		{name: "a newer version was agreed during the build", newer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saveState(baseSaved, sysEval)
			if tc.newer {
				agreeNewerFixture(t, cp, buildAgreement{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision})
				saveState(baseSaved, &newerDesign)
			}
			accepted := startedAt.Add(time.Duration(20+i) * time.Minute)
			failed := makeMixedRun(strings.Repeat(string(rune('b'+i)), 32), accepted, []eval.ScenarioReport{{
				ID: "intake_accepts_alert", StartedAt: accepted, Passed: false,
				Result: &eval.Result{Checks: []eval.Check{{Name: "http", Passed: false, Diagnostic: "expected HTTP 201, received HTTP 500"}}},
			}})
			writeStudioRunOnDisk(t, runsDir, reportDir, failed)

			work, err := cp.assignmentGenerations(t.Context())
			require.NoError(t, err)
			repairs := slices.DeleteFunc(work.Unread, func(notice AssignmentGeneration) bool {
				return notice.NoticeKind != NoticeVerificationRepair
			})
			require.Len(t, repairs, 1, "only the flow's own Builder is woken")
			assert.Equal(t, "builder-1", repairs[0].Handle)
			for handle, want := range map[string]genhighbay.BuilderWorkKind{
				"builder-1": genhighbay.BuilderWorkKindRepair,
				"builder-2": genhighbay.BuilderWorkKindWaiting,
				"builder-3": genhighbay.BuilderWorkKindWaiting,
			} {
				caller := Principal{ID: ownerPrincipal.ID, CallerID: handle, Kind: CallerBuilder}
				state, err := builderStateForTest(cp, WithPrincipal(t.Context(), caller))
				require.NoError(t, err)
				assert.Equal(t, want, state.kind, handle)
			}

			require.NoError(t, reopenBuilderRepairForTest(cp, t.Context(), ownerPrincipal, card.ChangeID, cp.activeWorkspaceDir))
			reopened := mustOpenBuildFile(t, cp)
			states := make(map[string]string, len(reopened.Slices))
			for _, slice := range reopened.Slices {
				states[slice.ServiceKey] = slice.State
			}
			assert.Equal(t, map[string]string{"intake": "active", "triage": "checked", "audit": "checked"}, states)

			cp.mu.RLock()
			record, _, err := cp.cards.load(card.ChangeID)
			cp.mu.RUnlock()
			require.NoError(t, err)
			progress, _, err := cp.targetProgress(
				t.Context(), cp.currentWorkspaceDir(), projectBuilds{Current: &reopened}, testerCheckReading{}, record,
				WorkspaceTeam{Snapshot: &genhighbay.TeamSnapshot{
					Roles: []*genhighbay.TeamRoleState{{Role: "builder", Handle: "builder-1"}},
				}},
				buildVerificationEvidence{runs: []verifyrun.Run{failed}}, genhighbay.BuildDispositionKindBuilding,
			)
			require.NoError(t, err)
			reasons := progress.Verification.LatestAttempt.FailureReasons
			require.Len(t, reasons, 1)
			assert.Equal(t, &genhighbay.VerificationRepairBuilder{
				Handle: "builder-1", ServiceKey: "intake", Generation: repairs[0].Generation,
			}, reasons[0].Builder, "the page offers a reply to the Builder who got the repair")

			posted, err := cp.SendTeamMessage(asCaller(ownerPrincipal.ID, CallerUser), &genhighbay.SendTeamMessagePayload{
				To: "builder", Text: "Please check the response status.",
				Context: genhighbay.NewTeamMessageSubjectVerificationFailure(&genhighbay.VerificationFailureReply{
					RunID: failed.Request.RunID, Check: reasons[0].Check, Builder: reasons[0].Builder,
				}),
			})
			require.NoError(t, err, "the person can write to the Builder who got the repair")
			assert.Equal(t, "Please check the response status.", posted.Text)
		})
	}
}

// TestReviewStudioApprovalRequiresCurrentRunBinding exercises the real owner
// ReviewVerification, ApproveMerge, GetChange, and MergeChange boundaries on a
// Studio build:
//  1. A pre-update run lacking attempt_id/base_generation (or mismatched
//     attempt_id, base_generation, build_number, build_started_at, or
//     StoryNotRecorded) reports InputsCurrent=false and Approval=blocked on
//     ReviewVerification and is rejected with unprocessable on ApproveMerge
//     without persisting approval.
//  2. A current bound Studio run reports InputsCurrent=true and
//     Approval=available, approves cleanly on ApproveMerge, and then reports
//     Approval=recorded on ReviewVerification while the stale pre-update run
//     remains blocked.
//  3. Advancing BaseGeneration (as update_dependencies does) immediately hides
//     the prior approval on GetChange, blocks ReviewVerification, and refuses
//     MergeChange with not_approved.
//  4. A concurrent BaseGeneration advance during unlocked artifact reads is
//     caught at acceptance by both ReviewVerification (blocked) and
//     ApproveMerge (conflict, zero persisted approval).
func TestReviewStudioApprovalRequiresCurrentRunBinding(t *testing.T) {
	t.Parallel()

	f := newReviewFixture(t)
	user := asCaller("alice@example.com", CallerUser)
	commit := f.req.Plan.CandidateCommit

	// Convert the fixture's real open build into a Studio build with one checked
	// slice whose AssembledCommit matches the real Git candidate on highbay/build-1.
	cp := f.cp
	cp.mu.Lock()
	build, found, err := cp.cards.loadOpenBuild()
	if err == nil && found {
		if build.Answers == nil {
			build.Answers = []*genhighbay.ConfirmedAnswer{}
		}
		if build.Examples == nil {
			build.Examples = []*genhighbay.AcceptanceExample{}
		}
		if build.PreservedBehaviors == nil {
			build.PreservedBehaviors = []string{}
		}
		build.BaseGeneration = 1
		build.BaseCommits = map[int]string{0: build.Base, 1: build.Base}
		build.AssembledCommit = commit
		build.WorkerSlots = []savedBuilderWorkerSlot{{Slot: 1, Handle: "builder-1"}}
		now := time.Now().UTC()
		build.Slices = []sliceAssignment{{
			ServiceKey: "orders", State: "checked", WorkerSlot: 1, WorkerHandle: "builder-1",
			BaseGeneration: 1, SliceCommit: commit, TreeDigest: strings.Repeat("a", 40),
			ProofDigest: strings.Repeat("b", 64), LastCheckAt: &now, Read: true,
		}}
		err = cp.cards.saveOpenBuild(build)
	}
	cp.mu.Unlock()
	require.NoError(t, err)
	require.True(t, found)

	// Order the synthetic runs after the fixture's first accepted run, regardless
	// of how long that run took to prepare.
	lastAcceptedAt := f.req.AcceptedAt
	writeRun := func(req verifyrun.Request, rep verify.Report) {
		t.Helper()
		lastAcceptedAt = lastAcceptedAt.Add(time.Second)
		req.AcceptedAt = lastAcceptedAt
		if req.StoryContext.State == verifyrun.StoryRecorded {
			req.StoryContext.Agreements = f.req.StoryContext.Agreements
		}
		dir := filepath.Join(f.cfg.RunsDir, req.RunID)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		for name, val := range map[string]any{
			"request.json": req,
			"result.json":  verifyrun.Result{Kind: verifyrun.ResultReport, ReportDigest: rep.Digest},
		} {
			raw, mErr := json.Marshal(val)
			require.NoError(t, mErr)
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), raw, 0o600))
		}
		repRaw, mErr := json.Marshal(rep)
		require.NoError(t, mErr)
		require.NoError(t, os.WriteFile(filepath.Join(f.cfg.Plan.ReportDir, rep.Digest+".json"), repRaw, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "lock"), nil, 0o600))
	}

	// 1. The run accepted before Studio assembly uses the earlier base generation.
	staleReview, err := cp.ReviewVerification(user, &genhighbay.ReviewVerificationPayload{RunID: f.req.RunID})
	require.NoError(t, err)
	assert.False(t, staleReview.InputsCurrent, "earlier base generation must not be InputsCurrent")
	assert.Equal(t, genhighbay.RunApprovalObservationKindBlocked, staleReview.Review.Approval.Kind(), "ReviewVerification must block approval on pre-update Studio run")

	_, err = cp.ApproveMerge(user, reviewApprovalPayload(f))
	require.Error(t, err, "ApproveMerge must refuse the earlier base generation")
	assert.Equal(t, "conflict", goaErrorName(err))
	cardAfterStale := mustGetChange(t, cp, user, f.card.ChangeID)
	assert.Nil(t, cardAfterStale.Approval, "refused ApproveMerge must persist no approval")

	// 2. Stale runs with wrong attempt_id, wrong base_generation, wrong build_number,
	// wrong build_started_at, or StoryNotRecorded are all blocked at both boundaries.
	gen0 := 0
	gen1 := 1
	for _, tc := range []struct {
		name string
		ctx  verifyrun.StoryContext
	}{
		{
			name: "wrong attempt_id",
			ctx: verifyrun.StoryContext{
				State: verifyrun.StoryRecorded, BuildNumber: build.Number, BuildStartedAt: build.StartedAt,
				TargetID: "attempt-old", BaseGeneration: &gen1,
			},
		},
		{
			name: "wrong base_generation",
			ctx: verifyrun.StoryContext{
				State: verifyrun.StoryRecorded, BuildNumber: build.Number, BuildStartedAt: build.StartedAt,
				TargetID: build.AttemptID, BaseGeneration: &gen0,
			},
		},
		{
			name: "wrong build_number",
			ctx: verifyrun.StoryContext{
				State: verifyrun.StoryRecorded, BuildNumber: build.Number + 1, BuildStartedAt: build.StartedAt,
				TargetID: build.AttemptID, BaseGeneration: &gen1,
			},
		},
		{
			name: "wrong build_started_at",
			ctx: verifyrun.StoryContext{
				State: verifyrun.StoryRecorded, BuildNumber: build.Number, BuildStartedAt: build.StartedAt.Add(-time.Second),
				TargetID: build.AttemptID, BaseGeneration: &gen1,
			},
		},
		{
			name: "story_not_recorded",
			ctx:  verifyrun.StoryContext{State: verifyrun.StoryNotRecorded},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep := passingReport(t, f.card.RequestRevision, commit, reportSpec{
				SuiteID:     "orders_" + strings.ReplaceAll(tc.name, " ", "_"),
				SuiteCommit: f.cfg.Plan.SuiteCommit, Environment: "sim", Artifacts: f.target.artifacts,
			})
			f.target.report = rep
			req := f.req
			req.RunID = verifyrun.NewRunID()
			req.StoryContext = tc.ctx
			writeRun(req, rep)

			rev, rErr := cp.ReviewVerification(user, &genhighbay.ReviewVerificationPayload{RunID: req.RunID})
			require.NoError(t, rErr)
			assert.False(t, rev.InputsCurrent)
			assert.Equal(t, genhighbay.RunApprovalObservationKindBlocked, rev.Review.Approval.Kind())

			_, aErr := cp.ApproveMerge(user, &genhighbay.ApproveMergePayload{
				ChangeID: f.card.ChangeID, RequestRevision: f.card.RequestRevision,
				CandidateCommit: commit, ReportDigest: rep.Digest,
				TargetID: genhighbay.BuildTargetID(build.AttemptID), RunID: req.RunID,
			})
			require.Error(t, aErr)
			assert.Contains(t, []string{"unprocessable", "conflict"}, goaErrorName(aErr))
		})
	}

	// 3. A current bound Studio run (matching build number, start time, attempt_id,
	// base_generation, candidate, and suite) is available and approves cleanly.
	currentReport := passingReport(t, f.card.RequestRevision, commit, reportSpec{
		SuiteID: "orders_current_studio", SuiteCommit: f.cfg.Plan.SuiteCommit,
		Environment: "sim", Artifacts: f.target.artifacts,
	})
	f.target.report = currentReport
	currentReq := f.req
	currentReq.RunID = verifyrun.NewRunID()
	currentReq.StoryContext = verifyrun.StoryContext{
		State: verifyrun.StoryRecorded, BuildNumber: build.Number, BuildStartedAt: build.StartedAt,
		TargetID: build.AttemptID, BaseGeneration: &gen1,
	}
	writeRun(currentReq, currentReport)

	currentReview, err := cp.ReviewVerification(user, &genhighbay.ReviewVerificationPayload{RunID: currentReq.RunID})
	require.NoError(t, err)
	assert.True(t, currentReview.InputsCurrent)
	assert.Equal(t, genhighbay.RunApprovalObservationKindAvailable, currentReview.Review.Approval.Kind())

	currentPayload := &genhighbay.ApproveMergePayload{
		ChangeID: f.card.ChangeID, RequestRevision: f.card.RequestRevision,
		CandidateCommit: commit, ReportDigest: currentReport.Digest,
		TargetID: genhighbay.BuildTargetID(build.AttemptID), RunID: currentReq.RunID,
	}
	approvedCard, err := cp.ApproveMerge(user, currentPayload)
	require.NoError(t, err)
	require.NotNil(t, approvedCard.Approval)
	assert.Equal(t, currentReport.Digest, approvedCard.Approval.ReportDigest)

	recordedReview, err := cp.ReviewVerification(user, &genhighbay.ReviewVerificationPayload{RunID: currentReq.RunID})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.RunApprovalObservationKindRecorded, recordedReview.Review.Approval.Kind())

	// The stale pre-update run remains blocked even after a valid run is approved.
	f.target.report = f.report
	staleAgain, err := cp.ReviewVerification(user, &genhighbay.ReviewVerificationPayload{RunID: f.req.RunID})
	require.NoError(t, err)
	assert.False(t, staleAgain.InputsCurrent)
	assert.Equal(t, genhighbay.RunApprovalObservationKindBlocked, staleAgain.Review.Approval.Kind())

	// 4. Advancing BaseGeneration (g1 -> g2) invalidates the prior g1 approval on
	// GetChange, ReviewVerification, and MergeChange.
	f.target.report = currentReport
	cp.mu.Lock()
	build.BaseGeneration = 2
	build.BaseCommits[2] = build.Base
	build.Slices[0].BaseGeneration = 2
	require.NoError(t, cp.cards.saveOpenBuild(build))
	cp.mu.Unlock()

	cardAfterBump := mustGetChange(t, cp, user, f.card.ChangeID)
	assert.Nil(t, cardAfterBump.Approval, "advancing BaseGeneration must hide the superseded g1 approval")

	reviewAfterBump, err := cp.ReviewVerification(user, &genhighbay.ReviewVerificationPayload{RunID: currentReq.RunID})
	require.NoError(t, err)
	assert.False(t, reviewAfterBump.InputsCurrent)
	assert.Equal(t, genhighbay.RunApprovalObservationKindRecorded, reviewAfterBump.Review.Approval.Kind(), "the original approval remains in run history")

	_, mergeErr := testApplyMerge(t, cp, user, &mergeSelection{
		ChangeID: f.card.ChangeID, RequestRevision: f.card.RequestRevision,
		CandidateCommit: commit, ReportDigest: currentReport.Digest, TargetBranch: "main",
		TargetID: currentPayload.TargetID, RunID: currentPayload.RunID, ExpectedHeadCommit: build.Base,
	})
	require.Error(t, mergeErr)
	assert.Equal(t, "not_approved", goaErrorName(mergeErr))

	// 5. Concurrent BaseGeneration advance during unlocked artifact read is caught
	// at acceptance by both ReviewVerification and ApproveMerge.
	g2Report := passingReport(t, f.card.RequestRevision, commit, reportSpec{
		SuiteID: "orders_g2_race", SuiteCommit: f.cfg.Plan.SuiteCommit,
		Environment: "sim", Artifacts: f.target.artifacts,
	})
	f.target.report = g2Report
	gen2 := 2
	g2Req := f.req
	g2Req.RunID = verifyrun.NewRunID()
	g2Req.StoryContext = verifyrun.StoryContext{
		State: verifyrun.StoryRecorded, BuildNumber: build.Number, BuildStartedAt: build.StartedAt,
		TargetID: build.AttemptID, BaseGeneration: &gen2,
	}
	writeRun(g2Req, g2Report)

	// Clear the old g1 approval on disk so ApproveMerge starts clean.
	cp.mu.Lock()
	rec, ok, err := cp.cards.load(f.card.ChangeID)
	require.NoError(t, err)
	require.True(t, ok)
	rec.card.Approval = nil
	require.NoError(t, cp.cards.save(rec))
	cp.mu.Unlock()

	reading, release := make(chan struct{}), make(chan struct{})
	releaseArtifacts := sync.OnceFunc(func() { close(release) })
	defer releaseArtifacts()
	f.target.artifactsReading, f.target.artifactsRelease = reading, release

	approveDone := make(chan error, 1)
	go func() {
		_, aErr := cp.ApproveMerge(user, &genhighbay.ApproveMergePayload{
			ChangeID: f.card.ChangeID, RequestRevision: f.card.RequestRevision,
			CandidateCommit: commit, ReportDigest: g2Report.Digest,
			TargetID: genhighbay.BuildTargetID(build.AttemptID), RunID: g2Req.RunID,
		})
		approveDone <- aErr
	}()

	select {
	case <-reading:
	case <-time.After(10 * time.Second):
		releaseArtifacts()
		t.Fatal("approve never reached artifact read")
	}
	cp.mu.Lock()
	build.BaseGeneration = 3
	build.BaseCommits[3] = build.Base
	build.Slices[0].BaseGeneration = 3
	require.NoError(t, cp.cards.saveOpenBuild(build))
	cp.mu.Unlock()
	releaseArtifacts()

	raceErr := <-approveDone
	require.Error(t, raceErr, "concurrent BaseGeneration advance during unlocked reads must refuse ApproveMerge")
	assert.Equal(t, "conflict", goaErrorName(raceErr))

	f.target.artifactsReading, f.target.artifactsRelease = nil, nil
	cardAfterRace := mustGetChange(t, cp, user, f.card.ChangeID)
	assert.Nil(t, cardAfterRace.Approval, "concurrently superseded ApproveMerge must persist no approval")

	// Also verify ReviewVerification catches concurrent BaseGeneration advance at acceptance.
	g3Report := passingReport(t, f.card.RequestRevision, commit, reportSpec{
		SuiteID: "orders_g3_review_race", SuiteCommit: f.cfg.Plan.SuiteCommit,
		Environment: "sim", Artifacts: f.target.artifacts,
	})
	f.target.report = g3Report
	gen3 := 3
	g3Req := f.req
	g3Req.RunID = verifyrun.NewRunID()
	g3Req.StoryContext = verifyrun.StoryContext{
		State: verifyrun.StoryRecorded, BuildNumber: build.Number, BuildStartedAt: build.StartedAt,
		TargetID: build.AttemptID, BaseGeneration: &gen3,
	}
	writeRun(g3Req, g3Report)

	revReading, revRelease := make(chan struct{}), make(chan struct{})
	releaseRev := sync.OnceFunc(func() { close(revRelease) })
	defer releaseRev()
	f.target.artifactsReading, f.target.artifactsRelease = revReading, revRelease
	revResCh := make(chan *genhighbay.VerificationReviewResult, 1)
	revErrCh := make(chan error, 1)
	go func() {
		res, rErr := cp.ReviewVerification(user, &genhighbay.ReviewVerificationPayload{RunID: g3Req.RunID})
		revResCh <- res
		revErrCh <- rErr
	}()
	select {
	case <-revReading:
	case <-time.After(10 * time.Second):
		releaseRev()
		t.Fatal("review never reached artifact read")
	}
	cp.mu.Lock()
	build.BaseGeneration = 4
	build.BaseCommits[4] = build.Base
	build.Slices[0].BaseGeneration = 4
	require.NoError(t, cp.cards.saveOpenBuild(build))
	cp.mu.Unlock()
	releaseRev()
	revRes := <-revResCh
	require.NoError(t, <-revErrCh)
	assert.Equal(t, genhighbay.RunApprovalObservationKindBlocked, revRes.Review.Approval.Kind(), "concurrent BaseGeneration advance during review must block approval offer")

	// 6 (H3): Dropping a Studio build under storedVerification (Options.Verification)
	// must keep InputsCurrent=false (both on the dropped run AND on pre-update runs),
	// hide the previously saved approval on GetChange, and block ReviewVerification.
	f.target.artifactsReading, f.target.artifactsRelease = nil, nil
	g4Report := passingReport(t, f.card.RequestRevision, commit, reportSpec{
		SuiteID: "orders_g4_drop", SuiteCommit: f.cfg.Plan.SuiteCommit,
		Environment: "sim", Artifacts: f.target.artifacts,
	})
	f.target.report = g4Report
	gen4 := 4
	g4Req := f.req
	g4Req.RunID = verifyrun.NewRunID()
	g4Req.StoryContext = verifyrun.StoryContext{
		State: verifyrun.StoryRecorded, BuildNumber: build.Number, BuildStartedAt: build.StartedAt,
		TargetID: build.AttemptID, BaseGeneration: &gen4,
	}
	writeRun(g4Req, g4Report)
	approvedG4, err := cp.ApproveMerge(user, &genhighbay.ApproveMergePayload{
		ChangeID: f.card.ChangeID, RequestRevision: f.card.RequestRevision,
		CandidateCommit: commit, ReportDigest: g4Report.Digest,
		TargetID: genhighbay.BuildTargetID(build.AttemptID), RunID: g4Req.RunID,
	})
	require.NoError(t, err)
	require.NotNil(t, approvedG4.Approval)

	// Mark the open build dropped in made_from.json (exact mechanism DropBuild uses).
	cp.mu.Lock()
	prov, hasProv, provErr := cp.cards.loadMadeFrom()
	require.NoError(t, provErr)
	if !hasProv {
		prov = madeFromRecord{Start: build.MadeFrom.Start}
	}
	prov.Write = max(prov.Write, build.MadeFrom.Start.Write) + 1
	prov.Start.Write = prov.Write
	prov.Start.Dropped = &droppedBuild{
		ChangeID:  build.ChangeID,
		StartedAt: build.StartedAt,
		Number:    build.Number,
	}
	require.NoError(t, cp.cards.saveMadeFrom(prov))
	cp.mu.Unlock()

	cardAfterDrop := mustGetChange(t, cp, user, f.card.ChangeID)
	assert.Nil(t, cardAfterDrop.Approval, "dropping a Studio build must hide its saved approval on GetChange")

	reviewDroppedG4, err := cp.ReviewVerification(user, &genhighbay.ReviewVerificationPayload{RunID: g4Req.RunID})
	require.NoError(t, err)
	assert.False(t, reviewDroppedG4.InputsCurrent, "dropped Studio build run must not flip to InputsCurrent=true")
	assert.Equal(t, genhighbay.RunApprovalObservationKindRecorded, reviewDroppedG4.Review.Approval.Kind(), "the original approval remains in run history")

	reviewDroppedPreUpdate, err := cp.ReviewVerification(user, &genhighbay.ReviewVerificationPayload{RunID: f.req.RunID})
	require.NoError(t, err)
	assert.False(t, reviewDroppedPreUpdate.InputsCurrent, "dropped Studio build must never flip pre-update run to InputsCurrent=true")
	assert.Equal(t, genhighbay.RunApprovalObservationKindBlocked, reviewDroppedPreUpdate.Review.Approval.Kind())

	// 7 (Pass 7 H1 + H2 + Pass 6 M4/M5): A corrupt run under runsDir is
	// contained by Builder repair reads: the readable runs are still read,
	// the damage stays on a span, and no error (path-free or otherwise)
	// refuses the repair read; dropped build is never mutated by repair reopen.
	corruptRunDir := filepath.Join(f.cfg.RunsDir, verifyrun.NewRunID())
	require.NoError(t, os.MkdirAll(corruptRunDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(corruptRunDir, "request.json"), []byte("{not-json"), 0o600))
	_, failedRunErr := cp.latestCurrentStudioFailedRun(t.Context(), build, rec, "alice@example.com")
	require.NoError(t, failedRunErr, "a damaged run no longer refuses the repair read")
	require.NoError(t, os.RemoveAll(corruptRunDir))

	// A pre-update passing run lacking attempt_id/base_generation must NOT be
	// treated as a merged pass by projectChangeStage.
	selected := projectStatusSelection{record: rec, builds: projectBuilds{Current: &build}, build: &build}
	require.NoError(t, cp.observeProjectStatusBuild(t.Context(), &selected))
	stage, _, stageErr := cp.projectChangeStage(t.Context(), selected)
	require.NoError(t, stageErr)
	assert.NotEqual(t, "merged", stage, "projectChangeStage must ignore pre-update Studio passes lacking attempt_id/base_generation")
}
