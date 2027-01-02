//go:build browser && (darwin || linux)

// This file proves in a real Chromium-family browser what jsdom tests cannot:
// Content-Security-Policy and framing enforcement, real Sec-Fetch-Site wire
// headers, origin-scoped localStorage with zero cookies, responsive workspace
// widths with zero horizontal overflow, keyboard navigation, and the first
// brief's progress from submission to the Architect's first read.
package project

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/testbrowser"
	"github.com/goadesign/highbay/internal/testchange"
)

type (
	// browserInput configures one browser_harness.cjs run.
	browserInput struct {
		DevTools         string   `json:"devtools"`
		CaptureDirectory string   `json:"capture_directory,omitempty"`
		TrashCaptureDir  string   `json:"trash_capture_directory,omitempty"`
		Origin           string   `json:"origin"`
		SameSiteOrigin   string   `json:"same_site_origin,omitempty"`
		CrossSiteOrigin  string   `json:"cross_site_origin,omitempty"`
		Link             string   `json:"link"`
		ChangeIDs        []string `json:"change_ids"`
		OpenChangeID     string   `json:"open_change_id,omitempty"`
		DetailChangeID   string   `json:"detail_change_id,omitempty"`
		ConfirmBody      string   `json:"confirm_body,omitempty"`
		BriefGuide       string   `json:"brief_guide,omitempty"`
		GoaSource        bool     `json:"goa_source,omitempty"`
		DiagramExport    bool     `json:"diagram_export,omitempty"`
		Respond          bool     `json:"respond,omitempty"`
		AdoptionGuide    string   `json:"adoption_guide,omitempty"`
		AdoptionCleanup  bool     `json:"adoption_cleanup,omitempty"`
		TestRepair       bool     `json:"test_repair,omitempty"`
		DependencyUpdate bool     `json:"dependency_update,omitempty"`
		Migration        bool     `json:"migration,omitempty"`
		Obligations      bool     `json:"obligations,omitempty"`
		// ObligationsTargets names the seeded proposals whose agreed-obligation
		// step the scenario opens, in capture order.
		ObligationsTargets []obligationsTargetInput `json:"obligations_targets,omitempty"`
	}

	// obligationsTargetInput names one seeded proposal for the agreed-obligations scenario.
	obligationsTargetInput struct {
		Name           string `json:"name"`
		ChangeID       string `json:"change_id"`
		Revision       string `json:"revision"`
		AgreedRevision string `json:"agreed_revision"`
		Heading        string `json:"heading"`
		// AnswerLabel, when set, is the response button the scenario clicks
		// after capturing the step, then captures the settled step.
		AnswerLabel string `json:"answer_label,omitempty"`
		// ReplaceProposal publishes another proposal while the saved agreement is open.
		ReplaceProposal bool `json:"replace_proposal,omitempty"`
	}

	// browserFacts mirrors browser_harness.cjs stdout with DisallowUnknownFields.
	browserFacts struct {
		Browser struct {
			Product   string `json:"product"`
			Protocol  string `json:"protocol"`
			UserAgent string `json:"user_agent"`
		} `json:"browser"`
		Views        viewsFacts               `json:"views,omitempty"`
		Framing      framingFacts             `json:"framing,omitempty"`
		OtherPages   []otherPageFacts         `json:"other_pages,omitempty"`
		Selected     selectedChangeFacts      `json:"selected,omitempty"`
		Responsive   []responsiveWidthFacts   `json:"responsive,omitempty"`
		Reload       reloadFacts              `json:"reload,omitempty"`
		LinkRecovery linkRecoveryFacts        `json:"link_recovery,omitempty"`
		Brief        *briefBrowserFacts       `json:"brief,omitempty"`
		GoaSource    bool                     `json:"goa_source,omitempty"`
		Diagram      *diagramBrowserFacts     `json:"diagram,omitempty"`
		Adoption     *adoptionBrowserFacts    `json:"adoption,omitempty"`
		Cleanup      bool                     `json:"cleanup,omitempty"`
		TestRepair   *testRepairBrowserFacts  `json:"test_repair,omitempty"`
		Migration    *migrationBrowserFacts   `json:"migration,omitempty"`
		Obligations  *obligationsBrowserFacts `json:"obligations,omitempty"`
	}

	// obligationsBrowserFacts records what Chromium observed on each agreed-obligations step.
	obligationsBrowserFacts struct {
		Captures []obligationsCaptureFacts  `json:"captures"`
		Answered []obligationsAnsweredFacts `json:"answered"`
	}

	// obligationsCaptureFacts records one opened agreed-obligations step.
	obligationsCaptureFacts struct {
		Name    string `json:"name"`
		Heading string `json:"heading"`
		Boxes   int    `json:"boxes"`
		HasKeep bool   `json:"has_keep"`
	}

	// obligationsAnsweredFacts records one agreed-obligations step after its
	// response was chosen: the remaining rows, whether Keep still shows, and
	// the saved answer receipt.
	obligationsAnsweredFacts struct {
		Name    string `json:"name"`
		Boxes   int    `json:"boxes"`
		HasKeep bool   `json:"has_keep"`
		Receipt string `json:"receipt"`
	}

	// migrationBrowserFacts records what Chromium observed across migrate-first adoption.
	migrationBrowserFacts struct {
		StrategyShown       bool                   `json:"strategy_shown"`
		StartMigrationLabel bool                   `json:"start_migration_label"`
		HoldingShown        bool                   `json:"holding_shown"`
		DesigningLinkShown  bool                   `json:"designing_link_shown"`
		MigrationChangeID   string                 `json:"migration_change_id"`
		Violations          []violation            `json:"violations"`
		Responsive          []responsiveWidthFacts `json:"responsive"`
	}

	// testRepairBrowserFacts records what Chromium observed across isolated baseline repair.
	testRepairBrowserFacts struct {
		StartOffered          bool                   `json:"start_offered"`
		WorkingShown          bool                   `json:"working_shown"`
		ReviewShown           bool                   `json:"review_shown"`
		CandidateOutputOpened bool                   `json:"candidate_output_opened"`
		OriginalOutputOpened  bool                   `json:"original_output_opened"`
		DiffOpened            bool                   `json:"diff_opened"`
		ApproveGated          bool                   `json:"approve_gated"`
		ApprovedAndPassed     bool                   `json:"approved_and_passed"`
		CandidateCommit       string                 `json:"candidate_commit"`
		RetentionSeconds      float64                `json:"retention_seconds"`
		KeptRepairFolder      string                 `json:"kept_repair_folder"`
		KeptRepairBranch      string                 `json:"kept_repair_branch"`
		Violations            []violation            `json:"violations"`
		Responsive            []responsiveWidthFacts `json:"responsive"`
	}

	// adoptionBrowserFacts records what Chromium observed across existing-repository adoption.
	adoptionBrowserFacts struct {
		ClassShown         bool                   `json:"class_shown"`
		ServiceSelected    bool                   `json:"service_selected"`
		BaselineFailed     bool                   `json:"baseline_failed"`
		OutputOpened       bool                   `json:"output_opened"`
		SavedWithScope     bool                   `json:"saved_with_scope"`
		StaleCommitOffered bool                   `json:"stale_commit_offered"`
		AutoSentNoManual   bool                   `json:"auto_sent_no_manual"`
		Read               bool                   `json:"read"`
		Violations         []violation            `json:"violations"`
		Responsive         []responsiveWidthFacts `json:"responsive"`
	}

	// briefBrowserFacts records what Chromium observed across the first submission.
	briefBrowserFacts struct {
		Empty bool `json:"empty"`
		Files bool `json:"files"`
		Saved bool `json:"saved"`
		Read  bool `json:"read"`
	}

	// diagramBrowserFacts records the diagram's width and export behavior in Chromium.
	diagramBrowserFacts struct {
		Width    float64 `json:"width"`
		Retained bool    `json:"retained"`
		Exported bool    `json:"exported"`
	}

	// responsiveWidthFacts records horizontal overflow at one viewport width.
	responsiveWidthFacts struct {
		Width               int `json:"width"`
		DocumentScrollWidth int `json:"document_scroll_width"`
		ViewportWidth       int `json:"viewport_width"`
	}

	// linkRecoveryFacts covers native reloads and same-project credential changes.
	linkRecoveryFacts struct {
		CleanReload      bool              `json:"clean_reload"`
		CleanRequests    []observedRequest `json:"clean_requests"`
		Rotated          bool              `json:"rotated"`
		DraftPreserved   bool              `json:"draft_preserved"`
		NoSubmission     bool              `json:"no_submission"`
		ResolvedReload   bool              `json:"resolved_reload"`
		ResolvedRequests []observedRequest `json:"resolved_requests"`
		UsedLinkReported bool              `json:"used_link_reported"`
	}

	// viewsFacts records initial load, network headers, storage, and CSP probes.
	viewsFacts struct {
		ChangeIDs          []string          `json:"change_ids"`
		ChangeListTimedOut bool              `json:"change_list_timed_out"`
		Href               string            `json:"href"`
		HistoryURLs        []string          `json:"history_urls"`
		CurrentHistoryURL  string            `json:"current_history_url"`
		TargetURL          string            `json:"target_url"`
		RequestsSettled    bool              `json:"requests_settled"`
		Requests           []observedRequest `json:"requests"`
		Storage            struct {
			LocalStorageKeys []string `json:"local_storage_keys"`
			SessionStorage   int      `json:"session_storage"`
			Cookie           string   `json:"cookie"`
			IndexedDB        int      `json:"indexed_db"`
			BrowserCookies   int      `json:"browser_cookies"`
		} `json:"storage"`
		LoadViolations         []violation       `json:"load_violations"`
		InjectedScriptRan      bool              `json:"injected_script_ran"`
		InjectedViolations     []violation       `json:"injected_violations"`
		ForeignFetch           string            `json:"foreign_fetch"`
		ForeignFetchViolations []violation       `json:"foreign_fetch_violations"`
		ForeignFetchRequests   []observedRequest `json:"foreign_fetch_requests"`
		SessionSeen            bool              `json:"session_seen"`
		Console                []string          `json:"console"`
	}

	// observedRequest is one network request recorded by DevTools with redacted credentials.
	observedRequest struct {
		ID          string            `json:"id"`
		Method      string            `json:"method"`
		URL         string            `json:"url"`
		Type        string            `json:"type"`
		PageHeaders map[string]string `json:"page_headers"`
		SentHeaders map[string]string `json:"sent_headers"`
		Status      int               `json:"status"`
		Failure     string            `json:"failure"`
	}

	// violation is one enforced CSP report.
	violation struct {
		EffectiveDirective string `json:"effective_directive"`
		ViolatedDirective  string `json:"violated_directive"`
		BlockedURI         string `json:"blocked_uri"`
		Disposition        string `json:"disposition"`
		SourceFile         string `json:"source_file"`
	}

	// framingFacts records what Chromium did when another origin framed /views.
	framingFacts struct {
		Frames    []observedFrame `json:"frames"`
		Navigated []observedFrame `json:"navigated"`
		Contexts  []struct {
			Origin    string `json:"origin"`
			FrameID   string `json:"frame_id"`
			IsDefault bool   `json:"is_default"`
		} `json:"contexts"`
		Console []string `json:"console"`
	}

	// observedFrame describes one DevTools frame and its isolated-world inspection.
	observedFrame struct {
		ID             string `json:"id"`
		ParentID       string `json:"parent_id"`
		URL            string `json:"url"`
		SecurityOrigin string `json:"security_origin"`
		UnreachableURL string `json:"unreachable_url"`
		View           *struct {
			Href         string `json:"href"`
			Origin       string `json:"origin"`
			HasViewsRoot bool   `json:"has_views_root"`
			Text         string `json:"text"`
			Error        string `json:"error"`
		} `json:"view"`
	}

	// otherPageFacts records cross-origin and same-site fetch attempts.
	otherPageFacts struct {
		Origin                    string            `json:"origin"`
		WithoutCredentials        string            `json:"without_credentials"`
		WithSession               string            `json:"with_session"`
		ConfirmWithoutCredentials string            `json:"confirm_without_credentials"`
		ConfirmWithSession        string            `json:"confirm_with_session"`
		RequestsSettled           bool              `json:"requests_settled"`
		Requests                  []observedRequest `json:"requests"`
		Console                   []string          `json:"console"`
	}

	// selectedChangeFacts records whether a saved change opens from the project
	// list and fits inside the workspace without horizontal overflow.
	selectedChangeFacts struct {
		Found               bool        `json:"found"`
		PanesRight          float64     `json:"panes_right"`
		StageRight          float64     `json:"stage_right"`
		DocumentScrollWidth int         `json:"document_scroll_width"`
		ViewportWidth       int         `json:"viewport_width"`
		Violations          []violation `json:"violations"`
	}

	// reloadFacts records live reload, sibling tab sharing, port isolation, and restart sign-out.
	reloadFacts struct {
		StayedSignedIn    bool            `json:"stayed_signed_in"`
		SiblingSignedIn   bool            `json:"sibling_signed_in"`
		OtherPortStorage  int             `json:"other_port_storage"`
		SignedOutText     string          `json:"signed_out_text"`
		SignedOutTimedOut bool            `json:"signed_out_timed_out"`
		PostRestartStore  int             `json:"post_restart_storage"`
		Href              string          `json:"href"`
		DataRequestStatus json.RawMessage `json:"data_request_status"`
	}

	// otherOrigin serves framing and cross-origin probe pages.
	otherOrigin struct {
		server    *httptest.Server
		sameSite  string
		crossSite string
		probes    atomic.Int64
	}
)

// TestViewsPageInARealBrowser verifies the guided workspace and its session and security policy in Chromium.
func TestViewsPageInARealBrowser(t *testing.T) {
	t.Run("session and security", checkViewsSessionInBrowser)
	t.Run("first brief", checkFirstBriefInBrowser)
	t.Run("diagram export", checkDiagramExportInBrowser)
	t.Run("Goa source", checkGoaSourceInBrowser)
	t.Run("existing repository adoption", func(t *testing.T) { checkRepositoryAdoptionInBrowser(t, false) })
	t.Run("baseline cleanup in Discover", func(t *testing.T) { checkRepositoryAdoptionInBrowser(t, true) })
	t.Run("baseline test repair", checkTestRepairInBrowser)
	t.Run("dependency update", checkDependencyUpdateInBrowser)
	t.Run("migrate first adoption", checkRepositoryMigrationInBrowser)
	t.Run("agreed obligations", checkAgreedObligationsInBrowser)
}

// checkGoaSourceInBrowser reads a committed project through the normal
// session, snapshot and source-index routes.
func checkGoaSourceInBrowser(t *testing.T) {
	executable := FindTestBrowser(t)
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	skipWithoutNodeWebSocket(t, node)
	harness, err := filepath.Abs("../../ui/testing/browser_harness.cjs")
	require.NoError(t, err)

	repo, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	files := map[string]string{
		"go.mod": "module example.com/orders\n\ngo 1.27\n",
		"design/orders.go": `package design

import . "goa.design/goa/v3/dsl"

var _ = Service("Orders", func() {
	Method("Lookup", func() {})
})

func quantity() int { é := defaultQuantity; return é }
`,
		"design/quantity.go":   "package design\n\nconst defaultQuantity = 1\n",
		"docs/design/index.md": "# Orders\n\nRead how [orders are defined](../../design/orders.go).\n",
		"docs/ARCHITECTURE.md": "# Order architecture\n\nThe order service owns its records.\n" +
			"\n## Service ownership\n\nThe service stores orders.\n\n## Request handling\n\nThe service returns the order number.\n",
	}
	for i := range 45 {
		files[fmt.Sprintf("docs/adr/decision-%02d.md", i+1)] = "# Architecture decision\n"
	}
	args := []string{"add", "--"}
	for name, content := range files {
		file := filepath.Join(repo, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
		require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
		args = append(args, name)
	}
	runBrowserGit(t, repo, "init", "--initial-branch=main")
	runBrowserGit(t, repo, "config", "user.name", "Highbay Test")
	runBrowserGit(t, repo, "config", "user.email", "test@example.com")
	runBrowserGit(t, repo, args...)
	runBrowserGit(t, repo, "commit", "-m", "Add order design")
	vp := startViewsProject(t, controlplane.Options{WorkspaceDir: repo})
	link, err := vp.link()
	require.NoError(t, err)
	profile := t.TempDir()
	browser := testbrowser.Start(t, executable, profile)
	defer browser.StopAndCheck(t)
	facts := driveBrowser(t, node, harness, browserInput{
		DevTools: browser.DevTools(), Origin: vp.state.Origin(), Link: link, GoaSource: true,
		CaptureDirectory: os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	assert.True(t, facts.GoaSource, "Goa source did not complete keyboard and cross-file navigation")

	// The browser has navigated, so its profile already records the active port.
	active, err := os.ReadFile(filepath.Join(profile, "DevToolsActivePort"))
	require.NoError(t, err, "the browser did not write its state into the throwaway profile")
	devtools, err := url.Parse(browser.DevTools())
	require.NoError(t, err)
	assert.Equal(t, devtools.Port(), strings.SplitN(string(active), "\n", 2)[0], "the profile's DevTools port")
}

// checkRepositoryAdoptionInBrowser verifies existing-Go repository inspection,
// Radix service selection, baseline check + paginated output sheet, saving a
// scoped request on a failing commit, automatic commit-change detection,
// starting the saved request on the fixed commit, server-owned Architect wake
// with zero manual Send button, Architect read, zero CSP violations, and zero
// horizontal overflow across desktop and mobile viewports.
func checkRepositoryAdoptionInBrowser(t *testing.T, cleanupOnly bool) {
	executable := FindTestBrowser(t)
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	skipWithoutNodeWebSocket(t, node)
	harness, err := filepath.Abs("../../ui/testing/browser_harness.cjs")
	require.NoError(t, err)

	repo, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/orders\n\ngo 1.27\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "cmd/api"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "cmd/worker"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "cmd/api/main.go"), []byte("package main\nfunc main() {}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "cmd/worker/main.go"), []byte("package main\nfunc main() {}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "cmd/worker/main_test.go"), []byte(
		"package main\nimport \"testing\"\nfunc TestOrdersBaseline(t *testing.T) {\n\tt.Fatal(\"starting failure\")\n}\n",
	), 0o600))
	runBrowserGit(t, repo, "init", "--initial-branch=main")
	runBrowserGit(t, repo, "config", "user.name", "Highbay Test")
	runBrowserGit(t, repo, "config", "user.email", "test@example.com")
	runBrowserGit(t, repo, "add", "go.mod", "cmd/api/main.go", "cmd/worker/main.go", "cmd/worker/main_test.go")
	runBrowserGit(t, repo, "commit", "-m", "Initial Go module")

	helperDir := t.TempDir()
	modeFile := filepath.Join(helperDir, "mode.txt")
	releaseFile := filepath.Join(helperDir, "finish-baseline")
	cleanupFixture := filepath.Join(helperDir, "held-check-scratch")
	t.Cleanup(func() { assert.NoError(t, releaseBrowserCheckScratch(cleanupFixture, false)) })
	require.NoError(t, os.WriteFile(modeFile, []byte("hold-fail\n"), 0o600))
	helperScript := filepath.Join(helperDir, "baseline_helper.cjs")
	require.NoError(t, os.WriteFile(helperScript, []byte(`"use strict";
const fs = require("node:fs");
const path = require("node:path");
const readline = require("node:readline");
const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });
rl.once("line", async (line) => {
  rl.close();
  const spec = JSON.parse(line);
  const modeFile = process.argv[2];
  const mode = fs.readFileSync(modeFile, "utf8").trim();
  const holdCleanup = mode === "cleanup-pass" || mode === "cleanup-fail";
  const passing = mode === "pass" || mode === "hold-pass" || mode === "cleanup-pass";
  if (mode === "hold-fail" || mode === "hold-pass") {
    // Releasing the verdict leaves the saved test data selected by mode intact.
    const releaseFile = process.argv[3];
    await new Promise((resolve) => {
      const finish = () => {
        if (!fs.existsSync(releaseFile)) return;
        fs.unwatchFile(releaseFile, finish);
        resolve();
      };
      fs.watchFile(releaseFile, { interval: 25 }, finish);
      finish();
    });
  }
  const beforeTest = "Running Go tests in the selected module\n";
  const unnamed = mode === "unnamed-fail";
  const single = mode === "single-fail";
  const damagedLog = mode === "setup-damaged-log";
  const setupFailed = mode === "setup-fail" || damagedLog;
  const incomplete = mode === "incomplete";
  let output = passing
    ? "ok  example.com/orders/cmd/worker 0.01s\n"
    : unnamed ? beforeTest : beforeTest + "--- FAIL: TestOrdersBaseline (0.00s)\n" +
      "    /src/cmd/worker/main_test.go:4: starting failure\n" +
      "    item checked\n".repeat(72) + "FAIL\texample.com/orders/cmd/worker\n";
  const failures = unnamed ? [] : [{
    package: "example.com/orders/cmd/worker", test: "TestOrdersBaseline", output_offset: Buffer.byteLength(beforeTest),
    reported_site: { path: "cmd/worker/main_test.go", line: 4 },
  }];
  if (!passing) {
    for (const [index, pkg] of (unnamed || single ? [] : ["cmd/worker", "inventory", "shipping"]).entries()) {
      for (let item = 0; item < 11; item++) {
        const test = item === 0 && index === 0 ? "TestOrdersBaseline/missing_order" : "TestReport" + item +
          "/when_the_order_has_several_shipments_in_different_warehouses" +
          "/and_the_worker_updates_the_requested_shipping_address";
        const failure = { package: "example.com/orders/" + pkg, test };
        if (item !== 0 || index !== 0) failure.output_offset = Buffer.byteLength(output);
        failures.push(failure);
        output += "--- FAIL: " + test + " (0.00s)\n";
      }
      if (mode === "partial-fail" && index === 0) {
        // Related subtests include repeated leaf names and a test whose
        // committed source cannot be located.
        for (const subtest of [
          "missing_order/when_the_customer_changes_the_delivery_window_and_pickup_address",
          "first_attempt/network_timeout", "retry/network_timeout",
          "retry/missing_currency", "retry/carrier_closed", "retry/invalid_address",
          "pickup/no_window", "pickup/window_expired", "pickup/unknown_depot",
          "delivery/no_driver", "delivery/duplicate_scan", "delivery/missing_signature",
          "shipment/incorrect_weight", "shipment/no_tracking_number", "shipment/already_delivered",
          "return/no_label", "return/unknown_shipment",
        ]) {
          const test = "TestReconcileDelivery/" + subtest;
          const failure = { package: "example.com/orders/" + pkg, test };
          if (!subtest.startsWith("missing_order/")) failure.output_offset = Buffer.byteLength(output);
          failures.push(failure);
          output += "--- FAIL: " + test + " (0.00s)\n";
        }
      }
    }
    if (mode === "partial-fail") {
      // The first page has one TestReport2 failure in cmd/worker.
      // Its second report is stored after the first page boundary.
      const test = "TestReport2/after_another_attempt";
      failures.push({
        package: "example.com/orders/cmd/worker", test, output_offset: Buffer.byteLength(output),
      });
      output += "--- FAIL: " + test + " (0.00s)\n";
    }
    if (mode === "hold-fail") {
      // Put diagnostic text across the direct-browser page boundary.
      const line = "    module fixture step complete\n";
      const beforeMarker = (1 << 20) - 12 - Buffer.byteLength(output);
      output += line.repeat(Math.floor(beforeMarker / line.length)) +
        " ".repeat(beforeMarker % line.length) + "check-output-page-marker\n";
    }
    for (let index = 0; index < 24; index++) {
      output += "panic: startup failed before tests\n" + "    setup stack frame\n".repeat(36) +
        "FAIL\texample.com/orders/integration/check" + index + "\n";
    }
  }
  if (!setupFailed) {
    const raw = Buffer.from(output, "utf8");
    fs.writeFileSync(path.join(spec.dir, "output.log"), raw);
    fs.writeFileSync(path.join(spec.dir, "output.json"), JSON.stringify({
      captured: raw.length, dropped: mode === "hold-fail" ? 4096 : 0,
    }));
  } else if (damagedLog) {
    fs.writeFileSync(path.join(spec.dir, "output.json"), "<unreadable output metadata>");
  }
  if (!passing && !setupFailed) {
    fs.writeFileSync(path.join(spec.dir, "baseline-test-failures.json"), JSON.stringify({
      complete: mode !== "partial-fail" && !incomplete,
      failures,
    }));
  }
  const diagnostic = incomplete ? "Go test ended before reporting a verdict."
    : damagedLog ? "The preparation command stopped.\n" + "Additional command output.\n".repeat(64) + "End of the original diagnostic."
    : "Go toolchain unavailable.\nInstall a Go toolchain and try again.";
  const result = passing
    ? { baseline: { state: "passed", message: "The selected Go module passed go test ./... with GOWORK=off." } }
    : setupFailed || incomplete
      ? { error: { message: diagnostic } }
      : { baseline: { state: "tests_failed", message: "Go tests failed in the selected module.\n" + output.slice(-6000) } };
  if (holdCleanup) {
    // Give the real cleanup retry a different entry at the recorded name.
    // The fixture keeps the check's own folder where teardown can remove it.
    const scratch = spec.scratch_dir;
    if (path.basename(scratch) !== ".hb-" + spec.op_id.slice(0, 12) ||
        fs.readFileSync(path.join(scratch, ".operation"), "utf8") !== spec.op_id) {
      throw new Error("The browser helper did not receive its own temporary folder");
    }
    const manifest = process.argv[4];
    fs.writeFileSync(manifest, JSON.stringify({ scratch, opID: spec.op_id }), { flag: "wx", mode: 0o600 });
    fs.renameSync(scratch, manifest + "-" + spec.op_id);
    fs.writeFileSync(scratch, spec.op_id, { flag: "wx", mode: 0o600 });
  }
  process.stdin.destroy();
  process.stdout.write(JSON.stringify(result) + "\n", () => process.exit(0));
});
`), 0o600))

	vp := startViewsProject(t, controlplane.Options{
		WorkspaceDir:     repo,
		ObserveWorkspace: controlplane.ObserveLocalWorkspace,

		CheckHelper: func() *exec.Cmd {
			return exec.Command(node, helperScript, modeFile, releaseFile, cleanupFixture)
		},
		CheckTimeout: time.Minute,
	})
	// Leave the current commit unchecked and fill Designing with saved requests.
	for i := range 16 {
		_, err := vp.cp.Load().SubmitBrief(userContext(vp.state), &genhighbay.SubmitBriefPayload{
			SubmissionKey: fmt.Sprintf("bfa08ea4-0134-412a-a293-%012d", i),
			Brief:         fmt.Sprintf("Update report %d.\n\nKeep the existing columns available.", i+1),
			Attachments:   []*genhighbay.TeamMessageAttachment{},
		})
		require.NoError(t, err)
	}
	upstream := *vp.handler.Load()
	var routed http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/__test/workspace-file" {
			workspaceSource := "go 1.27\n\nuse .\n" + strings.Repeat(
				"// Workspace notes explain which local modules developers use and why this committed workspace is checked.\n", 60)
			if err := os.WriteFile(filepath.Join(repo, "go.work"), []byte(workspaceSource), 0o600); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			links := []string{"add", "--", "go.work"}
			for i := 1; i <= 6; i++ {
				dir := fmt.Sprintf("link-%d", i)
				if err := os.Mkdir(filepath.Join(repo, dir), 0o700); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				name := filepath.Join(dir, "go.work")
				if err := os.Symlink("../go.mod", filepath.Join(repo, name)); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				links = append(links, name)
			}
			cmd := exec.CommandContext(r.Context(), "git", append([]string{"-C", repo}, links...)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				http.Error(w, string(out), http.StatusInternalServerError)
				return
			}
			cmd = exec.CommandContext(r.Context(), "git", "-C", repo, "commit", "-m", "Add Go workspace")
			if out, err := cmd.CombinedOutput(); err != nil {
				http.Error(w, string(out), http.StatusInternalServerError)
				return
			}
			if err := os.WriteFile(filepath.Join(repo, "go.work"), []byte("go 1.27\n\n// Local copy\nuse .\n"), 0o600); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/__test/untrack-workspace-file" {
			paths := []string{"-C", repo, "rm", "--cached", "--", "go.work"}
			if r.URL.Query().Get("only") == "links" {
				paths = []string{"-C", repo, "rm", "--cached", "--"}
				for i := 1; i <= 6; i++ {
					paths = append(paths, fmt.Sprintf("link-%d/go.work", i))
				}
			}
			cmd := exec.CommandContext(r.Context(), "git", paths...)
			if out, err := cmd.CombinedOutput(); err != nil {
				http.Error(w, string(out), http.StatusInternalServerError)
				return
			}
			cmd = exec.CommandContext(r.Context(), "git", "-C", repo, "commit", "-m", "Keep Go workspace local")
			if out, err := cmd.CombinedOutput(); err != nil {
				http.Error(w, string(out), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/__test/unreadable-source" {
			args := []string{"-C", repo, "add", "--", "a-broken.go", "z-linked.go"}
			if r.URL.Query().Get("fixed") == "true" {
				args[2] = "rm"
			} else {
				if err := os.WriteFile(filepath.Join(repo, "a-broken.go"), []byte("broken package declaration\n"), 0o600); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				if err := os.Symlink("go.mod", filepath.Join(repo, "z-linked.go")); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
			cmd := exec.CommandContext(r.Context(), "git", args...)
			if out, err := cmd.CombinedOutput(); err != nil {
				http.Error(w, string(out), http.StatusInternalServerError)
				return
			}
			cmd = exec.CommandContext(r.Context(), "git", "-C", repo, "commit", "-m", "Change unreadable sources")
			if out, err := cmd.CombinedOutput(); err != nil {
				http.Error(w, string(out), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/__test/finish-baseline" {
			if r.URL.Query().Get("rerun") == "hold" {
				if err := os.Remove(releaseFile); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				if err := os.WriteFile(modeFile, []byte("hold-pass\n"), 0o600); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			} else if err := os.WriteFile(releaseFile, nil, 0o600); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/__test/stale-baseline-device" {
			if err := staleBrowserBaselineDevice(vp.state.CardsDir()); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/__test/finish-check-cleanup" {
			restore := r.URL.Query().Get("restore") == "true"
			if err := releaseBrowserCheckScratch(cleanupFixture, restore); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if !restore {
				if err := os.WriteFile(modeFile, []byte("fail\n"), 0o600); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/__test/commit-unfixed" {
			mode := "fail"
			switch r.URL.Query().Get("result") {
			case "unnamed":
				mode = "unnamed-fail"
			case "partial":
				mode = "partial-fail"
			case "single":
				mode = "single-fail"
			case "incomplete":
				mode = "incomplete"
			case "setup":
				mode = "setup-fail"
			case "damaged":
				mode = "setup-damaged-log"
			case "cleanup-fail":
				mode = "cleanup-fail"
			}
			if err := os.WriteFile(modeFile, []byte(mode+"\n"), 0o600); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			cmd := exec.CommandContext(r.Context(), "git", "-C", repo, "commit", "--allow-empty", "-m", "Advance without fixing tests")
			if out, err := cmd.CombinedOutput(); err != nil {
				http.Error(w, string(out), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/__test/commit-fix" {
			mode := "pass"
			if r.URL.Query().Get("result") == "cleanup-pass" {
				mode = "cleanup-pass"
			}
			if err := os.WriteFile(modeFile, []byte(mode+"\n"), 0o600); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			fix := "package main\n// fixed\nfunc main() {}\n"
			if r.URL.Query().Get("standalone") == "true" {
				fix = "package main\n// follow-up fix\nfunc main() {}\n"
			}
			if err := os.WriteFile(filepath.Join(repo, "cmd/worker/main.go"), []byte(fix), 0o600); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			cmd := exec.CommandContext(r.Context(), "git", "-C", repo, "add", "cmd/worker/main.go")
			if out, err := cmd.CombinedOutput(); err != nil {
				http.Error(w, string(out), http.StatusInternalServerError)
				return
			}
			cmd = exec.CommandContext(r.Context(), "git", "-C", repo, "commit", "-m", "Fix baseline tests")
			if out, err := cmd.CombinedOutput(); err != nil {
				http.Error(w, string(out), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		upstream.ServeHTTP(w, r)
	})
	vp.handler.Store(&routed)

	link, err := vp.link()
	require.NoError(t, err)
	browser := testbrowser.Start(t, executable, t.TempDir())
	facts := driveBrowser(t, node, harness, browserInput{
		DevTools:         browser.DevTools(),
		Origin:           vp.state.Origin(),
		Link:             link,
		AdoptionGuide:    vp.agent(t, "guide"),
		AdoptionCleanup:  cleanupOnly,
		CaptureDirectory: os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	if cleanupOnly {
		assert.True(t, facts.Cleanup, "Discover did not complete baseline cleanup in both entry points")
		browser.StopAndCheck(t)
		return
	}
	require.NotNil(t, facts.Adoption)
	assert.True(t, facts.Adoption.ClassShown, "Discover did not show the existing Go repository readiness card")
	assert.True(t, facts.Adoption.ServiceSelected, "the Radix service picker did not select cmd/worker")
	assert.True(t, facts.Adoption.BaselineFailed, "standalone baseline check did not transition to Tests failed")
	assert.True(t, facts.Adoption.OutputOpened, "View test results did not open the recorded baseline output")
	assert.True(t, facts.Adoption.SavedWithScope, "Start designing did not save the request with the selected cmd/worker scope")
	assert.True(t, facts.Adoption.StaleCommitOffered, "committing a fix did not update the open brief to offer Start designing on the new commit")
	assert.True(t, facts.Adoption.AutoSentNoManual, "passing baseline did not notify the Architect automatically without showing manual Send")
	assert.True(t, facts.Adoption.Read, "the Architect's reported step did not appear in the open brief")
	assert.Empty(t, facts.Adoption.Violations, "existing-repository Discover flow triggered CSP violations")
	for _, r := range facts.Adoption.Responsive {
		assert.LessOrEqual(t, r.DocumentScrollWidth, r.ViewportWidth, "horizontal overflow at %dpx", r.Width)
	}
	browser.StopAndCheck(t)
}

// staleBrowserBaselineDevice simulates reopening a legacy saved check after a
// device renumbering. The repository, commit, operation, and logs are real
// fixture data. Replace its saved identity atomically for polling readers.
func staleBrowserBaselineDevice(cardsDir string) error {
	filename := filepath.Join(cardsDir, "workspace-adoption.json")
	raw, err := os.ReadFile(filename)
	if err != nil {
		return err
	}
	var saved, target map[string]json.RawMessage
	if err := json.Unmarshal(raw, &saved); err != nil {
		return err
	}
	if err := json.Unmarshal(saved["baseline_target"], &target); err != nil {
		return err
	}
	var device uint64
	if err := json.Unmarshal(target["device"], &device); err != nil {
		return err
	}
	target["device"] = strconv.AppendUint(nil, device^1, 10)
	delete(target, "volume_id")
	saved["baseline_target"], err = json.Marshal(target)
	if err != nil {
		return err
	}
	raw, err = json.Marshal(saved)
	if err != nil {
		return err
	}
	replacement := filename + ".browser-fixture"
	if err := os.WriteFile(replacement, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(replacement, filename)
}

// releaseBrowserCheckScratch removes the helper fixture's replacement entry.
// With restore set, it puts the original check directory back so a real retry
// can verify the removal. Otherwise the check sees a missing entry and the
// test's private directory keeps the moved files for test teardown.
func releaseBrowserCheckScratch(manifest string, restore bool) error {
	data, err := os.ReadFile(manifest)
	if errors.Is(err, os.ErrNotExist) && !restore {
		return nil
	}
	if err != nil {
		return err
	}
	var fixture struct{ Scratch, OpID string }
	if err := json.Unmarshal(data, &fixture); err != nil {
		return err
	}
	id, err := hex.DecodeString(fixture.OpID)
	if err != nil || len(id) != 16 || !filepath.IsAbs(fixture.Scratch) ||
		filepath.Base(fixture.Scratch) != ".hb-"+fixture.OpID[:12] {
		return errors.New("the cleanup fixture did not name its own check directory")
	}
	entry, err := os.ReadFile(fixture.Scratch)
	if err == nil {
		if string(entry) != fixture.OpID {
			return errors.New("the cleanup fixture's replacement entry changed")
		}
		if err := os.Remove(fixture.Scratch); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if restore {
		if err := os.Rename(manifest+"-"+fixture.OpID, fixture.Scratch); err != nil {
			return err
		}
	}
	return os.Remove(manifest)
}

func runBrowserGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v failed: %s", args, out)
}

// checkDiagramExportInBrowser uses the actual viewer because the page harness
// cannot measure SVG geometry or export the drawing it produced.
func checkDiagramExportInBrowser(t *testing.T) {
	executable := FindTestBrowser(t)
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	skipWithoutNodeWebSocket(t, node)
	harness, err := filepath.Abs("../../ui/testing/browser_harness.cjs")
	require.NoError(t, err)
	vp := startViewsProject(t, controlplane.Options{})
	addDiagramToBrowserSnapshot(t, vp)
	stopBrowserArchitect(t, vp)
	link, err := vp.link()
	require.NoError(t, err)
	browser := testbrowser.Start(t, executable, t.TempDir())
	facts := driveBrowser(t, node, harness, browserInput{
		DevTools: browser.DevTools(), Origin: vp.state.Origin(), Link: link, DiagramExport: true,
		CaptureDirectory: os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	require.NotNil(t, facts.Diagram)
	assert.Greater(t, facts.Diagram.Width, 860.0, "the architecture did not use the 960px viewport")
	assert.True(t, facts.Diagram.Retained, "the viewer disappeared or lost its controls after an export failure")
	assert.True(t, facts.Diagram.Exported, "retry did not export the diagram")
	browser.StopAndCheck(t)
}

// stopBrowserArchitect leaves a failed Architect and a working Skeptic so the
// diagram and recovery checks exercise an expanded panel with multiple roles.
func stopBrowserArchitect(t *testing.T, vp *viewsProject) {
	t.Helper()
	server := vp.server.Load()
	user := userContext(vp.state)
	require.NoError(t, server.StartRole(user, &genhighbay.StartTeamRolePayload{Role: "guide"}))
	_, err := vp.cp.Load().SubmitBrief(user, &genhighbay.SubmitBriefPayload{
		SubmissionKey: "c2160ba1-a466-44f5-8b72-77fbbb20e5ab",
		Brief:         "Show stock changes on the order timeline.",
		Attachments:   []*genhighbay.TeamMessageAttachment{},
	})
	require.NoError(t, err)
	require.NoError(t, ensureSkepticForTest(server, t.Context()))
	client, err := server.team.dependencies.DialTerminals(t.Context())
	require.NoError(t, err)
	core, ok := client.(*fakeCore)
	require.True(t, ok)
	record, roles := server.currentTeam()
	guide := server.guide(record, roles)
	terminals := core.matching(map[string]string{labelRole: "guide", "chorus.handle": guide.Handle}, true)
	require.Len(t, terminals, 1)
	terminal := terminals[0]
	terminal.State, terminal.ExitCode = hc.StateFinished, new(int32(2))
	core.add(terminal)
	skeptic := server.skeptic(record, roles)
	reviewers := core.matching(map[string]string{labelRole: "skeptic", "chorus.handle": skeptic.Handle}, true)
	require.Len(t, reviewers, 1)
	reviewer := reviewers[0]
	reviewer.Reported = true
	reviewer.Status = &hc.Status{State: "working"}
	core.add(reviewer)
	steps := make([]*genhighbay.ProgressStep, 12)
	for index := range steps {
		steps[index] = &genhighbay.ProgressStep{
			Title: fmt.Sprintf("Check the behavior at design step %d", index+1), Status: "pending",
		}
	}
	steps[0].Status = "in_progress"
	program := core.launchedProgram(skeptic.Handle)
	require.NotEmpty(t, program)
	require.NoError(t, server.RecordRoleProgress(
		"skeptic", skeptic.Handle, program, reviewer.Address, &genhighbay.TeamRoleProgress{
			Stage: "reviewing", Headline: "Reviewing the order design",
			Steps: steps, UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		}, nil,
	))
	observeCore(t, server, &teamFakes{core: core})
	work, err := vp.cp.Load().GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, work.Activity, 1)
	require.Len(t, work.Activity[0].Work, 2)
}

// addDiagramToBrowserSnapshot adds evaluated fixture views and document text to
// the real snapshot response. Session checks and the embedded page run unchanged.
func addDiagramToBrowserSnapshot(t *testing.T, vp *viewsProject) {
	t.Helper()
	const model = `{
	  "name":"Order tracking",
	  "model":{"people":[{"id":"customer","name":"Customer","tags":"Element,Person"}],
	    "softwareSystems":[{"id":"orders","name":"Orders","tags":"Element,Software System","containers":[
	    {"id":"intake","name":"Order intake","tags":"Element,Container,Service","relationships":[
	      {"id":"read","sourceId":"intake","destinationId":"stock","description":"Checks stock","tags":"Relationship"}
	    ]},
	    {"id":"stock","name":"Stock service","tags":"Element,Container,Service"}
	  ]}]},
	  "views":{
	    "containerViews":[{"key":"services","softwareSystemId":"orders",
	      "elements":[{"id":"intake"},{"id":"stock"}],"relationships":[{"id":"read"}]}],
	    "systemContextViews":[{"key":"context","softwareSystemId":"orders","elements":[{"id":"orders"}]}],
	    "systemLandscapeViews":[{"key":"landscape","title":"Order landscape",
	      "elements":[{"id":"orders"},{"id":"customer"}]}],
	    "dynamicViews":[
	      {"key":"order-check","elements":[{"id":"intake"},{"id":"stock"}],"relationships":[{"id":"read","order":"1"}]},
	      {"key":"stock-recheck","elements":[{"id":"intake"},{"id":"stock"}],"relationships":[{"id":"read","order":"1","description":"Rechecks stock"}]}
	    ]
	  }
	}`
	const docs = `{
	  "files":["docs/design/index.md"],"has_modular_index":true,
	  "markdown_files":{"docs/design/index.md":"# Orders\n\nRecord incoming orders.\n\n![System context](diagrams/system-context.svg)\n\n![External illustration](https://example.invalid/remote.svg)\n\n![Unavailable sketch](diagrams/missing.svg)\n"},
	  "decision_docs":{},"service_docs":{},"source_files":{},"refs":[]
	}`
	const flows = `[{
	  "key":"check-order","title":"Check an order","story":"Order tracking","complete":true,"diagram_view_key":"order-check","decisions":[],
	  "steps":[
	    {"key":"check","kind":"happens","summary":"Check available stock.","is_outcome":true,"requires_confirmation":false,
     "after":[],"assumptions":[],"uses_tools":[],"calls":[],"dispatches":[],"processes":[],"publishes":[]},
	    {"key":"recheck","branch_label":"stock_changed","kind":"happens","summary":"Recheck available stock.","is_outcome":true,"requires_confirmation":false,
     "after":[],"assumptions":[],"uses_tools":[],"calls":[],"dispatches":[],"processes":[],"publishes":[]}
	  ],
	  "branches":[{"label":"stock_changed","step_keys":["recheck"],"diagram_view_key":"stock-recheck"}],
	  "examples":[{"key":"changed","title":"Inventory changed during the check","input":"A second order reserves the last item.",
	    "expect":"Show that the item is unavailable.","branch_label":"stock_changed","diagram_view_key":"stock-recheck",
	    "verification_kind":"deterministic","step_values":{}}]
	}]`
	// The details show the service's description, and its box doesn't. It is long
	// enough to scroll on a phone.
	const contracts = `[{
	  "service_key":"intake","title":"Order intake","container_key":"intake","owned_state":["orders","reservations","order timeline"],
	  "description":"Receives each order from the storefront and checks its items against the stock on hand. An order that can ship at once is reserved and handed to the warehouse. An order that has to wait keeps its place in the queue, and the customer sees the date it is expected. When stock arrives, waiting orders are filled from the oldest to the newest. A customer can change the address or cancel until the warehouse starts to pack. After that, the change becomes a return, and the refund follows once the parcel is back. Every step is recorded on the order timeline, with the person or the service that took it.",
	  "agent_tools":[],"agents":[],"area_keys":[],"clients":[],"dispatches":[],"methods":[],"processes":[],"publishes":[],
	  "subscribes":[],"transports":[],"types":[]
	}]`
	modelJSON, err := json.Marshal(model)
	require.NoError(t, err)
	upstream := *vp.handler.Load()
	var routed http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/studio/snapshot" {
			upstream.ServeHTTP(w, r)
			return
		}
		response := httptest.NewRecorder()
		upstream.ServeHTTP(response, r)
		for key, values := range response.Header() {
			w.Header()[key] = values
		}
		if response.Code != http.StatusOK {
			w.WriteHeader(response.Code)
			_, err := response.Body.WriteTo(w)
			assert.NoError(t, err)
			return
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Errorf("read evaluated snapshot response: %v", err)
			http.Error(w, "invalid snapshot response", http.StatusInternalServerError)
			return
		}
		w.Header().Del("Content-Length")
		body["model_json"] = modelJSON
		// Highbay draws only a committed design. It names the commit and the saved
		// layout file, here a missing one, whose digest is that of no bytes.
		body["head_commit"] = json.RawMessage(`"` + strings.Repeat("a", 40) + `"`)
		body["layout_digest"] = json.RawMessage(fmt.Sprintf(`"%x"`, sha256.Sum256(nil)))
		body["services_views"] = json.RawMessage(`[{"view_key":"services","title":"Services"}]`)
		body["system_context_views"] = json.RawMessage(`[{"view_key":"context"}]`)
		body["landscape_views"] = json.RawMessage(`[{"view_key":"landscape","title":"Order landscape"}]`)
		body["service_contracts"] = json.RawMessage(contracts)
		body["design_docs"] = json.RawMessage(docs)
		body["flows"] = json.RawMessage(flows)
		assert.NoError(t, json.NewEncoder(w).Encode(body))
	})
	vp.handler.Store(&routed)
}

// checkFirstBriefInBrowser follows the first accepted request through the
// normal browser and Architect entry points.
func checkFirstBriefInBrowser(t *testing.T) {
	executable := FindTestBrowser(t)
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	skipWithoutNodeWebSocket(t, node)
	harness, err := filepath.Abs("../../ui/testing/browser_harness.cjs")
	require.NoError(t, err)
	vp := startViewsProject(t, controlplane.Options{})
	link, err := vp.link()
	require.NoError(t, err)
	guide := vp.agent(t, "guide")
	server := vp.server.Load()
	server.BindArchitectTaskReader(vp.cp.Load().NextArchitectTask)
	core, err := server.team.dependencies.DialTerminals(t.Context())
	require.NoError(t, err)
	terminalCore, ok := core.(*fakeCore)
	require.True(t, ok, "the browser fixture must use a fake Herdr core")
	terminalCore.mu.Lock()
	// The real server uses wall-clock time to distinguish a fresh launch
	// from one that has spent a minute without a status.
	terminalCore.now = time.Now
	terminalCore.mu.Unlock()
	var firstTerminal atomic.Pointer[string]
	// codexKeepsPrompts makes the checked Codex report no mode that skips
	// permission prompts, as a client update can, while its saved opt-in stays.
	var codexKeepsPrompts atomic.Bool
	upstream := *vp.handler.Load()
	var routed http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/__test/codex-keeps-prompts" {
			codexKeepsPrompts.Store(r.URL.Query().Get("keeps") == "true")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost || (r.URL.Path != "/__test/finish-first-agent-turn" && r.URL.Path != "/__test/start-architect-turn") {
			upstream.ServeHTTP(w, r)
			return
		}
		terminals, err := server.listRoleTerminals(r.Context(), core, "guide")
		if err != nil || len(terminals) != 1 {
			http.Error(w, "expected one live managed Architect", http.StatusConflict)
			return
		}
		terminal := terminals[0]
		if r.URL.Path == "/__test/start-architect-turn" {
			terminal.Status, terminal.Reported = &hc.Status{State: "working"}, true
			terminalCore.change(terminal, hc.StatusChanged{Status: terminal.Status, Reported: true})
			w.WriteHeader(http.StatusNoContent)
			return
		}
		firstTerminal.Store(new(terminal.Address))
		terminal.Status, terminal.Reported = &hc.Status{State: "done"}, true
		terminalCore.change(terminal, hc.StatusChanged{Status: terminal.Status, Reported: true})
		terminal.Turn = 1
		terminalCore.change(terminal, hc.TurnEnded{Turn: terminal.Turn, State: "done"})
		w.WriteHeader(http.StatusNoContent)
	})
	vp.handler.Store(&routed)
	require.NoError(t, ensureSkepticForTest(server, t.Context()))
	require.NoError(t, server.saveChoices(t.Context(), map[string]*genhighbay.RoleAgentChoice{
		"guide": {Client: "codex", Program: "/bin/codex", Yolo: true},
	}))
	// The first Codex launch check times out. Refresh and retry use the same
	// installed executable through the real browser and project endpoints.
	var probeRecovered atomic.Bool
	discover := server.team.dependencies.DiscoverAgents
	server.team.dependencies.DiscoverAgents = func(ctx context.Context) ([]*genhighbay.InstalledAgentOption, error) {
		options, err := discover(ctx)
		if err != nil {
			return options, err
		}
		result := make([]*genhighbay.InstalledAgentOption, 0, len(options))
		for _, option := range options {
			work := *option
			if work.Client == "codex" {
				if probeRecovered.Load() && codexKeepsPrompts.Load() {
					work.YoloSupported, work.YoloEffect = false, nil
				} else if probeRecovered.Load() {
					work.YoloSupported = true
					work.YoloEffect = new("Disables approval prompts and runs commands without Codex sandboxing.")
				} else {
					work.LaunchOptionsStatus = "unavailable"
					work.ModelSupported = false
				}
			}
			result = append(result, &work)
		}
		return result, nil
	}
	installed := server.team.dependencies.InstalledAgents
	server.team.dependencies.InstalledAgents = func(ctx context.Context) ([]InstalledAgent, error) {
		agents, err := installed(ctx)
		for i := range agents {
			if agents[i].Option.Client == "codex" {
				option := *agents[i].Option
				option.LaunchOptionsStatus = "unavailable"
				agents[i].Option = &option
			}
		}
		return agents, err
	}
	server.team.dependencies.CheckAgentOptions = func(_ context.Context, agent InstalledAgent) (InstalledAgent, error) {
		if agent.Option.Client != "codex" {
			return agent, errors.New("unexpected option check for the browser fixture")
		}
		if !probeRecovered.Swap(true) {
			return agent, context.DeadlineExceeded
		}
		agent.Option.LaunchOptionsStatus = "reported"
		agent.Option.YoloSupported = true
		return agent, nil
	}
	record, roles := server.currentTeam()
	skeptic := server.skeptic(record, roles)
	teamChorus, err := server.team.dependencies.ConnectChorus(t.Context())
	require.NoError(t, err)
	chorus, ok := teamChorus.(*fakeChorus)
	require.True(t, ok, "the browser fixture must use a fake Chorus server")
	chorus.set(func(view *genchorus.SwarmView) {
		view.Channels = []*genchorus.Channel{{
			Name:    "#" + record.Team,
			HeadSeq: 1,
			Messages: []*genchorus.Message{{
				Seq: 1, Sender: skeptic.Handle, SentAtMs: time.Now().UnixMilli(),
				Text: "I checked what happens when a package arrives without a scan. The warehouse team needs a way to flag it.\n\n" +
					strings.Repeat("The parcel label still needs its carrier, tracking number, arrival window, and route for exceptions. ", 7),
			}},
		}}
	})
	observeChorus(t, server, &teamFakes{chorus: chorus})
	previous := *vp.handler.Load()
	var withLaunchRefusal http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/__test/architect-launch" {
			previous.ServeHTTP(w, r)
			return
		}
		refuse := r.URL.Query().Get("refuse") == "true"
		if refuse {
			// Keep a real saved report so the stopped role still has a row
			// in Activity while the person opens Project channel.
			handle := server.guide(record, roles).Handle
			server.state.mu.Lock()
			session := server.state.sessions[handle]
			server.state.mu.Unlock()
			if err := server.RecordRoleProgress("guide", handle, session.Program, session.Terminal,
				&genhighbay.TeamRoleProgress{Stage: "designing", Headline: "Checking parcel arrivals"}, nil); err != nil {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			// The person sent this to the running Architect before trying
			// to restart it. It remains unread when the replacement fails.
			_, err := chorus.PostMessage(r.Context(), &genchorus.PostMessagePayload{
				Swarm: record.Team, Sender: userHandle(record), Kind: "human",
				To: "#" + record.Team, Text: "@" + handle + " Please check the parcel brief.",
			})
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		terminalCore.mu.Lock()
		terminalCore.runErr = nil
		if refuse {
			terminalCore.runErr = &hc.KindError{Kind: "config", Message: "fixture refuses the launch"}
		}
		terminalCore.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	vp.handler.Store(&withLaunchRefusal)
	browser := testbrowser.Start(t, executable, t.TempDir())
	facts := driveBrowser(t, node, harness, browserInput{
		DevTools: browser.DevTools(), Origin: vp.state.Origin(), Link: link,
		BriefGuide: guide, CaptureDirectory: os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	require.NotNil(t, facts.Brief)
	assert.True(t, facts.Brief.Empty, "the workspace did not show the empty brief")
	assert.True(t, facts.Brief.Files, "the file selection was not visible")
	assert.True(t, facts.Brief.Saved, "acceptance did not open the saved brief")
	assert.True(t, facts.Brief.Read, "the Architect read did not update the open brief")
	terminals, err := server.listRoleTerminals(t.Context(), core, "guide")
	require.NoError(t, err)
	require.Len(t, terminals, 1)
	require.NotNil(t, firstTerminal.Load())
	assert.NotEqual(t, *firstTerminal.Load(), terminals[0].Address,
		"Restart Architect must replace the exact managed terminal")
	assert.Equal(t, controlplane.ArchitectBrief, parseLaunchTaskKey(terminals[0].Labels[labelLaunchTask]).Kind,
		"the replacement must receive the still-unopened request")
	assert.Equal(t, "false", terminals[0].Labels[labelLaunchSkipPermissions],
		"brief acceptance and restart must honor the Architect’s saved permission preference")
	browser.StopAndCheck(t)
}

// checkViewsSessionInBrowser verifies link exchange, Sec-Fetch-Site wire marks,
// zero cookies, CSP enforcement, framing refusal, cross-origin refusal, a
// change opened from Designing without horizontal scroll, responsive widths
// down to 320px, live reload, restart sign-out, and draft recovery across fresh links.
func checkViewsSessionInBrowser(t *testing.T) {
	executable := FindTestBrowser(t)
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through its DevTools protocol")
	}
	skipWithoutNodeWebSocket(t, node)
	harness, err := filepath.Abs("../../ui/testing/browser_harness.cjs")
	require.NoError(t, err)

	vp := startViewsProject(t, controlplane.Options{})
	origin := vp.state.Origin()
	// The browser keeps this project's Project channel read positions under
	// its draft scope. Read it before the journey restarts the server.
	readMarks := "highbay." + vp.server.Load().sessionResult("").DraftScope + ".read-marks"
	guide := vp.agent(t, "guide")
	target := proposeChange(t, origin, guide, "refunds")
	confirmBody, err := genhighbay.EncodeConfirmIntentPayload(&genhighbay.ConfirmIntentPayload{
		ChangeID: target.ChangeID, RequestRevision: target.RequestRevision, Answers: map[string]string{}, Examples: target.Examples,
		ReviewedPredecessors: target.BasedOn,
		ReviewedChoices:      []*genhighbay.AgreementChoice{}, ReviewedRemovals: []*genhighbay.DroppedChoice{},
	})
	require.NoError(t, err)
	invoices := proposeChange(t, origin, guide, "invoices")
	shipment := proposeChange(t, origin, guide, "a shipment")
	detail := proposeAnsweredChange(t, vp, "packages")
	changeIDs := []string{target.ChangeID, invoices.ChangeID, shipment.ChangeID, detail.ChangeID}
	link, err := vp.link()
	require.NoError(t, err)

	// A different project can later claim the same address and directory name.
	// Switching the handler keeps the browser origin and stored drafts intact.
	replacement := &viewsProject{state: testState(t)}
	replacement.state.Record.Port = vp.state.Record.Port
	replacement.state.Record.Directory = filepath.Join(t.TempDir(), filepath.Base(vp.state.Record.Directory))
	require.NoError(t, os.Mkdir(replacement.state.Record.Directory, 0o700))
	require.NoError(t, replacement.restart())
	t.Cleanup(func() { assert.NoError(t, replacement.cp.Load().Close()) })
	first, err := replacement.link()
	require.NoError(t, err)
	second, err := replacement.link()
	require.NoError(t, err)
	// Only the iframe's URL carries this query. Record what reached the server
	// before the real handler decides whether to send the Views page.
	const framingQuery = "framing_probe=1"
	var framingMu sync.Mutex
	var framedDestinations []string
	original := vp.handler.Load()
	var switcher http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/views" && r.URL.RawQuery == framingQuery {
			framingMu.Lock()
			framedDestinations = append(framedDestinations, r.Header.Get("Sec-Fetch-Dest"))
			framingMu.Unlock()
		}
		if r.Method == http.MethodPost && r.URL.Path == "/__test/replace-project" {
			vp.handler.Store(replacement.handler.Load())
			assert.NoError(t, json.NewEncoder(w).Encode([]string{first, second}))
			return
		}
		(*original).ServeHTTP(w, r)
	})
	vp.handler.Store(&switcher)

	other := startOtherOrigin(t, origin+"/views?"+framingQuery)
	browser := testbrowser.Start(t, executable, t.TempDir())
	facts := driveBrowser(t, node, harness, browserInput{
		DevTools:         browser.DevTools(),
		Origin:           origin,
		SameSiteOrigin:   other.sameSite,
		CrossSiteOrigin:  other.crossSite,
		Link:             link,
		ChangeIDs:        changeIDs,
		OpenChangeID:     shipment.ChangeID,
		DetailChangeID:   detail.ChangeID,
		CaptureDirectory: os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
		ConfirmBody:      string(confirmBody),
	})
	targetAfter := readChange(t, origin, guide, target.ChangeID)

	t.Run("link exchanged once, scrubbed from address, and the changes listed in Designing", func(t *testing.T) {
		assert.False(t, facts.Views.ChangeListTimedOut)
		assert.ElementsMatch(t, changeIDs, facts.Views.ChangeIDs)
		exchanges := requestsTo(facts.Views.Requests, http.MethodPost, "/project/browser-session")
		if assert.Len(t, exchanges, 1) {
			assert.Equal(t, http.StatusCreated, exchanges[0].Status)
		}
		assert.Equal(t, origin+"/views", facts.Views.Href)
		assert.Equal(t, origin+"/views", facts.Views.CurrentHistoryURL)
		assert.Equal(t, origin+"/views", facts.Views.TargetURL)
		for _, address := range append([]string{facts.Views.Href, facts.Views.TargetURL}, facts.Views.HistoryURLs...) {
			assert.NotContains(t, address, link)
		}
	})

	t.Run("browser sent same-origin marks and server accepted", func(t *testing.T) {
		assert.True(t, facts.Views.RequestsSettled)
		data := pageFetches(facts.Views.Requests)
		assert.NotEmpty(t, requestsTo(data, http.MethodGet, "/workspace/overview"))
		assert.NotEmpty(t, requestsTo(data, http.MethodGet, "/change-updates"))
		for _, r := range data {
			if !assert.NotNil(t, r.SentHeaders, "%s %s", r.Method, r.URL) {
				continue
			}
			assert.Equal(t, "same-origin", r.SentHeaders["sec-fetch-site"])
			assert.Equal(t, vp.state.Address(), r.SentHeaders["host"])
			if pathOf(r.URL) == "/project/browser-session" && r.Method == http.MethodPost {
				assert.NotContains(t, r.SentHeaders, "authorization")
			} else {
				assert.Equal(t, "Bearer <redacted>", r.SentHeaders["authorization"])
			}
			if r.Method != http.MethodGet {
				assert.Equal(t, origin, r.SentHeaders["origin"])
			}
		}
	})

	t.Run("origin-scoped localStorage session with zero cookies", func(t *testing.T) {
		storage := facts.Views.Storage
		// The session is the page's only credential. Beside it the page keeps
		// only this project's Project channel read positions.
		assert.Contains(t, storage.LocalStorageKeys, "highbay.session")
		assert.Subset(t, []string{"highbay.session", readMarks}, storage.LocalStorageKeys)
		assert.Zero(t, storage.SessionStorage)
		assert.Empty(t, storage.Cookie)
		assert.Zero(t, storage.IndexedDB)
		assert.Zero(t, storage.BrowserCookies)
	})

	t.Run("CSP blocks inline script injection and foreign fetches with zero load violations", func(t *testing.T) {
		assert.Empty(t, facts.Views.LoadViolations)
		assert.False(t, facts.Views.InjectedScriptRan)
		assert.True(t, hasViolation(facts.Views.InjectedViolations, "script-src-elem", "inline"))
		assert.True(t, strings.HasPrefix(facts.Views.ForeignFetch, "refused: TypeError"))
		assert.True(t, hasViolation(facts.Views.ForeignFetchViolations, "connect-src", other.sameSite+"/csp-probe"))
		assert.Zero(t, other.probes.Load())
	})

	t.Run("framing is refused", func(t *testing.T) {
		framingMu.Lock()
		if assert.Len(t, framedDestinations, 1, "requests for the iframe URL received by the project server") {
			assert.Equal(t, "iframe", framedDestinations[0], "Sec-Fetch-Dest received by the project server")
		}
		framingMu.Unlock()
		for _, frame := range facts.Framing.Frames {
			assert.NotEqual(t, origin, frame.SecurityOrigin)
			if frame.ParentID != "" && assert.NotNil(t, frame.View) {
				assert.False(t, frame.View.HasViewsRoot)
			}
		}
		assert.True(t, containsText(facts.Framing.Console, "frame-ancestors"),
			"Chromium did not report a framing refusal: %v", facts.Framing.Console)
	})

	t.Run("other origins cannot read or confirm changes", func(t *testing.T) {
		assert.True(t, facts.Views.SessionSeen)
		require.Len(t, facts.OtherPages, 2)
		for _, page := range facts.OtherPages {
			assert.True(t, page.RequestsSettled)
			assert.Equal(t, "answered: opaque 0", page.WithoutCredentials)
			assert.True(t, strings.HasPrefix(page.WithSession, "refused: TypeError"))
			assert.Equal(t, "answered: opaque 0", page.ConfirmWithoutCredentials)
			assert.True(t, strings.HasPrefix(page.ConfirmWithSession, "refused: TypeError"))
		}
		assert.Equal(t, controlplane.StatusNeedsConfirmation, targetAfter.Status)
		assert.Nil(t, targetAfter.ConfirmedBy)
	})

	t.Run("a change opens from Designing with zero horizontal scroll", func(t *testing.T) {
		selected := facts.Selected
		require.True(t, selected.Found)
		assert.LessOrEqual(t, selected.PanesRight, selected.StageRight+1)
		assert.LessOrEqual(t, selected.DocumentScrollWidth, selected.ViewportWidth)
		assert.Empty(t, selected.Violations)
	})

	t.Run("zero horizontal overflow across [1440, 1280, 960, 768, 375, 320]", func(t *testing.T) {
		require.Len(t, facts.Responsive, 6)
		for _, r := range facts.Responsive {
			assert.LessOrEqual(t, r.DocumentScrollWidth, r.ViewportWidth, "horizontal overflow at %dpx", r.Width)
		}
	})

	t.Run("live reload, sibling tab sharing, port isolation, and restart sign-out", func(t *testing.T) {
		assert.True(t, facts.Reload.StayedSignedIn)
		assert.True(t, facts.Reload.SiblingSignedIn)
		assert.Zero(t, facts.Reload.OtherPortStorage)
		assert.False(t, facts.Reload.SignedOutTimedOut)
		assert.Contains(t, facts.Reload.SignedOutText, "highbay")
		assert.Contains(t, facts.Reload.SignedOutText, "/highbay")
		assert.Zero(t, facts.Reload.PostRestartStore)
		assert.JSONEq(t, strconv.Itoa(http.StatusUnauthorized), string(facts.Reload.DataRequestStatus))
	})

	t.Run("same-project links rotate the session and keep unsent edits", func(t *testing.T) {
		got := facts.LinkRecovery
		assert.True(t, got.CleanReload)
		assert.True(t, got.Rotated)
		assert.True(t, got.DraftPreserved)
		assert.True(t, got.NoSubmission)
		assert.True(t, got.ResolvedReload)
		assert.True(t, got.UsedLinkReported)
	})

	t.Run("browser ended cleanly", func(t *testing.T) {
		assert.Contains(t, facts.Browser.UserAgent, "HeadlessChrome")
		browser.StopAndCheck(t)
	})
}

func skipWithoutNodeWebSocket(t *testing.T, node string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "--version").Output()
	require.NoError(t, err)
	version := strings.TrimSpace(string(out))
	major, err := strconv.Atoi(strings.SplitN(strings.TrimPrefix(version, "v"), ".", 2)[0])
	require.NoError(t, err, "node --version printed %q", version)
	if major < 22 {
		t.Skipf("the browser harness needs Node 22 or newer for its built-in WebSocket; %s is %s", node, version)
	}
}

func proposeChange(t *testing.T, origin, credential, subject string) *genhighbay.ChangeCard {
	t.Helper()
	prompt := "Route " + subject + " to a manager."
	briefJSON, err := json.Marshal(&genhighbay.BeginChangePayload{Brief: prompt})
	require.NoError(t, err)
	begun := testRequest(t, http.DefaultClient, http.MethodPost, origin+"/changes/begin", string(briefJSON), credential, false)
	require.Equal(t, http.StatusCreated, begun.StatusCode)
	briefBody, err := io.ReadAll(begun.Body)
	require.NoError(t, err)
	brief, err := testchange.OpenedRequest(genhighbay.DecodeBegunChange(briefBody))
	require.NoError(t, err)
	require.NoError(t, begun.Body.Close())
	payload := map[string]any{
		"change_id": brief.ChangeID, "outcomes_revision": 0,
		"analysis": map[string]any{
			"summary":     prompt,
			"ambiguities": []any{},
			"examples": []any{map[string]any{
				"scenario": "Refund", "input_summary": "$40", "expected_outcome": "Approved", "verification_kind": "deterministic",
			}},
			"preserved_behaviors": []any{},
		},
	}
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, origin+"/changes/propose", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+credential)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode, "proposing %s: %s", brief.ChangeID, answer)
	card, err := testchange.OpenedDesignCard(genhighbay.DecodeSavedDesign(answer))
	require.NoError(t, err)
	return card
}

// proposeAnsweredChange seeds the change the detail-pane captures open: a
// proposal with two questions: one the owner answered with an option the
// draft does not implement (waiting for the guide), one still unanswered.
// It records the answer through
// the controlplane service the page reads, so the saved card is the state
// a real run leaves behind. Skeptic findings cannot be seeded this way:
// SubmitDesignReview only accepts targets from an evaluated design, and a
// CP1 proposal has none.
func proposeAnsweredChange(t *testing.T, vp *viewsProject, subject string) *genhighbay.ChangeCard {
	t.Helper()
	cp := vp.cp.Load()
	owner := vp.state.Record.Owner
	guide := controlplane.WithPrincipal(context.Background(), controlplane.Principal{ID: owner, CallerID: "guide", Kind: controlplane.CallerGuide})
	user := controlplane.WithPrincipal(context.Background(), controlplane.Principal{ID: owner, CallerID: "user-1", Kind: controlplane.CallerUser})
	prompt := "Route " + subject + " to a manager."
	brief, err := testchange.OpenedRequest(cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: prompt}))
	require.NoError(t, err)
	draftOption := "To the forklift bay"
	card, err := testchange.OpenedDesignCard(cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
		ChangeID: brief.ChangeID,
		Analysis: &genhighbay.CP1Analysis{
			Summary: prompt,
			Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{
				{
					Question:    "Where does a package that needs a forklift go?",
					Options:     []string{"To the forklift bay", "To the manager's desk"},
					DraftOption: &draftOption,
				},
				{
					Question: "Who is told when a forklift package is routed?",
					Options:  []string{"Nobody", "The warehouse team"},
				},
			},
			Examples: []*genhighbay.CP1AnalysisExample{{
				Scenario: "Forklift package", InputSummary: "One crate, 80 kg",
				ExpectedOutcome: "Routed to the forklift bay", VerificationKind: "deterministic",
			}},
			PreservedBehaviors: []string{},
		},
	}))
	require.NoError(t, err)
	require.Len(t, card.Ambiguities, 2)
	_, err = cp.SendTeamMessage(user, &genhighbay.SendTeamMessagePayload{
		To: "guide", Text: "Please update the plan for my answers.",
		Context: genhighbay.NewTeamMessageSubjectReviseAnswers(&genhighbay.DraftAmbiguityAnswers{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			Answers: map[string]string{
				card.Ambiguities[0].ID: "To the manager's desk",
			},
		}),
	})
	require.NoError(t, err)
	return card
}

func readChange(t *testing.T, origin, credential, id string) *genhighbay.ChangeCard {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin+"/changes/"+url.PathEscape(id), nil)
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+credential)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode, "reading %s: %s", id, answer)
	cardDetail, err := genhighbay.DecodeChangeDetail(answer)
	require.NoError(t, err)
	card := cardDetail.Card
	return card
}

func startOtherOrigin(t *testing.T, framed string) *otherOrigin {
	t.Helper()
	o := &otherOrigin{}
	page := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if _, err := io.WriteString(w, "<!doctype html><html><head><title>other origin</title></head><body>"+body+"</body></html>"); err != nil {
				t.Errorf("serving the other origin's page: %v", err)
			}
		}
	}
	mux := http.NewServeMux()
	mux.Handle("GET /frame", page(`<iframe id="views" src="`+html.EscapeString(framed)+`"></iframe>`))
	mux.Handle("GET /blank", page(""))
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/csp-probe", func(w http.ResponseWriter, _ *http.Request) {
		o.probes.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	o.server = httptest.NewServer(mux)
	t.Cleanup(o.server.Close)
	port := strconv.Itoa(o.server.Listener.Addr().(*net.TCPAddr).Port)
	o.sameSite = "http://127.0.0.1:" + port
	o.crossSite = "http://localhost:" + port
	return o
}

func driveBrowser(t *testing.T, node, harness string, input browserInput) browserFacts {
	t.Helper()
	raw, err := json.Marshal(input)
	require.NoError(t, err)
	inputPath := filepath.Join(t.TempDir(), "input.json")
	require.NoError(t, os.WriteFile(inputPath, raw, 0o600))
	driveBudget := 3 * time.Minute
	ctx, cancel := context.WithTimeout(t.Context(), driveBudget)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, harness, inputPath)
	cmd.Env = append(os.Environ(), "CI=true")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, "the browser harness failed:\n%s\nobserved so far: %s", stderr.String(), out)
	var facts browserFacts
	decoder := json.NewDecoder(bytes.NewReader(out))
	decoder.DisallowUnknownFields()
	require.NoError(t, decoder.Decode(&facts), "the browser harness's observations: %s", out)
	return facts
}

func requestsTo(rs []observedRequest, method, path string) []observedRequest {
	var out []observedRequest
	for _, r := range rs {
		if r.Method == method && pathOf(r.URL) == path {
			out = append(out, r)
		}
	}
	return out
}

func pageFetches(rs []observedRequest) []observedRequest {
	var out []observedRequest
	for _, r := range rs {
		if r.Type == "Fetch" {
			out = append(out, r)
		}
	}
	return out
}

func pathOf(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return address
	}
	return u.Path
}

func hasViolation(vs []violation, directive, blocked string) bool {
	for _, v := range vs {
		if v.EffectiveDirective == directive && v.BlockedURI == blocked && v.Disposition == "enforce" {
			return true
		}
	}
	return false
}

func containsText(lines []string, text string) bool {
	for _, line := range lines {
		if strings.Contains(line, text) {
			return true
		}
	}
	return false
}
