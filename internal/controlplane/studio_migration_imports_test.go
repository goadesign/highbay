// A migration must be able to repair multiple services on isolated branches.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designeval/designdoc"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/goadesign/highbay/internal/testchange"
)

// TestStudioBuildMigrationRepairsEachService leaves the design unchanged.
// Each Builder still has to repair its own service on an isolated branch.
// The final Go command is supplied by a fixture. Git assembly and import checks are real.
func TestStudioBuildMigrationRepairsEachService(t *testing.T) {

	checkGo := newFakeCheckGo(t)

	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) { opts.CheckHelper = checkGo.checkHelper(t) })
	files := studioTwoServiceFiles()
	files["design/stories/flows.go"] = strings.Replace(
		files["design/stories/flows.go"], "After(\"call_ping\")\n\t\t\tInArea(\"area_alpha\")",
		"After(\"call_ping\")\n\t\t\tInArea(\"area_beta\")", 1,
	)
	mod, sum := studioManifests(t)
	evaluation, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{
		Authored: files, Manifests: map[string]string{"go.mod": mod, "go.sum": sum},
	})
	require.NoError(t, err)
	project := maps.Clone(files)
	const misplaced = "services/beta/clients/legacy.go"
	project[misplaced] = "package clients\n"
	inventory := importguard.Inventory{}
	for _, key := range []string{"alpha", "beta"} {
		inventory[key] = importguard.Service{
			ServiceLocation: importguard.HighbayServiceLocation(key),
			ServicePackageOwnership: importguard.ServicePackageOwnership{
				ServicePackage: "gen/" + key,
				Generated:      []string{},
				Clients:        []string{},
			},
		}
		project["services/"+key+"/handler.go"] = "package " + key + "\nimport _ \"example.com/studiobuild/shared\"\n"
	}
	raw, err := json.Marshal(inventory)
	require.NoError(t, err)
	project[importguard.InventoryPath] = string(raw)
	project["shared/state.go"] = "package shared\n"
	feature := recordReviewedStudioMigration(t, cp, repo, project)
	head := string(feature.Delivery.Commit)
	card := confirmStudioChange(t, cp, migrationChangeID(feature), head, files, mod, evaluation.DesignDeps, evaluation)
	user := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	started, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	require.Len(t, started.Build.Slices, 2)

	// A target that dropped the migration or beta's assignment must check
	// beta strictly, even if the preceding target could defer those files.
	cp.mu.RLock()
	build, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	next := build.sliceCheckTarget()
	for _, change := range []func(*buildTargetTransition){
		func(t *buildTargetTransition) { t.Agreements = []buildAgreement{{ChangeID: feature.ChangeID}} },
		func(t *buildTargetTransition) { t.Services = []string{"alpha"} },
		func(t *buildTargetTransition) { t.ProjectBranch = "other" },
		func(t *buildTargetTransition) { t.ProjectCommit = t.BaseCommit },
	} {
		different := next
		change(&different)
		known, err := cp.sliceServiceImports(user, repo, "", different, "alpha")
		require.NoError(t, err)
		assert.Empty(t, known)
	}
	// A sibling's original import can wait. Its new import, a changed client
	// file and a file outside both services must still fail this check.
	deferred, err := cp.sliceServiceImports(user, repo, "", next, "alpha")
	require.NoError(t, err)
	changed := t.TempDir()
	writeWorkspaceFiles(t, changed, map[string]string{
		"go.mod": mod, misplaced: "package clients\nvar Changed bool\n",
		"services/beta/handler.go":  project["services/beta/handler.go"] + "import _ \"example.com/studiobuild/other\"\n",
		"services/unknown/extra.go": "package unknown\n",
	})
	findings, err := importguard.CheckService(user, changed, nil, inventory, "alpha", "design", nil, deferred)
	require.NoError(t, err)
	var refused []string
	for _, finding := range findings {
		refused = append(refused, finding.File)
	}
	assert.ElementsMatch(t, []string{misplaced, "services/beta/handler.go", "services/unknown/extra.go"}, refused)

	builder := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})
	for _, key := range []string{"alpha", "beta"} {
		assignment, err := getBuilderMaterial(cp, builder)
		require.NoError(t, err)
		require.Equal(t, key, *assignment.ServiceKey)
		folder := assignment.WorkingFolder
		file := "services/" + key + "/handler.go"
		check, err := cp.CheckProject(builder)
		require.NoError(t, err)
		assert.False(t, requireCheckCompleted(t, check).Passed, "the Builder must fix its own import")
		writeWorkspaceFiles(t, folder, map[string]string{file: "package " + key + "\n"})
		paths := []string{file}
		if key == "beta" {
			require.NoError(t, os.Remove(filepath.Join(folder, misplaced)))
			paths = append(paths, misplaced)
		}
		productionBuildGit(t, folder, append([]string{"commit", "-m", "Remove shared state", "--"}, paths...)...)
		check, err = cp.CheckProject(builder)
		require.NoError(t, err)
		done := requireCheckCompleted(t, check)
		require.True(t, done.Passed, done.Message)
	}
	finished := mustStartedBuild(t, cp, user, card.ChangeID)
	require.NotNil(t, finished.TargetProgress.AssembledCommit)
	known, err := cp.approvedServiceImports(user, repo, "", head)
	require.NoError(t, err)
	require.Empty(t, known)
	require.ErrorContains(t, cp.checkStudioCandidateImports(user, repo, "", head, "design", inventory, nil, known), "shared")
	assert.NoError(t, cp.checkStudioCandidateImports(user, repo, "", *finished.TargetProgress.AssembledCommit, "design", inventory, nil, known))
}

// TestMigrationSpecificationFollowsSavedIntent keeps the same missing
// specification on the original and sibling branches, without counting
// migration repairs as work on the sibling branch.
func TestMigrationSpecificationFollowsSavedIntent(t *testing.T) {
	var reopen Options
	repo, tracker, cp := newStudioBuildHarness(t, func(opts *Options) { reopen = *opts })
	var launches atomic.Int32
	tracker.teamServiceFixture.mu.Lock()
	tracker.ensureSkeptic = func(context.Context) error {
		launches.Add(1)
		return nil
	}
	tracker.teamServiceFixture.mu.Unlock()
	files := studioTwoServiceModule(t)
	betaDoc := files["docs/design/beta.md"]
	delete(files, "docs/design/beta.md")
	files["design/stories/flows.go"] = strings.Replace(
		files["design/stories/flows.go"], "After(\"call_ping\")\n\t\t\tInArea(\"area_alpha\")",
		"After(\"call_ping\")\n\t\t\tInArea(\"area_beta\")", 1,
	)
	project := maps.Clone(files)
	inventory := importguard.Inventory{}
	for _, key := range []string{"alpha", "beta"} {
		inventory[key] = importguard.Service{
			ServiceLocation: importguard.HighbayServiceLocation(key),
			ServicePackageOwnership: importguard.ServicePackageOwnership{
				ServicePackage: "gen/" + key,
				Generated:      []string{},
				Clients:        []string{},
			},
		}
	}
	raw, err := json.Marshal(inventory)
	require.NoError(t, err)
	project[importguard.InventoryPath] = string(raw)
	project["services/beta/handler.go"] = "package beta\nimport _ \"example.com/studiobuild/shared\"\n"
	project["shared/state.go"] = "package shared\n"
	feature := recordReviewedStudioMigration(t, cp, repo, project)
	id := migrationChangeID(feature)
	start := string(feature.Delivery.Commit)
	require.NoError(t, cp.cards.saveMadeFrom(madeFromRecord{Write: 1, Start: madeFromStart{Write: 1, ProjectCommit: start}}))
	saveBriefFixture(t, cp, studioOwner, id, "Move the service code into its owning service.")
	user := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "architect", Kind: CallerGuide})
	skeptic := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "skeptic", Kind: CallerSkeptic})
	seed := func(tag string, authored map[string]string) string {
		t.Helper()
		input, manifests := splitAuthoredAndManifests(authored, "design")
		eval, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{Authored: input, Manifests: manifests})
		require.NoError(t, err)
		return seedStudioAuthoredRefreshOp(t, cp, studioOwner, strings.Repeat(tag, 32), tag, eval, authored)
	}
	proposal, err := testchange.OpenedDesignCard(cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
		ChangeID: id, StoryRefreshOpID: new(seed("a", files)), Analysis: studioCP1Analysis(),
	}))
	require.NoError(t, err)
	assert.Equal(t, skepticStatusDidNotRun, derefStr(proposal.SkepticStatus))

	assertBlocked := func(revision string, repairs bool) {
		t.Helper()
		for _, caller := range []context.Context{user, guide} {
			snapshot, err := cp.GetStudioSnapshot(caller, &genhighbay.GetStudioSnapshotPayload{ChangeID: &id, RequestRevision: &revision})
			require.NoError(t, err)
			require.NotNil(t, snapshot.Agreement)
			assert.Equal(t, "blocked", snapshot.Agreement.State)
			require.Len(t, snapshot.Diagnostics, 1)
			assert.Contains(t, snapshot.Agreement.Blockers, &genhighbay.StudioAgreementBlocker{
				Kind: "missing_specification", TargetKey: new("beta"), Message: snapshot.Diagnostics[0].Message,
			})
			assert.Equal(t, designdoc.CodeMissingServiceDoc, snapshot.Diagnostics[0].Code)
		}
		workspace, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		assert.Empty(t, workspace.ReadyProposals)
		status, err := cp.ProjectStatus(t.Context())
		require.NoError(t, err)
		assert.Empty(t, status.Attention, "a proposal its defects block asks for no confirmation")
		owed, err := cp.assignmentGenerations(t.Context())
		require.NoError(t, err)
		assert.False(t, owed.SkepticHasWork)
		assert.Empty(t, owed.Unread)
		_, err = cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
			ChangeID: id, ReviewedRevision: revision, ReviewID: "review_aaaaaaaaaaaaaaaaaaaaaaaaaa",
			Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
		})
		assertRefused(t, err, "conflict")
		require.ErrorContains(t, err, "does not name the assigned review")
		_, err = confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
			ChangeID: id, RequestRevision: revision, Examples: proposal.Examples, WaiveSkeptic: true,
		})
		require.ErrorContains(t, err, "beta")
		record := loadMetadataRecord(t, cp, id)
		draft := record.latest()
		require.Equal(t, revision, draft.card.RequestRevision)
		workflow, err := record.revisionWorkflow(draft)
		require.NoError(t, err)
		require.Len(t, workflow.Diagnostics, 1)
		assert.Equal(t, "beta", derefStr(workflow.Diagnostics[0].TargetKey))
		cp.mu.RLock()
		baseline, err := cp.studioComparisonBaseline(t.Context(), record, draft, false)
		cp.mu.RUnlock()
		require.NoError(t, err)
		changes, err := cp.agreementServiceChanges(t.Context(), &baseline, draft, workflow)
		require.NoError(t, err)
		if repairs {
			assert.Contains(t, changes, designeval.ServiceChange{ServiceKey: "beta", CanReuseFlow: true})
		} else {
			assert.NotContains(t, changes, designeval.ServiceChange{ServiceKey: "beta", CanReuseFlow: true})
		}
	}
	assertBlocked(proposal.RequestRevision, true)
	productionBuildGit(t, repo, "switch", "-c", "sibling")
	assertBlocked(proposal.RequestRevision, false)
	const alphaDoc = "docs/design/alpha.md"
	files[alphaDoc] += "\nThe Caller can send a ping while the service is receiving another.\n"
	revised, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: id, RequestRevision: proposal.RequestRevision, Prompt: proposal.Prompt,
		RevisionNote: "Document requests that overlap.", Analysis: studioCP1RevisionAnalysis(proposal.Examples),
		StoryRefreshOpID: new(seed("b", files)),
	}))
	require.NoError(t, err)
	assertBlocked(revised.RequestRevision, false)
	productionBuildGit(t, repo, "switch", "main")
	assertBlocked(revised.RequestRevision, true)
	require.NoError(t, cp.Close())
	cp, err = newControlPlaneFixture(reopen)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })
	assertBlocked(revised.RequestRevision, true)
	productionBuildGit(t, repo, "switch", "sibling")
	assertBlocked(revised.RequestRevision, false)
	assert.Zero(t, launches.Load())

	files["docs/design/beta.md"] = betaDoc
	fixed, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: id, RequestRevision: revised.RequestRevision, Prompt: revised.Prompt,
		RevisionNote: "Document the service that owns the repair.", Analysis: studioCP1RevisionAnalysis(revised.Examples),
		StoryRefreshOpID: new(seed("c", files)),
	}))
	require.NoError(t, err)
	assert.Equal(t, skepticStatusRunning, derefStr(fixed.SkepticStatus))
	wantWork, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.True(t, wantWork.SkepticHasWork)
	require.Len(t, wantWork.Unread, 1)
	productionBuildGit(t, repo, "switch", "main")
	work, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.Equal(t, wantWork.Unread, work.Unread)
	assignment, err := cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	review, ok := assignment.Work.AsReviewOwed()
	require.True(t, ok)
	assert.Equal(t, id, review.ChangeID)
	assert.Equal(t, fixed.RequestRevision, review.ReviewedRevision)
	_, err = cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID: review.ChangeID, ReviewedRevision: review.ReviewedRevision, ReviewID: review.ReviewID,
		Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)
	assert.EqualValues(t, 1, launches.Load())

	// Advancing the original branch cannot transfer its repair grant to a
	// different commit. The saved review still identifies its owner service.
	productionBuildGit(t, repo, "commit", "--allow-empty", "-m", "Advance the original branch")
	current := loadMetadataRecord(t, cp, id)
	cp.mu.RLock()
	scope, err := cp.migrationSpecificationScope(current.latest())
	cp.mu.RUnlock()
	require.NoError(t, err)
	assert.Equal(t, []string{"beta"}, scope.services)
	repairsAllowed, err := scope.permitsAgreementRepairs(t.Context())
	require.NoError(t, err)
	assert.False(t, repairsAllowed)
}

// recordReviewedStudioMigration commits the fixture and records the real
// service import check the owner used to select migration.
func recordReviewedStudioMigration(t *testing.T, cp *ControlPlane, repo string, project map[string]string) briefRecord {
	t.Helper()
	writeWorkspaceFiles(t, repo, project)
	productionBuildGit(t, repo, append([]string{"add", "--"}, slices.Sorted(maps.Keys(project))...)...)
	productionBuildGit(t, repo, "commit", "-m", "Share state across services")
	head := productionBuildGit(t, repo, "rev-parse", "HEAD")
	commit := genhighbay.RepositoryCommit(head)
	target := adoptionTarget{
		Directory: repo, Device: cp.boundWorkspaceDev, Inode: cp.boundWorkspaceIno,
		Class: repoclass.ClassGoaGoldenPath, Commit: commit, Module: "example.com/studiobuild",
	}
	opID := strings.Repeat("ab", 16)
	snapshot := filepath.Join(cp.checkWorkDir, opID, "snapshot")
	require.NoError(t, os.MkdirAll(snapshot, 0o700))
	require.NoError(t, exportCommitToDir(t.Context(), repo, head, snapshot))
	unparsable, err := captureServiceImports(t.Context(), snapshot, openTestEvidenceRoot(t, filepath.Dir(snapshot)))
	require.NoError(t, errors.Join(unparsable, err))
	_, err = cp.saveCheckedAdoption(savedAdoption{
		BaselineTarget: target,
		Baseline:       &genhighbay.BaselineCheck{OpID: opID, Commit: commit, ModulePath: target.Module, State: "passed"},
	})
	require.NoError(t, err)
	feature := briefRecord{
		Owner: studioOwner, ChangeID: "feature", SubmissionKey: "feature", SubmittedAt: time.Now(),
		Brief: "Add a report.", Attachments: []briefAttachment{},
		Delivery: &briefDelivery{
			briefRepositoryScope: briefRepositoryScope{
				Commit: commit, Strategy: new(genhighbay.RepositoryStrategy("migrate_first")),
			},
			State:     "queued",
			Migration: &repositoryMigration{Repo: repo, Ref: "refs/heads/main", Target: target, Notice: "sent"},
		},
	}
	require.NoError(t, cp.cards.saveBrief(feature, nil))
	return feature
}
