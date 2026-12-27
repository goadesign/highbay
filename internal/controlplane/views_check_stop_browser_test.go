//go:build browser && (darwin || linux)

// This test stops and restarts first-use baseline tests from Discover in a
// real browser.
package controlplane

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestViewsPageStopsAndRestartsBaselineTestsInARealBrowser runs the baseline
// through the real check helper and waits for its held dependency download.
// The script stops the tests with the keyboard and reloads. It stops a second
// commit's tests, restarts them from the keyboard on Discover and stops them
// again, and checks out the first commit again, where it saves a
// request. It opens that request with the second commit checked out and
// restarts that commit's tests there; they pass, and the request stays saved
// for the first commit, unsent. It returns to the first commit. Its Restart
// reaches the server after another tab restarted the tests, and a stop is
// shown while the server ends the download. A last Stop reaches the server
// after the restarted tests passed. The saved request stays saved until the
// person starts it, and then reaches the Architect once.
func TestViewsPageStopsAndRestartsBaselineTestsInARealBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	repo := realTempDir(t)
	writeTree(t, repo, map[string]string{
		"go.mod":  "module example.com/orders\n\ngo 1.27\n",
		"main.go": "package main\n\nfunc main() {}\n",
	})
	require.NoError(t, initCommittedFixtureGit(repo))
	first := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	branch := adoptionTestGit(t, repo, "symbolic-ref", "--short", "HEAD")
	fake := newFakeCheckGo(t)
	var (
		// hold keeps each download running until passed closes or the
		// check's context ends.
		hold atomic.Bool
		// downloads counts the dependency downloads the checks started.
		downloads atomic.Int64
	)
	hold.Store(true)
	passed := make(chan struct{})
	downloadStarted := make(chan struct{})
	fake.setBeforeRun(func(ctx context.Context, command string) {
		if command != "mod" {
			return
		}
		if downloads.Add(1) == 1 {
			close(downloadStarted)
		}
		if hold.Load() {
			select {
			case <-ctx.Done():
			case <-passed:
			}
		}
	})
	team := &teamServiceFixture{}
	cp := pageControlPlane(t, Options{
		WorkspaceDir: repo, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: fake.checkHelper(t), CheckTimeout: time.Minute,
		Team: &TeamBinding{Owner: pageOwner, Service: team},
	})
	owner := WithPrincipal(t.Context(), Principal{ID: pageOwner, Kind: CallerUser})
	ps := startPageServer(t, cp)
	ps.act("wait-download-start", func() {
		select {
		case <-downloadStarted:
		case <-t.Context().Done():
		case <-time.After(15 * time.Second):
			t.Error("the baseline did not reach its held dependency download")
		}
	})
	var (
		// mu guards the fields below.
		mu sync.Mutex
		// withheld ends the check whose stop stop-window saved.
		withheld context.CancelCauseFunc
		// held is the key of the page request a gate holds.
		held string
		// returned is the download count when the first commit was checked
		// out again.
		returned int64
	)
	// stoppedOp names the stop of the checked-out commit's tests.
	stoppedOp := func() string {
		_, target, err := cp.inspectAdoption(owner)
		if !assert.NoError(t, err) {
			return ""
		}
		cp.mu.RLock()
		defer cp.mu.RUnlock()
		saved, err := cp.cards.loadAdoption()
		if !assert.NoError(t, err) {
			return ""
		}
		entry, stopped := cp.stoppedCheckOf(saved, target)
		assert.True(t, stopped, "the checked-out commit's tests are stopped")
		return entry.OpID
	}
	// savedRequest reads the change ID and delivery of the one request the
	// page saved.
	savedRequest := func() (briefRecord, bool) {
		cp.mu.RLock()
		defer cp.mu.RUnlock()
		entries, err := os.ReadDir(filepath.Join(cp.cards.dir, briefsDirectory))
		if !assert.NoError(t, err) || !assert.Len(t, entries, 1) {
			return briefRecord{}, false
		}
		brief, found, err := cp.cards.loadBriefDirectory(entries[0].Name())
		return brief, assert.NoError(t, err) && assert.True(t, found)
	}
	// wakes counts the Architect notices for change and fails on any other.
	wakes := func(change string) int {
		team.mu.Lock()
		defer team.mu.Unlock()
		count := 0
		for _, call := range team.calls {
			if call == "wake:"+change {
				count++
			} else {
				assert.NotContains(t, call, "wake", "only the saved request's notice")
			}
		}
		return count
	}
	gate := func(key string) {
		mu.Lock()
		held = key
		mu.Unlock()
		ps.mu.Lock()
		defer ps.mu.Unlock()
		ps.gates[key] = newPageGate(false)
	}
	reached := func() {
		mu.Lock()
		key := held
		mu.Unlock()
		ps.mu.Lock()
		reached := ps.gates[key].reached
		ps.mu.Unlock()
		select {
		case <-reached:
		case <-time.After(10 * time.Second):
			t.Errorf("the page's %s did not reach the server", key)
		}
	}
	release := func() {
		mu.Lock()
		key := held
		mu.Unlock()
		ps.mu.Lock()
		open := ps.gates[key].open
		delete(ps.gates, key)
		ps.mu.Unlock()
		close(open)
	}

	ps.act("advance", func() {
		adoptionTestGit(t, repo, "checkout", "-q", "-b", "next")
		adoptionTestGit(t, repo, "commit", "-q", "--allow-empty", "-m", "Advance to the next commit")
	})
	ps.act("revisit", func() {
		adoptionTestGit(t, repo, "checkout", "-q", "next")
	})
	// pass-next lets the second commit's restarted tests download at once.
	ps.act("pass-next", func() { hold.Store(false) })
	// wait-next-passed waits for the second commit's tests to pass, then
	// holds the next downloads again.
	ps.act("wait-next-passed", func() {
		defer hold.Store(true)
		assert.Eventually(t, func() bool {
			cp.mu.RLock()
			defer cp.mu.RUnlock()
			saved, err := cp.cards.loadAdoption()
			return err == nil && saved.Baseline != nil && saved.Baseline.Commit != first && saved.Baseline.State == "passed"
		}, 15*time.Second, 20*time.Millisecond, "the second commit's restarted tests pass")
		cp.work.wait(checkWork)
	})
	ps.act("return", func() {
		adoptionTestGit(t, repo, "checkout", "-q", branch)
		mu.Lock()
		defer mu.Unlock()
		returned = downloads.Load()
	})
	ps.act("check-no-run", func() {
		mu.Lock()
		before := returned
		mu.Unlock()
		assert.Equal(t, before, downloads.Load(), "the stopped commit ran no Go after it was checked out")
		cp.mu.RLock()
		defer cp.mu.RUnlock()
		assert.Empty(t, cp.activeAdoptionBaseline, "the stopped commit started no check")
	})
	// The one request the page saved keeps the stopped commit and the default
	// strategy without authorizing anything: it neither starts a check nor
	// wakes the Architect, even once the restarted tests pass.
	ps.act("check-saved-request", func() {
		brief, found := savedRequest()
		if !found || !assert.True(t, brief.savedOnly(), "the page saved the request without starting it") {
			return
		}
		scope := brief.OriginalSubmission.Scope
		assert.Equal(t, first, scope.Commit)
		if assert.NotNil(t, scope.Strategy) {
			assert.Equal(t, genhighbay.RepositoryStrategy("adopt_with_request"), *scope.Strategy)
		}
		assert.Zero(t, wakes(brief.ChangeID), "saving wakes no Architect")
		cp.mu.RLock()
		defer cp.mu.RUnlock()
		assert.Empty(t, cp.activeAdoptionBaseline, "saving starts no check")
	})
	ps.act("hold-restart", func() {
		gate("POST /workspace/adoption/checks/" + stoppedOp() + "/retry")
	})
	ps.act("wait-restart-held", reached)
	// Another tab restarts the tests while this page's Restart is on its way.
	ps.act("restart-elsewhere", func() {
		op := stoppedOp()
		assert.NoError(t, cp.RetryRepositoryCheck(owner, &genhighbay.RetryRepositoryCheckPayload{OpID: op}))
	})
	ps.act("release-restart", release)
	// stop-window saves the owner's stop but withholds its cancel until
	// end-stop-window: the state a long download shows until its commands
	// return.
	ps.act("stop-window", func() {
		cp.mu.Lock()
		op, cancel := cp.activeAdoptionBaseline, cp.stopActiveCheck
		cp.stopActiveCheck = func(error) {}
		cp.mu.Unlock()
		mu.Lock()
		withheld = cancel
		mu.Unlock()
		assert.NoError(t, cp.StopRepositoryCheck(owner, &genhighbay.StopRepositoryCheckPayload{OpID: op}))
	})
	ps.act("end-stop-window", func() {
		mu.Lock()
		cancel := withheld
		withheld = nil
		mu.Unlock()
		cancel(errCheckStoppedByOwner)
	})
	ps.act("hold-stop", func() {
		cp.mu.RLock()
		op := cp.activeAdoptionBaseline
		cp.mu.RUnlock()
		gate("POST /workspace/adoption/checks/" + op + "/stop")
	})
	ps.act("wait-stop-held", reached)
	// The download ends and the restarted tests pass. The saved request has
	// waited through every stop and restart.
	ps.act("pass-download", func() {
		brief, _ := savedRequest()
		assert.Zero(t, wakes(brief.ChangeID), "the saved request waited through every stop and restart")
		hold.Store(false)
		close(passed)
	})
	ps.act("wait-passed", func() {
		cp.work.wait(checkWork)
		cp.mu.RLock()
		defer cp.mu.RUnlock()
		saved, err := cp.cards.loadAdoption()
		if assert.NoError(t, err) && assert.NotNil(t, saved.Baseline) {
			assert.Equal(t, "passed", saved.Baseline.State)
			assert.Equal(t, first, saved.Baseline.Commit)
		}
	})
	ps.act("release-stop", release)
	// The person's Start sends the request to the Architect once. Start answers
	// once the delivery is saved and sends the notice as background work.
	ps.act("check-delivered", func() {
		brief, found := savedRequest()
		if !found || !assert.NotNil(t, brief.Delivery, "the person's start authorized the request") {
			return
		}
		assert.Equal(t, "sent", brief.Delivery.State, "the page showed the request as sent")
		assert.Equal(t, 1, wakes(brief.ChangeID), "the request reaches the Architect once, after the person starts it")
	})

	devtools, stop := startMilestoneBrowser(t)
	defer stop()
	raw, err := json.Marshal(map[string]any{
		"devtools": devtools, "origin": ps.server.URL, "link": pageLink,
		"repository_check_stop": true,
		"capture_directory":     os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	require.NoError(t, err)
	input := filepath.Join(t.TempDir(), "check-stop.json")
	require.NoError(t, os.WriteFile(input, raw, 0o600))
	ctx, cancelRun := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancelRun()
	output, err := exec.CommandContext(ctx, node, "../../ui/testing/browser_harness.cjs", input).CombinedOutput()
	require.NoError(t, err, "%s", output)
	t.Logf("browser facts: %s", strings.TrimSpace(string(output)))
	cp.work.wait(checkWork)
	saved, err := cp.cards.loadAdoption()
	require.NoError(t, err)
	require.NotNil(t, saved.Baseline)
	assert.Equal(t, "passed", saved.Baseline.State, "the late Stop left the passed result in place")
	assert.Empty(t, saved.Stopped, "the second commit's restart and the late Stop leave no commit stopped")
}
