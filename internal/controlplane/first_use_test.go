package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/repoclass"
)

// TestEachRequestDesignsUnderItsOwnStartUntilAChangeLands covers first use in
// a project Highbay did not initialize, from the first proposal to the first
// landing. Request A is started and requests B and D are only saved on commit
// C0, and A's proposal waits. On a changed commit C1 no Start covers, setup
// stays open: Current design and the Architect's draft run nothing, and A's
// Work row and its page offer A's own Start again. B's Start on C1 lets
// drafts read C1, but neither a revision of A nor a proposal of a request the
// Architect began may save a design under it. Once the person agrees to A, a
// commit C2 leaves the agreed card with no Work row, and its page offers A's
// Start, which lets drafts read C2. Once A lands, setup ends: D's page names
// what its Start sends now, a saved strategy, an older commit and a first-use
// request or check are refused, and D's Start reaches the Architect.
func TestEachRequestDesignsUnderItsOwnStartUntilAChangeLands(t *testing.T) {
	t.Parallel()
	commands := newFakeCheckGo(t)
	commands.setOnRun(func(*checkGoCommand) (string, string, int) { return "ok", "", 0 })
	repo := realTempDir(t)
	// A serving entrypoint leaves no service for the person to choose.
	const serving = "package main\n\nimport \"net/http\"\n\n" +
		"func main() { panic(http.ListenAndServe(\"127.0.0.1:8080\", nil)) }\n"
	writeTree(t, repo, map[string]string{
		"go.mod":                  "module example.com/shop\n\ngo 1.27\n",
		"go.sum":                  "",
		"main.go":                 serving,
		"eval/go.mod":             "module example.com/shop/eval\n\ngo 1.27\n",
		"design/design.go":        "package design\n\nconst ReportTitle = \"Reports\"\n",
		"services/shop/shop.go":   "package shop\n",
		importguard.InventoryPath: shopInventoryFixture,
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", ".")
	adoptionTestGit(t, repo, "commit", "-m", "Existing service")
	team := testTeamBinding()
	// Each first-use check records one span, so the spans count the checks run.
	spans := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	t.Cleanup(func() { assert.NoError(t, tracer.Shutdown(context.Background())) })
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, TracerProvider: tracer,
		CheckHelper: commands.checkHelper(t), CheckTimeout: time.Minute,
		ObserveWorkspace: func(ctx context.Context, root string) (WorkspaceObservation, error) {
			view, err := ObserveLocalWorkspace(ctx, root)
			view.Inspection.Class = repoclass.ClassGoaGoldenPath
			return view, err
		},
	}
	cp := newControlPlane(t, opts)
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerGuide, CallerID: "architect"})
	// ready saves passing setup checks for the checkout's commit.
	ready := func() genhighbay.RepositoryCommit {
		t.Helper()
		_, target, err := cp.inspectAdoption(user)
		require.NoError(t, err)
		require.NoError(t, cp.cards.saveAdoption(savedAdoption{
			Baseline: &genhighbay.BaselineCheck{
				OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "passed",
			},
			BaselineTarget: target, ImportScan: importsChecked,
			Dependencies: &adoptionDependencies{
				Target: target, Policy: cp.moduleFloorPolicy, OpID: newOperationID(), State: "passed",
			},
		}))
		return target.Commit
	}
	// submit saves a new request on commit with progress save or start.
	submit := func(key, words string, progress genhighbay.BriefProgress, commit genhighbay.RepositoryCommit) string {
		t.Helper()
		brief, err := cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
			Progress: progress, SubmissionKey: key, Commit: commit, Brief: words,
			Attachments: []*genhighbay.TeamMessageAttachment{},
		})
		require.NoError(t, err)
		cp.work.wait(checkWork)
		return brief.ChangeID
	}
	// start sends the person's Start of a saved request on commit.
	start := func(changeID string, commit genhighbay.RepositoryCommit, strategy *genhighbay.RepositoryStrategy) error {
		t.Helper()
		_, err := cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
			Progress: "start", ChangeID: changeID, Commit: commit, Strategy: strategy,
		})
		cp.work.wait(checkWork)
		return err
	}
	// rowAction returns the Work row action of change, or "" for none.
	rowAction := func(changeID string) genhighbay.BriefAction {
		t.Helper()
		workspace, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		i := slices.IndexFunc(workspace.Designing, func(row *genhighbay.WorkspaceChange) bool {
			return row.ChangeID == changeID
		})
		require.GreaterOrEqual(t, i, 0, "change %s has a Work row", changeID)
		if workspace.Designing[i].Action == nil {
			return ""
		}
		return *workspace.Designing[i].Action
	}
	// pageAction returns the action of change's own page.
	pageAction := func(changeID string) genhighbay.BriefAction {
		t.Helper()
		saved, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: changeID})
		require.NoError(t, err)
		return saved.Action
	}
	// architectNotices lists the notices Highbay has sent the Architect.
	architectNotices := func() []string {
		fixture := team.Service.(*teamServiceFixture)
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		return slices.DeleteFunc(slices.Clone(fixture.calls), func(call string) bool {
			return !strings.HasPrefix(call, "wake")
		})
	}
	// noticesOf lists the notices Highbay has sent the Architect about change.
	noticesOf := func(changeID string) []string {
		return slices.DeleteFunc(architectNotices(), func(call string) bool {
			return !strings.HasSuffix(call, ":"+changeID)
		})
	}
	// askForDocumentEdit saves the person's Design update on change, waiting
	// for the Architect, as accepting a document edit saves it.
	askForDocumentEdit := func(changeID string) {
		t.Helper()
		cp.mu.Lock()
		defer cp.mu.Unlock()
		record, found, err := cp.cards.load(changeID)
		require.NoError(t, err)
		require.True(t, found)
		record.designUpdates = append(record.designUpdates, savedDesignUpdate{
			Item: genhighbay.DesignUpdate{
				UpdateID: newOperationID(), AcceptedAt: time.Now().UTC().Format(time.RFC3339Nano), Source: "document",
				Base: designRevisionBase(record.latest().card.RequestRevision),
				Input: genhighbay.NewDesignUpdateEditDocumentEdit(&genhighbay.DesignUpdateEditBranchDocumentEdit{
					Path: "docs/design/report.md", Markdown: "# Order report\n\nGroup orders by week.\n",
				}),
				Status: genhighbay.NewDesignUpdateStatePending(&genhighbay.DesignUpdatePending{}),
			},
			RetryKey: "group-orders-by-week",
		})
		require.NoError(t, cp.cards.save(record))
	}
	const ownStartRefusal = "the person has not started this request on the current commit"

	// On C0, A is started and B and D are only saved; A's proposal waits
	// as ProposeChange stores it.
	c0 := ready()
	a := submit("0b9a6f1e-3c2d-4e5f-8a7b-1c2d3e4f5a60", "Add an order report.", "start", c0)
	b := submit("1c0b7a2f-4d3e-4f60-9b8c-2d3e4f5a6b71", "Add a refund report.", "save", c0)
	d := submit("2d1c8b3a-5e4f-4a71-8c9d-3e4f5a6b7c82", "Add a stock report.", "save", c0)
	files := map[string]string{
		"go.mod":           "module example.com/shop\n\ngo 1.27\n",
		"design/design.go": "package design\n\nconst ReportTitle = \"Reports\"\n",
	}
	source := saveDesignFixture(t, cp, files)
	card := &genhighbay.ChangeCard{
		ChangeID: a, Status: StatusNeedsConfirmation, Prompt: "Add an order report.", Summary: "Add an order report.",
	}
	var err error
	card.RequestRevision, err = computeCanonicalRevision(card, team.Owner, source)
	require.NoError(t, err)
	stored := storedChangeCard{
		card: card, owner: team.Owner, designCommit: source,
		architecture: &savedArchitecture{DesignDigest: designeval.SnapshotDigest(files)},
		madeFrom:     fixtureStoryProvenance(t, cp),
	}
	cp.mu.Lock()
	err = cp.cards.save(stored)
	cp.mu.Unlock()
	require.NoError(t, err)
	assert.Equal(t, [2]genhighbay.BriefAction{"", "none"}, [2]genhighbay.BriefAction{rowAction(a), pageAction(a)},
		"A's Start covers the checkout it was proposed on")

	// On C1, which no Start covers, setup stays open and nothing runs the
	// committed design. A's row and page offer its own Start again.
	writeTree(t, repo, map[string]string{"design/design.go": "package design\n\nconst ReportTitle = \"Changed\"\n"})
	adoptionTestGit(t, repo, "commit", "-am", "Changed design")
	c1 := ready()
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.NotNil(t, workspace.Adoption, "a proposal leaves first use open")
	assert.Equal(t, [2]genhighbay.BriefAction{"start", "start"}, [2]genhighbay.BriefAction{rowAction(a), pageAction(a)})
	studio, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	assert.Equal(t, "awaiting_start", studio.RefreshState)
	_, err = cp.UpdateDraft(guide)
	assertRefusalSays(t, err, "unprocessable", "design has not started on this commit")
	_, err = cp.RefreshStory(guide)
	assertRefusalSays(t, err, "unprocessable", "design has not started on this commit")

	// B's Start on C1 lets drafts read C1. It is not A's Start, nor the
	// Start of a request the Architect began.
	require.NoError(t, start(b, c1, nil))
	_, err = cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: a, RequestRevision: card.RequestRevision, Prompt: "Add an order report by week.",
		RevisionNote: "Group by week.", StoryRefreshOpID: new(newOperationID()),
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary: "A weekly order report.", QuestionEdits: []*genhighbay.AmbiguityEdit{},
			Examples: []*genhighbay.CP1RevisionAnalysisExample{}, RemovedExampleIds: []string{},
			PreservedBehaviors: []string{},
		},
	})
	assertRefusalSays(t, err, "conflict", ownStartRefusal)
	begun, err := cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Add a supplier report."})
	require.NoError(t, err)
	_, err = cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
		ChangeID: begun.ChangeID, StoryRefreshOpID: new(newOperationID()),
		Analysis: &genhighbay.CP1Analysis{
			Summary:     "A supplier report.",
			Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{}, Examples: []*genhighbay.CP1AnalysisExample{},
			PreservedBehaviors: []string{},
		},
	})
	assertRefusalSays(t, err, "conflict", ownStartRefusal)
	told := noticesOf(a)
	require.NoError(t, start(a, c1, nil), "the person starts A again on C1")
	assert.Equal(t, [2]genhighbay.BriefAction{"", "none"}, [2]genhighbay.BriefAction{rowAction(a), pageAction(a)},
		"A's own Start covers C1")
	assert.Equal(t, told, noticesOf(a), "a proposal's Start asks the Architect for no redraft")

	// The person agrees to A. On C2, which A's Start does not cover, the
	// agreed card has no Work row; its page offers A's Start, and that Start
	// lets drafts read C2.
	owner := team.Owner
	card.Status, card.ConfirmedBy = StatusConfirmed, &owner
	card.RequestRevision, err = computeCanonicalRevision(card, team.Owner, source)
	require.NoError(t, err)
	cp.mu.Lock()
	err = cp.cards.save(stored)
	cp.mu.Unlock()
	require.NoError(t, err)
	writeTree(t, repo, map[string]string{"README.md": "Shop reports\n"})
	adoptionTestGit(t, repo, "add", "README.md")
	adoptionTestGit(t, repo, "commit", "-m", "Add a readme")
	// While C2's tests fail, the person fixes them before any Start.
	_, failing, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	require.NoError(t, cp.cards.saveAdoption(savedAdoption{
		Baseline: &genhighbay.BaselineCheck{
			OpID: newOperationID(), Commit: failing.Commit, ModulePath: failing.Module, State: "tests_failed",
		},
		BaselineTarget: failing, ImportScan: importsChecked,
		Dependencies: &adoptionDependencies{
			Target: failing, Policy: cp.moduleFloorPolicy, OpID: newOperationID(), State: "passed",
		},
	}))
	assert.Equal(t, genhighbay.BriefAction("none"), pageAction(a), "A's Start waits while C2's tests fail")
	// The Architect opens A meanwhile and is told to wait for the person.
	waiting, err := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: a})
	require.NoError(t, err)
	require.NotNil(t, waiting.NextAction)
	assert.Equal(t, "person", waiting.NextAction.Actor)
	told = noticesOf(a)
	c2 := ready()
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.False(t, slices.ContainsFunc(workspace.Designing, func(row *genhighbay.WorkspaceChange) bool {
		return row.ChangeID == a
	}), "an agreed card has no Work row")
	assert.Equal(t, genhighbay.BriefAction("start"), pageAction(a), "the agreed A's page offers A's Start on C2")
	require.NoError(t, start(a, c2, nil), "the person starts the agreed A on C2")
	assert.Equal(t, genhighbay.BriefAction("none"), pageAction(a), "A's own Start covers C2")
	assert.Equal(t, append(told, "wake-brief-ready:"+a), noticesOf(a),
		"the Architect told to wait on A hears once that A's checks on C2 passed")
	draft, err := cp.currentDraftWorkspace(guide)
	require.NoError(t, err)
	assert.Equal(t, string(c2), draft.started, "A's Start lets drafts read C2")

	// On C3 the design's services have no committed inventory, so the
	// design-import check is due, and only a Start runs it. The agreed A's
	// Start runs it and then offers each step the checks need on C3. The
	// Architect read A after its notice on C2, so nothing is owed to it.
	// C3's design links a shop service design that imports a package the
	// module lacks, so the check cannot load the design to read which
	// services it binds.
	_, err = cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: a})
	require.NoError(t, err)
	writeTree(t, repo, map[string]string{
		"NOTES.md": "Report notes\n",
		"design/design.go": "package design\n\nimport _ \"example.com/shop/services/shop/design\"\n\n" +
			"const ReportTitle = \"Reports\"\n",
		"services/shop/design/shop.go": "package design\n\nimport _ \"example.com/shop/missing\"\n",
	})
	adoptionTestGit(t, repo, "add", "NOTES.md", "design/design.go", "services/shop/design/shop.go")
	adoptionTestGit(t, repo, "commit", "-m", "Link the shop service design")
	_, checkout, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	c3 := checkout.Commit
	passedDependencies := func() *adoptionDependencies {
		return &adoptionDependencies{Target: checkout, Policy: cp.moduleFloorPolicy, OpID: newOperationID(), State: "passed"}
	}
	scanOp := newOperationID()
	scanDir := filepath.Join(cp.checkWorkDir, scanOp)
	require.NoError(t, os.MkdirAll(scanDir, 0o700))
	require.NoError(t, (serviceImportScan{Outcome: needsDesignInventory}).save(openTestEvidenceRoot(t, scanDir)))
	require.NoError(t, cp.cards.saveAdoption(savedAdoption{
		Baseline: &genhighbay.BaselineCheck{
			OpID: scanOp, Commit: c3, ModulePath: checkout.Module, State: "passed",
		},
		BaselineTarget: checkout, ImportScan: needsDesignInventory, Dependencies: passedDependencies(),
	}))
	// step returns the checkout's next setup step and A's page action.
	step := func() [2]string {
		t.Helper()
		workspace, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		return [2]string{string(workspace.Adoption.NextAction), string(pageAction(a))}
	}
	// checksRun counts the finished checks whose span is name.
	checksRun := func(name string) int {
		return len(slices.DeleteFunc(spans.Ended(), func(span sdktrace.ReadOnlySpan) bool {
			return span.Name() != "highbay.controlplane."+name
		}))
	}
	assert.Equal(t, [2]string{"prepare_service_imports", "start"}, step())
	runs := checksRun("check_design_imports")
	require.NoError(t, start(a, c3, nil), "the person starts the agreed A on C3")
	// The check fails to load C3's service design.
	assert.Equal(t, [2]string{"retry_service_imports", "start"}, step(), "A's Start ran the check")
	assert.Equal(t, runs+1, checksRun("check_design_imports"))
	// While A's checks are unfinished, the person edits A's design. Its
	// Design update waits for the Architect, which can apply it only once
	// the checks pass.
	askForDocumentEdit(a)
	require.NoError(t, start(a, c3, nil), "the person retries the check")
	assert.Equal(t, runs+2, checksRun("check_design_imports"), "the retry runs the check again")
	// A failed dependency check is retried through the same Start.
	checks, err := cp.cards.loadAdoption()
	require.NoError(t, err)
	checks.Dependencies = &adoptionDependencies{
		Target: checkout, Policy: cp.moduleFloorPolicy, OpID: newOperationID(), State: "failed", Message: "go mod download failed",
	}
	require.NoError(t, cp.cards.saveAdoption(checks))
	assert.Equal(t, [2]string{"retry_design_dependencies", "start"}, step())
	runs = checksRun("check_design_dependencies")
	require.NoError(t, start(a, c3, nil), "the person retries the dependency check")
	assert.Equal(t, runs+1, checksRun("check_design_dependencies"), "the retry runs the dependency check")

	// A later check finds an import of another service's package. A can keep
	// it on that exact result; migrating first stays Discover's, without A.
	reviewOp := saveServiceImportCheck(t, cp, checkout, []importguard.SourceFinding{{
		SourceIssue: importguard.SourceIssue{
			Rule: importguard.RuleOtherService, Service: "shop", File: "services/shop/shop.go",
		},
		Message: "imports another service's package",
	}})
	checks, err = cp.cards.loadAdoption()
	require.NoError(t, err)
	checks.Dependencies = passedDependencies()
	require.NoError(t, cp.cards.saveAdoption(checks))
	assert.Equal(t, [2]string{"review_service_imports", "start"}, step())
	// review chooses strategy on the import check the person reviewed.
	review := func(strategy genhighbay.RepositoryStrategy, check string) error {
		t.Helper()
		_, err := cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
			Progress: "start", ChangeID: a, Commit: c3, ImportCheckOpID: &check, Strategy: &strategy,
		})
		cp.work.wait(checkWork)
		return err
	}
	assertRefusalSays(t, review("migrate_first", reviewOp), "conflict", cardKeepsImports)
	assertRefusalSays(t, review("leave_as_is", scanOp), "conflict", serviceImportReviewChanged)
	notices := len(architectNotices())
	require.NoError(t, review("leave_as_is", reviewOp), "A keeps the reviewed import")
	assert.Equal(t, [2]string{"send_request", "none"}, step())
	assert.Equal(t, []string{"wake-brief-ready:" + a}, architectNotices()[notices:],
		"the Architect is told once that A's checks on C3 passed, for the Design update they held back")
	kept := architectNotices()
	require.NoError(t, review("leave_as_is", reviewOp), "a repeated choice is accepted")
	assert.Equal(t, kept, architectNotices(), "a repeated choice sends no notice")
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	cp.work.wait(checkWork)
	assert.Equal(t, [2]string{"send_request", "none"}, step(), "the choice survives a reopen")
	assert.Equal(t, kept, architectNotices(), "a reopen sends no notice")
	draft, err = cp.currentDraftWorkspace(guide)
	require.NoError(t, err)
	assert.Equal(t, string(c3), draft.started, "A's Start lets drafts read C3")

	// A lands. Setup ends: D, saved before the merge, starts on the
	// current commit with no setup strategy.
	saveLandingFixture(t, cp, c0, buildAgreement{ChangeID: a, RequestRevision: card.RequestRevision})
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Nil(t, workspace.Adoption, "the first landing ends setup")
	saved, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: d})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BriefAction("start"), saved.Action)
	require.NotNil(t, saved.ScopeRecheck)
	assert.Equal(t, [2]any{c3, genhighbay.SavedServiceRecheckKindOmit},
		[2]any{saved.ScopeRecheck.Commit, saved.ScopeRecheck.Service.Kind()})
	assertRefusalSays(t, start(d, c3, new(genhighbay.RepositoryStrategy("adopt_with_request"))), "unprocessable", establishedStrategyRefusal)
	assertRefusalSays(t, start(d, c0, nil), "conflict", "The project commit changed.")
	_, err = cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
		Progress: "start", SubmissionKey: "3e2d9c4b-6f50-4b82-9dae-4f5a6b7c8d93", Commit: c3,
		Brief: "Add a returns report.", Attachments: []*genhighbay.TeamMessageAttachment{},
	})
	assertRefusalSays(t, err, "unprocessable", establishedWorkspaceRefusal)
	_, err = cp.RerunBaselineCheck(user, &genhighbay.RerunBaselineCheckPayload{OpID: newOperationID()})
	assertRefusalSays(t, err, "unprocessable", establishedWorkspaceRefusal)
	before := len(architectNotices())
	require.NoError(t, start(d, c3, nil))
	assert.Equal(t, []string{"wake:" + d}, architectNotices()[before:])
	saved, err = cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: d})
	require.NoError(t, err)
	assert.Nil(t, saved.ScopeRecheck, "only a request still waiting for its Start shows the recheck")
}

// TestOwnStartInANewProject checks the Start a new design needs in a new
// project, a Git repository holding only documentation: none for a request
// nobody started, planned or saved, whose next step is init_project, and the
// request's own Start for one the person only saved or planned or started on
// an earlier checkout. ProposeChange and ReviseChange ask the same rule.
func TestOwnStartInANewProject(t *testing.T) {
	t.Parallel()
	team := testTeamBinding()
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	repo := realTempDir(t)
	writeTree(t, repo, map[string]string{"README.md": "# Library\n"})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "README.md")
	adoptionTestGit(t, repo, "commit", "-m", "Notes")
	cp := newControlPlane(t, Options{WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace})
	reading, err := cp.readWorkspaceAdoption(user)
	require.NoError(t, err)
	require.NotNil(t, reading.adoption)
	require.Equal(t, genhighbay.WorkspaceNextAction("write_request"), reading.adoption.NextAction)
	earlier := reading.checkout
	earlier.Class, earlier.Commit, earlier.Module = repoclass.ClassGoaOffPath, "0123456789abcdef0123456789abcdef01234567", "example.com/library"

	cases := []struct {
		name    string
		brief   briefRecord
		refused bool
	}{
		{name: "begun by the Architect", brief: briefRecord{}},
		{name: "only saved", brief: briefRecord{OriginalSubmission: &briefSubmissionScope{Progress: "save"}}, refused: true},
		{name: "only planned", brief: briefRecord{Delivery: &briefDelivery{Planning: true}}, refused: true},
		{name: "started on an earlier checkout", brief: briefRecord{Delivery: &briefDelivery{DesignTarget: &earlier}}, refused: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.brief.ChangeID, tc.brief.Owner = "new-project-request", team.Owner
			err := cp.requireOwnStart(tc.brief, reading)
			if !tc.refused {
				assert.NoError(t, err)
				return
			}
			assertRefusalSays(t, err, "conflict", "the person has not started this request on the current commit")
		})
	}
}

// saveLandingFixture records one finished build whose recorded merge landed
// agreed, built on commit, as Highbay saves a merge. With no agreement given
// it lands a change the test never shows.
func saveLandingFixture(
	t *testing.T, cp *ControlPlane, commit genhighbay.RepositoryCommit, agreed ...buildAgreement,
) {
	t.Helper()
	if len(agreed) == 0 {
		agreed = []buildAgreement{{ChangeID: "landed-change", RequestRevision: strings.Repeat("a", 64)}}
	}
	target := buildTarget{
		ID: newOperationID(), DesignCommit: string(commit), ProjectCommit: string(commit),
		Cause: buildTargetAgreement, Agreements: agreed,
	}
	saveProjectTargetFixture(t, cp, projectBuilds{Finished: []finishedBuild{{
		Number: 1, ChangeID: agreed[0].ChangeID, StartedAt: time.Now(), Targets: []buildTarget{target},
		Merge: &buildMerge{TargetID: target.ID, RunID: newOperationID()},
	}}})
}
