// The checks in this file exercise evidence handling without running any Go
// source from the selected module.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRenewReviewForReadBrief exercises the owner's decision on fresh evidence
// after a rerun. The Architect keeps the same brief and can resume the draft.
func TestRenewReviewForReadBrief(t *testing.T) {
	t.Parallel()
	commands := newFakeCheckGo(t)
	commands.setOnRun(func(*checkGoCommand) (string, string, int) { return "ok", "", 0 })
	repo := realTempDir(t)
	const service = "services/shop/shop.go"
	const design = "design/design.go"
	const draftText = "package design\n\nconst ReportTitle = \"Order report\"\n"
	writeTree(t, repo, map[string]string{
		"go.mod":                  "module example.com/shop\n\ngo 1.27\n",
		"go.sum":                  "",
		"main.go":                 "package main\nfunc main() {}\n",
		"eval/go.mod":             "module example.com/shop/eval\n\ngo 1.27\n",
		design:                    "package design\n\nconst ReportTitle = \"Reports\"\n",
		service:                   "package shop\nimport _ \"example.com/shop/shared\"\n",
		"shared/state.go":         "package shared\nvar Enabled bool\n",
		heldMigrationStray:        "package stray\n",
		importguard.InventoryPath: shopInventoryFixture,
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "go.sum", "main.go", "eval/go.mod", design, "services", "shared", importguard.InventoryPath)
	adoptionTestGit(t, repo, "commit", "-m", "Existing service")
	fixture := &teamServiceFixture{}
	team := &TeamBinding{Owner: "owner", Service: fixture}
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team,
		CheckHelper: commands.checkHelper(t), CheckTimeout: time.Minute,
		ObserveWorkspace: func(ctx context.Context, root string) (WorkspaceObservation, error) {
			view, err := ObserveLocalWorkspace(ctx, root)
			view.Inspection.Class = repoclass.ClassGoaGoldenPath
			return view, err
		},
	}
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerGuide, CallerID: "architect"})
	cp := newControlPlane(t, opts)
	_, target, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	prior := &genhighbay.BaselineCheck{
		OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "passed",
	}
	// An older import check recorded a single exception. The new scan also
	// finds the file that has no service owner, so the old decision cannot carry over.
	priorImports, err := serviceImportSummary([]importguard.SourceFinding{{
		SourceIssue: importguard.SourceIssue{
			Rule: importguard.RuleModulePackage, Service: "shop", File: service, Imported: "example.com/shop/shared",
		}, Message: "imports a shared package",
	}})
	require.NoError(t, err)
	saved := savedAdoption{
		Baseline: prior, BaselineTarget: target, ImportScan: importsChecked, ServiceImports: priorImports,
		Dependencies: &adoptionDependencies{Target: target, Policy: cp.moduleFloorPolicy, OpID: newOperationID(), State: "passed"},
	}
	require.NoError(t, cp.cards.saveAdoption(saved))
	request := heldMigrationRequest(target.Commit)
	request.Brief = "Add an order report."
	request.Strategy = new(genhighbay.RepositoryStrategy("leave_as_is"))
	request.ImportCheckOpID = &prior.OpID
	brief, err := cp.StartRepositoryBrief(user, request)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	_, err = cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	read, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, read.ArchitectReadAt)
	require.NotNil(t, read.Delivery)
	require.Equal(t, "sent", read.Delivery.State)
	require.Equal(t, 1, slicesCount(fixture.calls, "wake:"+brief.ChangeID))
	draft, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{design: draftText})

	// A remount can leave an earlier design target without a verified volume.
	// The new baseline authorizes only the directory and commit bound by the
	// server, so the renewed choice saves that folder for the request.
	record, found, err := cp.cards.loadBrief(brief.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	oldTarget := target
	oldTarget.Device, oldTarget.VolumeID = target.Device+1, ""
	record.Delivery.DesignTarget = &oldTarget
	require.NoError(t, cp.cards.replaceBriefManifest(record))
	previousFailure := *prior
	previousFailure.OpID, previousFailure.State = newOperationID(), "tests_failed"
	saved.Baseline, saved.ServiceImports = &previousFailure, nil
	require.NoError(t, cp.cards.saveAdoption(saved))
	rerun, err := cp.RerunBaselineCheck(user, &genhighbay.RerunBaselineCheckPayload{OpID: previousFailure.OpID})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption)
	require.Equal(t, rerun.OpID, view.Adoption.Baseline.OpID)
	require.Equal(t, "passed", view.Adoption.Baseline.State)
	require.Equal(t, genhighbay.WorkspaceNextAction("review_service_imports"), view.Adoption.NextAction)
	// The dependencies passed on this commit, so the review's Starts run no
	// dependency check.
	assert.Equal(t, &genhighbay.DependencyCheck{
		OpID: saved.Dependencies.OpID, Commit: target.Commit, State: "passed",
	}, view.Adoption.DependencyCheck)
	// Without a dependency result, the same review reports no check, and each
	// of its Starts runs one.
	unchecked, err := cp.cards.loadAdoption()
	require.NoError(t, err)
	unchecked.Dependencies = nil
	insp, _, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	review := cp.adoptionForDesign(insp, target, unchecked, "")
	assert.Equal(t, genhighbay.WorkspaceNextAction("review_service_imports"), review.NextAction)
	assert.Nil(t, review.DependencyCheck)
	require.NotNil(t, view.Adoption.ServiceImports)
	require.Greater(t, view.Adoption.ServiceImports.Total, priorImports.Total)
	assertMigrationBriefAction(t, cp, user, brief.ChangeID, "start")
	_, err = cp.RefreshStory(guide)
	assert.Equal(t, "unprocessable", goaErrorName(err))

	choose := &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		ChangeID: brief.ChangeID, Commit: target.Commit, Service: request.Service, Strategy: request.Strategy,
	}
	_, err = cp.StartSavedRepositoryBrief(user, choose)
	assert.Equal(t, "conflict", goaErrorName(err), "the original scope alone cannot approve fresh evidence")
	choose.ImportCheckOpID = &prior.OpID
	_, err = cp.StartSavedRepositoryBrief(user, choose)
	assert.Equal(t, "conflict", goaErrorName(err), "the earlier approval cannot stand for the fresh review")
	choose.ImportCheckOpID = &rerun.OpID
	continued, err := cp.StartSavedRepositoryBrief(user, choose)
	require.NoError(t, err)
	require.NotNil(t, continued.Delivery)
	assert.Equal(t, read.ChangeID, continued.ChangeID)
	assert.Equal(t, read.Brief, continued.Brief)
	assert.Equal(t, read.Attachments, continued.Attachments)
	assert.Equal(t, read.ArchitectReadAt, continued.ArchitectReadAt)
	assert.Equal(t, "sent", continued.Delivery.State)
	assert.Equal(t, new(view.Adoption.ServiceImports.Total), continued.Delivery.KeptServiceImports)
	cp.work.wait(checkWork)
	approved, found, err := cp.cards.loadBrief(brief.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, rerun.OpID, approved.Delivery.ImportCheck)
	assert.Equal(t, &target, approved.Delivery.DesignTarget)
	assert.Equal(t, "none", offeredActions(continued.Actions))
	_, err = cp.StartSavedRepositoryBrief(user, choose)
	require.NoError(t, err, "replaying the same accepted decision is safe")
	cp.work.wait(checkWork)
	require.NoError(t, cp.Close())
	settled := newControlPlane(t, opts)
	settled.work.wait(checkWork)
	reopened, err := settled.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, reopened.Adoption)
	assert.Equal(t, genhighbay.WorkspaceNextAction("send_request"), reopened.Adoption.NextAction)
	assert.Equal(t, rerun.OpID, reopened.Adoption.Baseline.OpID)
	assert.Len(t, reopened.Designing, 1)
	assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+brief.ChangeID))
	unchanged, err := os.ReadFile(filepath.Join(draft.DraftFolder, design))
	require.NoError(t, err)
	assert.Equal(t, draftText, string(unchanged))
	refresh, err := settled.RefreshStory(guide)
	if assert.NoError(t, err, "the Architect can refresh the original draft after review") {
		assert.NotNil(t, refresh.OpID)
		settled.work.wait(storyRefreshWork)
	}
}

// TestAdoptionUpgradesPassingCheck uses Git to distinguish the old tested
// commit from uncommitted edits. No helper or container should run again.
func TestAdoptionUpgradesPassingCheck(t *testing.T) {
	t.Parallel()
	const source = "services/orders/order.go"
	pass := saveLegacyPass(t, map[string]string{
		"go.mod":                  "module example.com/shop\n\ngo 1.27\n",
		source:                    "package orders\n",
		importguard.InventoryPath: "{}",
	}, testCheckHelper(t))
	repo, opts, user, target := pass.repo, pass.opts, pass.user, pass.target
	baseline, dir, page := pass.baseline, pass.dir, pass.page

	// A pass from another commit stays untouched until its checkout returns.
	adoptionTestGit(t, repo, "switch", "-c", "later")
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Another commit")
	stale := newControlPlane(t, opts)
	other, err := stale.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), other.Adoption.NextAction)
	assert.NoFileExists(t, filepath.Join(dir, serviceImportsFile))
	require.NoError(t, stale.Close())
	adoptionTestGit(t, repo, "switch", "main")
	writeTree(t, repo, map[string]string{importguard.InventoryPath: "broken working copy"})

	reopened := newControlPlane(t, opts)
	reopened.work.wait(checkWork)
	view, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption)
	assert.Equal(t, genhighbay.WorkspaceNextAction("review_service_imports"), view.Adoption.NextAction)
	assert.Equal(t, &baseline, view.Adoption.Baseline)
	reused, err := reopened.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: target.Commit})
	require.NoError(t, err)
	assert.Equal(t, &baseline, reused)
	next, err := reopened.ReadCheckOutput(user, &genhighbay.ReadCheckOutputPayload{Cursor: page.NextCursor})
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(next.Text, "end of previous output\n"))
	assert.Equal(t, 1, strings.Count(next.Text, source))
	assert.Equal(t, int64(len(page.Text)+len(next.Text)), next.CapturedBytes)
	require.NoError(t, reopened.Close())
	again := newControlPlane(t, opts)
	again.work.wait(checkWork)
	after, err := again.ReadCheckOutput(user, &genhighbay.ReadCheckOutputPayload{Cursor: page.NextCursor})
	require.NoError(t, err)
	assert.Equal(t, next, after)
}

// TestPublishedStaticImportScanNotifiesSavedRequest follows the owner reading
// an earlier passing baseline while a saved request waits for its import scan.
// Only a published workspace result can release the request's notice.
func TestPublishedStaticImportScanNotifiesSavedRequest(t *testing.T) {
	pass := saveLegacyPass(t, map[string]string{
		"go.mod":                  "module example.com/shop\n\ngo 1.27\n",
		"main.go":                 "package main\n\nfunc main() {}\n",
		importguard.InventoryPath: "{}",
	}, testCheckHelper(t))
	adoptionTestGit(t, pass.repo, "switch", "-c", "later")
	adoptionTestGit(t, pass.repo, "commit", "--allow-empty", "-m", "Another commit")
	cp := newControlPlane(t, pass.opts)
	cp.work.wait(checkWork)
	adoptionTestGit(t, pass.repo, "switch", "main")

	guide := WithPrincipal(t.Context(), Principal{ID: pass.opts.Team.Owner, CallerID: "guide", Kind: CallerGuide})
	request, err := testchange.OpenedRequest(cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Add an order lookup."}))
	require.NoError(t, err)
	cp.mu.Lock()
	brief, found, err := cp.cards.loadBrief(request.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	brief.Delivery = queuedRepositoryDelivery(pass.target.Commit, genhighbay.AdoptionService{})
	brief.Delivery.DesignTarget = &pass.target
	require.NoError(t, cp.cards.replaceBriefManifest(brief))
	cp.mu.Unlock()
	team := pass.opts.Team.Service.(*teamServiceFixture)
	wakes := func() int {
		team.mu.Lock()
		defer team.mu.Unlock()
		return slicesCount(team.calls, "wake:"+request.ChangeID)
	}

	payload := &genhighbay.RunBaselineCheckPayload{Commit: pass.target.Commit}
	staging := filepath.Join(cp.cards.dir, adoptionStaging)
	require.NoError(t, os.Mkdir(staging, 0o700))
	_, err = cp.RunBaselineCheck(pass.user, payload)
	require.Error(t, err)
	cp.work.wait(checkWork)
	require.Zero(t, wakes(), "the previous summary still held the request")
	require.NoError(t, os.Remove(staging))

	cp.mu.Lock()
	cp.cards.syncAdoptionDir = func(_ string) error { return errors.New("fixture adoption directory flush failed") }
	cp.mu.Unlock()
	_, err = cp.RunBaselineCheck(pass.user, payload)
	assert.ErrorContains(t, err, "Follow the next step in Discover")
	cp.work.wait(checkWork)
	require.Equal(t, 1, wakes(), "the published scan releases this request once")
	submitted, err := cp.ReadSubmittedBrief(pass.user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: request.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, submitted.Delivery)
	require.Equal(t, pass.target.Commit, submitted.Delivery.Commit)
	assert.EqualValues(t, "sent", submitted.Delivery.State)
	view, err := cp.GetWorkspace(pass.user)
	require.NoError(t, err)
	assert.Equal(t, &pass.baseline, view.Adoption.Baseline)
}

// TestReviewedDesignIssuesReadTheReviewedCommit checks that a review which
// left an unowned service design file as it is keeps only what today's rules
// refuse in that file of the reviewed commit. A later change to a package the
// unchanged file imports cannot gain an exception.
func TestReviewedDesignIssuesReadTheReviewedCommit(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	const (
		design  = "services/orders/design/design.go"
		runtime = "example.com/shop/apps/orders"
		enums   = "backend/shared/enums/values.go"
		// orders is implemented in apps/orders, apart from its design.
		inventoryJSON = `{"orders": {"composition": "project_without_command", "implementation_dir": "apps/orders", ` +
			`"service_package": "gen/orders", "generated": [], "clients": []}}`
	)
	source := "package design\n\nimport (\n\t_ \"" + runtime + "\"\n\t_ \"example.com/shop/shared/enums\"\n)\n"
	writeTree(t, repo, map[string]string{
		"backend/go.mod":                       "module example.com/shop\n\ngo 1.27\n",
		"backend/" + importguard.InventoryPath: inventoryJSON,
		"backend/apps/orders/handler.go":       "package orders\n",
		enums:                                  "package enums\n\nconst Paid = 1\n",
		"backend/" + design:                    source,
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "backend")
	adoptionTestGit(t, repo, "commit", "-m", "Reviewed project")
	reviewed := adoptionTestGit(t, repo, "rev-parse", "HEAD")
	writeTree(t, repo, map[string]string{enums: "package enums\n\nvar Paid = 1\n"})
	adoptionTestGit(t, repo, "commit", "-am", "Make the shared value a variable")

	sum := sha256.Sum256([]byte(source))
	accepted := importguard.SourceIssue{Rule: importguard.RuleUnknownService, File: design, Content: hex.EncodeToString(sum[:])}
	issues, err := currentReviewedIssues(t.Context(), repo, "backend", reviewed, []importguard.SourceIssue{accepted})
	require.NoError(t, err)
	assert.Equal(t, []importguard.SourceIssue{
		{Rule: importguard.RuleOtherService, File: design, Imported: runtime},
	}, issues)

	inventory, err := importguard.ParseInventory([]byte(inventoryJSON))
	require.NoError(t, err)
	findings, err := importguard.ScanServiceSources(t.Context(), filepath.Join(repo, "backend"), "design", inventory)
	require.NoError(t, err)
	_, unmatched := importguard.PartitionSourceFindings(findings, issues)
	require.Len(t, unmatched, 1)
	assert.Equal(t, importguard.SourceIssue{
		Rule: importguard.RuleModulePackage, File: design, Imported: "example.com/shop/shared/enums",
	}, unmatched[0].SourceIssue)
}

// TestAdoptionRecordsUnparsableLegacyPass completes an earlier server's pass on
// a commit whose service file has imports that do not parse. Highbay records the
// setup failure a fresh check records, once, and the earlier output stays readable.
func TestAdoptionRecordsUnparsableLegacyPass(t *testing.T) {
	t.Parallel()
	goTests := startFakeGoTests(t, "", 0)
	const broken = "services/orders/order_test.go"
	pass := saveLegacyPass(t, map[string]string{
		"go.mod":                   "module example.com/shop\n\ngo 1.27\n",
		"services/orders/order.go": "package orders\n",
		broken:                     "package orders\nimport (\n",
		importguard.InventoryPath: `{"orders":{"composition":"highbay","implementation_dir":"services/orders",` +
			`"command_dir":"services/orders/cmd/orders","service_package":"gen/orders","generated":[],"clients":[]}}`,
	}, goTests.checkHelper(t))
	// The server starts on another commit, so the pass waits for its checkout.
	adoptionTestGit(t, pass.repo, "switch", "-c", "later")
	adoptionTestGit(t, pass.repo, "commit", "--allow-empty", "-m", "Another commit")
	cp := newControlPlane(t, pass.opts)
	cp.work.wait(checkWork)
	adoptionTestGit(t, pass.repo, "switch", "main")

	// Running the baseline completes the earlier pass and returns its failure.
	failed, err := cp.RunBaselineCheck(pass.user, &genhighbay.RunBaselineCheckPayload{Commit: pass.target.Commit})
	require.NoError(t, err)
	require.NotNil(t, failed.Message)
	want := pass.baseline
	want.State, want.Message = "setup_failed", failed.Message
	want.FailureReason = new(genhighbay.BaselineFailureReason("service_imports_unreadable"))
	assert.Equal(t, &want, failed)
	assert.True(t, strings.HasPrefix(*failed.Message, "the tests passed, but Highbay could not check this commit's "+
		"service imports: check committed service imports: read source imports of "+broken+": "), *failed.Message)
	view, err := cp.GetWorkspace(pass.user)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), view.Adoption.NextAction)
	assert.Equal(t, &want, view.Adoption.Baseline)
	require.NoError(t, cp.Close())

	// A restart keeps the record, and the earlier output continues unchanged.
	reopened := newControlPlane(t, pass.opts)
	reopened.work.wait(checkWork)
	view, err = reopened.GetWorkspace(pass.user)
	require.NoError(t, err)
	assert.Equal(t, &want, view.Adoption.Baseline)
	next, err := reopened.ReadCheckOutput(pass.user, &genhighbay.ReadCheckOutputPayload{Cursor: pass.page.NextCursor})
	require.NoError(t, err)
	assert.Equal(t, "end of previous output\n", next.Text)

	// A second attempt runs a fresh check of the same commit, which names the
	// failure exactly as the upgraded pass recorded it.
	again, err := reopened.RunBaselineCheck(pass.user, &genhighbay.RunBaselineCheckPayload{Commit: pass.target.Commit})
	require.NoError(t, err)
	assert.NotEqual(t, failed.OpID, again.OpID)
	reopened.work.wait(checkWork)
	view, err = reopened.GetWorkspace(pass.user)
	require.NoError(t, err)
	assert.Equal(t, "setup_failed", view.Adoption.Baseline.State)
	assert.Equal(t, want.FailureReason, view.Adoption.Baseline.FailureReason)
	require.NotNil(t, view.Adoption.Baseline.Message)
	assert.Equal(t, *failed.Message, *view.Adoption.Baseline.Message)
	require.NoError(t, reopened.Close())
}

// TestRepairServiceImportEvidence distinguishes absent evidence from an
// unreadable inventory or a link at either boundary.
func TestRepairServiceImportEvidence(t *testing.T) {
	t.Parallel()
	cp := &ControlPlane{checkWorkDir: t.TempDir()}
	opID := newOperationID()
	dir := filepath.Join(cp.checkWorkDir, opID)
	module := filepath.Join(dir, "committed-module")
	require.NoError(t, os.MkdirAll(module, 0o700))
	evidenceRoot := openTestEvidenceRoot(t, dir)
	capture := func() error {
		unparsable, err := captureServiceImports(t.Context(), module, evidenceRoot)
		return errors.Join(unparsable, err)
	}

	// A previous operation or an ordinary Go project has no exceptions.
	findings, err := cp.checkedServiceImports(opID)
	require.NoError(t, err)
	assert.Nil(t, findings)
	require.NoError(t, capture())
	writeTree(t, module, map[string]string{
		"gen/file.go":             "package gen\n",
		"services/shop/README.md": "Reports\n",
	})
	require.NoError(t, os.Symlink("shared-docs", filepath.Join(module, "docs")))
	require.NoError(t, capture())
	scan, err := readServiceImports(dir)
	require.NoError(t, err)
	assert.Equal(t, noServiceBoundaries, scan.Outcome)

	// A broken inventory must stop the check before any test can run.
	inventory := filepath.Join(module, importguard.InventoryPath)
	require.NoError(t, os.Symlink("missing", inventory))
	assert.ErrorContains(t, capture(), importguard.InventoryPath)
	require.NoError(t, os.Remove(inventory))
	writeTree(t, module, map[string]string{importguard.InventoryPath: "{"})
	assert.ErrorContains(t, capture(), importguard.InventoryPath)
	writeTree(t, module, map[string]string{importguard.InventoryPath: "{}"})
	assert.ErrorContains(t, capture(), "go.mod")
	writeTree(t, module, map[string]string{"go.mod": "module example.com/shop\n"})
	require.NoError(t, capture())
	scan, err = readServiceImports(dir)
	require.NoError(t, err)
	assert.Equal(t, importsChecked, scan.Outcome)
	assert.Empty(t, scan.Findings)

	// Check output must have room for all findings before the tests run.
	writeTree(t, module, map[string]string{"services/old/report.go": "package old\n"})
	require.NoError(t, capture())
	lock, err := os.Open(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, lock.Close()) })
	op := &checkOperation{evidenceLock: lock, out: &capWriter{}}
	assert.ErrorContains(t, op.reportServiceImports(), "complete list")
	evidence := filepath.Join(dir, serviceImportsFile)
	info, err := os.Lstat(evidence)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode())
	require.NoError(t, os.WriteFile(evidence, []byte("null"), 0o600))
	_, err = cp.checkedServiceImports(opID)
	assert.ErrorContains(t, err, "not a JSON object")
	require.NoError(t, os.Remove(evidence))

	// Even a valid JSON file supplied by the project cannot be substituted
	// for the record that the server saved outside the module.
	writeTree(t, module, map[string]string{serviceImportsFile: `{"outcome":"checked"}`})
	require.NoError(t, os.Symlink(filepath.Join(module, serviceImportsFile), evidence))
	_, err = cp.checkedServiceImports(opID)
	assert.ErrorContains(t, err, "symbolic link")
}

// legacyPass is a passing baseline that an earlier server saved: the check's
// output exists, but it recorded no service import evidence.
type legacyPass struct {
	repo     string
	opts     Options
	user     context.Context
	target   adoptionTarget
	baseline genhighbay.BaselineCheck
	dir      string
	page     *genhighbay.CheckOutputPage
}

// saveLegacyPass commits files as the selected module on main and saves its
// passing check the way an earlier server did, with a first page of output
// read, on a control plane with helper. That control plane is closed before
// it returns.
func saveLegacyPass(t *testing.T, files map[string]string, helper CheckHelper) legacyPass {
	t.Helper()
	repo := realTempDir(t)
	writeTree(t, repo, files)
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, append([]string{"add"}, slices.Sorted(maps.Keys(files))...)...)
	adoptionTestGit(t, repo, "commit", "-m", "Existing service")
	team := testTeamBinding()
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: helper, CheckTimeout: time.Minute,
	}
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	cp := newControlPlane(t, opts)
	_, target, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	baseline := genhighbay.BaselineCheck{
		OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "passed",
	}
	dir := filepath.Join(cp.checkWorkDir, baseline.OpID)
	require.NoError(t, os.Mkdir(dir, 0o700))
	out, err := newTestCapWriter(t, dir)
	require.NoError(t, err)
	_, err = out.Write([]byte(strings.Repeat("a", maxCheckMessageBytes) + "end of previous output\n"))
	require.NoError(t, err)
	require.NoError(t, out.close())
	page, err := cp.ReadCheckOutput(user, &genhighbay.ReadCheckOutputPayload{OpID: &baseline.OpID})
	require.NoError(t, err)
	require.NotNil(t, page.NextCursor)
	require.NoError(t, cp.cards.saveAdoption(savedAdoption{Baseline: &baseline, BaselineTarget: target}))
	require.NoError(t, cp.Close())
	return legacyPass{repo: repo, opts: opts, user: user, target: target, baseline: baseline, dir: dir, page: page}
}
