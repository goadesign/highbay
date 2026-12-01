package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/project"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/eval"

	"github.com/goadesign/highbay/internal/verify"
)

// TestStandaloneVerifyToolsEnvPreservesShellSelection covers PATH without
// account configuration, the account tools default, and an explicit directory.
func TestStandaloneVerifyToolsEnvPreservesShellSelection(t *testing.T) {
	t.Setenv(verify.BuildToolsDirEnv, "")
	require.NoError(t, os.Unsetenv(verify.BuildToolsDirEnv))
	runtime := projectRuntime{configRoot: func() (string, error) {
		return "", errors.New("no user configuration directory")
	}}
	env, err := runtime.standaloneVerifyToolsEnv()
	require.NoError(t, err)
	assert.Empty(t, env)

	runtime.configRoot = func() (string, error) { return t.TempDir(), nil }
	t.Setenv(verify.BuildToolsDirEnv, "")
	env, err = runtime.standaloneVerifyToolsEnv()
	require.NoError(t, err)
	require.Len(t, env, 1)
	assert.Contains(t, env[0], "/highbay/operator/tools")

	t.Setenv(verify.BuildToolsDirEnv, "/explicit/tools")
	runtime.configRoot = func() (string, error) {
		t.Fatal("an explicit selection needs no account configuration lookup")
		return "", nil
	}
	env, err = runtime.standaloneVerifyToolsEnv()
	require.NoError(t, err)
	assert.Empty(t, env)
}

// TestParseVerifyFlagsBuildsTheExplicitPlan checks required inputs and every
// supported spelling of the report-view flag without starting a run.
func TestParseVerifyFlagsBuildsTheExplicitPlan(t *testing.T) {
	complete := []string{
		"-candidate-repo", "/repos/candidate",
		"-candidate-commit", "1111111111111111111111111111111111111111",
		"-candidate-module", "examples/incidents",
		"-binary", "intake=./services/intake/cmd/intake",
		"-binary", "correlator=./services/correlator/cmd/correlator",
		"-binary", "commander=./services/commander/cmd/commander",
		"-suite-repo", "/repos/suite",
		"-suite-commit", "2222222222222222222222222222222222222222",
		"-suite-module", "examples/incidents/eval",
		"-suite-command", "./gen/cmd/incidents-evals",
		"-request-revision", "rev-1",
		"-work-dir", "/private/work",
		"-report-dir", "/private/reports",
	}
	wantPlan := verify.Plan{
		CandidateRepo:   "/repos/candidate",
		CandidateCommit: "1111111111111111111111111111111111111111",
		CandidateModule: "examples/incidents",
		Binaries: map[string]string{
			"intake":     "./services/intake/cmd/intake",
			"correlator": "./services/correlator/cmd/correlator",
			"commander":  "./services/commander/cmd/commander",
		},
		SuiteRepo:       "/repos/suite",
		SuiteCommit:     "2222222222222222222222222222222222222222",
		SuiteModule:     "examples/incidents/eval",
		SuiteCommand:    "./gen/cmd/incidents-evals",
		RequestRevision: "rev-1",
		WorkDir:         "/private/work",
		ReportDir:       "/private/reports",
		Tests:           verify.TestsEvaluator,
	}

	cases := []struct {
		name            string
		args            []string
		wantBuilderView bool
		wantErr         string
	}{
		{name: "omitted builder view defaults to true", args: complete, wantBuilderView: true},
		{name: "bare builder view", args: append([]string{"-builder-view"}, complete...), wantBuilderView: true},
		{name: "explicit true builder view", args: append([]string{"-builder-view=true"}, complete...), wantBuilderView: true},
		{name: "explicit false prints full report", args: append([]string{"-builder-view=false"}, complete...)},
		{
			name:    "no flags names every required flag",
			args:    nil,
			wantErr: "verify requires -candidate-repo, -candidate-commit, -suite-repo, -suite-commit, -suite-command, -request-revision, -work-dir, -report-dir, -binary",
		},
		{name: "missing request revision", args: without(complete, "-request-revision"), wantErr: "verify requires -request-revision"},
		{name: "missing binaries", args: without(complete, "-binary"), wantErr: "verify requires -binary"},
		{name: "repeated binary name", args: append(complete, "-binary", "intake=./cmd/other"), wantErr: `binary name "intake" is repeated`},
		{name: "binary without package", args: append(complete, "-binary", "tool="), wantErr: `binary "tool=" must be name=package`},
		{name: "binary without name", args: append(complete, "-binary", "=./cmd/tool"), wantErr: `binary "=./cmd/tool" must be name=package`},
		{name: "binary without separator", args: append(complete, "-binary", "tool"), wantErr: `binary "tool" must be name=package`},
		{name: "positional argument", args: append(complete, "extra"), wantErr: `unexpected arguments ["extra"]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, timeout, builderView, err := parseVerifyFlags(tc.args)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, wantPlan, plan)
			assert.Zero(t, timeout, "highbay verify imposes no time limit unless -timeout is given")
			assert.Equal(t, tc.wantBuilderView, builderView)
		})
	}
	t.Run("module directories default to the repository root", func(t *testing.T) {
		plan, _, _, err := parseVerifyFlags(without(without(complete, "-candidate-module"), "-suite-module"))
		require.NoError(t, err)
		want := wantPlan
		want.CandidateModule, want.SuiteModule = ".", "."
		assert.Equal(t, want, plan)
	})
}

func TestWriteVerifyReportPrintsBeforeFailing(t *testing.T) {
	report := verify.Report{
		Digest: "abc123",
		Counts: verify.Counts{Required: 2, Passed: 1, Failed: 1},
		Scenarios: []verify.ScenarioResult{
			{ID: "refund_within_limit", Outcome: verify.OutcomePassed},
			{ID: "cross_customer_refund_refused", Holdout: true, Outcome: verify.OutcomeFailed},
		},
	}
	cases := []struct {
		name        string
		passed      bool
		builderView bool
		wantIDs     []string
		wantErr     string
	}{
		{name: "passed full report", passed: true, wantIDs: []string{"refund_within_limit", "cross_customer_refund_refused"}},
		{name: "failed full report", wantIDs: []string{"refund_within_limit", "cross_customer_refund_refused"}, wantErr: "verification did not pass (report abc123)"},
		{name: "failed builder view hides holdout names", builderView: true, wantIDs: []string{"refund_within_limit", "holdout-1"}, wantErr: "verification did not pass (report abc123)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := report
			r.Passed = tc.passed
			var out bytes.Buffer
			err := writeVerifyReport(&out, r, tc.builderView)
			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			var printed struct {
				Scenarios []struct {
					ID string `json:"id"`
				} `json:"scenarios"`
			}
			require.NoError(t, json.Unmarshal(out.Bytes(), &printed))
			ids := make([]string, 0, len(printed.Scenarios))
			for _, s := range printed.Scenarios {
				ids = append(ids, s.ID)
			}
			assert.Equal(t, tc.wantIDs, ids)
			if tc.builderView {
				assert.NotContains(t, out.String(), "cross_customer_refund_refused")
			}
		})
	}

	// A repair scenario whose record of the binaries it ran failed Highbay's
	// artifact check: the check's detail quotes what the test program
	// reported, so only the full report prints it.
	const planted = "FAKE_HOLDOUT_refund_over_limit_417"
	mismatched, err := verify.Assemble(
		verify.Binding{
			CandidateCommit: "abc", RequestRevision: "rev-1", SuiteID: "orders_acceptance",
			SuiteCommit: "suite-1", Artifacts: map[string]string{"orders": "d1"}, Environment: "sim",
		},
		verify.Suite{ID: "orders_acceptance", Environment: "sim", Scenarios: []verify.Scenario{{ID: "refund_within_limit"}}},
		eval.Report{SuiteID: "orders_acceptance", Scenarios: []eval.ScenarioReport{{
			ID: "refund_within_limit", StartedAt: time.Now(), Passed: true,
			Result: &eval.Result{
				Checks:    []eval.Check{{Name: "check", Passed: true}},
				Artifacts: []eval.Artifact{{Name: "candidate:orders", URI: "sha256:" + planted}},
			},
		}}}, 0)
	require.NoError(t, err)
	views := []struct {
		name        string
		builderView bool
		want        string
		wantAbsent  []string
	}{
		{
			name: "full report keeps the artifact check's detail",
			want: "scenario executed orders with digest " + planted + ", bound d1",
		},
		{
			name:        "builder view names the failed artifact check only",
			builderView: true,
			want: "The test program's record of the binaries it ran does not match what Highbay built " +
				"(it recorded a binary whose digest is not that of the binary Highbay built), " +
				"so no check of this scenario counts; the full detail is in the saved report named by report_digest.",
			wantAbsent: []string{planted, "candidate:"},
		},
	}
	for _, tc := range views {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := writeVerifyReport(&out, mismatched, tc.builderView)
			require.EqualError(t, err, "verification did not pass (report "+mismatched.Digest+")")
			var printed struct {
				Scenarios []struct {
					Outcome string `json:"outcome"`
					Error   string `json:"error"`
					Detail  struct {
						Error string `json:"error"`
					} `json:"detail"`
				} `json:"scenarios"`
			}
			require.NoError(t, json.Unmarshal(out.Bytes(), &printed))
			require.Len(t, printed.Scenarios, 1)
			assert.Equal(t, "harness_error", printed.Scenarios[0].Outcome)
			// The builder view carries the error on the scenario; the full
			// report carries it in the scenario's detail.
			assert.Equal(t, tc.want, printed.Scenarios[0].Error+printed.Scenarios[0].Detail.Error)
			for _, absent := range tc.wantAbsent {
				assert.NotContains(t, out.String(), absent)
			}
		})
	}
}

// TestWriteVerifySummaryKeepsJSONOnStdoutAndHoldoutsHidden verifies the one
// human-readable line highbay verify writes to stderr: it gives the verdict,
// counts and non-passing scenarios with each ID quoted, so an ID containing a
// line break keeps it on one line; the report on stdout stays decodable JSON
// on its own, and the parsed default never prints a holdout's name. Explicit
// -builder-view=false preserves the full report and summary.
func TestWriteVerifySummaryKeepsJSONOnStdoutAndHoldoutsHidden(t *testing.T) {
	args := []string{
		"-candidate-repo", "/repos/candidate",
		"-candidate-commit", strings.Repeat("1", 40),
		"-binary", "orders=./cmd/orders",
		"-suite-repo", "/repos/suite",
		"-suite-commit", strings.Repeat("2", 40),
		"-suite-command", "./cmd/fixture-evals",
		"-request-revision", "rev-1",
		"-work-dir", "/private/work",
		"-report-dir", "/private/reports",
	}
	report := verify.Report{
		Digest: "abc123",
		Counts: verify.Counts{Required: 3, Passed: 1, Failed: 1, NotRun: 1},
		Scenarios: []verify.ScenarioResult{
			{ID: "refund_within_limit", Outcome: verify.OutcomePassed},
			{ID: "cross_customer_refund_refused", Holdout: true, Outcome: verify.OutcomeFailed},
			{ID: "slow\nrefund", Outcome: verify.OutcomeNotRun},
		},
	}
	cases := []struct {
		name      string
		suiteExit int
		flags     []string
		want      string
	}{
		{
			name:  "full report names every non-passing scenario",
			flags: []string{"-builder-view=false"},
			want: "highbay: verification report did not pass: 1/3 scenarios passed; failed: 1, not run: 1, harness errors: 0; " +
				`not passing: "cross_customer_refund_refused", "slow\nrefund" (report abc123)` + "\n",
		},
		{
			name: "default builder view names holdouts only by number",
			want: "highbay: verification report did not pass: 1/3 scenarios passed; failed: 1, not run: 1, harness errors: 0; " +
				`not passing: "holdout-1", "slow\nrefund" (report abc123)` + "\n",
		},
		{
			name: "a failed suite run is said", suiteExit: 2,
			want: "highbay: verification report did not pass: 1/3 scenarios passed; failed: 1, not run: 1, harness errors: 0; " +
				`the suite run itself failed; not passing: "holdout-1", "slow\nrefund" (report abc123)` + "\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, builderView, err := parseVerifyFlags(append(tc.flags, args...))
			require.NoError(t, err)
			r := report
			r.SuiteExit = tc.suiteExit
			var stdout, stderr bytes.Buffer
			// runVerify writes the JSON first and the summary after it.
			require.Error(t, writeVerifyReport(&stdout, r, builderView), "every case is a report that did not pass")
			writeVerifySummary(&stderr, r, builderView)
			assert.Equal(t, tc.want, stderr.String())
			assert.Equal(t, 1, strings.Count(stderr.String(), "\n"), "an ID with a line break stays on the summary's one line")
			var wantReport any = r
			if builderView {
				wantReport = r.ForBuilders()
				assert.NotContains(t, stderr.String(), "cross_customer_refund_refused")
			}
			wantJSON, err := json.Marshal(wantReport)
			require.NoError(t, err)
			assert.JSONEq(t, string(wantJSON), stdout.String(), "stdout holds only the chosen report JSON")
		})
	}

	// A passing report can also be the partial report of a run stopped after
	// its suite passed; the line describes the report, and runVerify's
	// interruption error follows it.
	t.Run("a passing report has no not-passing list", func(t *testing.T) {
		passing := verify.Report{
			Digest: "def456", Passed: true,
			Counts:    verify.Counts{Required: 1, Passed: 1},
			Scenarios: []verify.ScenarioResult{{ID: "refund_within_limit", Outcome: verify.OutcomePassed}},
		}
		var stderr bytes.Buffer
		writeVerifySummary(&stderr, passing, false)
		assert.Equal(t, "highbay: verification report passed: 1/1 scenarios passed; failed: 0, not run: 0, harness errors: 0 (report def456)\n", stderr.String())
	})
}

func TestRunPrintsHelpAndDispatchesCommands(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		wantUsage bool
		wantErr   string
	}{
		{name: "no arguments", args: nil},
		{name: "help", args: []string{"help"}, wantUsage: true},
		{name: "-h", args: []string{"-h"}, wantUsage: true},
		{name: "--help", args: []string{"--help"}, wantUsage: true},
		{name: "help help", args: []string{"help", "help"}, wantUsage: true},
		{name: "help -h", args: []string{"help", "-h"}, wantUsage: true},
		{name: "help for a command", args: []string{"help", "verify"}},
		{name: "command -h", args: []string{"preview", "-h"}},
		{name: "command --help", args: []string{"approve", "--help"}},
		{name: "help for an unknown command", args: []string{"help", "deploy"}, wantErr: `unknown command "deploy"`},
		{name: "help with two commands", args: []string{"help", "verify", "approve"}, wantErr: "unexpected arguments"},
		{name: "unknown command", args: []string{"unknown"}, wantErr: `unknown command "unknown"; run "highbay help"`},
		{name: "verify without flags", args: []string{"verify"}, wantErr: "verify requires -candidate-repo"},
		{name: "approve without flags", args: []string{"approve"}, wantErr: "approve requires -report"},
		{name: "init without flags", args: []string{"init"}, wantErr: "init requires -dir and -module"},
		{name: "help for init", args: []string{"help", "init"}},
		{name: "init with a mutable version", args: []string{"init", "-dir", "x", "-module", "example.com/x", "-highbay-version", "latest"}, wantErr: "not an exact module version"},

		{name: "diff with a stray argument", args: []string{"diff", "-old-dir", "a", "-new-dir", "b", "c"}, wantErr: `unexpected arguments ["c"]`},
		{name: "preview with a bad flag", args: []string{"preview", "-nope"}, wantErr: "flag provided but not defined"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			var err error
			if tc.args == nil {
				err = runWithRuntime(tc.args, &out, projectDispatchRuntime(t))
			} else {
				err = run(tc.args, &out)
			}
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
			if tc.args == nil {
				assert.Contains(t, out.String(), "Highbay is running for")
			} else if tc.wantUsage {
				assert.Equal(t, usage, out.String())
			} else {
				assert.Empty(t, out.String())
			}
		})
	}
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = r.Close()
		_ = w.Close()
	})
	saved := os.Stderr
	os.Stderr = w
	func() {
		defer func() { os.Stderr = saved }()
		fn()
	}()
	require.NoError(t, w.Close())
	out, err := io.ReadAll(r)
	require.NoError(t, err)
	return string(out)
}

// without returns a copy of args with every occurrence of the flag named name
// and its value removed.
func without(args []string, name string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == name {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// projectDispatchRuntime proves no-argument dispatch through actual management HTTP
// while replacing terminal and browser effects and every state-root resolution.
func projectDispatchRuntime(t *testing.T) projectRuntime {
	t.Helper()
	root := t.TempDir()
	runtime := testProjectRuntimeAt(root)
	bindFixtureTeamEffects(&runtime)
	runtime.preflight = func(bool) error { return nil }
	runtime.waitTerminal = func(ctx context.Context, id string) (bool, error) { <-ctx.Done(); return false, nil }
	starts, opens := 0, 0
	runtime.startTerminal = func(ctx context.Context, state *project.State) (string, error) {
		starts++
		management, err := project.NewServer(state, func() {}, fixtureTeamDependencies(state))
		if err != nil {
			return "", err
		}
		cp, err := controlplane.New(fixtureProjectOptions(state, management))
		if err != nil {
			return "", err
		}
		t.Cleanup(func() { assert.NoError(t, cp.Close()) })
		listener, err := net.Listen("tcp", state.Address())
		if err != nil {
			return "", err
		}
		require.NoError(t, management.PublishRunning(os.Getpid(), "stand-in"))
		server := &http.Server{Handler: management.Handler(controlplane.NewHTTPHandler(cp, management.Authenticate)), ReadHeaderTimeout: time.Second}
		t.Cleanup(func() { assert.NoError(t, server.Close()) })
		go func() {
			if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
				assert.NoError(t, err)
			}
		}()
		return "stand-in", nil
	}
	runtime.openViews = func(ctx context.Context, link string) error {
		opens++
		assert.Contains(t, link, "/views#link=")
		return nil
	}
	t.Cleanup(func() { assert.Equal(t, 1, starts); assert.Equal(t, 1, opens) })
	return runtime
}

// TestDefaultProjectEffectsAreBlocked prevents dispatch regressions from reaching
// user config, real terminals, or the browser when a test omits its stand-ins.
func TestDefaultProjectEffectsAreBlocked(t *testing.T) {
	runtime := testProjectRuntime()
	_, err := runtime.configRoot()
	require.ErrorContains(t, err, "test-owned configuration directory")
	_, err = runtime.startTerminal(t.Context(), nil)
	require.ErrorContains(t, err, "cannot start real")
	_, err = runtime.readTerminal(t.Context(), "unused")
	require.ErrorContains(t, err, "cannot read real")
	require.ErrorContains(t, runtime.openViews(t.Context(), "unused"), "cannot open real")
	_, err = runtime.startDaemon(nil)
	require.ErrorContains(t, err, "cannot start real project daemons")
	_, err = runtime.teamDependencies(t.Context(), nil)
	require.ErrorContains(t, err, "cannot resolve or change real project teams")
	// The constructor fixtures bind in-memory stand-ins: opting into startup
	// stand-ins must never reach a real herdr-core or Chorus.
	isolateServeWorkspace(t)
	state, err := fixtureProjectState(t.TempDir())
	require.NoError(t, err)
	dependencies := fixtureTeamDependencies(state)
	terminals, err := dependencies.DialTerminals(t.Context())
	require.NoError(t, err)
	assert.IsType(t, &fixtureTerminals{}, terminals)
	chorus, err := dependencies.ConnectChorus(t.Context())
	require.NoError(t, err)
	assert.IsType(t, fixtureChorus{}, chorus)
	require.ErrorContains(t, run(nil, io.Discard), "cannot start real")
}
