// This file checks that reopening Discover keeps evidence on the same volume.
package controlplane

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAdoptionReopensOnRenumberedVolume covers a saved passing baseline and
// confirms that reading it never writes a new identity to disk.
func TestAdoptionReopensOnRenumberedVolume(t *testing.T) {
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
