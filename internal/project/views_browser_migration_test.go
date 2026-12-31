//go:build browser && (darwin || linux)

// This file verifies the migrate-first adoption flow in real Chromium against
// a real local Git repository and project server: choosing a separate migration ->
// Start migration -> passing baseline holding the saved feature -> Architect
// calling begin_migration_change -> Discover displaying the active
// migration link while keeping the feature queued.
package project

import (
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testbrowser"
)

// checkRepositoryMigrationInBrowser drives Discover on a custom-layout Goa repo
// through choosing a separate migration, saving and holding the request across
// a passing baseline check, opening the separate migration change through the
// Architect's begin_migration_change route, and verifying live
// migration status, link, zero CSP violations, and zero responsive overflow.
func checkRepositoryMigrationInBrowser(t *testing.T) {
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
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.sum"), nil, 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "cmd/orders"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "cmd/orders/main.go"), []byte("package main\nimport \"net/http\"\nfunc main() { _ = http.ListenAndServe(\":0\", nil) }\n"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(repo, "design"), 0o700))
	design := []byte("package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = Service(\"orders\", func() {})\n")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "design/orders.go"), design, 0o600))
	runBrowserGit(t, repo, "init", "--initial-branch=main")
	runBrowserGit(t, repo, "config", "user.name", "Highbay Test")
	runBrowserGit(t, repo, "config", "user.email", "test@example.com")
	runBrowserGit(t, repo, "add", "go.mod", "go.sum", "cmd/orders/main.go", "design/orders.go")
	runBrowserGit(t, repo, "commit", "-m", "Initial custom-layout Goa service")

	// Prepare two newer commits with the same assignable boundary exception.
	// The browser checks a failure and its rerun on the first, then an ordinary
	// passing check on the second while the migration still holds the original commit.
	runBrowserGit(t, repo, "switch", "-c", "assignable-imports")
	for path, content := range map[string]string{
		importguard.InventoryPath: `{"orders":{"service_package":"gen/orders","composition":"highbay",
			"implementation_dir":"services/orders","command_dir":"services/orders/cmd/orders","generated":[],"clients":[]}}`,
		"services/orders/orders.go": "package orders\nimport _ \"example.com/orders/shared\"\n",
		"shared/state.go":           "package shared\nvar Enabled bool\n",
	} {
		file := filepath.Join(repo, path)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
		require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	}
	runBrowserGit(t, repo, "add", importguard.InventoryPath, "services/orders/orders.go", "shared/state.go")
	runBrowserGit(t, repo, "commit", "-m", "Add an assignable service import")
	runBrowserGit(t, repo, "branch", "rerun-imports")
	runBrowserGit(t, repo, "commit", "--allow-empty", "-m", "Advance the checkout for an ordinary check")
	runBrowserGit(t, repo, "switch", "main")

	helperDir := t.TempDir()
	helperScript := filepath.Join(helperDir, "migration_helper.cjs")
	require.NoError(t, os.WriteFile(helperScript, []byte(`"use strict";
const fs = require("node:fs");
const path = require("node:path");
const readline = require("node:readline");
const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });
rl.once("line", (line) => {
  rl.close();
  const spec = JSON.parse(line);
  if (spec.tool === "check_module_floors") {
    // The real dependency check passes this go.mod, as the journey needs.
    process.stdin.destroy();
    process.stdout.write(JSON.stringify({ module_floors: { state: "passed" } }) + "\n", () => process.exit(0));
    return;
  }
  const failed = process.argv[2] === "fail";
  const output = failed ? "FAIL\texample.com/orders/cmd/orders\n" : "ok  \texample.com/orders/cmd/orders\t0.01s\n";
  const raw = Buffer.from(output, "utf8");
  fs.writeFileSync(path.join(spec.dir, "output.log"), raw);
  fs.writeFileSync(path.join(spec.dir, "output.json"), JSON.stringify({ captured: raw.length, dropped: 0 }));
  const baseline = failed
    ? { state: "tests_failed", message: "Go tests failed in the selected module." }
    : { state: "passed", message: "Baseline tests passed." };
  const result = spec.tool === "run_baseline_check"
    ? { baseline }
    : { error: { message: "unexpected check tool: " + spec.tool } };
  process.stdin.destroy();
  process.stdout.write(JSON.stringify(result) + "\n", () => process.exit(0));
});
`), 0o600))

	var failNextBaseline atomic.Bool
	vp := startViewsProject(t, controlplane.Options{
		WorkspaceDir:     repo,
		ObserveWorkspace: controlplane.ObserveLocalWorkspace,

		CheckHelper: func() *exec.Cmd {
			if failNextBaseline.Swap(false) {
				return exec.Command(node, helperScript, "fail")
			}
			return exec.Command(node, helperScript)
		},
		CheckTimeout: time.Minute,
	})
	guideToken := vp.agent(t, "guide")

	const reviewPath = "/__test/migration-branch/review"
	const mainPath = "/__test/migration-branch/main"
	const importsPath = "/__test/migration-branch/import-opening"
	const advancePath = "/__test/migration-branch/advance"
	const rerunPath = "/__test/migration-branch/advance-rerun"
	upstream := *vp.handler.Load()
	var routed http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && (r.URL.Path == reviewPath || r.URL.Path == mainPath || r.URL.Path == importsPath ||
			r.URL.Path == advancePath || r.URL.Path == rerunPath) {
			args := []string{"switch", "main"}
			switch r.URL.Path {
			case reviewPath:
				args = []string{"switch", "-c", "boundary-review"}
			case importsPath:
				args = []string{"switch", "assignable-imports"}
			case advancePath:
				args = []string{"merge", "--ff-only", "assignable-imports"}
			case rerunPath:
				args = []string{"merge", "--ff-only", "rerun-imports"}
			}
			cmd := exec.CommandContext(r.Context(), "git", append([]string{"-C", repo}, args...)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				http.Error(w, string(out), http.StatusInternalServerError)
				return
			}
			if r.URL.Path == rerunPath {
				failNextBaseline.Store(true)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/__test/architect-begin-migration" {
			migReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, vp.state.Origin()+"/changes/migration", r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			migReq.Header.Set("Authorization", "Bearer "+guideToken)
			migReq.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(migReq)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			body, err := io.ReadAll(resp.Body)
			if closeErr := resp.Body.Close(); err == nil {
				err = closeErr
			}
			if err != nil || resp.StatusCode != http.StatusCreated {
				http.Error(w, "begin_migration_change failed: "+string(body), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if _, err := w.Write(body); err != nil {
				t.Errorf("write migration response: %v", err)
			}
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
		Migration:        true,
		CaptureDirectory: os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	require.NotNil(t, facts.Migration)
	assert.True(t, facts.Migration.StrategyShown, "Discover did not show the observed design folder and both choices")
	assert.True(t, facts.Migration.StartMigrationLabel, "the separate migration choice did not update the composer button to Start migration")
	assert.True(t, facts.Migration.HoldingShown, "submitting a migrate_first request did not show the migration hold after baseline passed")
	assert.True(t, facts.Migration.DesigningLinkShown, "opening the migration via begin_migration_change did not surface the Open migration link")
	assert.NotEmpty(t, facts.Migration.MigrationChangeID)
	assert.Empty(t, facts.Migration.Violations, "migrate-first flow triggered CSP violations")
	for _, r := range facts.Migration.Responsive {
		assert.LessOrEqual(t, r.DocumentScrollWidth, r.ViewportWidth, "horizontal overflow at %dpx", r.Width)
	}
	browser.StopAndCheck(t)
}
