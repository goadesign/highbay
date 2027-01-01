//go:build browser && (darwin || linux)

// This file verifies the isolated baseline test repair journey in real Chromium:
// failed baseline -> start repair -> real isolated worker commit & check ->
// review candidate tests, original tests, changed tests/fixtures, and paged
// diff sheet -> deliberate owner confirmation -> fast-forward merge onto main.
package project

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/testbrowser"
	"github.com/goadesign/highbay/internal/testmodule"
)

// checkDependencyUpdateInBrowser opens the same outdated commit in Discover
// and Current design, then starts its isolated update from Current design.
func checkDependencyUpdateInBrowser(t *testing.T) {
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
	files := testmodule.Module(t, "example.com/orders", testmodule.MinimumGoaAIGoaVersion, map[string]string{
		"design/design.go": `package design
import (
	_ "example.com/orders/services/orders/design"
	. "goa.design/goa/v3/dsl"
)
var _ = API("Orders", func() {})
`,
		"services/orders/design/service.go": `package design
import . "goa.design/goa/v3/dsl"
var _ = Service("Orders", func() { Method("Get", func() {}) })
`,
	})
	for name, source := range files {
		file := filepath.Join(repo, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
		require.NoError(t, os.WriteFile(file, []byte(source), 0o600))
	}
	runBrowserGit(t, repo, "init", "--initial-branch=main")
	runBrowserGit(t, repo, "config", "user.name", "Highbay Test")
	runBrowserGit(t, repo, "config", "user.email", "test@example.com")
	paths := []string{"add", "go.mod", "go.sum", "design/design.go", "services/orders/design/service.go"}
	runBrowserGit(t, repo, paths...)
	runBrowserGit(t, repo, "commit", "-m", "Set up a Goa design below the dependency floor")

	// The test executable's fixture helper runs the saved dependency check in
	// the real check helper, which finds the floor this commit is below.
	self, err := os.Executable()
	require.NoError(t, err)
	vp := startViewsProject(t, controlplane.Options{
		WorkspaceDir: repo, ObserveWorkspace: controlplane.ObserveLocalWorkspace,
		CheckTimeout: time.Minute,
		CheckHelper:  func() *exec.Cmd { return exec.Command(self, "fixture-check") },
	})
	link, err := vp.link()
	require.NoError(t, err)
	browser := testbrowser.Start(t, executable, t.TempDir())
	driveBrowser(t, node, harness, browserInput{
		DevTools: browser.DevTools(), Origin: vp.state.Origin(), Link: link,
		DependencyUpdate: true, CaptureDirectory: os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	browser.StopAndCheck(t)
}

// checkTestRepairInBrowser drives Discover from a failing baseline check
// through isolated worker repair, diff and dual-output inspection, deliberate
// confirmation gating, and exact fast-forward approval onto the project branch.
func checkTestRepairInBrowser(t *testing.T) {
	executable := FindTestBrowser(t)
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	skipWithoutNodeWebSocket(t, node)
	harness, err := filepath.Abs("../../ui/testing/browser_harness.cjs")
	require.NoError(t, err)

	// The module sits in the repository's orders folder, so Git names its
	// files from the repository root while the review names them from the
	// module.
	repo, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	module := filepath.Join(repo, "orders")
	require.NoError(t, os.MkdirAll(filepath.Join(module, "cmd/orders"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(module, "internal/calc/testdata"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(module, "go.mod"), []byte("module example.com/orders\n\ngo 1.27\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(module, "cmd/orders/main.go"), []byte("package main\nimport \"net/http\"\nfunc main() { _ = http.ListenAndServe(\":0\", nil) }\n"), 0o600))
	unchangedSource := "\n// The checked file also keeps this surrounding source.\n\n" +
		"func Zero() int {\n\treturn 0\n}\n" +
		strings.Repeat("// Keep this source line available for reading.\n", 180)
	require.NoError(t, os.WriteFile(filepath.Join(module, "internal/calc/calc.go"),
		[]byte("package calc\nfunc Total(a, b int) int { return a - b }\n"+unchangedSource), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(module, "internal/calc/legacy.go"),
		[]byte("package calc\n\n// The starting version of a helper the fix removes.\nfunc legacy() {}\n"), 0o600))
	const checkedCases = "\n// Compare the same saved inputs and expected totals when the checked file" +
		" wraps at a different width and the earliest row moves out of view.\n" + `
var additionalTotals = [][3]int{
	{0, 0, 0},
	{0, 1, 1},
	{1, 0, 1},
	{-1, 1, 0},
	{1, -1, 0},
	{1, 2, 3},
	{2, 4, 6},
	{3, 6, 9},
	{4, 8, 12},
	{5, 10, 15},
	{6, 12, 18},
	{7, 14, 21},
	{8, 16, 24},
	{9, 18, 27},
	{10, 20, 30},
	{11, 22, 33},
	{12, 24, 36},
	{13, 26, 39},
	{14, 28, 42},
	{15, 30, 45},
	{60, 7, 67},
}
`
	const startingTest = "package calc\nimport \"testing\"\nfunc TestTotal(t *testing.T) { if Total(2, 3) != 5 { t.Fatal(\"wrong\") } }\n"
	require.NoError(t, os.WriteFile(filepath.Join(module, "internal/calc/calc_test.go"), []byte(startingTest+checkedCases), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(module, "internal/calc/testdata/case.json"), []byte("{\"expected\":5}\n"), 0o600))
	runBrowserGit(t, repo, "init", "--initial-branch=work/preserve-exact-order-total-and-existing-tax-rounding")
	runBrowserGit(t, repo, "config", "user.name", "Highbay Test")
	runBrowserGit(t, repo, "config", "user.email", "test@example.com")
	runBrowserGit(t, repo, "add", "orders/go.mod", "orders/cmd/orders/main.go", "orders/internal/calc/calc.go",
		"orders/internal/calc/legacy.go", "orders/internal/calc/calc_test.go", "orders/internal/calc/testdata/case.json")
	runBrowserGit(t, repo, "commit", "-m", "Initial Go module with failing test")

	helperScript := writeRepairCheckHelper(t)
	checkRelease := filepath.Join(t.TempDir(), "finish-check")

	vp := startViewsProject(t, controlplane.Options{
		WorkspaceDir:     module,
		ObserveWorkspace: controlplane.ObserveLocalWorkspace,
		CheckHelper:      func() *exec.Cmd { return exec.Command(node, helperScript, checkRelease) },
		CheckTimeout:     time.Minute,
	})
	applyEdits := func(folder string) error {
		// Edit production code, test, fixture, and manifest inside the isolated
		// worktree. The module's own orders folder makes Git name
		// orders/orders/price.go beside the module's root price.go, and the
		// removed helper exists only at the starting commit.
		if err := os.Remove(filepath.Join(folder, "internal/calc/legacy.go")); err != nil {
			return err
		}
		edits := map[string]string{
			"internal/calc/calc.go":            "package calc\nfunc Total(a, b int) int { return a + b }\n" + unchangedSource,
			"internal/calc/calc_test.go":       strings.Replace(startingTest, "wrong", "sum mismatch", 1) + checkedCases,
			"internal/calc/snapshot.bin":       "fixture\x00data",
			"internal/calc/testdata/case.json": "{\"expected\":5,\"checked\":true}\n",
			"orders/price.go":                  "package orders\n\n// The orders package inside the orders module.\n",
			"price.go":                         "package orders\n\n// The orders module's root package.\n",
			"go.mod":                           "module example.com/orders\n\n// repaired\ngo 1.27\n",
		}
		// Give the changed-test category several pages and repeated basenames.
		for index := range 10 {
			path := fmt.Sprintf("internal/calc/testdata/examples/%02d/case.json", index)
			edits[path] = fmt.Sprintf("{\"expected\":%d}\n", index)
		}
		for rel, content := range edits {
			path := filepath.Join(folder, rel)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				return err
			}
		}
		return nil
	}
	var installRoutes func() error
	installRoutes = func() error {
		core, err := vp.server.Load().team.dependencies.DialTerminals(t.Context())
		if err != nil {
			return err
		}
		terminalCore, ok := core.(*fakeCore)
		if !ok {
			return fmt.Errorf("the browser fixture requires the fake Herdr core")
		}
		terminalCore.mu.Lock()
		// The project observes a fresh launch until the fixture reports completion.
		terminalCore.now = time.Now
		terminalCore.mu.Unlock()
		installWorkerSubmitRepairRoute(t, vp, terminalCore, checkRelease, applyEdits)
		installRepairDiffRecoveryRoute(t, vp)
		installRepairRetentionRoutes(t, vp, func() error {
			if err := vp.restart(); err != nil {
				return err
			}
			return installRoutes()
		})
		return nil
	}
	require.NoError(t, installRoutes())

	link, err := vp.link()
	require.NoError(t, err)
	browser := testbrowser.Start(t, executable, t.TempDir())
	facts := driveBrowser(t, node, harness, browserInput{
		DevTools:         browser.DevTools(),
		Origin:           vp.state.Origin(),
		Link:             link,
		TestRepair:       true,
		CaptureDirectory: os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	require.NotNil(t, facts.TestRepair)
	assert.True(t, facts.TestRepair.StartOffered, "Discover did not offer Prepare a fix after baseline failure")
	assert.True(t, facts.TestRepair.WorkingShown, "starting repair did not show the active Fixing tests state")
	assert.True(t, facts.TestRepair.ReviewShown, "checked candidate did not show separate Candidate tests, Original tests, Changed tests and fixtures, and Module dependencies changed sections")
	assert.True(t, facts.TestRepair.CandidateOutputOpened, "View candidate test output did not open the candidate test output sheet")
	assert.True(t, facts.TestRepair.OriginalOutputOpened, "View original test output did not open the original test output sheet")
	assert.True(t, facts.TestRepair.DiffOpened, "View full diff did not open the candidate repair diff sheet")
	assert.True(t, facts.TestRepair.ApproveGated, "Approve and merge fix was not gated behind the deliberate confirmation checkbox")
	assert.True(t, facts.TestRepair.ApprovedAndPassed, "approving the fix did not settle the repair and report Passed baseline tests")
	assert.Empty(t, facts.TestRepair.Violations, "baseline test repair flow triggered CSP violations")
	require.NotEmpty(t, facts.TestRepair.DeletedRepairFolder)
	require.NotEmpty(t, facts.TestRepair.KeptRepairFolder)
	_, err = os.Lstat(facts.TestRepair.DeletedRepairFolder)
	assert.ErrorIs(t, err, os.ErrNotExist)
	deletedRef := exec.CommandContext(t.Context(), "git", "-C", repo,
		"show-ref", "--verify", "--quiet", "refs/heads/"+facts.TestRepair.DeletedRepairBranch)
	var missingRef *exec.ExitError
	require.ErrorAs(t, deletedRef.Run(), &missingRef)
	assert.Equal(t, 1, missingRef.ExitCode())
	runBrowserGit(t, repo, "show-ref", "--verify", "refs/heads/"+facts.TestRepair.KeptRepairBranch)
	keptEdit, err := os.ReadFile(filepath.Join(facts.TestRepair.KeptRepairFolder+"-original", "retained-edit.txt"))
	require.NoError(t, err)
	assert.Equal(t, "Retain the unfinished repair.\n", string(keptEdit))
	replacementEdit, err := os.ReadFile(filepath.Join(facts.TestRepair.KeptRepairFolder, "replacement-edit.txt"))
	require.NoError(t, err)
	assert.Equal(t, "Leave the replacement alone.\n", string(replacementEdit))
	t.Logf("discard, reopen, restart and delete browser steps took %.2fs", facts.TestRepair.RetentionSeconds)
	for _, r := range facts.TestRepair.Responsive {
		assert.LessOrEqual(t, r.DocumentScrollWidth, r.ViewportWidth, "horizontal overflow at %dpx", r.Width)
	}
	require.NotEmpty(t, facts.TestRepair.CandidateCommit)
	headCmd := exec.CommandContext(t.Context(), "git", "-C", repo, "rev-parse", "HEAD")
	headOut, err := headCmd.CombinedOutput()
	require.NoError(t, err, string(headOut))
	assert.Equal(t, facts.TestRepair.CandidateCommit, strings.TrimSpace(string(headOut)),
		"approving the repair must fast-forward the real local branch to the exact checked candidate commit")
	statusCmd := exec.CommandContext(t.Context(), "git", "-C", repo, "status", "--porcelain")
	statusOut, err := statusCmd.CombinedOutput()
	require.NoError(t, err, string(statusOut))
	assert.Empty(t, strings.TrimSpace(string(statusOut)), "project worktree must stay clean after repair merge")
	browser.StopAndCheck(t)
}

// installRepairRetentionRoutes edits only the browser fixture's active linked
// folder. The browser uses the real owner routes to retain and delete copies.
func installRepairRetentionRoutes(t *testing.T, vp *viewsProject, restart func() error) {
	t.Helper()
	upstream := *vp.handler.Load()
	var routed http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			upstream.ServeHTTP(w, r)
			return
		}
		switch r.URL.Path {
		case "/__test/restart-retained-repair":
			if err := restart(); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "/__test/edit-retained-repair", "/__test/replace-retained-repair":
			owner := controlplane.WithPrincipal(r.Context(), controlplane.Principal{
				ID: vp.state.Record.Owner, Kind: controlplane.CallerUser,
			})
			view, err := vp.cp.Load().GetWorkspace(owner)
			if err != nil || view.TestRepair == nil || view.TestRepair.State != "working" {
				http.Error(w, "the fixture has no active repair", http.StatusConflict)
				return
			}
			folder := filepath.Join(vp.state.CardsDir(), ".highbay-test-repair-"+string(view.TestRepair.RepairID))
			if r.URL.Path == "/__test/edit-retained-repair" {
				err = os.WriteFile(filepath.Join(folder, "retained-edit.txt"), []byte("Retain the unfinished repair.\n"), 0o600)
			} else {
				err = replaceRetainedRepairFixture(folder)
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{
				"folder": folder, "branch": "highbay/fix-" + string(view.TestRepair.RepairID),
			}))
		default:
			upstream.ServeHTTP(w, r)
		}
	})
	vp.handler.Store(&routed)
}

// replaceRetainedRepairFixture verifies the reopened edit before moving the
// original aside and placing a different physical folder at the same path.
func replaceRetainedRepairFixture(folder string) error {
	edit, err := os.ReadFile(filepath.Join(folder, "retained-edit.txt"))
	if err != nil {
		return err
	}
	if string(edit) != "Retain the unfinished repair.\n" {
		return fmt.Errorf("reopen did not preserve the fixture's edit")
	}
	link, err := os.ReadFile(filepath.Join(folder, ".git"))
	if err != nil {
		return err
	}
	if err := os.Rename(folder, folder+"-original"); err != nil {
		return err
	}
	if err := os.Mkdir(folder, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(folder, ".git"), link, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(folder, "replacement-edit.txt"), []byte("Leave the replacement alone.\n"), 0o600)
}

// installRepairDiffRecoveryRoute removes only the settled fixture's saved patch.
// Its next recovery request goes through the real HTTP handler, then the fixture
// interrupts the successful reply so Chrome must read the published patch.
func installRepairDiffRecoveryRoute(t *testing.T, vp *viewsProject) {
	t.Helper()
	retiredPatch := filepath.Join(t.TempDir(), "changes.diff")
	upstream := *vp.handler.Load()
	var interruptRestore atomic.Bool
	var routed http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/__test/remove-saved-repair-diff":
			owner := controlplane.WithPrincipal(r.Context(), controlplane.Principal{
				ID: vp.state.Record.Owner, Kind: controlplane.CallerUser,
			})
			workspace, err := vp.cp.Load().GetWorkspace(owner)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			repair := workspace.TestRepair
			if repair == nil || repair.State != "ready_for_approval" || !repair.DiffAvailable {
				http.Error(w, "the fixture has no settled repair patch", http.StatusConflict)
				return
			}
			candidate := repair.Candidate
			checkID := candidate.CandidateCheck.OpID
			patch := filepath.Join(vp.state.CardsDir(), "check-work", checkID, "changes.diff")
			if err := os.Rename(patch, retiredPatch); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			interruptRestore.Store(true)
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{
				"repair_id": string(repair.RepairID), "candidate_commit": string(candidate.Commit), "check_op_id": checkID,
			}))
		case r.Method == http.MethodPost && r.URL.Path == "/workspace/adoption/review-diff/recover" &&
			interruptRestore.CompareAndSwap(true, false):
			response := httptest.NewRecorder()
			upstream.ServeHTTP(response, r)
			if response.Code != http.StatusNoContent {
				for key, values := range response.Header() {
					w.Header()[key] = values
				}
				w.WriteHeader(response.Code)
				_, err := w.Write(response.Body.Bytes())
				assert.NoError(t, err)
				return
			}
			// Write headers before aborting so Chrome observes the interrupted
			// response rather than replaying a request on a reused connection.
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", "32")
			w.WriteHeader(http.StatusOK)
			_, err := io.WriteString(w, `{"result":`)
			assert.NoError(t, err)
			assert.NoError(t, http.NewResponseController(w).Flush())
			panic(http.ErrAbortHandler)
		default:
			upstream.ServeHTTP(w, r)
		}
	})
	vp.handler.Store(&routed)
}

// writeRepairCheckHelper writes the node check helper shared by the repair
// browser checks: it answers run_baseline_check, check_test_repair and
// check_original_repair_tests with fixed results and writes the captured
// output files beside the operation, exactly as a real check run leaves them.
func writeRepairCheckHelper(t *testing.T) string {
	t.Helper()
	helperScript := filepath.Join(t.TempDir(), "repair_helper.cjs")
	require.NoError(t, os.WriteFile(helperScript, []byte(`"use strict";
const fs = require("node:fs");
const path = require("node:path");
const readline = require("node:readline");
const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });
rl.once("line", (line) => {
  rl.close();
  const spec = JSON.parse(line);
  let output = "";
  let result = null;
  if (spec.tool === "run_baseline_check") {
    output = "--- FAIL: TestTotal (0.00s)\n    /src/internal/calc/calc_test.go:3: wrong\nFAIL\texample.com/orders/internal/calc\n";
    fs.writeFileSync(path.join(spec.dir, "baseline-test-failures.json"), JSON.stringify({
      complete: true,
      failures: [{
        package: "example.com/orders/internal/calc", test: "TestTotal", output_offset: 0,
        reported_site: { path: "internal/calc/calc_test.go", line: 3 },
      }],
    }));
    result = { baseline: { state: "tests_failed", message: "Go tests failed in the selected module." } };
  } else if (spec.tool === "check_test_repair") {
    output = "ok  \texample.com/orders/internal/calc\t0.01s\n";
    result = { repair: { OpID: spec.op_id, State: "passed", FailedPackages: [], BuildFailedPackages: [] } };
  } else if (spec.tool === "check_original_repair_tests") {
    output = "--- FAIL: TestOriginalContract (0.00s)\nFAIL\texample.com/orders/internal/legacy [build failed]\n";
    result = {
      repair: {
        OpID: spec.op_id,
        State: "build_failed",
        Message: "1 test package(s) could not build.",
        FailedPackages: [{ Package: "example.com/orders/internal/calc", FailedTests: ["TestOriginalContract"] }],
        BuildFailedPackages: ["example.com/orders/internal/legacy"],
      },
    };
  } else {
    result = { error: { message: "unexpected check tool: " + spec.tool } };
  }
  const raw = Buffer.from(output, "utf8");
  fs.writeFileSync(path.join(spec.dir, "output.log"), raw);
  fs.writeFileSync(path.join(spec.dir, "output.json"), JSON.stringify({ captured: raw.length, dropped: 0 }));
  const finish = () => {
    process.stdin.destroy();
    process.stdout.write(JSON.stringify(result) + "\n", () => process.exit(0));
  };
  const release = process.argv[2];
  if (spec.tool !== "check_test_repair" || release === undefined) {
    finish();
  } else {
    const deadline = setTimeout(() => process.exit(1), 45000);
    const finishIfReleased = () => {
      if (fs.existsSync(release)) {
        fs.unwatchFile(release);
        clearTimeout(deadline);
        finish();
      }
    };
    fs.watchFile(release, { interval: 25 }, finishIfReleased);
    finishIfReleased();
  }
});
`), 0o600))
	return helperScript
}

// installWorkerSubmitRepairRoute routes POST /__test/worker-submit-repair to
// the real repair worker credential: it reads the worker assignment, applies
// the check's edits inside the isolated worktree, commits them, asks the
// server to check the candidate, reports that the terminal is done, and
// answers with the candidate commit. The route exists only in browser checks.
func installWorkerSubmitRepairRoute(
	t *testing.T, vp *viewsProject, terminalCore *fakeCore, checkRelease string, applyEdits func(folder string) error,
) {
	t.Helper()
	upstream := *vp.handler.Load()
	var routed http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/__test/finish-repair-check" {
			if err := os.WriteFile(checkRelease, nil, 0o600); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/__test/worker-submit-repair" {
			// Locate the real CallerTestRepair credential registered by StartTestRepairWorker.
			vp.state.mu.Lock()
			var handle string
			for h, rec := range vp.state.Record.Agents {
				if rec.Role == string(controlplane.CallerTestRepair) {
					handle = h
					break
				}
			}
			vp.state.mu.Unlock()
			if handle == "" {
				http.Error(w, "no active test_repair agent registered", http.StatusConflict)
				return
			}
			tokenBytes, err := os.ReadFile(vp.state.AgentFile(handle))
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			token := strings.TrimSpace(string(tokenBytes))
			assignReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, vp.state.Origin()+"/workspace/adoption/repair-assignment", nil)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			assignReq.Header.Set("Authorization", "Bearer "+token)
			assignResp, err := http.DefaultClient.Do(assignReq)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			body, err := io.ReadAll(assignResp.Body)
			if closeErr := assignResp.Body.Close(); err == nil {
				err = closeErr
			}
			if err != nil || assignResp.StatusCode != http.StatusOK {
				http.Error(w, "assignment failed: "+string(body), http.StatusInternalServerError)
				return
			}
			var assignment struct {
				Folder string `json:"folder"`
			}
			if err := json.Unmarshal(body, &assignment); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if err := applyEdits(assignment.Folder); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			gitAdd := exec.CommandContext(r.Context(), "git", "-C", assignment.Folder, "add", "-A")
			if out, err := gitAdd.CombinedOutput(); err != nil {
				http.Error(w, string(out), http.StatusInternalServerError)
				return
			}
			gitCommit := exec.CommandContext(r.Context(), "git", "-C", assignment.Folder, "commit", "-m", "Submit worker repair")
			if out, err := gitCommit.CombinedOutput(); err != nil {
				http.Error(w, string(out), http.StatusInternalServerError)
				return
			}
			revParse := exec.CommandContext(r.Context(), "git", "-C", assignment.Folder, "rev-parse", "HEAD")
			commitOut, err := revParse.CombinedOutput()
			if err != nil {
				http.Error(w, string(commitOut), http.StatusInternalServerError)
				return
			}
			candidateCommit := strings.TrimSpace(string(commitOut))
			checkReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, vp.state.Origin()+"/workspace/adoption/repair-assignment/check", nil)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			checkReq.Header.Set("Authorization", "Bearer "+token)
			checkResp, err := http.DefaultClient.Do(checkReq)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			checkBody, err := io.ReadAll(checkResp.Body)
			if closeErr := checkResp.Body.Close(); err == nil {
				err = closeErr
			}
			if err != nil || checkResp.StatusCode != http.StatusAccepted {
				http.Error(w, "check failed: "+string(checkBody), http.StatusInternalServerError)
				return
			}
			terminals, err := vp.server.Load().listWorkerTerminals(r.Context(), terminalCore,
				teamRole{Role: string(controlplane.CallerTestRepair), Handle: handle})
			if err != nil || len(terminals) != 1 {
				http.Error(w, "expected one managed repair terminal", http.StatusConflict)
				return
			}
			terminal := terminals[0]
			terminal.Status, terminal.Reported = &hc.Status{State: "done"}, true
			terminalCore.change(terminal, hc.StatusChanged{Status: terminal.Status, Reported: true})
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]string{"candidate_commit": candidateCommit}); err != nil {
				t.Errorf("encode candidate commit: %v", err)
			}
			return
		}
		upstream.ServeHTTP(w, r)
	})
	vp.handler.Store(&routed)
}
