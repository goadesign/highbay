//go:build browser && (darwin || linux)

// This test asks the owner to confirm, in a real browser, that the commands
// of a check Highbay lost track of ended.
package controlplane

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestViewsPageConfirmsAnUnconfirmedCheckInARealBrowser opens Discover on a
// plain Go module with a long module path while a dependency check from two
// days ago waits for the owner's confirmation. The script reads the notice
// and its guide by keyboard. Another tab confirms that check while the guide
// is open. A second check, started today, is confirmed by another tab while
// this tab's confirmation is on its way. While a third check waits, the
// owner saves a request, which keeps its commit and choices and neither
// starts a check nor wakes the Architect.
func TestViewsPageConfirmsAnUnconfirmedCheckInARealBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	const module = "example.com/orders/services/a-very-long-module-path-that-has-to-wrap/inside-the-card"
	repo := realTempDir(t)
	writeTree(t, repo, map[string]string{
		"go.mod":  "module " + module + "\n\ngo 1.27\n",
		"main.go": "package main\n\nfunc main() {}\n",
	})
	require.NoError(t, initCommittedFixtureGit(repo))
	team := &teamServiceFixture{}
	cp := pageControlPlane(t, Options{
		WorkspaceDir: repo, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
		Team: &TeamBinding{Owner: pageOwner, Service: team},
	})
	owner := WithPrincipal(t.Context(), Principal{ID: pageOwner, Kind: CallerUser})
	_, target, err := cp.inspectAdoption(owner)
	require.NoError(t, err)
	var (
		// mu guards lost and current: every check this test lost, and the one
		// that holds the slot.
		mu      sync.Mutex
		lost    []string
		current string
	)
	// loseCheck saves a dependency check that started at started and left its
	// active marker, as when its helper was killed, so it holds the slot.
	loseCheck := func(started time.Time) {
		opID := newOperationID()
		markOperationActive(t, filepath.Join(cp.checkWorkDir, opID))
		cp.mu.Lock()
		defer cp.mu.Unlock()
		saved, err := cp.cards.loadAdoption()
		if !assert.NoError(t, err) {
			return
		}
		saved.Dependencies = &adoptionDependencies{
			Target: target, Policy: cp.moduleFloorPolicy, OpID: opID,
			StartedAt: started.UTC().Truncate(time.Minute), State: "cleanup_failed",
		}
		if !assert.NoError(t, cp.cards.saveAdoption(saved)) {
			return
		}
		cp.activeAdoptionBaseline = opID
		mu.Lock()
		lost = append(lost, opID)
		current = opID
		mu.Unlock()
	}
	held := func() string {
		mu.Lock()
		defer mu.Unlock()
		return "POST /workspace/adoption/checks/" + current + "/confirm-stopped"
	}
	loseCheck(time.Now().Add(-48 * time.Hour))
	first := current

	ps := startPageServer(t, cp)
	ps.act("lose-check-today", func() { loseCheck(time.Now()) })
	ps.act("lose-check-again", func() { loseCheck(time.Now()) })
	// The one request the page saved waits on the checked-out commit with the
	// default strategy; the check that waits for confirmation keeps the slot.
	ps.act("check-saved-request", func() {
		cp.mu.RLock()
		defer cp.mu.RUnlock()
		entries, err := os.ReadDir(filepath.Join(cp.cards.dir, briefsDirectory))
		if !assert.NoError(t, err) || !assert.Len(t, entries, 1) {
			return
		}
		brief, found, err := cp.cards.loadBriefDirectory(entries[0].Name())
		if !assert.NoError(t, err) || !assert.True(t, found) || !assert.NotNil(t, brief.Delivery) {
			return
		}
		assert.Equal(t, target.Commit, brief.Delivery.Commit)
		assert.Equal(t, "queued", brief.Delivery.State)
		if assert.NotNil(t, brief.Delivery.Strategy) {
			assert.Equal(t, genhighbay.RepositoryStrategy("adopt_with_request"), *brief.Delivery.Strategy)
		}
		mu.Lock()
		holder := current
		mu.Unlock()
		assert.Equal(t, holder, cp.activeAdoptionBaseline, "saving starts no check")
		team.mu.Lock()
		defer team.mu.Unlock()
		for _, call := range team.calls {
			assert.NotContains(t, call, "wake", "saving wakes no Architect")
		}
	})
	ps.act("confirm-elsewhere", func() {
		mu.Lock()
		opID := current
		mu.Unlock()
		assert.NoError(t, cp.ConfirmCheckStopped(owner, &genhighbay.ConfirmCheckStoppedPayload{OpID: opID}))
	})
	ps.act("hold-confirm", func() {
		ps.mu.Lock()
		defer ps.mu.Unlock()
		ps.gates[held()] = newPageGate(false)
	})
	ps.act("wait-confirm-held", func() {
		ps.mu.Lock()
		gate := ps.gates[held()]
		ps.mu.Unlock()
		select {
		case <-gate.reached:
		case <-time.After(10 * time.Second):
			t.Error("the page's confirmation did not reach the server")
		}
	})
	ps.act("release-confirm", func() {
		key := held()
		ps.mu.Lock()
		gate := ps.gates[key]
		delete(ps.gates, key)
		ps.mu.Unlock()
		close(gate.open)
	})
	devtools, stop := startMilestoneBrowser(t)
	defer stop()
	raw, err := json.Marshal(map[string]any{
		"devtools": devtools, "origin": ps.server.URL, "link": pageLink, "unconfirmed_check": true,
		// The notice names the check by its typed fields only.
		"forbidden_text":    []string{cp.checkWorkDir, first, "check-work", "mod download", "-modfile"},
		"capture_directory": os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	require.NoError(t, err)
	input := filepath.Join(t.TempDir(), "unconfirmed-check.json")
	require.NoError(t, os.WriteFile(input, raw, 0o600))
	ctx, cancelRun := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancelRun()
	output, err := exec.CommandContext(ctx, node, "../../ui/testing/browser_harness.cjs", input).CombinedOutput()
	require.NoError(t, err, "%s", output)
	mu.Lock()
	ops := slices.Clone(lost)
	mu.Unlock()
	require.Len(t, ops, 3)
	for _, opID := range ops[:2] {
		assert.NoFileExists(t, filepath.Join(cp.checkWorkDir, opID, activeCheckFile), "each confirmation that reached the server removed its marker")
	}
	assert.FileExists(t, filepath.Join(cp.checkWorkDir, ops[2], activeCheckFile), "the check still waiting keeps its marker")
}
