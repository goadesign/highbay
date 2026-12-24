// This file checks that reopening Discover keeps evidence on the same volume.
package controlplane

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAdoptionReopensOnRenumberedVolume covers a saved passing baseline and
// confirms that reading it never writes a new identity to disk.
func TestAdoptionReopensOnRenumberedVolume(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod":  "module example.com/shop\n",
		"main.go": "package main\nfunc main() {}\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "main.go")
	adoptionTestGit(t, repo, "commit", "-m", "Starting Go module")
	opts := Options{WorkspaceDir: repo, ObserveWorkspace: ObserveLocalWorkspace}
	setup := newControlPlane(t, opts)
	volume := setup.initialWorkspaceVolumeID
	if volume == "" {
		t.Skip("APFS volume identity is required to simulate a device change")
	}
	_, live, err := setup.inspectAdoption(t.Context())
	require.NoError(t, err)
	opts.CardsDir = setup.cards.dir
	require.NoError(t, setup.Close())

	for _, tc := range []struct {
		name   string
		device uint64
		volume string
		state  string
		next   genhighbay.WorkspaceNextAction
	}{
		{"same volume changed device", live.Device + 1, volume, "passed", "send_request"},
		{"other volume same device", live.Device, "apfs:112233445566778899aabbccddeeff00", "passed", "run_baseline"},
		{"legacy same device", live.Device, "", "passed", "send_request"},
		{"legacy changed device", live.Device + 1, "", "passed", "run_baseline"},
		{"same volume failed recheck", live.Device + 1, volume, "setup_failed", "run_baseline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const opID = "b00b2ce3b1d64f0f904017e37a17d153"
			stored := live
			stored.Device = tc.device
			// Write the stored shape directly so the same fixture exercises older
			// binaries and can simulate st_dev reassignment without remounting.
			raw, err := json.Marshal(struct {
				Baseline *genhighbay.BaselineCheck `json:"baseline"`
				Scan     importScanOutcome         `json:"import_scan"`
				Target   struct {
					adoptionTarget
					Volume string `json:"volume_id,omitempty"`
				} `json:"baseline_target"`
			}{
				Scan: noServiceDesign,
				Baseline: &genhighbay.BaselineCheck{
					OpID: opID, Commit: live.Commit, ModulePath: live.Module, State: tc.state,
				},
				Target: struct {
					adoptionTarget
					Volume string `json:"volume_id,omitempty"`
				}{stored, tc.volume},
			})
			require.NoError(t, err)
			path := filepath.Join(opts.CardsDir, adoptionFile)
			require.NoError(t, os.WriteFile(path, raw, 0o600))
			// Make the persisted device number differ independently of the live root.
			t.Logf("saved device %d; live device %d", tc.device, live.Device)
			reopened := newControlPlane(t, opts)
			user := WithPrincipal(t.Context(), Principal{ID: reopened.team.Owner, Kind: CallerUser})
			overview, err := reopened.GetWorkspace(user)
			require.NoError(t, err)
			require.NotNil(t, overview.Adoption)
			require.NotNil(t, overview.Adoption.Baseline)
			assert.Equal(t, tc.next, overview.Adoption.NextAction)
			assert.Equal(t, opID, overview.Adoption.Baseline.OpID)
			assert.Equal(t, tc.state, overview.Adoption.Baseline.State)
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, raw, after)
		})
	}
}

// TestRepairRecoveryCanBeDiscarded checks the startup identity gate and the
// cancellation path that waits for preparation while holding the workspace.
func TestRepairRecoveryCanBeDiscarded(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod":  "module example.com/shop\n",
		"main.go": "package main\nfunc main() {}\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "main.go")
	adoptionTestGit(t, repo, "commit", "-m", "Starting Go module")
	opts := Options{WorkspaceDir: repo, ObserveWorkspace: ObserveLocalWorkspace}
	cp := newControlPlane(t, opts)
	_, target, err := cp.inspectAdoption(t.Context())
	require.NoError(t, err)
	repair := testRepairRecord{
		ID: genhighbay.TestRepairID(newOperationID()), Repo: repo, Target: target,
		TargetRef: "refs/heads/main", State: "preparing",
		Baseline: &genhighbay.BaselineCheck{
			OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "tests_failed",
		},
	}

	// An old record without proof of the previous volume cannot start a worker.
	unproven := repair
	unproven.Target.Device++
	unproven.Target.VolumeID = ""
	require.NoError(t, cp.cards.saveTestRepair(unproven))
	cp.resumeTestRepair()
	cp.work.wait(checkWork)
	stopped, found, err := cp.cards.loadTestRepair()
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, genhighbay.TestRepairState("setup_failed"), stopped.State)
	assert.Contains(t, stopped.Message, "Discard the isolated repair in Discover")
	assert.NoDirExists(t, stopped.worktree(cp.cards.dir))
	user := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
	checkout := unproven.checkout(cp.cards.dir)
	message, err := cp.discardRepositoryCheckout(user, checkout, unproven.Target)
	require.NoError(t, err)
	assert.Empty(t, message, "Discard must not report keeping a branch it did not find")
	// The replacement repository can contain a ref with the same name. With no
	// linked worktree to establish ownership, Discard must leave that ref alone.
	branch := checkout.Branch
	adoptionTestGit(t, repo, "branch", "--", branch, string(target.Commit))
	discarded, err := cp.DiscardTestRepair(user, &genhighbay.DiscardTestRepairPayload{RepairID: unproven.ID})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestRepairState("discarded"), discarded.State)
	require.NotNil(t, discarded.Message)
	assert.Contains(t, *discarded.Message, branch)
	assert.Equal(t, string(target.Commit), adoptionTestGit(t, repo, "rev-parse", "refs/heads/"+branch))

	// The actual private worktree and its registered branch still establish
	// ownership even if the workspace's old device number cannot be verified.
	linked := unproven
	linked.ID = genhighbay.TestRepairID(newOperationID())
	linked.State = "discarding"
	checkout = linked.checkout(cp.cards.dir)
	require.NoError(t, checkout.create(t.Context(), string(target.Commit)))
	require.NoError(t, cp.cards.saveTestRepair(linked))
	cp.resumeTestRepair()
	cp.work.wait(checkWork)
	settled, found, err := cp.cards.loadTestRepair()
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, genhighbay.TestRepairState("discarded"), settled.State)
	assert.Empty(t, settled.Message)
	assert.NoDirExists(t, checkout.Directory)
	assert.Empty(t, adoptionTestGit(t, repo, "branch", "--list", checkout.Branch))

	// Block the accepted worker at preparation until Discard cancels it.
	// Discard holds workspaceMu while it waits for the worker to finish.
	repair.ID = genhighbay.TestRepairID(newOperationID())
	require.NoError(t, cp.cards.saveTestRepair(repair))
	entered := make(chan struct{})
	cp.mu.Lock()
	cp.startRepositoryWork(t.Context(), string(repair.ID), func(ctx context.Context) {
		close(entered)
		<-ctx.Done()
		cp.prepareTestRepair(ctx, repair)
	})
	cp.mu.Unlock()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the repair worker did not reach preparation")
	}
	discarded, err = cp.DiscardTestRepair(user, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestRepairState("discarded"), discarded.State)
	assert.NoDirExists(t, repair.worktree(cp.cards.dir))
}
