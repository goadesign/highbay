package controlplane

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/eval"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// TestArchitectureRepairRejectsUnrelatedStagedChanges calls the tree check
// with real commits, including changes the checkout itself never selected.
func TestArchitectureRepairRejectsUnrelatedStagedChanges(t *testing.T) {
	t.Parallel()
	const modelFile = "diagram/model/model.go"
	const clientFile = "gen/orders/client.go"
	const startingSum = "example.com/module v1.0.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n"
	const original = `// Package model defines the Orders architecture.
package model
import . "goa.design/model/dsl"

// Register the Orders architecture.
var _ = Design("Orders", "Order tracking", func() {
	Views(func() {})
})

// Keep the note about the helper with that helper.
//go:generate go version
func helper() {}
`
	repaired := strings.Replace(original, "Views(func() {})", "AddImpliedRelationships()\n\tViews(func() {})", 1)
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{modelFile: original, clientFile: "package orders\n", "go.sum": startingSum})
	productionBuildGit(t, repo, "init", "--initial-branch=main")
	productionBuildGit(t, repo, "add", "--", modelFile, clientFile, "go.sum")
	productionBuildGit(t, repo, "commit", "-m", "Keep the starting design")
	base := productionBuildGit(t, repo, "rev-parse", "HEAD")
	for _, tc := range []struct {
		name      string
		change    func(t *testing.T, stage string)
		additions map[string][]byte
		refuse    string
	}{
		{name: "drawing only", change: func(*testing.T, string) {}},
		{name: "comments attached to the drawing", change: func(t *testing.T, stage string) {
			withDoc := strings.Replace(repaired, "Register the Orders architecture.", "Describe the system and its callers.", 1)
			withNote := strings.Replace(withDoc, "\tViews(func() {})", "\t/* Start with the system view. */\n\tViews(func() {})", 1)
			withTrailing := strings.Replace(withNote, "\n})", "\n}) // End of the Orders drawing.", 1)
			writeWorkspaceFiles(t, stage, map[string]string{modelFile: withTrailing})
		}},
		{name: "package documentation", change: func(t *testing.T, stage string) {
			text := strings.Replace(repaired, "defines the Orders architecture.", "defines the Payments architecture.", 1)
			writeWorkspaceFiles(t, stage, map[string]string{modelFile: text})
		}, refuse: modelFile},
		{name: "documentation on another declaration", change: func(t *testing.T, stage string) {
			text := strings.Replace(repaired, "Keep the note about the helper with that helper.", "Edited the helper note.", 1)
			writeWorkspaceFiles(t, stage, map[string]string{modelFile: text})
		}, refuse: modelFile},
		{name: "file build constraint", change: func(t *testing.T, stage string) {
			writeWorkspaceFiles(t, stage, map[string]string{modelFile: "//go:build linux\n\n" + repaired})
		}, refuse: modelFile},
		{name: "generation directive in drawing documentation", change: func(t *testing.T, stage string) {
			text := strings.Replace(repaired, "\nvar _", "\n//go:generate go version\nvar _", 1)
			writeWorkspaceFiles(t, stage, map[string]string{modelFile: text})
		}, refuse: modelFile},
		{name: "generation directive inside a drawing block comment", change: func(t *testing.T, stage string) {
			text := strings.Replace(repaired, "\tViews", "\t/* Explain the layout.\n//go:generate go version\n\t*/\n\tViews", 1)
			writeWorkspaceFiles(t, stage, map[string]string{modelFile: text})
		}, refuse: modelFile},
		{name: "line directive inside a mixed comment group", change: func(t *testing.T, stage string) {
			text := strings.Replace(repaired, "\tViews", "\t// Explain the layout.\n\t/*line layout.go:12*/\n\tViews", 1)
			writeWorkspaceFiles(t, stage, map[string]string{modelFile: text})
		}, refuse: modelFile},
		{name: "runtime declaration in same file", change: func(t *testing.T, stage string) {
			writeWorkspaceFiles(t, stage, map[string]string{modelFile: repaired + "\nfunc RuntimeDefault() int { return 10 }\n"})
		}, refuse: modelFile},
		{name: "generated client", change: func(t *testing.T, stage string) {
			writeWorkspaceFiles(t, stage, map[string]string{clientFile: "package orders\nconst Limit = 10\n"})
		}, refuse: clientFile},
		{name: "announced verification input", change: func(t *testing.T, stage string) {
			writeWorkspaceFiles(t, stage, map[string]string{importguard.InventoryPath: "announced inventory\n"})
		}, additions: map[string][]byte{importguard.InventoryPath: []byte("announced inventory\n")}},
		{name: "changed verification input", change: func(t *testing.T, stage string) {
			writeWorkspaceFiles(t, stage, map[string]string{importguard.InventoryPath: "substituted inventory\n"})
		}, additions: map[string][]byte{importguard.InventoryPath: []byte("announced inventory\n")}, refuse: importguard.InventoryPath},
		{name: "new dependency checksum", change: func(t *testing.T, stage string) {
			writeWorkspaceFiles(t, stage, map[string]string{
				"go.sum": startingSum + "example.com/current v1.0.0 h1:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB=\n",
			})
		}, refuse: "go.sum"},
		{name: "added Model file", change: func(t *testing.T, stage string) {
			writeWorkspaceFiles(t, stage, map[string]string{"diagram/model/added.go": repaired})
		}, refuse: "diagram/model/added.go"},
		{name: "deleted source", change: func(t *testing.T, stage string) {
			require.NoError(t, os.Remove(filepath.Join(stage, clientFile)))
		}, refuse: clientFile},
		{name: "renamed Model file", change: func(t *testing.T, stage string) {
			require.NoError(t, os.Rename(filepath.Join(stage, modelFile), filepath.Join(stage, "diagram/model/renamed.go")))
		}, refuse: modelFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stage := realTempDir(t)
			require.NoError(t, exportBaselineModule(t.Context(), repo, "", base, stage))
			writeWorkspaceFiles(t, stage, map[string]string{modelFile: repaired})
			tc.change(t, stage)
			commit, err := commitStagedModuleTree(t.Context(), repo, "", base, stage, filepath.Join(t.TempDir(), "index"), tc.name)
			require.NoError(t, err)
			err = checkArchitectureRepairTree(t.Context(), repo, "", base, commit, tc.additions)
			if tc.refuse == "" {
				require.NoError(t, err)
			} else {
				assertRefusalSays(t, err, "unprocessable", tc.refuse)
			}
			assert.Equal(t, base, productionBuildGit(t, repo, "rev-parse", "refs/heads/main"))
			assert.Empty(t, productionBuildGit(t, repo, "status", "--porcelain=v1"))
		})
	}
}

// TestDrawingRepairBuildKeepsUnchangedDesignBytes stages the saved drawing
// delta on an unformatted project and checks the exact candidate tree.
func TestDrawingRepairBuildKeepsUnchangedDesignBytes(t *testing.T) {
	t.Parallel()
	const entry = "design/design.go"
	const model = "diagram/model/model.go"
	const service = "services/orders/design/design.go"
	const entryText = `package design
import . "goa.design/goa/v3/dsl"
var _=API("Orders", func(){Title("Order tracking")})
`
	const modelText = `package model

import . "goa.design/model/dsl"

var _ = Design("Orders", "Order tracking", func() {
	Views(func() {})
})
`
	const serviceText = `package design
import . "goa.design/goa/v3/dsl"
var _=Service("orders",func(){Description("Track orders")})
`
	ctx := t.Context()
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod": "module example.com/orders\n\ngo 1.27\n",
		entry:    entryText, model: modelText, service: serviceText,
	})
	productionBuildGit(t, repo, "init", "--initial-branch=main")
	productionBuildGit(t, repo, "add", "--", "go.mod", entry, model, service)
	productionBuildGit(t, repo, "commit", "-m", "Keep the original project design")
	base := productionBuildGit(t, repo, "rev-parse", "refs/heads/main")
	store := newControlPlane(t, Options{WorkspaceDir: repo, CardsDir: t.TempDir()})
	starting, _, err := committedDesignAt(ctx, repo, repo, "", base)
	require.NoError(t, err)
	require.NotEqual(t, entryText, starting[entry])
	require.NotEqual(t, serviceText, starting[service])
	baseline := saveDesignFixture(t, store, starting)
	repaired := strings.Replace(modelText, "Views(func() {})", "AddImpliedRelationships()\n\tViews(func() {})", 1)

	for _, tc := range []struct {
		name, serviceText string
		remove, refuse    bool
	}{
		{name: "retain unchanged authored files", serviceText: starting[service]},
		{name: "keep an agreed service edit visible to the guard", serviceText: strings.Replace(starting[service], "Track orders", "Close orders", 1), refuse: true},
		{name: "keep an agreed removal visible to the guard", remove: true, refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			authored := map[string]string{entry: starting[entry], model: repaired}
			if !tc.remove {
				authored[service] = tc.serviceText
			}
			agreed := saveDesignFixture(t, store, authored)
			stage := realTempDir(t)
			require.NoError(t, exportBaselineModule(ctx, repo, "", base, stage))
			root, err := os.OpenRoot(stage)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, root.Close()) })
			previous, _, err := designeval.ReadSystemDesignFromRoot(root, "design")
			require.NoError(t, err)
			require.NoError(t, store.cards.keepUnchangedDrawingSources(ctx, baseline, agreed, "design", previous, authored))
			require.NoError(t, writeBuildDesign(ctx, root, authored, "design"))
			candidate, err := commitStagedModuleTree(ctx, repo, "", base, stage,
				filepath.Join(t.TempDir(), "index"), tc.name)
			require.NoError(t, err)
			err = checkArchitectureRepairTree(ctx, repo, "", base, candidate, nil)
			if tc.refuse {
				assertRefusalSays(t, err, "unprocessable", service)
			} else {
				require.NoError(t, err)
				assert.Equal(t, model, productionBuildGit(t, repo, "diff", "--name-only", base, candidate))
			}
			assert.Equal(t, base, productionBuildGit(t, repo, "rev-parse", "refs/heads/main"))
		})
	}
}

// TestArchitectureRepairHoldsOriginalProposalAcrossRestart checks the owner's
// choice at its browser-facing reads and writes using a real committed folder
// and pre-recorded architecture evidence.
func TestArchitectureRepairHoldsOriginalProposalAcrossRestart(t *testing.T) {
	t.Parallel()
	const changeID = "order-report"
	const document = "docs/design/index.md"
	const added = "docs/design/review.md"
	const removed = "docs/design/old-drawing.md"
	const model = "diagram/model/model.go"
	const baselineText = "# Existing orders\n"
	const heldAgreement = "This proposal is on hold. Check Architecture review for the next step."
	const draftText = "# Orders with a proposed report\n"
	const startingModel = "package model\n\nconst View = \"context\"\n"
	const editedModel = "package model\n\nconst View = \"landscape\"\n"
	const moduleText = "module example.com/orders\n\ngo 1.27\n"
	const suiteManifest = "eval/go.mod"
	const serviceCommand = "services/orders/cmd/orders/main.go"
	const legacyFile = "services/orders/design/legacy.go"
	const sharedFile = "shared/state.go"
	const legacyImport = "example.com/orders/shared"
	const legacySource = "package design\n\nimport _ \"" + legacyImport + "\"\n"
	startingDesign := map[string]string{
		document: baselineText, model: startingModel, removed: "# Old drawing\n", legacyFile: legacySource,
	}
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, startingDesign)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod":       moduleText,
		suiteManifest:  "module example.com/orders/eval\n\ngo 1.27\nreplace example.com/orders => ..\n",
		serviceCommand: "package main\n\nfunc main() {}\n",
		sharedFile:     "package shared\nvar Enabled bool\n",
	})
	productionBuildGit(t, repo, "init", "--initial-branch=main")
	productionBuildGit(t, repo, "add", "--",
		"go.mod", document, model, removed, suiteManifest, serviceCommand, legacyFile, sharedFile)
	productionBuildGit(t, repo, "commit", "-m", "Keep the existing module")
	team := testTeamBinding()
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, RunsDir: t.TempDir(), Team: team,
		CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
		ObserveWorkspace: func(ctx context.Context, dir string) (WorkspaceObservation, error) {
			view, err := ObserveLocalWorkspace(ctx, dir)
			view.Inspection.Class = repoclass.ClassGoaGoldenPath
			return view, err
		},
	}
	cp := newControlPlane(t, opts)
	user := asCaller(cp.team.Owner, CallerUser)
	guide := asCaller(cp.team.Owner, CallerGuide)
	_, target, err := cp.inspectAdoption(t.Context())
	require.NoError(t, err)
	saveDraftSourceCardFixture(t, cp, changeID, map[string]string{document: draftText})
	record := loadMetadataRecord(t, cp, changeID)
	record.baselineCommit = string(target.Commit)
	record.madeFrom.Start.ProjectCommit = record.baselineCommit
	record.systemEval = &designeval.SystemEvaluation{
		Outcome:          designeval.OutcomeSucceeded,
		ServiceContracts: []*genhighbay.StudioServiceContract{{ServiceKey: "orders"}},
		Flows:            []*genhighbay.StudioFlow{{Key: "order-recorded", Complete: true}},
	}
	legacyIssue := importguard.SourceIssue{
		Rule: importguard.RuleModulePackage, Service: "orders", File: legacyFile, Imported: legacyImport,
	}
	importCheck := saveServiceImportCheck(t, cp, target, []importguard.SourceFinding{{
		SourceIssue: legacyIssue, Message: "imports a shared module package " + legacyImport,
	}})
	reviewed, err := cp.cards.loadAdoption()
	require.NoError(t, err)
	coverage := func(contexts []string) *designeval.AuthoredArchitecture {
		return &designeval.AuthoredArchitecture{Systems: []designeval.SystemArchitectureViews{{
			SystemKey: "orders", ContextViewKeys: contexts, ServicesViewKeys: []string{"services"},
			Services: []designeval.ArchitectureService{{ServiceKey: "orders", Shown: true}},
		}}}
	}
	cp.mu.Lock()
	brief, found, err := cp.cards.loadBrief(changeID)
	if err == nil && found {
		brief.Delivery = &briefDelivery{
			briefRepositoryScope: briefRepositoryScope{
				Commit: target.Commit, Strategy: new(genhighbay.RepositoryStrategy("leave_as_is")),
			},
			DesignTarget: &target, State: "sent", ImportCheck: importCheck, KeptServiceImports: new(1),
		}
		err = cp.cards.replaceBriefManifest(brief)
	}
	cp.mu.Unlock()
	require.NoError(t, err)
	require.True(t, found)
	original := coverage(nil)
	for i := range 240 {
		original.Systems[0].MissingServiceConnections = append(original.Systems[0].MissingServiceConnections,
			designeval.ArchitectureConnection{
				From: fmt.Sprintf("orders_channel_%03d", i), To: fmt.Sprintf("payments_processor_%03d", i),
			})
	}
	record.architectureReview, err = cp.cards.saveProposalArchitecture(&preparedProposalArchitecture{
		review:     proposalArchitectureReview{Target: target, Original: original, Proposed: coverage([]string{"context"})},
		comparison: &proposalImportComparison{issues: []importguard.SourceIssue{}},
		original: &importguard.ServiceSourceLayout{EntryDir: "design", Inventory: importguard.Inventory{
			"orders": {ServiceLocation: importguard.HighbayServiceLocation("orders"), ServicePackageOwnership: importguard.ServicePackageOwnership{
				ServicePackage: "gen/orders", Generated: []string{"gen/orders"}, Clients: []string{},
			}},
		}},
	})
	require.NoError(t, err)
	revision, err := computeCanonicalRevisionWithEvidence(
		record.card, record.owner, record.designCommit, record.designDeps, record.stories, nil, nil, nil,
		record.architectureReview.revisionIdentity(record.baselineCommit), record.madeFrom,
	)
	require.NoError(t, err)
	record.card.RequestRevision = revision
	saveMetadataRecord(t, cp, record)
	read := func() *genhighbay.StudioSnapshot {
		t.Helper()
		snapshot, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
			ChangeID: new(changeID), RequestRevision: &revision,
		})
		require.NoError(t, err)
		require.NotNil(t, snapshot.ProposalArchitecture)
		return snapshot
	}
	request := &genhighbay.StartArchitectureRepairPayload{
		ChangeID: changeID, RequestRevision: revision, ExpectedCommit: target.Commit,
		RepairChangeID: "unoffered-repair",
	}
	assert.Equal(t, genhighbay.SeparateArchitectureRepairKindNeedsFinishedFlow, read().ProposalArchitecture.SeparateRepair.Kind())
	_, err = cp.StartArchitectureRepair(user, request)
	assertRefusalSays(t, err, "unprocessable", "starting design has no finished Flow")
	record.baselineEval = record.systemEval
	startingDesign["go.mod"] = moduleText
	record.baselineDesignCommit = saveDesignFixture(t, cp, startingDesign)
	saveMetadataRecord(t, cp, record)
	readOffer := func() string {
		t.Helper()
		offer, ok := read().ProposalArchitecture.SeparateRepair.AsAvailable()
		require.True(t, ok, "the proposal still offers a separate repair")
		require.NotEmpty(t, offer.RepairChangeID)
		assert.Equal(t, []string{"import_inventory"}, offer.Prerequisites)
		return offer.RepairChangeID
	}
	briefCount := func() int {
		t.Helper()
		entries, err := os.ReadDir(filepath.Join(opts.CardsDir, briefsDirectory))
		require.NoError(t, err)
		return len(entries)
	}
	readStoredBrief := func(id string) briefRecord {
		t.Helper()
		cp.mu.RLock()
		stored, found, err := cp.cards.loadBrief(id)
		cp.mu.RUnlock()
		require.NoError(t, err)
		require.True(t, found)
		return stored
	}
	request.RepairChangeID = readOffer()
	assert.Equal(t, request.RepairChangeID, readOffer())
	beforeRepair := briefCount()
	_, err = cp.StartArchitectureRepair(asCaller("other@example.com", CallerUser), request)
	assertRefusalSays(t, err, "forbidden", "only the project owner")
	wrong := *request
	wrong.RepairChangeID = "unoffered-repair"
	_, err = cp.StartArchitectureRepair(user, &wrong)
	assertRefusalSays(t, err, "conflict", "no longer offered")
	wrong = *request
	wrong.RequestRevision = strings.Repeat("0", 64)
	_, err = cp.StartArchitectureRepair(user, &wrong)
	assertRefusalSays(t, err, "conflict", "Reopen the current feature proposal")
	wrong = *request
	wrong.ExpectedCommit = genhighbay.RepositoryCommit(strings.Repeat("0", 40))
	_, err = cp.StartArchitectureRepair(user, &wrong)
	assertRefusalSays(t, err, "conflict", "starting commit changed")
	assert.Equal(t, beforeRepair, briefCount(), "refusals create no briefs")

	productionBuildGit(t, repo, "switch", "-c", "other-commit")
	productionBuildGit(t, repo, "commit", "--allow-empty", "-m", "Review another commit")
	assert.Equal(t, genhighbay.SeparateArchitectureRepairKindStartingCheckoutChanged,
		read().ProposalArchitecture.SeparateRepair.Kind(), "the original evidence remains readable")
	_, err = cp.StartArchitectureRepair(user, request)
	assertRefusalSays(t, err, "conflict", "commit shown for this step")
	assert.Equal(t, beforeRepair, briefCount(), "a moved checkout creates no repair")
	_, other, err := cp.inspectAdoption(t.Context())
	require.NoError(t, err)
	cp.mu.Lock()
	err = cp.cards.saveAdoption(savedAdoption{
		BaselineTarget: other,
		Baseline: &genhighbay.BaselineCheck{
			OpID: newOperationID(), Commit: other.Commit, ModulePath: other.Module, State: "passed",
		},
	})
	cp.mu.Unlock()
	require.NoError(t, err)
	productionBuildGit(t, repo, "switch", "main")
	assert.Equal(t, request.RepairChangeID, readOffer())
	work, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, work.Adoption)
	assert.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), work.Adoption.NextAction)
	index := slices.IndexFunc(work.Designing, func(row *genhighbay.WorkspaceChange) bool {
		return row.ChangeID == changeID
	})
	require.NotEqual(t, -1, index, "Work keeps the original proposal reachable while the baseline is due")
	require.NotNil(t, work.Designing[index].Actions)
	assert.False(t, work.Designing[index].Actions.Start, "the original request already has its Start")
	// Restore the passing check at the original Start for the rest of the journey.
	cp.mu.Lock()
	err = cp.cards.saveAdoption(reviewed)
	cp.mu.Unlock()
	require.NoError(t, err)

	// The brief can publish before the card save fails. Reopen both the
	// server and the proposal before retrying the same offer.
	blocked := filepath.Join(opts.CardsDir, stagingFile)
	require.NoError(t, os.Mkdir(blocked, 0o700))
	_, err = cp.StartArchitectureRepair(user, request)
	assertRefusalSays(t, err, "unavailable", "could not check or save")
	require.NoError(t, os.Remove(blocked))
	partial := readStoredBrief(request.RepairChangeID)
	require.Nil(t, partial.Delivery.Strategy, "the derived brief does not make an import decision")
	assert.Equal(t, beforeRepair+1, briefCount())
	assert.Equal(t, request.RepairChangeID, readOffer(), "the partial save does not hold the feature")
	savedPlan := &genhighbay.StartSavedRepositoryBriefPayload{
		ChangeID: partial.ChangeID, Progress: "plan", Commit: target.Commit,
	}
	_, err = cp.StartSavedRepositoryBrief(user, savedPlan)
	assertRefusalSays(t, err, "conflict", "original proposal")
	err = cp.SendBriefToArchitect(user, &genhighbay.SendBriefToArchitectPayload{ChangeID: partial.ChangeID})
	assertRefusalSays(t, err, "unprocessable", "drawing review is closed")
	err = cp.ContinueRepositoryDesign(user, &genhighbay.ContinueRepositoryDesignPayload{
		ChangeID: partial.ChangeID, Commit: target.Commit,
	})
	assertRefusalSays(t, err, "conflict", "sent no new message")
	savedPartial, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: partial.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, &genhighbay.BriefActions{Notice: "none"}, savedPartial.Actions)
	assert.Equal(t, partial.Delivery, readStoredBrief(partial.ChangeID).Delivery, "a partial brief cannot claim a notice")
	pending, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.False(t, slices.ContainsFunc(pending.Designing, func(row *genhighbay.WorkspaceChange) bool {
		return row.ChangeID == partial.ChangeID
	}), "the partial brief is absent from Work")
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	assert.Equal(t, request.RepairChangeID, readOffer(), "restart keeps the same pending offer")
	started, err := cp.StartArchitectureRepair(user, request)
	require.NoError(t, err)
	assert.Equal(t, request.RepairChangeID, started.ChangeID)
	assert.Equal(t, partial.SubmittedAt, readStoredBrief(started.ChangeID).SubmittedAt)
	assert.Equal(t, beforeRepair+1, briefCount(), "retry reuses the saved brief")
	replay, err := cp.StartArchitectureRepair(user, request)
	require.NoError(t, err)
	assert.Equal(t, started, replay)
	productionBuildGit(t, repo, "switch", "-c", "same-commit")
	_, err = cp.StartArchitectureRepair(user, request)
	assertRefusalSays(t, err, "conflict", "commit shown for this step")
	_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		ChangeID: started.ChangeID, Progress: "start", Commit: target.Commit,
	})
	assertRefusalSays(t, err, "conflict", "commit shown for this step")
	err = cp.ContinueRepositoryDesign(user, &genhighbay.ContinueRepositoryDesignPayload{
		ChangeID: started.ChangeID, Commit: target.Commit,
	})
	assertRefusalSays(t, err, "conflict", "commit shown for this step")
	savedRepair, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: started.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, &genhighbay.BriefActions{Notice: "none"}, savedRepair.Actions)
	productionBuildGit(t, repo, "switch", "main")
	ordinaryDraft := filepath.Join(repo, draftFolderName)
	writeWorkspaceFiles(t, ordinaryDraft, map[string]string{document: draftText})
	mcp := func() *httptest.Server {
		return httptest.NewServer(NewHTTPHandler(cp, fixtureCredentials(map[string]Principal{
			"guide":   {ID: cp.team.Owner, Kind: CallerGuide, CallerID: "architect"},
			"builder": {ID: cp.team.Owner, Kind: CallerBuilder, CallerID: "builder"},
			"skeptic": {ID: cp.team.Owner, Kind: CallerSkeptic, CallerID: "skeptic"},
			"foreign": {ID: "other@example.com", Kind: CallerGuide, CallerID: "architect"},
		})))
	}
	tool := mcp()
	t.Cleanup(tool.Close)
	listChanges := func(role string) *genhighbay.ChangeList {
		t.Helper()
		refusal, raw := mcpToolCall(t, tool.URL, role, "list_changes", "{}")
		require.Empty(t, refusal)
		result, err := genhighbay.DecodeChangeList(raw)
		require.NoError(t, err)
		return result
	}
	refreshFromList := func(
		list *genhighbay.ChangeList, change string,
	) *genhighbay.PendingDrawingRefresh {
		t.Helper()
		for _, item := range list.Changes {
			if item.ChangeID == change {
				return item.DrawingRefresh
			}
		}
		t.Fatalf("%s is missing from the saved Change Cards", change)
		return nil
	}
	readRepairBrief := func() *genhighbay.RepairDrawingEvidence {
		t.Helper()
		refusal, raw := mcpToolCall(t, tool.URL, "guide", "get_brief", fmt.Sprintf(`{"change_id":%q}`, started.ChangeID))
		require.Empty(t, refusal)
		result, err := genhighbay.DecodeArchitectBrief(raw)
		require.NoError(t, err)
		require.NotNil(t, result.RepairDrawings)
		assert.NotContains(t, string(raw), brief.Brief, "the repair does not reproduce the feature's words")
		assert.Nil(t, result.RepositoryDocuments)
		evidence, err := genhighbay.EncodeRepairDrawingEvidence(result.RepairDrawings)
		require.NoError(t, err)
		assert.Less(t, len(evidence), briefDocumentPathBytes+briefDocumentFolderBytes)
		return result.RepairDrawings
	}
	drawings := readRepairBrief()
	require.NotNil(t, drawings.DraftFolder)
	readText := func(folder, path string) string {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(folder, path))
		require.NoError(t, err)
		return string(body)
	}
	assert.Equal(t, baselineText, readText(*drawings.DraftFolder, document))
	assert.Equal(t, moduleText, readText(*drawings.DraftFolder, "go.mod"))
	require.NotEqual(t, ordinaryDraft, *drawings.DraftFolder)
	writeWorkspaceFiles(t, *drawings.DraftFolder, map[string]string{
		document: baselineText + "\nReview edits.\n", model: editedModel, added: "# Reviewed drawings\n",
	})
	require.NoError(t, os.Remove(filepath.Join(*drawings.DraftFolder, removed)))
	assert.Equal(t, draftText, readText(ordinaryDraft, document))
	briefArgs := fmt.Sprintf(`{"change_id":%q}`, started.ChangeID)
	refused, skepticBrief := mcpToolCall(t, tool.URL, "skeptic", "get_brief", briefArgs)
	require.Empty(t, refused)
	skepticResult, err := genhighbay.DecodeArchitectBrief(skepticBrief)
	require.NoError(t, err)
	require.NotNil(t, skepticResult.RepairDrawings)
	assert.Nil(t, skepticResult.RepairDrawings.DraftFolder)
	for _, token := range []string{"skeptic", "builder", "foreign"} {
		refused, result := mcpToolCall(t, tool.URL, token, "refresh_drawing_review", briefArgs)
		assert.NotEmpty(t, refused)
		assert.Empty(t, result)
	}
	wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
	ordinaryKey := storyRefreshKey{owner: cp.team.Owner, workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}
	repairKey := ordinaryKey
	repairKey.source = drawingReviewRefreshTarget(started.ChangeID)
	capture, source, err := cp.readAssignedStorySnapshot(t.Context(), repairKey)
	require.NoError(t, err)
	identity, statErr := source.Stat(".")
	require.NoError(t, source.Close())
	require.NoError(t, statErr)
	assert.Equal(t, string(target.Commit), capture.saved.Start.ProjectCommit)
	assert.Equal(t, designFileVersion(map[string]string{document: baselineText}, document), capture.saved.Start.FolderVersions[document])
	assert.Equal(t, baselineText+"\nReview edits.\n", capture.files[document])
	cp.workspaceMu.RLock()
	cp.mu.RLock()
	order, err := cp.assignedStoryOrder(t.Context(), repairKey, identity)
	cp.mu.RUnlock()
	cp.workspaceMu.RUnlock()
	require.NoError(t, err)
	assert.Empty(t, order, "the feature is still awaiting Agreement")
	ordinaryBefore := madeFromRecord{
		Write: 1, Start: madeFromStart{Write: 1, ProjectCommit: string(target.Commit)},
		Entries: map[string][]madeFromVersion{},
	}
	savedBuildSource := capture.saved.snapshot()
	buildSource := &savedBuildSource
	cp.draftMu.Lock()
	cp.mu.Lock()
	_, err = cp.enterDraftVersion(&ordinaryBefore, document, map[string]string{document: draftText})
	if err == nil {
		err = cp.cards.saveMadeFrom(ordinaryBefore)
	}
	if err == nil {
		err = cp.recordIsolatedDesignSnapshot(t.Context(), record.baselineDesignCommit, refreshedSnapshot{
			madeFrom: buildSource, files: capture.files, entryDir: capture.entryDir,
		})
	}
	cp.mu.Unlock()
	cp.draftMu.Unlock()
	require.NoError(t, err)
	require.NoError(t, checkDesignBase(t.Context(), repo, string(target.Commit), buildSource))
	require.Len(t, buildSource.Entries[added], 2)
	require.Len(t, buildSource.Entries[removed], 2)
	assert.Equal(t, absentDesignVersion, buildSource.Entries[added][0].Version)
	assert.Equal(t, absentDesignVersion, buildSource.Entries[removed][1].Version)
	ordinaryAfter, _, err := cp.cards.loadMadeFrom()
	require.NoError(t, err)
	assert.Greater(t, ordinaryAfter.Write, ordinaryBefore.Write)
	ordinaryAfter.Write = ordinaryBefore.Write
	assert.Equal(t, ordinaryBefore, ordinaryAfter)
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes = map[storyRefreshKey]*storyRefreshOp{
		ordinaryKey: {state: storyRefreshStateFailed},
		repairKey:   {state: storyRefreshStateRunning},
	}
	cp.storyRefreshMu.Unlock()
	withRepair := []storedChangeCard{
		loadMetadataRecord(t, cp, changeID),
		{owner: cp.team.Owner, draftSeq: 100, card: &genhighbay.ChangeCard{
			ChangeID: started.ChangeID, Status: StatusNeedsConfirmation,
		}},
	}
	ordinaryState, _ := cp.proposalOpState(withRepair, cp.team.Owner, changeID, wsDir, wsDev, wsIno)
	drawingState, _ := cp.proposalOpState(withRepair, cp.team.Owner, started.ChangeID, wsDir, wsDev, wsIno)
	assert.Equal(t, storyRefreshStateFailed, ordinaryState)
	assert.Equal(t, storyRefreshStateRunning, drawingState)
	beforeRefreshResult, err := cp.ListChanges(user)
	require.NoError(t, err)
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes[repairKey].state = storyRefreshStateFailed
	cp.storyRefreshMu.Unlock()
	afterRefreshResult, err := cp.ListChanges(user)
	require.NoError(t, err)
	assert.NotEqual(t, beforeRefreshResult.Version, afterRefreshResult.Version,
		"the owner's page sees a drawing refresh finish even before it changes a proposal")
	cp.storyRefreshMu.Lock()
	delete(cp.storyRefreshes, ordinaryKey)
	delete(cp.storyRefreshes, repairKey)
	cp.storyRefreshMu.Unlock()
	assert.Equal(t, &genhighbay.StudioSourceRevision{ChangeID: changeID, RequestRevision: revision}, drawings.Proposal)
	require.NotEmpty(t, drawings.Gaps.Items)
	require.NotNil(t, drawings.Gaps.NextCursor)
	assert.Equal(t, "System context view missing", derefStr(drawings.Gaps.Items[0].Label))
	assert.Equal(t, drawings, readRepairBrief(), "reading again gives the same page and cursor")
	query := func(selection genhighbay.DesignEvidenceSelection) string {
		t.Helper()
		raw, err := genhighbay.EncodeDesignEvidenceQuery(&genhighbay.DesignEvidenceQuery{
			Target: genhighbay.NewStudioSourceTargetRevision(drawings.Proposal), Selection: selection,
		})
		require.NoError(t, err)
		return string(raw)
	}
	pageQuery := func(cursor *string) string {
		return query(genhighbay.NewDesignEvidenceSelectionCatalog(&genhighbay.DesignEvidenceCatalog{
			Kind: architectureRepairEvidenceKind, Cursor: cursor,
		}))
	}
	firstContinuation := pageQuery(drawings.Gaps.NextCursor)
	for _, token := range []string{"builder", "foreign"} {
		refusal, raw := mcpToolCall(t, tool.URL, token, "read_design_detail", firstContinuation)
		assert.NotEmpty(t, refusal)
		assert.Empty(t, raw)
	}
	page, total := drawings.Gaps, len(drawings.Gaps.Items)
	for page.NextCursor != nil {
		carry := page.NextCursor
		refusal, raw := mcpToolCall(t, tool.URL, "guide", "read_design_detail", pageQuery(carry))
		require.Empty(t, refusal)
		result, err := genhighbay.DecodeDesignEvidenceResult(raw)
		require.NoError(t, err)
		var ok bool
		page, ok = result.Detail.AsCatalog()
		require.True(t, ok)
		require.NotEmpty(t, page.Items)
		require.NotEqual(t, carry, page.NextCursor)
		total += len(page.Items)
		require.LessOrEqual(t, total, 241)
	}
	assert.Equal(t, 241, total, "the catalog reaches the final connection")
	last := page.Items[len(page.Items)-1]
	refusal, raw := mcpToolCall(t, tool.URL, "guide", "read_design_detail", query(
		genhighbay.NewDesignEvidenceSelectionItem(&genhighbay.DesignEvidenceItem{
			Kind: architectureRepairEvidenceKind, Reference: last.Reference,
		}),
	))
	require.Empty(t, refusal)
	detail, err := genhighbay.DecodeDesignEvidenceResult(raw)
	require.NoError(t, err)
	item, ok := detail.Detail.AsItem()
	require.True(t, ok)
	assert.Contains(t, item.Text, "orders_channel_239")
	assert.Contains(t, item.Text, "payments_processor_239")
	ref := &genhighbay.ArchitectureRepairReference{
		ChangeID: changeID, RequestRevision: revision, RepairChangeID: started.ChangeID,
	}
	assertWaiting := func() {
		t.Helper()
		snapshot := read()
		waiting, ok := snapshot.ProposalArchitecture.SeparateRepair.AsWaiting()
		require.True(t, ok)
		assert.Equal(t, started.ChangeID, waiting.ChangeID)
		require.NotEmpty(t, snapshot.Agreement.Blockers)
		assert.Equal(t, "architecture_repair", snapshot.Agreement.Blockers[0].Kind)
		assert.Equal(t, heldAgreement, snapshot.Agreement.Blockers[0].Message)
		workspace, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		assert.Empty(t, workspace.ReadyProposals)
		assertWorkspaceDrawingReview(t, workspace, changeID, revision, snapshot.ProposalArchitecture.SeparateRepair)
		saved, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: changeID})
		require.NoError(t, err)
		assert.Equal(t, brief.Brief, saved.Brief)
		assert.Equal(t, &genhighbay.BriefActions{Notice: "none"}, saved.Actions)
	}
	assertWaiting()
	_, err = cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: changeID, RequestRevision: revision, Answers: map[string]string{}, Examples: record.card.Examples,
		KeepArchitecture: &genhighbay.KeepProposalArchitecture{},
	})
	assertRefusalSays(t, err, "unprocessable", heldAgreement)
	_, err = cp.ReviseChange(guide, revisionPayload(changeID, revision, "Add an order report", "Keep refunds bounded"))
	assertRefusalSays(t, err, "conflict", "Wait for the owner to continue")
	err = cp.ContinueAfterArchitectureRepair(user, &genhighbay.ContinueAfterArchitectureRepairPayload{
		ChangeID: changeID, RequestRevision: revision, RepairChangeID: started.ChangeID,
		Branch: "main", Commit: target.Commit, ContinuationVersion: "unoffered",
	})
	assertRefusalSays(t, err, "conflict", "drawing review action or checkout changed")
	require.NoError(t, cp.Close())
	tool.Close()
	cp = newControlPlane(t, opts)
	tool = mcp()
	t.Cleanup(tool.Close)
	assertWaiting()
	assert.Equal(t, drawings, readRepairBrief(), "the exact page survives a restart")
	assert.Equal(t, baselineText+"\nReview edits.\n", readText(*drawings.DraftFolder, document))
	productionBuildGit(t, repo, "switch", "-c", "new-work")
	writeWorkspaceFiles(t, repo, map[string]string{model: "package model\n\nconst View = \"outside\"\n"})
	productionBuildGit(t, repo, "add", "--", model)
	productionBuildGit(t, repo, "commit", "-m", "Add unrelated work")
	outside := productionBuildGit(t, repo, "rev-parse", "HEAD")
	err = checkDesignBase(t.Context(), repo, outside, buildSource)
	assertRefusalSays(t, err, "design_changed_outside", model)
	for _, text := range []string{editedModel, startingModel} {
		writeWorkspaceFiles(t, repo, map[string]string{model: text})
		productionBuildGit(t, repo, "add", "--", model)
		productionBuildGit(t, repo, "commit", "-m", "Change the tracked model")
		head := productionBuildGit(t, repo, "rev-parse", "HEAD")
		err = checkDesignBase(t.Context(), repo, head, buildSource)
		if text == editedModel {
			require.NoError(t, err)
		} else {
			assertRefusalSays(t, err, "design_changed_outside", model)
		}
	}
	moved, ok := read().ProposalArchitecture.SeparateRepair.AsCheckoutChanged()
	require.True(t, ok)
	assert.Equal(t, "main", moved.Branch)
	assert.Equal(t, target.Commit, moved.Commit)
	assert.False(t, moved.InOpenBuild)
	require.NoError(t, cp.AbandonArchitectureRepair(user, ref))
	require.NoError(t, cp.AbandonArchitectureRepair(user, ref))
	assert.Equal(t, genhighbay.SeparateArchitectureRepairKindStartingCheckoutChanged,
		read().ProposalArchitecture.SeparateRepair.Kind(), "the moved first-use checkout still requires its own Start")
	assert.Equal(t, baselineText+"\nReview edits.\n", readText(*drawings.DraftFolder, document))
	assert.Equal(t, draftText, readText(ordinaryDraft, document))
	assert.Equal(t, "new-work", productionBuildGit(t, repo, "branch", "--show-current"))
	_, err = cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: changeID, RequestRevision: revision, Answers: map[string]string{}, Examples: record.card.Examples,
		KeepArchitecture: &genhighbay.KeepProposalArchitecture{},
	})
	assertRefusalSays(t, err, "unprocessable", "checkout changed after this proposal")
	productionBuildGit(t, repo, "switch", "main")
	nextOffer := readOffer()
	assert.NotEqual(t, started.ChangeID, nextOffer)
	_, err = cp.StartArchitectureRepair(user, request)
	assertRefusalSays(t, err, "conflict", "drawing review is closed")
	_, err = cp.StartSavedRepositoryBrief(user, savedPlan)
	assertRefusalSays(t, err, "conflict", "original proposal")
	assert.Equal(t, nextOffer, readOffer(), "replaying a closed choice leaves the next offer available")
	assert.Equal(t, beforeRepair+1, briefCount(), "replaying a closed choice writes no brief")
	_, err = cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: started.ChangeID})
	assertRefusalSays(t, err, "unprocessable", "drawing review is closed")
	refusal, raw = mcpToolCall(t, tool.URL, "guide", "read_design_detail", firstContinuation)
	assert.Contains(t, refusal, "no longer has the active drawing review")
	assert.Empty(t, raw)

	// Use the same saved request with a fresh choice. The drawing commit
	// alone cannot prove the current checkout took the verified review.
	request.RepairChangeID = nextOffer
	second, err := cp.StartArchitectureRepair(user, request)
	require.NoError(t, err)
	assert.Equal(t, nextOffer, second.ChangeID)
	refusal, raw = mcpToolCall(t, tool.URL, "guide", "read_design_detail", firstContinuation)
	assert.NotEmpty(t, refusal, "a new repair cannot reuse the abandoned repair's cursor")
	assert.Empty(t, raw)
	productionBuildGit(t, repo, "switch", "-c", "drawing-candidate")
	writeWorkspaceFiles(t, repo, map[string]string{"diagram/design.json": "{}\n"})
	productionBuildGit(t, repo, "add", "--", "diagram/design.json")
	productionBuildGit(t, repo, "commit", "-m", "Save the checked drawings")
	candidate := productionBuildGit(t, repo, "rev-parse", "HEAD")
	productionBuildGit(t, repo, "switch", "-c", "drawing-tests", string(target.Commit))
	writeWorkspaceFiles(t, repo, map[string]string{"eval/review_test.go": "package eval\n"})
	productionBuildGit(t, repo, "add", "--", "eval/review_test.go")
	productionBuildGit(t, repo, "commit", "-m", "Save the checked tests")
	suite := productionBuildGit(t, repo, "rev-parse", "HEAD")
	productionBuildGit(t, repo, "switch", "main")
	productionBuildGit(t, repo, "merge", "--no-ff", "-m", "Merge the drawings alone", "drawing-candidate")
	partialHead := genhighbay.RepositoryCommit(productionBuildGit(t, repo, "rev-parse", "HEAD"))
	continueRequest := &genhighbay.ContinueAfterArchitectureRepairPayload{
		ChangeID: changeID, RequestRevision: revision, RepairChangeID: second.ChangeID,
		Branch: "main", Commit: partialHead, ContinuationVersion: "unoffered",
	}
	// The checkout moved before Highbay recorded a matching finished Build.
	unrecorded := read().ProposalArchitecture.SeparateRepair
	checkout, ok := unrecorded.AsCheckoutChanged()
	require.True(t, ok)
	assert.Equal(t, target.Commit, checkout.Commit)
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, workspace.ReadyProposals)
	assertWorkspaceDrawingReview(t, workspace, changeID, revision, unrecorded)
	err = cp.ContinueAfterArchitectureRepair(user, continueRequest)
	assertRefusalSays(t, err, "conflict", "drawing review action or checkout changed")

	finishedTarget := buildTarget{
		ID: newOperationID(), Cause: buildTargetAgreement,
		Agreements:   []buildAgreement{{ChangeID: second.ChangeID, RequestRevision: strings.Repeat("a", 64)}},
		DesignCommit: record.designCommit, ProjectCommit: string(target.Commit), ProjectBranch: "main",
	}
	cp.mu.RLock()
	err = cp.cards.checkArchitectureRepairMerge(finishedTarget, "main", string(partialHead))
	cp.mu.RUnlock()
	assertRefusalSays(t, err, "unprocessable",
		"Highbay can merge this drawing review only from its starting branch and commit. "+
			"If you merge outside Highbay, include both the checked drawings and tests. "+
			"To abandon the review, use Set aside in Build, then Abandon drawing review on the original proposal.",
	)
	runID := verifyrun.NewRunID()
	finished := finishedBuild{
		Number: 1, ChangeID: second.ChangeID, StartedAt: time.Now().UTC(), ChecksOnly: true,
		Targets: []buildTarget{finishedTarget},
		Merge:   &buildMerge{TargetID: finishedTarget.ID, RunID: runID, ChecksOnly: new(true)},
	}
	saveProjectTargetFixture(t, cp, projectBuilds{Finished: []finishedBuild{finished}})
	assert.Equal(t, genhighbay.SeparateArchitectureRepairKindLandingUnavailable,
		read().ProposalArchitecture.SeparateRepair.Kind(), "without the run the server cannot establish what Git took")
	saveDrawingReviewRun(t, cp, finished, candidate, suite)
	onNewCheckout, ok := read().ProposalArchitecture.SeparateRepair.AsNewCheckout()
	require.True(t, ok, "the drawings alone do not prove the verified review landed")
	assert.Equal(t, partialHead, onNewCheckout.Commit)
	assert.Equal(t, "main", onNewCheckout.Branch)
	continueRequest.ContinuationVersion = onNewCheckout.ContinuationVersion

	productionBuildGit(t, repo, "merge", "--no-ff", "-m", "Merge the checked tests", "drawing-tests")
	landed := genhighbay.RepositoryCommit(productionBuildGit(t, repo, "rev-parse", "HEAD"))
	outsideMerge, ok := read().ProposalArchitecture.SeparateRepair.AsExternalMerge()
	require.True(t, ok, "the named checkout contains both verified commits")
	assert.Equal(t, landed, outsideMerge.Commit)
	assert.Equal(t, "main", outsideMerge.Branch)
	err = cp.ContinueAfterArchitectureRepair(user, continueRequest)
	assertRefusalSays(t, err, "conflict", "drawing review action or checkout changed")

	// A Highbay-reviewed merge instead uses the saved landing after the run is gone.
	finished.Merge = &buildMerge{
		TargetID: finishedTarget.ID, RunID: verifyrun.NewRunID(), ReviewID: genhighbay.MergeReviewID(strings.Repeat("a", 64)),
		Landing: &genhighbay.BranchCommit{Branch: "main", HeadCommit: string(landed)}, ChecksOnly: new(true),
	}
	saveProjectTargetFixture(t, cp, projectBuilds{Finished: []finishedBuild{finished}})
	ready, ok := read().ProposalArchitecture.SeparateRepair.AsReadyToContinue()
	require.True(t, ok)
	assert.Equal(t, landed, ready.LandedCommit)
	continueRequest.Commit, continueRequest.ContinuationVersion = landed, ready.ContinuationVersion
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, workspace.ReadyProposals, "the original Agreement still waits for a refreshed proposal")
	assertWorkspaceDrawingReview(t, workspace, changeID, revision, read().ProposalArchitecture.SeparateRepair)
	needsContinue := func(attention *genhighbay.WorkspaceAttention) bool {
		proposal, ok := attention.Request.AsProposal()
		return ok && proposal.ChangeID == changeID && proposal.RequestRevision == revision
	}
	assert.True(t, slices.ContainsFunc(workspace.Waiting, needsContinue), "the owner can find Continue in Needs you")
	approved, err := cp.approvedServiceImports(user, repo, "", string(landed))
	require.NoError(t, err)
	require.Equal(t, []importguard.SourceIssue{legacyIssue}, approved)
	require.NoError(t, cp.ContinueAfterArchitectureRepair(user, continueRequest))
	require.NoError(t, cp.ContinueAfterArchitectureRepair(user, continueRequest))
	cp.work.wait(checkWork)
	require.NoError(t, cp.Close())
	tool.Close()
	cp = newControlPlane(t, opts)
	tool = mcp()
	t.Cleanup(tool.Close)
	_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		ChangeID: changeID, Progress: "start", Commit: landed,
	})
	assertRefusalSays(t, err, "conflict", "refreshing this feature")
	revising, ok := read().ProposalArchitecture.SeparateRepair.AsRevisingFeature()
	require.True(t, ok)
	assert.Equal(t, landed, revising.Commit)
	assert.Equal(t, continueRequest.ContinuationVersion, revising.ContinuationVersion)
	require.Equal(t, genhighbay.BriefNoticeAction("none"), revising.Notice)
	teamState := team.Service.(*teamServiceFixture)
	observeArchitect := func(availability genhighbay.RoleAvailability, state string) {
		teamState.mu.Lock()
		attention := "none"
		if state == "needs_you" {
			attention = "unknown"
		}
		teamState.snapshot.Roles = []*genhighbay.TeamRoleState{{
			Role: "guide", Handle: "architect", Availability: availability, State: state,
			Attention: attention, Assignment: "nothing_owed", HasTerminal: availability == "running",
		}}
		teamState.mu.Unlock()
	}
	countProposalActions := func() int {
		t.Helper()
		view, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		assertWorkspaceDrawingReview(t, view, changeID, revision, read().ProposalArchitecture.SeparateRepair)
		var count int
		for _, action := range view.Waiting {
			if needsContinue(action) {
				count++
			}
		}
		return count
	}
	observeArchitect("running", "working")
	assert.Zero(t, countProposalActions(), "the owner has nothing to do while the Architect works")
	observeArchitect("stopped", "not_started")
	assert.Equal(t, 1, countProposalActions(), "the owner needs to start the Architect")
	observeArchitect("stopped", "error")
	assert.Zero(t, countProposalActions(), "a failed Architect uses the terminal recovery row")
	terminalRecovery := func() bool {
		t.Helper()
		view, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		return slices.ContainsFunc(view.Waiting, func(attention *genhighbay.WorkspaceAttention) bool {
			role, ok := attention.Request.AsAgent()
			return ok && role.Role == "guide" && role.Kind == "error"
		})
	}
	assert.True(t, terminalRecovery())
	settledBrief := readStoredBrief(changeID)
	noticeOwed := settledBrief
	delivery := *settledBrief.Delivery
	delivery.Resume = "owed"
	noticeOwed.Delivery = &delivery
	cp.mu.Lock()
	err = cp.cards.replaceBriefManifest(noticeOwed)
	cp.mu.Unlock()
	require.NoError(t, err)
	pendingNotice, ok := read().ProposalArchitecture.SeparateRepair.AsRevisingFeature()
	require.True(t, ok)
	assert.Equal(t, genhighbay.BriefNoticeAction("continue"), pendingNotice.Notice)
	assert.Equal(t, 1, countProposalActions(), "only the owed notice asks for action")
	assert.False(t, terminalRecovery(), "the owed notice takes precedence over refresh recovery")
	cp.mu.Lock()
	err = cp.cards.replaceBriefManifest(settledBrief)
	cp.mu.Unlock()
	require.NoError(t, err)
	require.NoError(t, cp.DeferProposal(user, &genhighbay.ChangeRevision{ChangeID: changeID, RequestRevision: revision}))
	assert.Zero(t, countProposalActions(), "a deferred proposal's action stays in Work")

	continued, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: changeID})
	require.NoError(t, err)
	assert.Equal(t, landed, continued.Delivery.Commit)
	const newFile = "services/orders/design/copy.go"
	locations := map[string]importguard.ServiceLocation{"orders": importguard.HighbayServiceLocation("orders")}
	imports, err := cp.checkStoryDesignImports(user, repo, "", string(landed), "design",
		map[string]string{legacyFile: legacySource, newFile: legacySource}, moduleText, locations, nil)
	require.NoError(t, err)
	assert.NotContains(t, imports.diagnostic, legacyFile, "the refreshed proposal can use the reviewed occurrence")
	assert.Contains(t, imports.diagnostic, newFile, "a new occurrence requires its own correction")
	assert.Equal(t, new(1), continued.Delivery.KeptServiceImports, "the count describes the original review")
	assert.Equal(t, importCheck, readStoredBrief(changeID).Delivery.ImportCheck)
	task, err := cp.NextArchitectTask(t.Context())
	require.NoError(t, err)
	assert.Equal(t, ArchitectTask{Kind: ArchitectDrawingRefresh, ChangeID: changeID, StartingCommit: landed}, task)
	refusal, raw = mcpToolCall(t, tool.URL, "guide", "get_brief", fmt.Sprintf(`{"change_id":%q}`, changeID))
	require.Empty(t, refusal)
	guideBrief, err := genhighbay.DecodeArchitectBrief(raw)
	require.NoError(t, err)
	require.NotNil(t, guideBrief.RepositoryScope)
	assert.Equal(t, landed, guideBrief.RepositoryScope.Commit)
	require.NotNil(t, guideBrief.NextAction)
	assert.Equal(t, "architect", guideBrief.NextAction.Actor)
	action, ok := guideBrief.NextAction.Action.AsContinueDesign()
	require.True(t, ok)
	assert.Equal(t, landed, action.Commit)
	require.NotNil(t, readStoredBrief(changeID).ArchitectReadAt)
	list := listChanges("guide")
	assert.Equal(t, &genhighbay.PendingDrawingRefresh{Commit: landed}, refreshFromList(list, changeID))
	assert.Nil(t, refreshFromList(listChanges("builder"), changeID))
	observeArchitect("stopped", "not_started")
	reopened, err := cp.NextArchitectTask(t.Context())
	require.NoError(t, err)
	assert.Equal(t, task, reopened, "a replacement receives the refresh after the first Architect opened it")
	for _, tc := range []struct {
		state string
		text  string
	}{
		{state: "error", text: "Agent session failed"},
		{state: "needs_you", text: "Waiting for input in terminal"},
	} {
		observeArchitect("running", tc.state)
		view, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		assert.True(t, slices.ContainsFunc(view.Waiting, func(attention *genhighbay.WorkspaceAttention) bool {
			role, ok := attention.Request.AsAgent()
			return ok && role.Role == "guide" && role.Summary == tc.text
		}), "the terminal still owes the refresh")
	}
	observeArchitect("running", "working")
	require.NoError(t, cp.ContinueAfterArchitectureRepair(user, continueRequest))
	teamState.mu.Lock()
	wakes := slices.Clone(teamState.calls)
	teamState.mu.Unlock()
	assert.Equal(t, 1, len(slices.DeleteFunc(wakes, func(call string) bool {
		return call != "wake-drawing-refresh:"+changeID
	})), "opening, polling and replaying Continue do not deliver a second refresh notice")
	assert.Equal(t, string(landed), productionBuildGit(t, repo, "rev-parse", "HEAD"))
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assertWorkspaceDrawingReview(t, workspace, changeID, revision, read().ProposalArchitecture.SeparateRepair)
	replay, err = cp.StartArchitectureRepair(user, request)
	require.NoError(t, err)
	assert.Equal(t, second, replay, "the same proposal still holds the continued repair")
	assert.Equal(t, beforeRepair+2, briefCount())
	_, err = cp.ReviseChange(guide, revisionPayload(changeID, revision, "Add an order report", "Keep refunds bounded"))
	assertRefusalSays(t, err, "conflict", "Refresh the feature's design on the authorized commit")

	// Save only the card half of a second Continue, as if the server stopped
	// before replacing the brief. Returning to the first checkout must still
	// require a new authorization, even though the old brief names that commit.
	productionBuildGit(t, repo, "switch", "-c", "advanced-feature")
	writeWorkspaceFiles(t, repo, map[string]string{"notes.md": "Later work.\n"})
	productionBuildGit(t, repo, "add", "--", "notes.md")
	productionBuildGit(t, repo, "commit", "-m", "Save later work")
	assert.Nil(t, refreshFromList(listChanges("guide"), changeID))
	assert.NotEqual(t, list.Version, listChanges("guide").Version, "a moved checkout changes the offered work")
	advanced, ok := read().ProposalArchitecture.SeparateRepair.AsReadyToContinue()
	require.True(t, ok)
	assert.Equal(t, "advanced-feature", advanced.Branch)
	assert.Equal(t, landed, advanced.LandedCommit)
	assert.NotEqual(t, landed, advanced.Commit)
	oldScope := readStoredBrief(changeID).ScopeRevision
	updated := loadMetadataRecord(t, cp, changeID)
	updated.architectureRepair(second.ChangeID).Refresh = &drawingReviewFeatureScope{
		Branch: advanced.Branch, Commit: advanced.Commit, Version: advanced.ContinuationVersion, BriefScopeRevision: oldScope + 1,
	}
	saveMetadataRecord(t, cp, updated)
	productionBuildGit(t, repo, "switch", "main")
	require.NoError(t, cp.Close())
	tool.Close()
	cp = newControlPlane(t, opts)
	tool = mcp()
	t.Cleanup(tool.Close)
	task, err = cp.NextArchitectTask(t.Context())
	require.NoError(t, err)
	assert.Empty(t, task.Kind)
	_, err = cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: changeID})
	assertRefusalSays(t, err, "conflict", "resumed scope was not saved")
	err = cp.ContinueAfterArchitectureRepair(user, continueRequest)
	assertRefusalSays(t, err, "conflict", "drawing review action or checkout changed")
	back, ok := read().ProposalArchitecture.SeparateRepair.AsReadyToContinue()
	require.True(t, ok)
	assert.Equal(t, "main", back.Branch)
	assert.Equal(t, landed, back.Commit)
	assert.NotEqual(t, continueRequest.ContinuationVersion, back.ContinuationVersion)
	recovered := *continueRequest
	recovered.ContinuationVersion = back.ContinuationVersion
	require.NoError(t, cp.ContinueAfterArchitectureRepair(user, &recovered))
	revising, ok = read().ProposalArchitecture.SeparateRepair.AsRevisingFeature()
	require.True(t, ok)
	assert.Equal(t, back.ContinuationVersion, revising.ContinuationVersion)
	assert.Equal(t, string(landed), productionBuildGit(t, repo, "rev-parse", "refs/heads/main"))
	assert.Equal(t, string(advanced.Commit), productionBuildGit(t, repo, "rev-parse", "refs/heads/advanced-feature"))
	productionBuildGit(t, repo, "switch", "-c", "another-module")
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": "module example.com/other\n\ngo 1.27\n"})
	productionBuildGit(t, repo, "add", "--", "go.mod")
	productionBuildGit(t, repo, "commit", "-m", "Use a different module")
	assert.Equal(t, genhighbay.SeparateArchitectureRepairKindCheckoutRequired,
		read().ProposalArchitecture.SeparateRepair.Kind(), "a different module cannot refresh this saved feature")
	assert.Nil(t, refreshFromList(listChanges("guide"), changeID))
	productionBuildGit(t, repo, "switch", "main")

	// Two outstanding refreshes share the current checkout. The attached
	// Architect can see both, and managed startup gives it the oldest first.
	const laterChange = "later-feature"
	saveDraftSourceCardFixture(t, cp, laterChange, map[string]string{document: draftText})
	later := loadMetadataRecord(t, cp, laterChange)
	resumed := loadMetadataRecord(t, cp, changeID)
	laterRepair := *resumed.architectureRepair(second.ChangeID)
	laterRepair.ChangeID, laterRepair.ProposalRevision = "later-drawing-review", later.card.RequestRevision
	laterRepair.AcceptedAt = laterRepair.AcceptedAt.Add(time.Second)
	later.architectureRepairs = []savedArchitectureRepair{laterRepair}
	saveMetadataRecord(t, cp, later)
	laterBrief := readStoredBrief(laterChange)
	continuedBrief := readStoredBrief(changeID)
	laterBrief.Delivery, laterBrief.ScopeRevision = continuedBrief.Delivery, continuedBrief.ScopeRevision
	cp.mu.Lock()
	err = cp.cards.replaceBriefManifest(laterBrief)
	cp.mu.Unlock()
	require.NoError(t, err)
	both := listChanges("guide")
	assert.Equal(t, &genhighbay.PendingDrawingRefresh{Commit: landed}, refreshFromList(both, changeID))
	assert.Equal(t, &genhighbay.PendingDrawingRefresh{Commit: landed}, refreshFromList(both, laterChange))
	task, err = cp.NextArchitectTask(t.Context())
	require.NoError(t, err)
	assert.Equal(t, changeID, task.ChangeID)

	// The card saved by a successful revision supplies a new proposal ID.
	// The old authorization remains recorded but no longer owns a task.
	resumed.card.Summary = "Report orders using the reviewed drawings"
	resumed.card.RequestRevision, err = computeCanonicalRevisionWithEvidence(
		resumed.card, resumed.owner, resumed.designCommit, resumed.designDeps, resumed.stories, nil, nil, nil,
		resumed.architectureReview.revisionIdentity(resumed.baselineCommit), resumed.madeFrom,
	)
	require.NoError(t, err)
	require.NotEqual(t, revision, resumed.card.RequestRevision)
	saveMetadataRecord(t, cp, resumed)
	one := listChanges("guide")
	assert.Nil(t, refreshFromList(one, changeID))
	assert.Equal(t, &genhighbay.PendingDrawingRefresh{Commit: landed}, refreshFromList(one, laterChange))
	assert.NotEqual(t, both.Version, one.Version)
	task, err = cp.NextArchitectTask(t.Context())
	require.NoError(t, err)
	assert.Equal(t, ArchitectTask{Kind: ArchitectDrawingRefresh, ChangeID: laterChange, StartingCommit: landed}, task)
}

// saveDrawingReviewRun records a passing run for the candidate and suite the
// fixture can merge independently. The drawing review reads it via verifyrun.
func saveDrawingReviewRun(t *testing.T, cp *ControlPlane, finished finishedBuild, candidate, suite string) {
	t.Helper()
	const suiteID = "orders"
	const scenarioID = "start-orders"
	const environment = "test"
	const digest = "0d3a0d3a"
	agreement := finished.Targets[0].Agreements[0]
	binding := verify.Binding{
		CandidateCommit: candidate, RequestRevision: agreement.RequestRevision, SuiteCommit: suite,
		SuiteID: suiteID, Environment: environment, Artifacts: map[string]string{"orders": digest},
	}
	scenarios := verify.Suite{
		ID: suiteID, Environment: environment, Scenarios: []verify.Scenario{{ID: scenarioID}},
	}
	evidence := eval.Report{SuiteID: suiteID, Passed: true, Scenarios: []eval.ScenarioReport{{
		ID: scenarioID, StartedAt: finished.StartedAt, Passed: true,
		Result: &eval.Result{Artifacts: []eval.Artifact{{Name: "candidate:orders", URI: "sha256:" + digest}}},
	}}}
	report, err := verify.Assemble(binding, scenarios, evidence, 0)
	require.NoError(t, err)
	require.True(t, report.Passed)
	reportDir := t.TempDir()
	writeStudioRunOnDisk(t, cp.runsDir, reportDir, verifyrun.Run{
		Request: verifyrun.Request{
			RunID: finished.Merge.RunID, Owner: cp.team.Owner, ChangeID: agreement.ChangeID, AcceptedAt: finished.StartedAt,
			Plan: verify.Plan{
				CandidateCommit: candidate, SuiteCommit: suite, RequestRevision: agreement.RequestRevision,
				Tests: verify.TestsWritten, ReportDir: reportDir,
			},
			StoryContext: verifyrun.StoryContext{State: verifyrun.StoryRecorded, TargetID: finished.Merge.TargetID},
		},
		State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: report},
	})
}

// TestCheckArchitectureRepairDesignAcrossModelVersions confirms the forwarding
// repair guard admits a drawing-only repair when a newer supported Model adds
// derived impliedBy provenance and refuses an authored property change.
func TestCheckArchitectureRepairDesignAcrossModelVersions(t *testing.T) {
	t.Parallel()
	const template = `{"model":{"people":[{"id":"operator","relationships":[%s]}],"softwareSystems":[
		{"id":"dispatch","containers":[{"id":"intake","serviceName":"intake","technology":"Go"}]}]},
		"views":{"systemContextViews":[%s],"containerViews":[
		{"key":"services","softwareSystemId":"dispatch","elements":[{"id":"operator"},{"id":"intake"}],
		"relationships":[{"id":"operator-intake"}]}]}}`
	const call = `{"id":"operator-intake","sourceId":"operator","destinationId":"intake",
		"description":"Submits a dispatch request","technology":"HTTPS","transport":"http"}`
	const callWithPerm = `{"id":"operator-intake","sourceId":"operator","destinationId":"intake",
		"description":"Submits a dispatch request","technology":"HTTPS","transport":"http","properties":{"permission":"admin"}}`
	const impliedV1174 = `{"id":"operator-dispatch","sourceId":"operator","destinationId":"dispatch",
		"description":"Submits a dispatch request","technology":"HTTPS"}`
	const impliedV1175 = `{"id":"operator-dispatch","sourceId":"operator","destinationId":"dispatch",
		"description":"Submits a dispatch request","technology":"HTTPS","impliedBy":["operator-intake"]}`
	const contextView = `{"key":"dispatch-context","softwareSystemId":"dispatch",
		"elements":[{"id":"operator"},{"id":"dispatch"}],"relationships":[{"id":"operator-dispatch"}]}`
	evalOf := func(rels, ctxView string) *designeval.SystemEvaluation {
		return &designeval.SystemEvaluation{
			Outcome:          designeval.OutcomeSucceeded,
			ModelJSON:        fmt.Sprintf(template, rels, ctxView),
			ServiceContracts: []*genhighbay.StudioServiceContract{{ServiceKey: "intake"}},
			Bindings:         designeval.CrossLayerBindings{ServiceContainers: map[string]string{"intake": "intake"}},
		}
	}
	before := evalOf(call+","+impliedV1174, "")
	repaired := evalOf(call+","+impliedV1175, contextView)
	changedPerm := evalOf(callWithPerm+","+impliedV1175, contextView)
	require.NoError(t, checkArchitectureRepairDesign(before, repaired, 0))
	assertRefusalSays(t, checkArchitectureRepairDesign(before, changedPerm, 0), "unprocessable", "preserve the existing interactions")
}

// assertWorkspaceDrawingReview checks that Work can reopen the same revision
// and shows exactly the drawing review step the proposal returns.
func assertWorkspaceDrawingReview(
	t *testing.T, workspace *genhighbay.WorkspaceOverview, changeID, revision string,
	want genhighbay.SeparateArchitectureRepair,
) {
	t.Helper()
	row := slices.IndexFunc(workspace.Designing, func(row *genhighbay.WorkspaceChange) bool {
		return row.ChangeID == changeID
	})
	require.NotEqual(t, -1, row, "Work keeps the original proposal reachable")
	assert.Equal(t, &revision, workspace.Designing[row].RequestRevision)
	assert.Equal(t, want, workspace.Designing[row].SeparateRepair)
}
