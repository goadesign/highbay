package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/testmodule"
)

// TestVerificationSettingsReadsTheOperatorsPlanStrictly exercises named-file setup and startup reload.
func TestVerificationSettingsReadsTheOperatorsPlanStrictly(t *testing.T) {
	isolateServeWorkspace(t)
	complete := `{"candidate_repo":"/srv/app.git","candidate_module":".","binaries":{"app":"./cmd/app"},"suite_repo":"/srv/eval.git","suite_commit":"` + strings.Repeat("b", 40) + `","suite_module":".","suite_command":"./cmd/app-evals","timeout":"30m"}`
	path := filepath.Join(t.TempDir(), "verification.json")
	require.NoError(t, os.WriteFile(path, []byte(complete), 0o600))
	require.NoError(t, runProjectSettings("verification", []string{"set", path}, io.Discard))
	ws, err := configureServeWorkspace()
	require.NoError(t, err)
	cfg := ws.verification
	require.NotNil(t, cfg)
	assert.Equal(t, ws.runsDir, cfg.RunsDir)
	assert.Equal(t, filepath.Join(filepath.Dir(ws.cardsDir), "reports"), cfg.Plan.ReportDir)
	assert.Equal(t, map[string]string{"app": "./cmd/app"}, cfg.Plan.Binaries)
	assert.Equal(t, "./cmd/app-evals", cfg.Plan.SuiteCommand)
	assert.Empty(t, cfg.Plan.CandidateCommit)
	assert.Empty(t, cfg.Plan.WorkDir)
	require.Len(t, cfg.Command, 1)
	assert.Equal(t, 30*time.Minute, cfg.Timeout)
	for _, tc := range []struct{ name, content, wantErr string }{
		{"unknown field", `{"runs_dir":"x","suite":"y"}`, "unknown field"},
		{"missing fields", `{}`, "are missing candidate_repo, candidate_module, suite_repo, suite_commit, suite_module, suite_command, timeout, binaries"},
		{"trailing data", complete + `{}`, "data after the configuration"},
		{"bad timeout", strings.Replace(complete, `"30m"`, `"soon"`, 1), "must be a positive duration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(path, []byte(tc.content), 0o600))
			assert.ErrorContains(t, runProjectSettings("verification", []string{"set", path}, io.Discard), tc.wantErr)
			current, err := configureServeWorkspace()
			require.NoError(t, err)
			assert.Equal(t, cfg, current.verification, "invalid replacement preserves stored plan")
		})
	}
	assert.ErrorIs(t, runProjectSettings("verification", []string{"set", filepath.Join(t.TempDir(), "missing.json")}, io.Discard), os.ErrNotExist)
}

// TestConfigureServeWorkspaceBindsTheNamedProject checks which project folder
// the project server binds, from a relative path or through a link's parent,
// and that without stored verification settings it verifies with the tests
// accepted for each change, keeping runs and reports outside the project.
// Which commits a run uses is the control plane's choice, at each call.
func TestConfigureServeWorkspaceBindsTheNamedProject(t *testing.T) {
	isolateGitConfig(t)
	// assertWrittenTestRuns checks that ws runs the tests accepted for each
	// change, with this highbay executable, outside project.
	assertWrittenTestRuns := func(t *testing.T, ws workspaceServeConfig, project string) {
		t.Helper()
		assert.Nil(t, ws.verification)
		require.NotNil(t, ws.writtenTestRuns)
		require.Len(t, ws.writtenTestRuns.Command, 1, "runs re-execute this highbay executable")
		assert.Equal(t, defaultProjectVerifyTimeout, ws.writtenTestRuns.Timeout)
		assertOutsideDirectory(t, ws.runsDir, project)
		assertOutsideDirectory(t, ws.writtenTestRuns.ReportDir, project)
	}

	t.Run("relative paths resolve from the working directory", func(t *testing.T) {
		repo := newGitRepo(t)
		project := filepath.Join(repo, "services", "shop")
		writeStarter(t, project, "example.com/shop")
		gitCommitAll(t, repo, "starter")
		for _, start := range []struct{ dir, arg string }{{project, "."}, {repo, "services/shop"}} {
			isolateServeWorkspace(t)
			t.Chdir(start.dir)
			ws, err := configureServeWorkspace(start.arg)
			require.NoError(t, err, "project %s from %s", start.arg, start.dir)
			assert.Equal(t, project, ws.workspaceDir)
			assertWrittenTestRuns(t, ws, project)
		}
	})

	t.Run("symlink parent paths select the linked project", func(t *testing.T) {
		repo := newGitRepo(t)
		writeStarter(t, repo, "example.com/shop")
		gitCommitAll(t, repo, "starter")
		nested := filepath.Join(repo, "nested")
		require.NoError(t, os.Mkdir(nested, 0o700))

		other := newGitRepo(t)
		writeStarter(t, other, "example.com/other")
		gitCommitAll(t, other, "other starter")
		require.NoError(t, os.Symlink(nested, filepath.Join(other, "alias")))

		// Keep the raw parent component: filepath.Join would erase the link.
		for _, arg := range []string{"alias/..", other + "/alias/.."} {
			isolateServeWorkspace(t)
			t.Chdir(other)
			ws, err := configureServeWorkspace(arg)
			require.NoError(t, err, "project %s", arg)
			assert.Equal(t, repo, ws.workspaceDir, "project %s", arg)
			assertWrittenTestRuns(t, ws, repo)
		}
	})
}

// TestStoredVerificationSupportsIndependentEvaluatorRepositories verifies project
// workspace binding and externally stored evaluator settings compose on older
// Git. The non-short subtest uses supported Git to save the bound project's
// evaluated draft through the public refresh/proposal flow.
func TestStoredVerificationSupportsIndependentEvaluatorRepositories(t *testing.T) {
	isolateServeWorkspace(t)

	root := t.TempDir()
	opsSessionDir := filepath.Join(root, "ops", "session")
	shopDir := filepath.Join(root, "work", "shop")
	require.NoError(t, os.MkdirAll(opsSessionDir, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(shopDir, "design"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(shopDir, "design", "design.go"), []byte("package design\n// shop workspace design\n"), 0o644))
	runTestGit(t, filepath.Join(root, "work"), "init", "-q")

	// Simulate Git <= 2.44 (rejecting --no-lazy-fetch) to verify that explicit
	// stored verification settings and startup binding need no draft Git reads.
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)
	fakeBin := filepath.Join(root, "fake-git-244")
	require.NoError(t, os.MkdirAll(fakeBin, 0o700))
	script := "#!/bin/sh\nfor arg in \"$@\"; do\n  if [ \"$arg\" = \"--no-lazy-fetch\" ]; then\n    printf 'unknown option: --no-lazy-fetch\\nusage: git [-v | --version] [-h | --help]\\n' >&2\n    exit 129\n  fi\ndone\nexec \"" + realGit + "\" \"$@\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(fakeBin, "git"), []byte(script), 0o700))
	originalPath := os.Getenv("PATH")
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+originalPath)

	verPath := filepath.Join(root, "ops", "shop-eval.json")
	verContent := `{"candidate_repo":"` + shopDir + `","candidate_module":".","binaries":{"shop":"./cmd/shop"},` +
		`"suite_repo":"` + filepath.Join(root, "ops", "eval-repo") + `","suite_commit":"` + strings.Repeat("d", 40) + `",` +
		`"suite_module":".","suite_command":"./cmd/shop-evals","timeout":"15m"}`
	require.NoError(t, os.WriteFile(verPath, []byte(verContent), 0o600))

	t.Chdir(shopDir)
	require.NoError(t, runProjectSettings("verification", []string{"set", verPath}, io.Discard))
	opts, err := serveOptions(nil)
	require.NoError(t, err)
	require.NotNil(t, opts.Verification)
	boundProject, err := filepath.EvalSymlinks(shopDir)
	require.NoError(t, err)
	assert.Equal(t, boundProject, opts.WorkspaceDir, "stored verification settings preserve the bound project")
	assert.Nil(t, opts.WrittenTestRuns, "stored verification settings leave no runs of written tests")
	expectedSuite, err := filepath.EvalSymlinks(filepath.Join(root, "ops"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(expectedSuite, "eval-repo"), opts.Verification.Plan.SuiteRepo)
	assert.Equal(t, 15*time.Minute, opts.Verification.Timeout)
	opts.Team = fixtureWorkflowTeam("alice@example.com")
	opts.BuildCacheDir = testmodule.CompilerCache(t)
	cp, err := controlplane.New(opts)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })

	t.Run("proposal adopts the evaluated project draft", func(t *testing.T) {
		if testing.Short() {
			t.Skip("evaluates the real bound project draft; the full suite covers refresh adoption")
		}
		// Draft reads require Git's no-lazy-fetch support. The older-Git shim
		// above covers settings/startup only, not this evaluated design flow.
		t.Setenv("PATH", originalPath)
		files := testmodule.Snapshot(t, "", `package design

import . "goa.design/goa/v3/dsl"

// shop workspace design
var _ = API("shop", func() {})
var _ = Service("shop", func() {
	Method("health", func() {
		Result(String)
		HTTP(func() { GET("/health") })
	})
})
`)
		for name, content := range files {
			file := filepath.Join(shopDir, filepath.FromSlash(name))
			require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
			require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
		}
		alice := controlplane.WithPrincipal(context.Background(), controlplane.Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: controlplane.CallerUser})
		refresh := mustRefreshStory(t, cp, alice)
		// Adoption must retain the evaluated draft, even when the project folder
		// changes after the selected refresh has completed.
		require.NoError(t, os.WriteFile(filepath.Join(shopDir, "design", "design.go"), []byte("package design\n// later project edit\n"), 0o644))
		guide := controlplane.WithPrincipal(t.Context(), controlplane.Principal{ID: "alice@example.com", CallerID: "guide", Kind: controlplane.CallerGuide})
		brief, err := cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Add coupon validation"})
		require.NoError(t, err)
		_, err = cp.ProposeChange(alice, &genhighbay.ProposeChangePayload{
			ChangeID:         brief.ChangeID,
			Prompt:           "Add coupon validation",
			StoryRefreshOpID: refresh.OpID,
			Analysis: &genhighbay.CP1Analysis{
				Summary:     "Add coupon validation.",
				Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
				Examples: []*genhighbay.CP1AnalysisExample{{
					Scenario:         "Apply valid coupon",
					InputSummary:     "Valid coupon code SAVE10 on a $50.00 order",
					ExpectedOutcome:  "Discounts the order total to $45.00",
					VerificationKind: "deterministic",
				}},
				PreservedBehaviors: []string{"Checkout without a coupon is unchanged."},
			},
		})
		require.NoError(t, err)
		// The saved card records the evaluated draft selected by op_id.
		sum := sha256.Sum256([]byte(brief.ChangeID))
		raw, err := os.ReadFile(filepath.Join(opts.CardsDir, hex.EncodeToString(sum[:])+".json"))
		require.NoError(t, err)
		var saved struct {
			DesignSource string `json:"design_source"`
		}
		require.NoError(t, json.Unmarshal(raw, &saved))
		assert.Contains(t, saved.DesignSource, "shop workspace design", "stored verification settings preserve adoption of the bound project's evaluated draft")
		assert.NotContains(t, saved.DesignSource, "later project edit")
	})
}

// isolateGitConfig disables system/global Git configuration without changing HOME.
func isolateGitConfig(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

// newGitRepo creates an empty Git repository in a new temporary directory and
// returns its symlink-free path.
func newGitRepo(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	runTestGit(t, dir, "init", "-q")
	return dir
}

// writeStarter writes the files the project server reads from a starter
// created by highbay init with module modulePath: both go.mod files, one file in
// the candidate's command directory and one in the evaluator suite's
// generated program.
func writeStarter(t *testing.T, dir, modulePath string) {
	t.Helper()
	name := path.Base(modulePath)
	files := map[string]string{
		"go.mod":                   "module " + modulePath + "\n\ngo 1.26\n",
		"cmd/" + name + "/main.go": "package main\n",
		"eval/go.mod":              "module " + modulePath + "/eval\n\ngo 1.26\n",
		"eval/gen/cmd/" + name + "-evals/main.go": "package main\n",
	}
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	}
}

// gitCommitAll commits every file in repo and returns the new HEAD commit ID.
func gitCommitAll(t *testing.T, repo, message string) string {
	t.Helper()
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-q", "-m", message)
	return strings.TrimSpace(runTestGit(t, repo, "rev-parse", "HEAD"))
}

// runTestGit runs git in dir with a fixed test identity, no inherited GIT_*
// variables and no system or global configuration (testGitEnv), and returns
// its stdout.
func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Highbay Test",
		"-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = testGitEnv()
	out, err := cmd.Output()
	require.NoError(t, err, "git %v", args)
	return string(out)
}

// testGitEnv returns the environment every git command a test runs gets: the
// test process's environment without any GIT_* variable, no system or global
// Git configuration, and the fixed test identity as author and committer. Git
// exports GIT_DIR, GIT_WORK_TREE and GIT_INDEX_FILE to the commands its hooks
// run, so a test started from a hook would otherwise commit into the hook's
// repository instead of its own.
func testGitEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	return append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=Highbay Test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Highbay Test", "GIT_COMMITTER_EMAIL=test@example.com")
}
