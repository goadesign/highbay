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
	"testing"
	"time"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/uxplayer/teamfixture"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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

// TestParseVerifyFlagsBuildsTheExplicitPlan checks required inputs without
// starting a run.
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
		name    string
		args    []string
		wantErr string
	}{
		{name: "complete", args: complete},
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
			plan, timeout, err := parseVerifyFlags(tc.args)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, wantPlan, plan)
			assert.Zero(t, timeout, "highbay verify imposes no time limit unless -timeout is given")
		})
	}
	t.Run("module directories default to the repository root", func(t *testing.T) {
		plan, _, err := parseVerifyFlags(without(without(complete, "-candidate-module"), "-suite-module"))
		require.NoError(t, err)
		want := wantPlan
		want.CandidateModule, want.SuiteModule = ".", "."
		assert.Equal(t, want, plan)
	})
}

// TestWriteVerifyReportPrintsBeforeFailing checks that stdout gets the whole
// report as JSON, including when the command then fails.
func TestWriteVerifyReportPrintsBeforeFailing(t *testing.T) {
	report := verify.Report{
		Digest: "abc123",
		Counts: verify.Counts{Required: 2, Passed: 1, Failed: 1},
		Scenarios: []verify.ScenarioResult{
			{ID: "refund_within_limit", Outcome: verify.OutcomePassed},
			{ID: "cross_customer_refund_refused", Outcome: verify.OutcomeFailed},
		},
	}
	for _, tc := range []struct {
		name    string
		passed  bool
		wantErr string
	}{
		{name: "passed", passed: true},
		{name: "failed", wantErr: "verification did not pass (report abc123)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := report
			r.Passed = tc.passed
			var out bytes.Buffer
			err := writeVerifyReport(&out, r)
			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			want, err := json.Marshal(r)
			require.NoError(t, err)
			assert.JSONEq(t, string(want), out.String())
		})
	}
}

// TestWriteVerifySummaryNamesEveryScenarioThatDidNotPass verifies the one
// human-readable line highbay verify writes to stderr: it gives the verdict,
// counts and non-passing scenarios with each ID quoted, so an ID containing a
// line break keeps it on one line.
func TestWriteVerifySummaryNamesEveryScenarioThatDidNotPass(t *testing.T) {
	report := verify.Report{
		Digest: "abc123",
		Counts: verify.Counts{Required: 3, Passed: 1, Failed: 1, NotRun: 1},
		Scenarios: []verify.ScenarioResult{
			{ID: "refund_within_limit", Outcome: verify.OutcomePassed},
			{ID: "cross_customer_refund_refused", Outcome: verify.OutcomeFailed},
			{ID: "slow\nrefund", Outcome: verify.OutcomeNotRun},
		},
	}
	for _, tc := range []struct {
		name      string
		suiteExit int
		want      string
	}{
		{
			name: "scenarios did not pass",
			want: "highbay: verification report did not pass: 1/3 scenarios passed; failed: 1, not run: 1, harness errors: 0; " +
				`not passing: "cross_customer_refund_refused", "slow\nrefund" (report abc123)` + "\n",
		},
		{
			name: "a failed suite run is said", suiteExit: 2,
			want: "highbay: verification report did not pass: 1/3 scenarios passed; failed: 1, not run: 1, harness errors: 0; " +
				`the suite run itself failed; not passing: "cross_customer_refund_refused", "slow\nrefund" (report abc123)` + "\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := report
			r.SuiteExit = tc.suiteExit
			var stderr bytes.Buffer
			writeVerifySummary(&stderr, r)
			assert.Equal(t, tc.want, stderr.String())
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
		writeVerifySummary(&stderr, passing)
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
		{name: "example init with a mutable version", args: []string{"init", "-example", "-dir", "x", "-module", "example.com/x", "-highbay-version", "latest"}, wantErr: "not an exact module version"},

		{name: "diff with a stray argument", args: []string{"diff", "-old-dir", "a", "-new-dir", "b", "c"}, wantErr: `unexpected arguments ["c"]`},
		{name: "preview with a bad flag", args: []string{"preview", "-nope"}, wantErr: "flag provided but not defined"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			var err error
			if tc.args == nil {
				t.Chdir(t.TempDir())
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
		cp, err := newControlPlaneFixture(fixtureProjectOptions(state, management))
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
	assert.IsType(t, teamfixture.TerminalConnection{}, terminals)
	chorus, err := dependencies.ConnectChorus(t.Context())
	require.NoError(t, err)
	assert.IsType(t, &teamfixture.Team{}, chorus)
	require.ErrorContains(t, run(nil, io.Discard), "cannot start real")
}
