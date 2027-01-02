// This file checks the exact offer the owner can reopen, review and accept.
package controlplane

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane/internal/records"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/repoclass"
)

const (
	proposalFixtureChange = "change-show-order-architecture"
	proposalFixtureFile   = "services/orders/worker.go"
	proposalFixtureShared = "example.org/shop/gen/shared"
	proposalFixtureOther  = "example.org/shop/gen/other"
	proposalFixtureSource = "package orders\nimport (\n_ \"" + proposalFixtureShared + "\"\n_ \"" + proposalFixtureOther + "\"\n)\n"
)

// proposalArchitectureFixture owns a committed repository and the proposal
// revisions sharing that repository evidence in a temporary project.
type proposalArchitectureFixture struct {
	cp        *ControlPlane
	target    adoptionTarget
	card      *genhighbay.ChangeCard
	rules     importguard.ServiceSourceLayout
	revisions []string
}

// TestArchitectureReviewIdentityBindsMissingDirections verifies that the
// owner's choice binds the missing connection, even if both sets of drawings
// have the same coverage status.
func TestArchitectureReviewIdentityBindsMissingDirections(t *testing.T) {
	t.Parallel()
	const commit = "de8161436c1b8c8b1d39cbc5d12192e508dc6403"
	model := func(view string, connections ...designeval.ArchitectureConnection) *designeval.AuthoredArchitecture {
		return &designeval.AuthoredArchitecture{Systems: []designeval.SystemArchitectureViews{{
			SystemKey: "dispatch", ContextViewKeys: []string{view}, ServicesViewKeys: []string{"services"},
			Services:                  []designeval.ArchitectureService{{ServiceKey: "intake", Shown: true}},
			MissingContextConnections: connections,
		}}}
	}
	forward := designeval.ArchitectureConnection{From: "operator", To: "dispatch"}
	reverse := designeval.ArchitectureConnection{From: "dispatch", To: "operator"}
	review := proposalArchitectureReview{
		Original: model("overview", forward), Proposed: model("repaired"), Inherited: &proposalImportEvidence{},
	}
	first := review.revisionIdentity(commit)
	require.NotNil(t, first)
	missing := genhighbay.ArchitectureViewCoverage("missing")
	assert.Equal(t, missing, review.snapshot().Original.SystemContext)
	review.Original = model("renamed-overview", forward)
	assert.Equal(t, first, review.revisionIdentity(commit), "the same gap keeps the offer when a drawing is renamed")
	review.Original = model("renamed-overview", reverse)
	assert.Equal(t, missing, review.snapshot().Original.SystemContext)
	assert.NotEqual(t, first, review.revisionIdentity(commit), "the opposite direction is a different offer")
}

// TestProposalArchitectureEvidenceSurvivesRestart uses the same committed
// source for two different import offers, then accepts the current evidence
// and waives its exact pending review together. The reopened server serves
// the saved proposal with its evaluator closed.
func TestProposalArchitectureEvidenceSurvivesRestart(t *testing.T) {
	t.Parallel()
	const (
		changeID = proposalFixtureChange
		file     = proposalFixtureFile
		shared   = proposalFixtureShared
		other    = proposalFixtureOther
		original = proposalFixtureSource
	)
	fixture := newProposalArchitectureFixture(t, "gen/other", "gen/other", "gen/shared")
	cp, target := fixture.cp, fixture.target
	owner, repo, commit := cp.team.Owner, target.Directory, string(target.Commit)
	first, repeated, second := fixture.revisions[0], fixture.revisions[1], fixture.revisions[2]
	assert.Equal(t, first, repeated, "an identical offer has one revision")
	assert.NotEqual(t, first, second, "an offer of a different occurrence changes the revision even at the same commit")
	user := asCaller(owner, CallerUser)
	_, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: changeID, RequestRevision: first, Answers: map[string]string{}, Examples: fixture.card.Examples,
		KeepArchitecture: &genhighbay.KeepProposalArchitecture{},
	})
	assertRefused(t, err, "conflict")
	build := buildTarget{ProjectCommit: commit, Agreements: []buildAgreement{{ChangeID: changeID, RequestRevision: second}}}
	issues, err := cp.approvedArchitectureImports(t.Context(), repo, "", build.ProjectCommit, build.Agreements, nil)
	require.NoError(t, err)
	assert.Empty(t, issues, "offers do not grant Build permission")

	closedEvaluator := designeval.NewEvaluatorInDir(t.TempDir())
	require.NoError(t, closedEvaluator.Close())
	cardsDir := cp.cards.dir
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, Options{CardsDir: cardsDir, WorkspaceDir: repo, Evaluator: closedEvaluator})
	snapshot, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: new(changeID), RequestRevision: &second})
	require.NoError(t, err)
	require.NotNil(t, snapshot.ProposalArchitecture)
	require.NotNil(t, snapshot.Agreement)
	assert.Equal(t, "blocked", snapshot.Agreement.State)
	require.NotNil(t, snapshot.Agreement.ReviewID, "the person needs the exact review to choose Keep and Agree without the Skeptic’s review together")
	assert.Equal(t, fixtureReviewID(t, cp, changeID, second), *snapshot.Agreement.ReviewID)
	require.Len(t, snapshot.Agreement.Blockers, 2)
	assert.Equal(t, "architecture_choice", snapshot.Agreement.Blockers[0].Kind)
	assert.Equal(t, "skeptic_running", snapshot.Agreement.Blockers[1].Kind)
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, workspace.ReadyProposals)
	require.Len(t, workspace.Waiting, 1)
	waiting, ok := workspace.Waiting[0].Request.AsProposal()
	require.True(t, ok)
	assert.Equal(t, changeID, waiting.ChangeID)
	assert.Equal(t, second, waiting.RequestRevision)
	overview, err := cp.GetDesignOverview(user, &genhighbay.GetDesignOverviewPayload{
		ChangeID: new(changeID), RequestRevision: &second,
	})
	require.NoError(t, err)
	assert.Equal(t, "blocked", derefStr(overview.AgreementState))
	catalog, err := cp.ReadDesignDetail(user, &genhighbay.DesignEvidenceQuery{
		Target:    genhighbay.NewStudioSourceTargetRevision(&genhighbay.StudioSourceRevision{ChangeID: changeID, RequestRevision: second}),
		Selection: genhighbay.NewDesignEvidenceSelectionCatalog(&genhighbay.DesignEvidenceCatalog{Kind: "agreement_blockers"}),
	})
	require.NoError(t, err)
	blockers, ok := catalog.Detail.AsCatalog()
	require.True(t, ok)
	require.Len(t, blockers.Items, 2)
	assert.ElementsMatch(t, []string{"architecture_choice", "skeptic_running"},
		[]string{derefStr(blockers.Items[0].Scope), derefStr(blockers.Items[1].Scope)})
	require.NotNil(t, snapshot.RepositoryDocumentCommit)
	assert.Equal(t, target.Commit, *snapshot.RepositoryDocumentCommit)
	count, ok := snapshot.ProposalArchitecture.InheritedImports.AsChecked()
	require.True(t, ok)
	assert.Equal(t, 1, count.Occurrences)
	restored := loadMetadataRecord(t, cp, changeID)
	history, found, err := restored.revisionMetadataAt(first)
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, history.architectureReview)
	oldRules, err := records.ReadEvidence[importguard.ServiceSourceLayout](cp.cards.files, *restored.architectureReview.OriginalRules)
	require.NoError(t, err)
	assert.Equal(t, fixture.rules, *oldRules, "future revisions can read the original rules without running Go")
	page, err := cp.ListProposalImportFiles(user, &genhighbay.ListProposalImportFilesPayload{
		ChangeID: changeID, RequestRevision: second, ExpectedCommit: target.Commit,
	})
	require.NoError(t, err)
	require.Len(t, page.Files, 1)
	assert.Equal(t, file, page.Files[0].Path)
	detail, err := cp.GetProposalImportFile(user, &genhighbay.GetProposalImportFilePayload{
		ChangeID: changeID, RequestRevision: second, ExpectedCommit: target.Commit, Path: file,
	})
	require.NoError(t, err)
	text, ok := detail.Content.AsSource()
	require.True(t, ok)
	assert.Equal(t, original, text.Text)
	assert.Equal(t, []int{4}, text.RefusedLines)
	require.Len(t, detail.Findings, 1)
	refused, ok := detail.Findings[0].Refusal.AsImport()
	require.True(t, ok)
	assert.Equal(t, other, refused.Imported)
	_, err = cp.GetProposalImportFile(user, &genhighbay.GetProposalImportFilePayload{
		ChangeID: changeID, RequestRevision: second, ExpectedCommit: target.Commit, Path: "unrelated.go",
	})
	assertRefused(t, err, "not_found")

	choice := &genhighbay.ConfirmIntentPayload{
		ChangeID: changeID, RequestRevision: second, Answers: map[string]string{}, Examples: fixture.card.Examples,
		KeepArchitecture: &genhighbay.KeepProposalArchitecture{},
		WaiveSkeptic:     true, WaiveReviewID: snapshot.Agreement.ReviewID,
	}
	before := savedFile(t, cp, changeID)
	onlyKeep := *choice
	onlyKeep.WaiveSkeptic, onlyKeep.WaiveReviewID = false, nil
	_, err = cp.ConfirmIntent(user, &onlyKeep)
	assertRefused(t, err, "unprocessable")
	require.ErrorContains(t, err, "still needs a Skeptic review")
	onlyWaive := *choice
	onlyWaive.KeepArchitecture = nil
	_, err = cp.ConfirmIntent(user, &onlyWaive)
	assertRefused(t, err, "unprocessable")
	require.ErrorContains(t, err, snapshot.Agreement.Blockers[0].Message)
	staleReview := fixtureReviewID(t, cp, changeID, first)
	require.NotEqual(t, *choice.WaiveReviewID, staleReview)
	for _, id := range []*genhighbay.ReviewID{nil, &staleReview} {
		invalid := *choice
		invalid.WaiveReviewID = id
		_, err = cp.ConfirmIntent(user, &invalid)
		assertRefused(t, err, "conflict")
		require.ErrorContains(t, err, "requested waiver does not match")
	}
	assert.Equal(t, before, savedFile(t, cp, changeID))
	productionBuildGit(t, repo, "switch", "-c", "changed-proposal-checkout")
	productionBuildGit(t, repo, "commit", "--allow-empty", "-m", "Review different checkout")
	unrelatedCommit := productionBuildGit(t, repo, "rev-parse", "HEAD")
	_, err = cp.ConfirmIntent(user, choice)
	assertRefusalSays(t, err, "conflict", "committed repository changed")
	productionBuildGit(t, repo, "switch", "main")
	parent := filepath.Dir(repo)
	replacement := filepath.Join(parent, "same-commit-different-folder")
	originalFolder := filepath.Join(parent, "checked-folder")
	productionBuildGit(t, parent, "clone", "--no-local", "--", repo, replacement)
	require.Equal(t, commit, productionBuildGit(t, replacement, "rev-parse", "HEAD"))
	swap := func() {
		t.Helper()
		require.NoError(t, os.Rename(repo, originalFolder))
		require.NoError(t, os.Rename(replacement, repo))
	}
	restore := func() {
		t.Helper()
		require.NoError(t, os.Rename(repo, replacement))
		require.NoError(t, os.Rename(originalFolder, repo))
	}
	swap()
	_, err = cp.ConfirmIntent(user, choice)
	assertRefused(t, err, "conflict")
	_, err = cp.GetProposalImportFile(user, &genhighbay.GetProposalImportFilePayload{
		ChangeID: changeID, RequestRevision: second, ExpectedCommit: target.Commit, Path: file,
	})
	assertRefused(t, err, "not_found")
	restore()
	offer, ok := snapshot.ProposalArchitecture.SeparateRepair.AsAvailable()
	require.True(t, ok)
	start := &genhighbay.StartArchitectureRepairPayload{
		ChangeID: changeID, RequestRevision: second, ExpectedCommit: target.Commit,
		RepairChangeID: offer.RepairChangeID,
	}
	repair, err := cp.StartArchitectureRepair(user, start)
	require.NoError(t, err)
	require.NoError(t, cp.AbandonArchitectureRepair(user, &genhighbay.ArchitectureRepairReference{
		ChangeID: changeID, RequestRevision: second, RepairChangeID: repair.ChangeID,
	}))
	_, err = cp.StartArchitectureRepair(user, start)
	assertRefusalSays(t, err, "conflict", "drawing review is closed")
	agreed, err := cp.ConfirmIntent(user, choice)
	require.NoError(t, err)
	assert.Equal(t, skepticStatusWaivedWhileRunning, derefStr(agreed.SkepticStatus))
	require.NotNil(t, agreed.EarlyAgreementReview)
	assert.Equal(t, second, agreed.EarlyAgreementReview.ProposalRevision)
	build.Agreements[0].RequestRevision = agreed.RequestRevision
	issues, err = cp.approvedArchitectureImports(t.Context(), repo, "", build.ProjectCommit, build.Agreements, nil)
	require.NoError(t, err)
	require.Len(t, issues, 1)
	assert.Equal(t, other, issues[0].Imported)
	overlap, err := cp.approvedArchitectureImports(t.Context(), repo, "", build.ProjectCommit, build.Agreements, issues)
	require.NoError(t, err)
	assert.Len(t, overlap, 1, "an existing review of the same occurrence cannot approve it twice")
	swap()
	_, err = cp.approvedArchitectureImports(t.Context(), repo, "", build.ProjectCommit, build.Agreements, nil)
	assertRefused(t, err, "unprocessable")
	restore()
	unrelated := buildTarget{ProjectCommit: commit}
	issues, err = cp.approvedArchitectureImports(t.Context(), repo, "", unrelated.ProjectCommit, unrelated.Agreements, nil)
	require.NoError(t, err)
	assert.Empty(t, issues, "a confirmed agreement outside the target has granted no permissions before landing")

	// A later target can use this decision when its checkout includes the
	// recorded landing. A fork at the original reviewed commit cannot.
	productionBuildGit(t, repo, "commit", "--allow-empty", "-m", "Land the architecture agreement")
	landing := productionBuildGit(t, repo, "rev-parse", "HEAD")
	build.ID, build.Cause, build.ProjectBranch = newOperationID(), buildTargetAgreement, "main"
	build.DesignCommit = loadMetadataRecord(t, cp, changeID).revisionInForce().designCommit
	saveProjectTargetFixture(t, cp, projectBuilds{Finished: []finishedBuild{{
		Number: 1, ChangeID: changeID, StartedAt: time.Now().UTC(), Targets: []buildTarget{build},
		Merge: &buildMerge{
			TargetID: build.ID, RunID: newOperationID(),
			Landing: &genhighbay.BranchCommit{Branch: "main", HeadCommit: landing},
		},
	}}})
	productionBuildGit(t, repo, "commit", "--allow-empty", "-m", "Continue after the architecture agreement")
	descendant := buildTarget{ProjectCommit: productionBuildGit(t, repo, "rev-parse", "HEAD")}
	issues, err = cp.approvedArchitectureImports(t.Context(), repo, "", descendant.ProjectCommit, descendant.Agreements, nil)
	require.NoError(t, err)
	require.Len(t, issues, 1)
	assert.Equal(t, other, issues[0].Imported)
	unrelated.ProjectCommit = unrelatedCommit
	issues, err = cp.approvedArchitectureImports(t.Context(), repo, "", unrelated.ProjectCommit, unrelated.Agreements, nil)
	require.NoError(t, err)
	assert.Empty(t, issues, "a different checkout shares the reviewed commit but excludes the landing")

	without := "package orders\nimport _ \"" + shared + "\"\n"
	for _, content := range []string{without, original} {
		writeWorkspaceFiles(t, repo, map[string]string{file: content})
		productionBuildGit(t, repo, "add", "--", file)
		productionBuildGit(t, repo, "commit", "-m", "Update the order worker imports")
	}
	build.ProjectCommit = productionBuildGit(t, repo, "rev-parse", "HEAD")
	issues, err = cp.approvedArchitectureImports(t.Context(), repo, "", build.ProjectCommit, build.Agreements, nil)
	require.NoError(t, err)
	assert.Empty(t, issues, "a removed import cannot regain the original permission by returning")
}

// TestCommittedServiceDesignImportsRequireProposalReview checks one refresh may
// reach the request that can present its exact committed findings, while new
// imports, ineligible requests and missing comparison evidence stay blocked.
func TestCommittedServiceDesignImportsRequireProposalReview(t *testing.T) {
	t.Parallel()
	const (
		module   = "example.org/shop"
		manifest = "module " + module + "\n\ngo 1.27\n"
		file     = "services/beta/design/beta.go"
		imported = module + "/internal/rollout/catalog"
		contents = "package design\n\nimport (\n_ \"" + imported + "\"\n_ \"" + module + "/shared/labels\"\n)\n"
	)
	ctx := t.Context()
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod":                              manifest,
		file:                                  contents,
		"internal/rollout/catalog/catalog.go": "package catalog\n\nconst Label = \"current\"\n",
		"shared/labels/labels.go":             "package labels\n\nconst Label = \"shared\"\n",
	})
	productionBuildGit(t, repo, "init", "--initial-branch=main")
	productionBuildGit(t, repo, "add", "--", "go.mod", "services", "internal", "shared")
	productionBuildGit(t, repo, "commit", "-m", "Save the authored import and both packages")
	commit := productionBuildGit(t, repo, "rev-parse", "HEAD")
	cp := newControlPlane(t, Options{WorkspaceDir: repo})
	dir, dev, ino := cp.currentWorkspaceTarget()
	_, _, _, volume, err := openWorkspaceRootAndStat(repo)
	require.NoError(t, err)
	target := adoptionTarget{
		Directory: dir, Device: dev, Inode: ino, VolumeID: volume, Class: repoclass.ClassGoaGoldenPath,
		Commit: genhighbay.RepositoryCommit(commit), Module: module,
	}
	plan := designeval.ServicePackagePlan{Services: map[string]importguard.ServicePackageOwnership{
		"alpha": {ServicePackage: "gen/alpha"},
		"beta":  {ServicePackage: "gen/beta"},
	}}
	locations := map[string]importguard.ServiceLocation{
		"alpha": {Implementation: "internal/alpha", Command: "cmd/alpha"},
		"beta":  importguard.HighbayServiceLocation("beta"),
	}
	original := sourceLayout("design", plan, locations)
	alpha := locations["alpha"]
	alpha.Implementation, alpha.Command = "internal/rollout", "cmd/rollout"
	locations["alpha"] = alpha
	proposed := sourceLayout("design", plan, locations)
	draft := map[string]string{file: contents}
	before, err := cp.checkStoryDesignImports(ctx, repo, "", commit, "design", draft, manifest, original.Inventory.Locations(), original)
	require.NoError(t, err)
	assert.Empty(t, before.diagnostic)
	assert.Empty(t, before.pending)
	after, err := cp.checkStoryDesignImports(ctx, repo, "", commit, "design", draft, manifest, locations, proposed)
	require.NoError(t, err)
	require.Empty(t, after.diagnostic)
	require.Len(t, after.pending, 1)
	want := importguard.SourceIssue{Rule: importguard.RuleOtherService, Service: "beta", File: file, Imported: imported}
	assert.Equal(t, want, after.pending[0].SourceIssue)
	edited, err := cp.checkStoryDesignImports(ctx, repo, "", commit, "design",
		map[string]string{file: contents + "\n// Edited in this proposal.\n"}, manifest, locations, proposed)
	require.NoError(t, err)
	assert.Empty(t, edited.pending)
	assert.Contains(t, edited.diagnostic, imported)
	assignedRepair, err := cp.checkStoryDesignImports(ctx, repo, "", commit, "design", draft, manifest, locations, nil)
	require.NoError(t, err)
	assert.Empty(t, assignedRepair.pending)
	assert.Contains(t, assignedRepair.diagnostic, imported)

	owner := cp.team.Owner
	key := storyRefreshKey{owner: owner, workspaceDir: dir, workspaceDev: dev, workspaceIno: ino}
	cp.storyRefreshes = map[storyRefreshKey]*storyRefreshOp{key: {
		id: "review-unchanged-import", entryDir: "design", state: storyRefreshStateSucceeded,
		files: map[string]string{"go.mod": manifest, file: contents}, madeFrom: &madeFromSnapshot{ProjectCommit: commit},
		systemEval:  &designeval.SystemEvaluation{ServiceLocations: locations},
		packagePlan: plan, pendingImports: after.pending,
	}}
	guide := asCaller(owner, CallerGuide)
	status, err := cp.GetStoryRefresh(guide)
	require.NoError(t, err)
	assert.Equal(t, storyRefreshStateSucceeded, status.State)
	assert.Contains(t, status.Message, "require review")
	snapshot, err := cp.adoptStoryRefresh(Principal{ID: owner, Kind: CallerGuide}, *status.OpID)
	require.NoError(t, err)
	_, err = proposeWithBriefFixture(t, cp, guide, "Propose an ordinary change", &genhighbay.ProposeChangePayload{
		ChangeID: "ordinary-proposal", StoryRefreshOpID: status.OpID, Analysis: studioCP1Analysis(),
	})
	assertRefusalSays(t, err, "unprocessable", file)
	ordinary := saveProposedCardFixture(t, cp, owner, "ordinary-revision", "Review Beta", studioCP1Analysis())
	_, err = cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: ordinary.ChangeID, RequestRevision: ordinary.RequestRevision,
		Prompt: ordinary.Prompt, RevisionNote: "Update the design", StoryRefreshOpID: status.OpID,
		Analysis: studioCP1RevisionAnalysis(ordinary.Examples),
	})
	assertRefusalSays(t, err, "unprocessable", file)
	_, err = cp.prepareProposalArchitecture(ctx, nil, nil, nil, nil, snapshot)
	assertRefusalSays(t, err, "unprocessable", file)
	_, err = cp.prepareProposalArchitecture(ctx, &target, nil, nil, nil, snapshot)
	assertRefusalSays(t, err, "unprocessable", file)
	_, err = cp.prepareProposalArchitecture(ctx, &target, nil, proposed, nil, snapshot)
	assertRefusalSays(t, err, "unprocessable", file)
	prepared, err := cp.prepareProposalArchitecture(ctx, &target, nil, original, nil, snapshot)
	require.NoError(t, err)
	require.NotNil(t, prepared.comparison)
	assert.Contains(t, prepared.comparison.issues, want)

	// First use can end while the comparison is reading the repository.
	cp.mu.Lock()
	brief, found, err := cp.cards.loadBrief(ordinary.ChangeID)
	if err == nil && found {
		brief.Delivery = &briefDelivery{
			briefRepositoryScope: briefRepositoryScope{Commit: target.Commit},
			DesignTarget:         &target, State: "sent",
		}
		err = cp.cards.replaceBriefManifest(brief)
	}
	cp.mu.Unlock()
	require.NoError(t, err)
	require.True(t, found)
	saveLandingFixture(t, cp, target.Commit)
	cp.mu.Lock()
	err = cp.architectureTargetStillApplies(ctx, ordinary.ChangeID, &target, nil, snapshot.pendingImports)
	cp.mu.Unlock()
	assertRefusalSays(t, err, "unprocessable", file)
}

// newProposalArchitectureFixture saves real committed import findings, a
// starting drawing gap, and the proposal and pending review using the card
// store's test setup. The selected package changes create exact revisions
// without a Go evaluator or a model call. Each entry keeps one of the two
// original generated package paths, for tests comparing the two choices.
func newProposalArchitectureFixture(t *testing.T, allowedPackages ...string) proposalArchitectureFixture {
	t.Helper()
	const manifest = "module example.org/shop\n\ngo 1.27\n"
	const suiteManifest = "eval/go.mod"
	const serviceCommand = "services/orders/cmd/orders/main.go"
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod":            manifest,
		suiteManifest:       "module example.org/shop/eval\n\ngo 1.27\n",
		serviceCommand:      "package main\n\nfunc main() {}\n",
		proposalFixtureFile: proposalFixtureSource,
		"unrelated.go":      "package shop\n",
	})
	productionBuildGit(t, repo, "init", "--initial-branch=main")
	productionBuildGit(t, repo, "add", "--",
		"go.mod", suiteManifest, serviceCommand, proposalFixtureFile, "unrelated.go",
	)
	productionBuildGit(t, repo, "commit", "-m", "Keep the existing order imports")
	commit := productionBuildGit(t, repo, "rev-parse", "HEAD")
	root, dev, ino, volume, err := openWorkspaceRootAndStat(repo)
	require.NoError(t, err)
	target := adoptionTarget{
		Directory: root, Device: dev, Inode: ino, VolumeID: volume, Class: repoclass.ClassGoaGoldenPath,
		Commit: genhighbay.RepositoryCommit(commit), Module: "example.org/shop",
	}
	cp := newControlPlane(t, Options{WorkspaceDir: repo})
	owner := cp.team.Owner
	card := saveDraftSourceCardFixture(t, cp, proposalFixtureChange, map[string]string{
		"docs/design/index.md": "# Orders\n",
		"go.mod":               manifest,
	})
	record := loadMetadataRecord(t, cp, card.ChangeID)
	record.baselineCommit = commit
	record.madeFrom.Start.ProjectCommit = commit
	record.dependencyReview, err = fixtureDependencyChanges(cp, t.Context(), repo, record.designCommit, record.madeFrom)
	require.NoError(t, err)
	record.systemEval = &designeval.SystemEvaluation{
		Outcome:          designeval.OutcomeSucceeded,
		Flows:            []*genhighbay.StudioFlow{{Key: "orders-recorded", Complete: true}},
		ServiceContracts: []*genhighbay.StudioServiceContract{{ServiceKey: "orders"}},
	}
	baseline := *record.systemEval
	baseline.Flows = []*genhighbay.StudioFlow{{Key: "existing-order-flow", Complete: true}}
	record.baselineEval, record.baselineDesignCommit = &baseline, record.designCommit
	cp.mu.Lock()
	brief, found, err := cp.cards.loadBrief(proposalFixtureChange)
	if err == nil && found {
		brief.Delivery = &briefDelivery{
			briefRepositoryScope: briefRepositoryScope{Commit: target.Commit},
			DesignTarget:         &target, State: "sent",
		}
		err = cp.cards.replaceBriefManifest(brief)
	}
	cp.mu.Unlock()
	require.NoError(t, err)
	require.True(t, found)

	layout := func(allowed ...string) importguard.ServiceSourceLayout {
		return importguard.ServiceSourceLayout{EntryDir: "design", Inventory: importguard.Inventory{
			"orders": {
				ServiceLocation: importguard.HighbayServiceLocation("orders"),
				ServicePackageOwnership: importguard.ServicePackageOwnership{
					ServicePackage: "gen/orders", Generated: allowed, Clients: []string{},
				},
			},
		}}
	}
	old := layout("gen/shared", "gen/other")
	coverage := &designeval.AuthoredArchitecture{Systems: []designeval.SystemArchitectureViews{
		{
			SystemKey: "orders", ContextViewKeys: []string{"context"}, ServicesViewKeys: []string{"services"},
			Services: []designeval.ArchitectureService{{ServiceKey: "orders", Shown: true}},
		},
	}}
	starting := &designeval.AuthoredArchitecture{Systems: []designeval.SystemArchitectureViews{
		{SystemKey: "orders", ServicesViewKeys: []string{"services"}, Services: coverage.Systems[0].Services},
	}}
	publish := func(allowed string) string {
		t.Helper()
		prior := record.revisionInForce()
		findings, err := importguard.ScanServiceSourceChanges(t.Context(), repo, old, layout(allowed), manifest, nil)
		require.NoError(t, err)
		require.Len(t, findings, 1)
		cp.mu.Lock()
		review, err := cp.cards.saveProposalArchitecture(&preparedProposalArchitecture{
			review:   proposalArchitectureReview{Target: target, Original: starting, Proposed: coverage},
			original: &old, comparison: &proposalImportComparison{issues: []importguard.SourceIssue{findings[0].SourceIssue}},
		})
		cp.mu.Unlock()
		require.NoError(t, err)
		record.architectureReview = review
		identity := review.revisionIdentity(commit)
		revision, err := computeCanonicalRevisionWithEvidence(
			record.card, owner, record.designCommit, record.designDeps, record.stories, nil, nil,
			record.dependencyReview, identity, record.madeFrom,
		)
		require.NoError(t, err)
		card := *record.card
		card.RequestRevision = revision
		record.card = &card
		record.rememberDesign(prior)
		record.draftSeq++
		record.setProposalReview(skepticStatusPending, newSkepticPass(record.draftSeq))
		saveMetadataRecord(t, cp, record)
		return revision
	}
	revisions := make([]string, 0, len(allowedPackages))
	for _, allowed := range allowedPackages {
		revisions = append(revisions, publish(allowed))
	}
	return proposalArchitectureFixture{
		cp: cp, target: target, card: record.card, rules: old, revisions: revisions,
	}
}
