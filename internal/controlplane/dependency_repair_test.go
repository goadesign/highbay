package controlplane

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDependencyUpdateRepairsTheSelectedDesign exercises the committed
// dependency gate, isolated revision, authored example diagnostic, and review.
func TestDependencyUpdateRepairsTheSelectedDesign(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("evaluates and regenerates a real Goa design")
	}

	daemon := newFakeCheckGo(t)

	var repairRuns atomic.Int32
	daemon.setOnRun(func(container *checkGoCommand) (string, string, int) {
		switch container.Args[0] {
		case "mod", "list":
			return "", "", 0
		case "test":
			if container.Dir != container.source() {
				repairRuns.Add(1)
				file, err := os.Stat(filepath.Join(container.Dir, "gen/orders/service.go"))
				if err != nil {
					return err.Error(), "", 1
				}
				assert.Equal(t, os.FileMode(0o600), file.Mode().Perm(),
					"test the committed export without publishing generated files again")
			}
			return `{"Action":"pass","Package":"example.com/design/design"}` + "\n", "", 0
		default:
			return "unexpected command", "", 1
		}
	})

	const file = "design/design.go"
	const authored = `package design

import . "goa.design/goa/v3/dsl"

var OrderPayload = Type("OrderPayload", func() {
	Attribute("order_id", String)
	Example(Val{"orderId": "order-1"})
})

var _ = API("orders", func() {})

var _ = Service("orders", func() {
	Method("get", func() { Payload(OrderPayload) })
})
`
	repo := realTempDir(t)
	module := filepath.Join(repo, "backend")
	startingVersion := testmodule.MinimumGoaAIGoaVersion
	starting := testmodule.Snapshot(t, startingVersion, authored)
	// Repositories may label web assets for their source browser.
	const attributes = "web/.gitattributes"
	const metadata = "*.css linguist-generated=false\n"
	const script = "tools/format.sh"
	const scriptLink = "tools/format"
	const projectOutput = "gen/orders/assets/labels"
	const labels = "project labels\n"
	starting[projectOutput] = labels
	starting[attributes] = metadata
	starting[script] = "#!/bin/sh\nexit 0\n"
	writeWorkspaceFiles(t, module, starting)
	require.NoError(t, os.Symlink(filepath.Base(script), filepath.Join(module, scriptLink)))
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "backend/go.mod", "backend/go.sum", "backend/"+file,
		"backend/"+projectOutput, "backend/"+attributes, "backend/"+script, "backend/"+scriptLink)
	adoptionTestGit(t, repo, "commit", "-m", "Commit starting design")
	base := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	fixture := &teamServiceFixture{}
	team := &TeamBinding{Owner: "owner", Service: fixture}
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	options := Options{
		CardsDir: t.TempDir(), WorkspaceDir: module, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: daemon.checkHelper(t), CheckTimeout: 2 * time.Minute,
	}
	cp := newControlPlane(t, options)

	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Adoption)
	assert.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), workspace.Adoption.NextAction)
	assert.Nil(t, workspace.Adoption.Repository.DependencyFloorBlock)
	// Before the person's Start, Current design and the Architect's overview
	// run nothing: only evaluating this design finds its Goa below the floor.
	// The committed source stays readable.
	waiting, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	assert.Equal(t, "awaiting_start", waiting.RefreshState)
	assert.Nil(t, waiting.DependencyFloorBlock)
	assert.Empty(t, waiting.ModelJSON)
	assert.Contains(t, waiting.DesignDocs.SourceFiles, file)
	guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: "guide", Kind: CallerGuide})
	overview, err := cp.GetDesignOverview(guide, nil)
	require.NoError(t, err)
	assert.Equal(t, "awaiting_start", overview.RefreshState)
	posted, err := cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
		Progress:      "start",
		SubmissionKey: "828572f6-60ae-40d9-aa64-4560f08719e0",
		Brief:         "Keep this request while checking the selected dependencies.", Commit: base,
		Attachments: []*genhighbay.TeamMessageAttachment{},
		Strategy:    new(genhighbay.RepositoryStrategy("adopt_with_request")),
	})
	require.NoError(t, err)
	require.NotNil(t, posted.Delivery)
	assert.EqualValues(t, "queued", posted.Delivery.State)
	cp.work.wait(checkWork)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Adoption)
	assert.Equal(t, genhighbay.WorkspaceNextAction("prepare_dependency_update"), workspace.Adoption.NextAction)
	block := workspace.Adoption.Repository.DependencyFloorBlock
	require.NotNil(t, block)
	require.Len(t, block.Modules, 1)
	assert.Equal(t, startingVersion, block.Modules[0].ResolvedVersion)
	updateVersion := testmodule.HighbayVersion(t, "goa.design/goa/v3")
	assert.Equal(t, updateVersion, block.Modules[0].Floor)
	studio, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	assert.Equal(t, block, studio.DependencyFloorBlock)

	// A passing starting baseline cannot satisfy the design dependency gate.
	_, err = cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: base})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Adoption.Baseline)
	assert.Equal(t, "passed", workspace.Adoption.Baseline.State)
	assert.Equal(t, genhighbay.WorkspaceNextAction("prepare_dependency_update"), workspace.Adoption.NextAction)

	// An untracked attributes file blocks the checkout. Its enclosing directory
	// appears in Git's refusal, but the saved message must omit it.
	blockedAttributes := "private-rule-source/.gitattributes"
	writeWorkspaceFiles(t, repo, map[string]string{blockedAttributes: "# Local checkout rules\n"})
	request := &genhighbay.StartTestRepairPayload{Commit: base}
	repair, err := cp.StartTestRepair(user, request)
	require.NoError(t, err)
	reason, ok := repair.Reason.AsDependencyFloor()
	require.True(t, ok)
	assert.Equal(t, block, reason)
	cp.work.wait(checkWork)
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, options)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.TestRepair)
	assert.Equal(t, repair.RepairID, workspace.TestRepair.RepairID)
	assert.Equal(t, genhighbay.TestRepairState("setup_failed"), workspace.TestRepair.State)
	assert.Equal(t, genhighbay.RepairWorkerAction("retry"), workspace.TestRepair.WorkerAction)
	assert.Equal(t, new("Git attribute rules blocked the isolated checkout. Review .gitattributes and local Git attribute rules before retrying."), workspace.TestRepair.Message)
	assert.Equal(t, base, genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD")))
	assert.Empty(t, adoptionTestGit(t, repo, "branch", "--list", "highbay/fix-"+string(repair.RepairID)))

	// After removing the local blocker, retry reaches the worker. A launch
	// diagnostic stays private even though the checkout is now available.
	require.NoError(t, os.Remove(filepath.Join(repo, blockedAttributes)))
	fixture.mu.Lock()
	fixture.repairStartErr = errors.New("worker launch output contained a private setting")
	fixture.mu.Unlock()
	retried, err := cp.StartTestRepair(user, request)
	require.NoError(t, err)
	assert.Equal(t, repair.RepairID, retried.RepairID)
	cp.work.wait(checkWork)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.TestRepair)
	assert.Equal(t, genhighbay.TestRepairState("setup_failed"), workspace.TestRepair.State)
	assert.Equal(t, genhighbay.RepairWorkerAction("retry"), workspace.TestRepair.WorkerAction)
	assert.Equal(t, new("Highbay prepared the isolated checkout but could not start the coding agent. Check the agent setup before retrying."), workspace.TestRepair.Message)
	fixture.mu.Lock()
	fixture.repairStartErr = nil
	fixture.mu.Unlock()
	retried, err = cp.StartTestRepair(user, request)
	require.NoError(t, err)
	assert.Equal(t, repair.RepairID, retried.RepairID)
	cp.work.wait(checkWork)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.TestRepair)
	assert.Equal(t, genhighbay.TestRepairState("working"), workspace.TestRepair.State)
	assert.Nil(t, workspace.TestRepair.Message)

	worker := WithPrincipal(t.Context(), Principal{
		ID: team.Owner, Kind: CallerTestRepair, CallerID: "repair-" + string(repair.RepairID[:24]),
	})
	assignment, err := cp.GetTestRepairAssignment(worker)
	require.NoError(t, err)
	target, ok := assignment.Reason.AsDependencyFloor()
	require.True(t, ok)
	assert.Equal(t, block, target)
	folder := assignment.Folder
	actualMetadata, err := os.ReadFile(filepath.Join(folder, attributes))
	require.NoError(t, err)
	assert.Equal(t, metadata, string(actualMetadata))
	// The current Goa release checks example fields, so the repair can
	// surface the authored example's error after updating dependencies.
	updated := testmodule.Snapshot(t, updateVersion, authored)
	writeWorkspaceFiles(t, folder, updated)
	adoptionTestGit(t, folder, "add", "go.mod", "go.sum")
	adoptionTestGit(t, folder, "commit", "-m", "Update Goa to the current release")
	_, err = cp.CheckTestRepair(worker)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	assignment, err = cp.GetTestRepairAssignment(worker)
	require.NoError(t, err)
	require.NotNil(t, assignment.DesignOutput)
	assert.Contains(t, *assignment.DesignOutput, `example value contains unknown field "orderId"`)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.TestRepair)
	require.NotNil(t, workspace.TestRepair.Candidate)
	design := workspace.TestRepair.Candidate.DesignCheck
	require.NotNil(t, design)
	assert.Equal(t, "failed", design.State)
	require.Len(t, design.ExampleLocations, 1, "%s", *assignment.DesignOutput)
	assert.Equal(t, file, design.ExampleLocations[0].File)
	assert.Equal(t, 5, design.ExampleLocations[0].Line)
	assert.Equal(t, base, genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD")))

	corrected := strings.Replace(authored, `"orderId":`, `"order_id":`, 1)
	writeWorkspaceFiles(t, folder, map[string]string{file: corrected})
	root, err := os.OpenRoot(folder)
	require.NoError(t, err)
	files, err := designeval.ReadModuleSnapshotFromRoot(t.Context(), folder, root)
	require.NoError(t, err)
	generated, err := cp.evaluator.GenerateRepository(t.Context(), root, designeval.ModuleSnapshot{
		Files: files, Source: designeval.SourceFromRoot(root),
	}, "design")
	require.NoError(t, err)
	published, err := genpublish.Publish(t.Context(), root, generated)
	require.NoError(t, err)
	require.NoError(t, root.Close())
	data, err := os.ReadFile(filepath.Join(folder, projectOutput))
	require.NoError(t, err)
	assert.Equal(t, labels, string(data))
	stage := []string{"add", "--", file, "gen"}
	for _, name := range published.WrittenFiles {
		if !strings.HasPrefix(name, "gen/") {
			stage = append(stage, name)
		}
	}
	adoptionTestGit(t, folder, stage...)
	adoptionTestGit(t, folder, "commit", "--amend", "--no-edit")
	head := genhighbay.RepositoryCommit(adoptionTestGit(t, folder, "rev-parse", "HEAD"))
	_, err = cp.CheckTestRepair(worker)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.TestRepair)
	candidateResult := workspace.TestRepair.Candidate
	require.NotNil(t, candidateResult)
	require.Equal(t, genhighbay.TestRepairState("ready_for_approval"), workspace.TestRepair.State,
		"design: %+v, candidate tests: %+v, original tests: %+v",
		candidateResult.DesignCheck, candidateResult.CandidateCheck, candidateResult.OriginalTestProof)
	assert.Equal(t, "The committed design evaluated with the updated dependencies.", candidateResult.DesignCheck.Message)
	require.NotNil(t, candidateResult.OriginalTestProof)
	assert.Equal(t, candidateResult.CandidateCheck.OpID, candidateResult.OriginalTestProof.OpID)
	assert.EqualValues(t, 1, repairRuns.Load(), "unchanged tests share the dependency update's one execution")
	merged, err := cp.ApproveTestRepair(user, &genhighbay.ApproveTestRepairPayload{
		RepairID: repair.RepairID, CandidateCommit: head, CheckOpID: candidateResult.CandidateCheck.OpID,
	})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestRepairState("merged"), merged.State)
	assert.Equal(t, head, genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD")))
	data, err = os.ReadFile(filepath.Join(module, projectOutput))
	require.NoError(t, err)
	assert.Equal(t, labels, string(data))
	link, err := os.Readlink(filepath.Join(module, scriptLink))
	require.NoError(t, err)
	assert.Equal(t, filepath.Base(script), link)
	// The merged repair is a new commit, which the request's Start does not
	// cover: Current design waits until the person starts the request there.
	studio, err = cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	assert.Equal(t, "awaiting_start", studio.RefreshState)
	saved, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: posted.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, posted.Brief, saved.Brief, "the saved request keeps its words")
	assert.Equal(t, "start+plan", offeredActions(saved.Actions), "the request can start or plan on the merged commit")
	_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start", ChangeID: posted.ChangeID, Commit: head, Strategy: posted.Delivery.Strategy,
	})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	studio, err = cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	assert.Nil(t, studio.DependencyFloorBlock)
	assert.Contains(t, []string{designeval.OutcomeSucceeded, designeval.OutcomeSucceededWithDiagnostics}, studio.RefreshState)
	assert.Contains(t, studio.DesignDocs.SourceFiles[file], `Example(Val{"order_id": "order-1"})`)
}
