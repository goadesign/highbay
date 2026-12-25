// This file checks what a Legacy cleanup saves when the project server stops
// while its module check runs.
package controlplane

import (
	"context"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLegacyCleanupKeepsAFinishedCheckWhenTheServerStops holds the module
// check's helper in its Go settings read, stops the server there, and lets
// the read fail for its own reason, as on a machine without Go. The finished
// verdict is saved for the same candidate and survives a restart, instead of
// the restart reporting an interrupted check to run again.
func TestLegacyCleanupKeepsAFinishedCheckWhenTheServerStops(t *testing.T) {
	t.Parallel()
	gate := newHelperGate(t)
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod":          "module example.com/service\n\ngo 1.27\n",
		"service.go":      "package service\n",
		"cmd/old/main.go": "package main\nfunc main() {}\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "--", "go.mod", "service.go", "cmd/old/main.go")
	adoptionTestGit(t, repo, "commit", "-m", "Migrated service")
	// The restart below reuses opts, so its helpers get the same settings.
	helper := testCheckHelper(t, checkHelperGoUnavailableEnv+"=1", checkHelperGoSettingsGateEnv+"="+gate.dir)
	opts := Options{
		WorkspaceDir: repo, CardsDir: t.TempDir(), ObserveWorkspace: ObserveLocalWorkspace,
		Team:        &TeamBinding{Owner: "owner", Service: &teamServiceFixture{}},
		CheckHelper: helper, CheckTimeout: time.Minute,
	}
	cp := newControlPlane(t, opts)
	user := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
	_, target, err := cp.inspectAdoption(user)
	require.NoError(t, err)

	// Seed a landed migration whose cleanup candidate is being checked, as
	// CheckLegacyCleanup leaves it.
	cleanup := &legacyCleanupRecord{ID: genhighbay.LegacyCleanupID(newOperationID()), Base: target.Commit, State: "checking"}
	feature := briefRecord{
		ChangeID: "feature", Owner: cp.team.Owner, SubmissionKey: "feature", Brief: "Add a report.",
		Attachments: []briefAttachment{}, SubmittedAt: time.Now().UTC(),
		Delivery: queuedRepositoryDelivery(target.Commit, genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."})),
	}
	feature.Delivery.Strategy = new(genhighbay.RepositoryStrategy("migrate_first"))
	feature.Delivery.Migration = &repositoryMigration{
		Repo: repo, Ref: "refs/heads/main", Target: target, Notice: "sent", Cleanup: cleanup,
	}
	checkout := cleanup.checkout(cp.cards.dir, *feature.Delivery.Migration)
	require.NoError(t, checkout.create(user, string(target.Commit)))
	adoptionTestGit(t, checkout.Directory, "rm", "--quiet", "--", "cmd/old/main.go")
	adoptionTestGit(t, checkout.Directory, "commit", "-m", "Remove the retired command")
	check := repairSetupFailure(newOperationID(), "Checking the selected module.")
	check.State = "running"
	cleanup.Candidate = &genhighbay.LegacyCleanupCandidate{
		Commit:       genhighbay.RepositoryCommit(adoptionTestGit(t, checkout.Directory, "rev-parse", "HEAD")),
		RetiredFiles: []string{"cmd/old/main.go"}, ModuleCheck: check, StoryState: "not_started",
	}
	require.NoError(t, cp.cards.saveBrief(feature, nil))
	migrationID := migrationChangeID(feature)
	require.NoError(t, cp.cards.saveBrief(briefRecord{
		ChangeID: migrationID, Owner: feature.Owner, SubmissionKey: migrationID, Brief: "Migrate the service.",
		Attachments: []briefAttachment{}, SubmittedAt: feature.SubmittedAt,
	}, nil))
	targetID := strings.Repeat("a", 32)
	require.NoError(t, cp.cards.saveProjectBuilds(projectBuilds{Finished: []finishedBuild{{
		Number: 1, ChangeID: migrationID, StartedAt: feature.SubmittedAt,
		Targets: []buildTarget{{ID: targetID, ProjectCommit: string(target.Commit), DesignCommit: string(target.Commit),
			Agreements: []buildAgreement{{ChangeID: migrationID, RequestRevision: strings.Repeat("b", 64)}}, Cause: buildTargetAgreement}},
		Merge: &buildMerge{
			TargetID: targetID, RunID: verifyrun.NewRunID(),
			Landing: &genhighbay.BranchCommit{Branch: "main", HeadCommit: string(target.Commit)},
		},
	}}}))

	go func() {
		select {
		case <-gate.held:
			cp.cancelServer()
			assert.NoError(t, gate.release())
		case <-t.Context().Done():
		}
	}()
	cp.checkLegacyCandidate(cp.serverCtx, jointMigrationAuthorization(feature), verifyrun.Request{})
	// The check ended only after the server stopped: the helper waited at
	// the gate until then. Close below would stop the server either way.
	assert.ErrorIs(t, cp.serverCtx.Err(), context.Canceled)

	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	cp.work.wait(checkWork)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Migration)
	require.NotNil(t, view.Migration.Cleanup)
	reopened := view.Migration.Cleanup
	assert.Equal(t, genhighbay.LegacyCleanupState("working"), reopened.State)
	require.NotNil(t, reopened.Candidate)
	assert.Equal(t, cleanup.Candidate.Commit, reopened.Candidate.Commit)
	assert.Nil(t, reopened.Candidate.StoryRunID)
	saved := reopened.Candidate.ModuleCheck
	assert.Equal(t, check.OpID, saved.OpID)
	assert.Equal(t, "setup_failed", saved.State)
	require.NotNil(t, saved.Message)
	assert.Contains(t, *saved.Message, "go: command not found")
}
