// This file checks the outcome a baseline check saves when the project server
// stops while the check helper reads the Go settings.
package controlplane

import (
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBaselineKeepsAMissingGoWhenTheServerStops holds the helper in its Go
// settings read, stops the server, and reads the saved baseline. A read the
// stop ended is an interruption. A read that failed for its own reason, as on
// a machine without Go, is a setup failure that names that reason, although
// the server stopped before the outcome was saved.
func TestBaselineKeepsAMissingGoWhenTheServerStops(t *testing.T) {
	for _, tc := range []struct {
		// name is how the Go settings read ends.
		name string
		// unavailable makes the read fail for its own reason.
		unavailable bool
		// state is the saved baseline state.
		state string
	}{
		{"ended by the stop", false, "interrupted"},
		{"Go unavailable", true, "setup_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unavailable {
				t.Setenv(checkHelperGoUnavailableEnv, "1")
			}
			gate := newHelperGate(t, checkHelperGoSettingsGateEnv)
			repo := realTempDir(t)
			writeTree(t, repo, map[string]string{
				"go.mod":                   "module example.com/shop\n\ngo 1.27\n",
				"main.go":                  "package main\nfunc main() {}\n",
				"gen/highbay_imports.json": shopInventoryFixture,
				"services/shop/shop.go":    "package shop\n",
			})
			adoptionTestGit(t, repo, "init", "--initial-branch=main")
			adoptionTestGit(t, repo, "add", ".")
			adoptionTestGit(t, repo, "commit", "-m", "Existing service")
			team := testTeamBinding()
			cp := newControlPlane(t, Options{
				CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
				CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
			})
			go func() {
				select {
				case <-gate.held:
					cp.cancelServer()
					assert.NoError(t, gate.release())
				case <-t.Context().Done():
				}
			}()
			user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
			commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
			_, err := cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: commit})
			require.NoError(t, err)
			cp.work.wait(checkWork)
			saved, err := cp.cards.loadAdoption()
			require.NoError(t, err)
			require.NotNil(t, saved.Baseline)
			assert.Equal(t, tc.state, saved.Baseline.State)
			require.NotNil(t, saved.Baseline.Message)
			if tc.unavailable {
				assert.Contains(t, *saved.Baseline.Message, "go: command not found")
			} else {
				assert.Contains(t, *saved.Baseline.Message, "check was canceled while reading the local Go settings")
			}
		})
	}
}
