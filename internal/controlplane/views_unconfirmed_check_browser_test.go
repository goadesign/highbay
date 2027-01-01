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
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testmodule"
)

// TestViewsPageConfirmsAnUnconfirmedCheckInARealBrowser opens Discover on a
// new checkout while a dependency check from two days ago still holds the
// slot. Once its outcome is saved the owner can confirm. The script reads the notice
// and its guide by keyboard. Another tab confirms that check while the guide
// is open. A second check, started today, is confirmed by another tab while
// this tab's confirmation is on its way. While a third check waits, the
// owner saves a request, which keeps its commit and choices and neither
// starts a check nor wakes the Architect. The owner then confirms the third
// check from the saved request while its save cannot be flushed: Highbay acts
// on it, and the page keeps the server's answer readable with the focus.
// Reading the workspace keeps the answer. Starting a new check from Discover
// or the saved request leaves that answer behind and shows the new action.
func TestViewsPageConfirmsAnUnconfirmedCheckInARealBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	// The checkout has a Goa design and application code, so Discover offers
	// an adoption choice before running the dependency check.
	const module = "example.com/orders/services/a-very-long-module-path-that-has-to-wrap/inside-the-card"
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, testmodule.Module(t, module, "", map[string]string{
		"app.go":           "package orders\n",
		"design/design.go": "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = API(\"orders\", func() {})\n",
	}))
	require.NoError(t, initCommittedFixtureGit(repo))
	team := &teamServiceFixture{}
	retryCheckGo, bin := newFakeEvaluatorGo(t)
	cp := pageControlPlane(t, Options{
		WorkspaceDir: repo, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: retryCheckGo.checkHelper(t), CheckTimeout: time.Minute,
		Team: &TeamBinding{Owner: pageOwner, Service: team},
	})
	owner := WithPrincipal(t.Context(), Principal{ID: pageOwner, Kind: CallerUser})
	_, earlier, err := cp.inspectAdoption(owner)
	require.NoError(t, err)
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Advance while checking dependencies")
	_, target, err := cp.inspectAdoption(owner)
	require.NoError(t, err)
	retryGo := holdGoCommands(t, retryCheckGo, bin, "list")
	t.Cleanup(retryGo.release)
	var (
		// mu guards lost and current: every check this test lost, and the one
		// that holds the slot.
		mu      sync.Mutex
		lost    []string
		current string
	)
	// holdCheck presents the saved identity of a dependency check that owns
	// the slot. Its active marker remains until the owner confirms the outcome.
	holdCheck := func(checked adoptionTarget, started time.Time, state string) {
		opID := newOperationID()
		markOperationActive(t, filepath.Join(cp.checkWorkDir, opID))
		cp.mu.Lock()
		defer cp.mu.Unlock()
		saved, err := cp.cards.loadAdoption()
		if !assert.NoError(t, err) {
			return
		}
		saved.Dependencies = &adoptionDependencies{
			Target: checked, Policy: cp.moduleFloorPolicy, OpID: opID,
			StartedAt: started.UTC().Truncate(time.Minute), State: state,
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
	holdCheck(earlier, time.Now().Add(-48*time.Hour), "checking")
	first := current

	ps := startPageServer(t, cp)
	ps.act("publish-check-outcome", func() {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		saved, err := cp.cards.loadAdoption()
		if !assert.NoError(t, err) || !assert.NotNil(t, saved.Dependencies) {
			return
		}
		assert.Equal(t, first, saved.Dependencies.OpID)
		assert.NoError(t, cp.saveUnconfirmedDependencyCheck(saved, *saved.Dependencies))
	})
	ps.act("lose-check-today", func() { holdCheck(target, time.Now(), "cleanup_failed") })
	ps.act("lose-check-again", func() { holdCheck(target, time.Now(), "cleanup_failed") })
	// checkSavedRequest reports, under the control plane's lock, that the one
	// request the page saved is kept without a start on the checked-out
	// commit with the default strategy, that holder holds the check slot, and
	// that no Architect was woken.
	checkSavedRequest := func(holder, step string) {
		cp.mu.RLock()
		defer cp.mu.RUnlock()
		entries, err := os.ReadDir(filepath.Join(cp.cards.dir, briefsDirectory))
		if !assert.NoError(t, err) || !assert.Len(t, entries, 1) {
			return
		}
		brief, found, err := cp.cards.loadBriefDirectory(entries[0].Name())
		if !assert.NoError(t, err) || !assert.True(t, found) ||
			!assert.True(t, brief.savedOnly(), step+" keeps the request saved without a start") {
			return
		}
		scope := brief.OriginalSubmission.Scope
		assert.Equal(t, target.Commit, scope.Commit)
		if assert.NotNil(t, scope.Strategy) {
			assert.Equal(t, genhighbay.RepositoryStrategy("adopt_with_request"), *scope.Strategy)
		}
		assert.Equal(t, holder, cp.activeAdoptionBaseline, step+" leaves the check slot to its holder")
		team.mu.Lock()
		defer team.mu.Unlock()
		for _, call := range team.calls {
			assert.NotContains(t, call, "wake", step+" wakes no Architect")
		}
	}
	// Saving the request starts no check: the check that waits for
	// confirmation keeps the slot.
	ps.act("check-saved-request", func() {
		mu.Lock()
		holder := current
		mu.Unlock()
		checkSavedRequest(holder, "saving")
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
	// fail-flush makes the save that confirms the waiting check fail only its
	// folder flush, once, after the new file is in place. Every other save,
	// including any step the confirmation starts, flushes. unflushed counts
	// the failed flushes under the control plane's lock.
	var (
		restoreFlush func()
		unflushed    int
	)
	ps.act("fail-flush", func() {
		mu.Lock()
		opID := current
		mu.Unlock()
		failed := false
		restoreFlush = failAdoptionFlushes(t, cp, func(saved savedAdoption) bool {
			confirmed := !failed && saved.Dependencies != nil && saved.Dependencies.OpID == opID &&
				saved.Dependencies.State == "failed"
			if confirmed {
				failed = true
				unflushed++
			}
			return confirmed
		})
	})
	ps.act("restore-flush", func() { restoreFlush() })
	// The unflushed confirmation still freed the slot, only the person's
	// retry starts the dependency check again, and the request stays saved.
	ps.act("check-request-after-confirm", func() {
		cp.work.wait(checkWork)
		checkSavedRequest("", "an unflushed confirmation")
		cp.mu.RLock()
		defer cp.mu.RUnlock()
		assert.Equal(t, 1, unflushed, "only the confirmation's own save fails its flush")
	})
	// The actual retry reaches Go with a new operation on the same saved
	// checkout. Holding Go lets the browser read the running state.
	ps.act("check-retry-running", func() {
		select {
		case <-retryGo.arrived:
		case <-time.After(10 * time.Second):
			t.Error("the retry did not start its dependency check")
			return
		}
		cp.mu.RLock()
		defer cp.mu.RUnlock()
		saved, err := cp.cards.loadAdoption()
		if !assert.NoError(t, err) || !assert.NotNil(t, saved.Dependencies) {
			return
		}
		assert.Equal(t, "checking", saved.Dependencies.State)
		assert.Equal(t, target.Commit, saved.Dependencies.Target.Commit)
		assert.Equal(t, saved.Dependencies.OpID, cp.activeAdoptionBaseline)
		mu.Lock()
		defer mu.Unlock()
		assert.NotContains(t, lost, saved.Dependencies.OpID)
		assert.Equal(t, 2, unflushed)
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
		"waiting_check_commit": earlier.Commit, "waiting_check_module": earlier.Module,
		// The notice names the check by its typed fields only.
		"forbidden_text": []string{cp.checkWorkDir, first, "check-work", "mod download", "-modfile"},
		// The answer to the unflushed confirmation names neither the cards
		// folder nor the flush's own error.
		"unflushed_forbidden_text": []string{cp.cards.dir, syscall.EIO.Error()},
		"capture_directory":        os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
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
	require.Len(t, ops, 4)
	for _, opID := range ops {
		assert.NoFileExists(t, filepath.Join(cp.checkWorkDir, opID, activeCheckFile), "each confirmation that reached the server removed its marker")
	}
}
