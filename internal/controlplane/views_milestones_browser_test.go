//go:build browser && (darwin || linux)

// This file renders the milestone rows the control plane derives from saved
// state in a real Chromium browser: accepted tests with no Tester report, a
// passed Builder slice check beside a running verification, a submitted
// Skeptic review, and verification attempt transitions replacing the row.
package controlplane

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// milestoneBrowserFacts mirrors the milestones scenario's harness facts.
type milestoneBrowserFacts struct {
	// Browser is the harness's browser identification.
	Browser struct {
		Product   string `json:"product"`
		Protocol  string `json:"protocol"`
		UserAgent string `json:"user_agent"`
	} `json:"browser"`
	// Milestones reports which rendered rows the scenario observed.
	Milestones struct {
		TestsAccepted            bool `json:"tests_accepted"`
		SliceCheckPassed         bool `json:"slice_check_passed"`
		VerificationRunning      bool `json:"verification_running"`
		VerificationFailed       bool `json:"verification_failed"`
		VerificationRunningAgain bool `json:"verification_running_again"`
		ReviewSubmitted          bool `json:"review_submitted"`
		SkepticNoStatus          bool `json:"skeptic_no_status"`
		SkepticTerminalAndRead   bool `json:"skeptic_terminal_and_read"`
	} `json:"milestones"`
}

// TestViewsPageMilestonesInARealBrowser seeds saved build, run, and review
// state in the control plane, serves the real page, and captures the derived
// milestone rows in Activity and on the Build stage across viewports.
func TestViewsPageMilestonesInARealBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	devtools, stopBrowser := startMilestoneBrowser(t)
	defer stopBrowser()
	harness, err := filepath.Abs("../../ui/testing/browser_harness.cjs")
	require.NoError(t, err)

	runsDir := t.TempDir()
	team := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{}}
	cp := newBuildControlPlane(t, Options{
		Team:            &TeamBinding{Owner: pageOwner, Service: team},
		RunsDir:         runsDir,
		WrittenTestRuns: &WrittenTestRuns{ReportDir: t.TempDir(), Timeout: time.Minute},
	})
	cp.changesWait = 400 * time.Millisecond
	cp.changesPoll = 20 * time.Millisecond

	card := buildableChange(t, cp, "chg")
	builderActivity := "Building the shop service"
	// The Skeptic reviewed a second change whose proposal still awaits the
	// person's confirmation. Its last saved report predates the submission
	// (one step still in progress); the completed review retires that
	// checklist in the workspace read. The terminal still reports a live
	// turn after submission, while the workspace shows the completed review.
	reviewChange := saveProposedCardFixture(t, cp, "alice@example.com", "chg-review",
		"Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant."))
	reviewChangeID := reviewChange.ChangeID
	reviewRecord := loadMetadataRecord(t, cp, reviewChangeID)
	reviewRecord.skepticStatus = skepticStatusReviewed
	if reviewRecord.proposed != nil {
		reviewRecord.proposed.skepticStatus = skepticStatusReviewed
	}
	saveMetadataRecord(t, cp, reviewRecord)
	skepticActivity := "Reviewing the refund design"
	skepticProgress := &genhighbay.TeamRoleProgress{
		ChangeID: &reviewChangeID, Stage: "reviewing", Headline: "Reviewing the refund design",
		Steps:     []*genhighbay.ProgressStep{{Title: "Review the design", Status: "in_progress"}},
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	team.snapshot.Roles = []*genhighbay.TeamRoleState{
		{Role: "guide", Handle: "guide-1", Availability: "unknown", State: "working", Attention: "none", Assignment: "no_work"},
		{
			Role: "skeptic", Handle: "skeptic-1", Availability: "running", State: "working",
			Attention: "none", Assignment: "no_work", HasTerminal: true, TerminalManaged: true,
			ActiveChangeID: &reviewChangeID, Activity: &skepticActivity, ObservedActivity: new("Working"),
			Progress: skepticProgress, ChannelReadSeq: new(1),
		},
		{Role: "builder", Handle: "builder-1", Availability: "unknown", State: "working", Attention: "none", Assignment: "nothing_owed", Activity: &builderActivity},
		{Role: "test_writer", Handle: "tester-1", Availability: "unknown", State: "working", Attention: "none", Assignment: "nothing_owed"},
	}
	followUp := &genhighbay.TeamMessage{
		ID: fixtureTeamChannel + ":1", Target: fixtureTeamChannel, Seq: 1, Sender: "you", SenderRole: "you",
		Text: "What would make the refund design safe to retry?", SentAtMs: time.Now().UnixMilli(),
		Recipient: genhighbay.NewMessageRecipientOne("skeptic-1"), Mentions: []*genhighbay.TeamMessageMention{},
	}
	team.snapshot.RecentMessages = []*genhighbay.TeamMessage{followUp}
	team.conversation.Messages = team.snapshot.RecentMessages

	build := fixtureOpenBuild(t, cp, card, buildRolesBuilderAndTestWriter)
	build.WorkerSlots[0].Handle = "builder-1"
	build.Slices[0].WorkerHandle = "builder-1"
	build.Slices[0].LastCheckPassed = new(true)
	cp.mu.Lock()
	require.NoError(t, cp.cards.saveOpenBuild(build))
	cp.mu.Unlock()

	commit := strings.Repeat("3", 40)
	saveListedTestState(t, cp, card.ChangeID, testsAccepted, commit)

	loaded, story := checkedBaseStoryFixture(t, cp)
	targetID := loaded.Targets[len(loaded.Targets)-1].ID
	team.observedWork = map[string]ObservedWorkspaceWork{
		"builder-1": {AssignedTarget: genhighbay.BuildTargetID(targetID)},
		"tester-1":  {AssignedTarget: genhighbay.BuildTargetID(targetID)},
	}
	spec := reportSpec{
		SuiteID: "orders_acceptance", SuiteCommit: commit,
		Environment: "sim", Artifacts: map[string]string{"orders": strings.Repeat("a", 64)},
	}
	failedReport := failingReport(t, card.RequestRevision, loaded.AssembledCommit, spec)
	runRequest := func(runID string, accepted time.Time) verifyrun.Request {
		return verifyrun.Request{
			RunID: runID, Owner: pageOwner, ChangeID: card.ChangeID,
			AcceptedAt: accepted, Timeout: time.Minute,
			StoryContext: story,
			Plan: verify.Plan{
				CandidateCommit: loaded.AssembledCommit, RequestRevision: card.RequestRevision,
				BaseCommit:  loaded.testsBaseCommit(),
				SuiteCommit: commit, Tests: verify.TestsWritten,
				ReportDir: filepath.Join(runsDir, "reports"),
				WorkDir:   filepath.Join(runsDir, runID, "work"),
			},
		}
	}
	attempt1ID := strings.Repeat("1", 32)
	attempt2ID := strings.Repeat("2", 32)
	attempt3ID := strings.Repeat("4", 32)

	var heldMu sync.Mutex
	held := writeMilestoneRun(t, runsDir, attempt1ID,
		runRequest(attempt1ID, loaded.StartedAt.Add(time.Minute)), nil)
	releaseHeld := func() {
		heldMu.Lock()
		defer heldMu.Unlock()
		releaseMilestoneRun(t, held)
		held = nil
	}
	t.Cleanup(func() {
		heldMu.Lock()
		defer heldMu.Unlock()
		if held != nil {
			_ = syscall.Flock(int(held.Fd()), syscall.LOCK_UN)
			_ = held.Close()
		}
	})

	ps := startPageServer(t, cp)
	ps.act("milestone-attempt-failed", func() {
		releaseHeld()
		writeMilestoneRun(t, runsDir, attempt2ID,
			runRequest(attempt2ID, loaded.StartedAt.Add(2*time.Minute)), &failedReport)
	})
	ps.act("milestone-attempt-running", func() {
		heldMu.Lock()
		defer heldMu.Unlock()
		held = writeMilestoneRun(t, runsDir, attempt3ID,
			runRequest(attempt3ID, loaded.StartedAt.Add(3*time.Minute)), nil)
	})

	input := map[string]any{
		"devtools":          devtools,
		"origin":            ps.server.URL,
		"link":              pageLink,
		"milestones":        true,
		"capture_directory": os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	}
	raw, err := json.Marshal(input)
	require.NoError(t, err)
	inputPath := filepath.Join(t.TempDir(), "milestones-input.json")
	require.NoError(t, os.WriteFile(inputPath, raw, 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, harness, inputPath)
	cmd.Env = append(os.Environ(), "CI=true")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, "the milestones browser harness failed:\n%s\nobserved so far: %s", stderr.String(), out)
	var facts milestoneBrowserFacts
	decoder := json.NewDecoder(bytes.NewReader(out))
	decoder.DisallowUnknownFields()
	require.NoError(t, decoder.Decode(&facts), "the milestones harness's observations: %s", out)
	assert.True(t, facts.Milestones.TestsAccepted, "no Tests accepted row rendered for a Tester who never reported")
	assert.True(t, facts.Milestones.SliceCheckPassed, "no Slice check passed row rendered")
	assert.True(t, facts.Milestones.VerificationRunning, "no running Verification row rendered")
	assert.True(t, facts.Milestones.VerificationFailed, "the failed Verification row did not replace the running row")
	assert.True(t, facts.Milestones.VerificationRunningAgain, "attempt 3 running did not replace the failed row")
	assert.True(t, facts.Milestones.ReviewSubmitted, "no Review submitted row rendered for the Skeptic")
	assert.True(t, facts.Milestones.SkepticNoStatus, "the idle Skeptic entry still renders a status label")
	assert.True(t, facts.Milestones.SkepticTerminalAndRead, "the saved review should keep an active terminal route and a truthful read receipt")
}

// startMilestoneBrowser launches a headless Chromium-family browser and
// returns its DevTools websocket URL; the returned stop ends the whole
// process group. It skips through missingPageTool when no browser exists.
func startMilestoneBrowser(t *testing.T) (string, func()) {
	t.Helper()
	executable := ""
	if explicit := os.Getenv("HIGHBAY_TEST_BROWSER"); explicit != "" {
		info, err := os.Stat(explicit)
		require.NoError(t, err, "%s names a browser that does not exist", "HIGHBAY_TEST_BROWSER")
		require.False(t, info.IsDir(), "%s must name the browser's executable, not a directory", "HIGHBAY_TEST_BROWSER")
		executable = explicit
	} else {
		for _, candidate := range []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"google-chrome", "google-chrome-stable", "chromium", "chromium-browser",
		} {
			if filepath.IsAbs(candidate) {
				if _, err := os.Stat(candidate); err == nil {
					executable = candidate
					break
				}
				continue
			}
			if found, err := exec.LookPath(candidate); err == nil {
				executable = found
				break
			}
		}
	}
	if executable == "" {
		missingPageTool(t, "no Chromium-family browser found; install Google Chrome or Chromium, or set HIGHBAY_TEST_BROWSER to its executable")
	}
	profile := t.TempDir()
	cmd := exec.CommandContext(t.Context(), executable,
		"--headless=new",
		"--remote-debugging-port=0",
		"--user-data-dir="+profile,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-component-update",
		"--disable-extensions",
		"--disable-sync",
		"--mute-audio",
		"about:blank",
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderr, err := cmd.StderrPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	devtools := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "DevTools listening on ") {
				devtools <- strings.TrimSpace(strings.TrimPrefix(line, "DevTools listening on "))
				return
			}
		}
	}()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	stop := func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
	select {
	case url := <-devtools:
		return url, stop
	case err := <-done:
		t.Fatalf("the browser exited before it listened for DevTools: %v", err)
	case <-time.After(30 * time.Second):
		stop()
		t.Fatal("the browser printed no DevTools address within 30s")
	}
	return "", stop
}
