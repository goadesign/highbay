package controlplane

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/verify/candidate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGenerationRepairAppliesTheCheckedCommit exercises an older published
// manifest with a real generator, an isolated module, and a fake Docker runner.
func TestGenerationRepairAppliesTheCheckedCommit(t *testing.T) {
	if testing.Short() {
		t.Skip("regenerates a real Goa design")
	}
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	daemon.setOnStart(func(container *recordedContainer) (string, string, int) {
		switch container.Args[0] {
		case "mod", "list":
			return "", "", 0
		case "test":
			return "{\"Action\":\"pass\",\"Package\":\"example.com/design/design\"}\n", "", 0
		default:
			return "unexpected command", "", 1
		}
	})

	const design = `package design
import . "goa.design/goa/v3/dsl"
var _ = API("orders", func() {})
var _ = Service("orders", func() { Method("get", func() {}) })
`
	const legacyManifest = "[\"services/orders/cmd/orders/main.go\"]\n"
	const command = "services/orders/cmd/orders/main.go"
	const authoredCommand = "package main\n\nfunc main() {}\n"
	repo := realTempDir(t)
	module := filepath.Join(repo, "backend")
	files := testmodule.Snapshot(t, "", design)
	files[genpublish.ManifestPath] = legacyManifest
	files[command] = authoredCommand
	writeWorkspaceFiles(t, module, files)
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "backend/go.mod", "backend/go.sum", "backend/design/design.go",
		"backend/"+genpublish.ManifestPath, "backend/"+command)
	adoptionTestGit(t, repo, "commit", "-m", "Commit an older generated project")
	base := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	team := testTeamBinding()
	service := team.Service.(*teamServiceFixture)
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	cp := newControlPlane(t, Options{
		WorkspaceDir: module, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		Checker: candidate.NewContainerRunner(), CheckHelper: testCheckHelper(t), CheckTimeout: 2 * time.Minute,
	})
	brief := briefRecord{
		ChangeID: "change-existing-scope", Owner: team.Owner, SubmissionKey: "existing-scope",
		Brief: "Add order lookup", Attachments: []briefAttachment{}, SubmittedAt: time.Now().UTC(),
		Delivery: &briefDelivery{briefRepositoryScope: briefRepositoryScope{Commit: base}, State: "sent"},
	}
	cp.mu.Lock()
	err := cp.cards.saveBrief(brief, nil)
	cp.mu.Unlock()
	require.NoError(t, err)
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Adoption)
	assert.Equal(t, genhighbay.WorkspaceNextAction("prepare_generation_update"), workspace.Adoption.NextAction)
	studio, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	require.NotNil(t, studio.GenerationUpdate)
	assert.Equal(t, studio.GenerationUpdate, workspace.Adoption.Repository.GenerationUpdate)

	request := &genhighbay.StartTestRepairPayload{Commit: base}
	_, err = cp.StartTestRepair(user, request)
	require.ErrorContains(t, err, "no exact github.com/goadesign/highbay module version")
	_, found, err := cp.cards.loadTestRepair()
	require.NoError(t, err)
	assert.False(t, found)
	assert.NotContains(t, adoptionTestGit(t, repo, "worktree", "list"), testRepairFolderPrefix)

	cp.highbayVersion = "v0.4.0"
	started, err := cp.StartTestRepair(user, request)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.RepairReasonKindGenerationOutdated, started.Reason.Kind())
	cp.work.wait(checkWork)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	repair := workspace.TestRepair
	require.NotNil(t, repair)
	if repair.State != "ready_for_approval" {
		saved, _, err := cp.cards.loadTestRepair()
		require.NoError(t, err)
		require.Equal(t, genhighbay.TestRepairState("ready_for_approval"), repair.State, "repair=%+v output=%s", repair, derefStr(saved.DesignOutput))
	}
	assert.Equal(t, started.RepairID, repair.RepairID)
	assert.Equal(t, base, genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD")))
	card := saveProposedCardFixture(t, cp, team.Owner, "generation-blocked", "Add parcel tracking", studioCP1Analysis())
	ws, dev, ino := cp.currentWorkspaceTarget()
	refreshKey := storyRefreshKey{owner: team.Owner, workspaceDir: ws, workspaceDev: dev, workspaceIno: ino}
	cp.storyRefreshMu.Lock()
	if cp.storyRefreshes == nil {
		cp.storyRefreshes = make(map[storyRefreshKey]*storyRefreshOp)
	}
	cp.storyRefreshes[refreshKey] = &storyRefreshOp{
		state: storyRefreshStateFailed, generationOutdated: true,
		draftRevision: changeRevision{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision},
	}
	cp.storyRefreshMu.Unlock()
	wake := "wake-generation:" + string(repair.Candidate.Commit) + ":" + card.ChangeID + ":" + card.RequestRevision
	approval := &genhighbay.ApproveTestRepairPayload{RepairID: repair.RepairID, CandidateCommit: base}
	_, err = cp.ApproveTestRepair(user, approval)
	require.ErrorContains(t, err, "checked candidate changed")
	assert.NotContains(t, service.calls, wake)

	approval.CandidateCommit = repair.Candidate.Commit
	service.wakeErr = errors.New("Chorus unavailable")
	_, err = cp.ApproveTestRepair(user, approval)
	require.ErrorContains(t, err, "project update was applied")
	assert.Equal(t, string(approval.CandidateCommit), adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	assert.Contains(t, service.calls, wake)
	// A restarted server has no in-memory refresh, so the retry must use the
	// target saved before applying the checked commit.
	cp.storyRefreshMu.Lock()
	delete(cp.storyRefreshes, refreshKey)
	cp.storyRefreshMu.Unlock()
	service.wakeErr = nil
	merged, err := cp.ApproveTestRepair(user, approval)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestRepairState("merged"), merged.State)
	assert.Equal(t, 2, strings.Count(strings.Join(service.calls, "\n"), wake))
	assert.Equal(t, string(approval.CandidateCommit), adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	archive, err := os.ReadFile(filepath.Join(module, genpublish.LegacyManifestArchivePath))
	require.NoError(t, err)
	assert.Equal(t, legacyManifest, string(archive))
	commandBytes, err := os.ReadFile(filepath.Join(module, command))
	require.NoError(t, err)
	assert.Equal(t, authoredCommand, string(commandBytes))
	studio, err = cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	assert.Nil(t, studio.GenerationUpdate)
	assert.Equal(t, string(approval.CandidateCommit), *studio.HeadCommit)
	guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerGuide})
	savedRequest, err := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, savedRequest.RepositoryScope)
	assert.Equal(t, approval.CandidateCommit, savedRequest.RepositoryScope.Commit)
	assert.Equal(t, brief.Brief, savedRequest.Brief)
	assert.Equal(t, genhighbay.BriefNextActionKindContinueDesign, savedRequest.NextAction.Action.Kind())
}
