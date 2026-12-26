package verifyrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/eval"

	"github.com/goadesign/highbay/internal/modelsettings"
	"github.com/goadesign/highbay/internal/selfexe"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/verify/suite"
)

// TestRequestAndResultIgnoreRemovedFields proves saved verification
// requests and results carrying fields later builds removed still decode:
// run-directory records are written only by verifyrun (the project server
// and its verify-run children, one logical service). Restoring
// DisallowUnknownFields in decodeRequest or decodeResult makes this fail.
func TestRequestAndResultIgnoreRemovedFields(t *testing.T) {
	runID := NewRunID()
	req := Request{RunID: runID, Owner: "cli", AcceptedAt: time.Now().UTC(), Plan: evaluatorPlan}
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	doc["removed_field"] = true
	raw, err = json.Marshal(doc)
	require.NoError(t, err)
	got, err := decodeRequest(runID, raw)
	require.NoError(t, err)
	assert.Equal(t, "cli", got.Owner)

	raw, err = json.Marshal(interrupted("stopped"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &doc))
	doc["removed_field"] = true
	raw, err = json.Marshal(doc)
	require.NoError(t, err)
	gotResult, err := decodeResult(raw)
	require.NoError(t, err)
	assert.Equal(t, ResultNoReport, gotResult.Kind)
}

const (
	// fakeModeEnv selects what the test executor's verification does: "pass"
	// and "failing" save a report that passed or failed, "fail" fails at the
	// build stage, and "hang" creates a store directory, starts a child
	// process in the run's group, records both PIDs, and on cancellation
	// removes the store, as a suite removes its pinned binaries.
	fakeModeEnv = "VERIFYRUN_TEST_FAKE"
	// fakeTimeoutEnv, when set, is the run timeout start uses.
	fakeTimeoutEnv = "VERIFYRUN_TEST_TIMEOUT"
)

// TestMain lets the test binary act as `highbay verify-run supervise|execute`
// so the lifecycle runs in real processes.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "verify-run" {
		// A malformed child invocation must never start the test suite again.
		if len(os.Args) != 5 {
			fmt.Fprintln(os.Stderr, "verify-run needs a role, run directory and build cache directory")
			os.Exit(1)
		}
		os.Exit(helper(os.Args[2], os.Args[3]))
	}
	if len(os.Args) >= 2 && os.Args[1] == "--live" {
		os.Exit(fakeSuiteLive())
	}
	if len(os.Args) == 3 && os.Args[1] == "live-host" {
		os.Exit(liveHost(os.Args[2]))
	}
	if len(os.Args) == 6 && os.Args[1] == "copy-start" {
		os.Exit(startFromCopy(os.Args[2], os.Args[3], os.Args[4], os.Args[5]))
	}
	os.Exit(m.Run())
}

// TestExecutorsRequireAControlPipe starts both worker roles with a file in
// place of their supervisor's pipe. Each refuses before signaling its group.
func TestExecutorsRequireAControlPipe(t *testing.T) {
	self, err := os.Executable()
	require.NoError(t, err)
	for _, role := range []string{"execute", "live"} {
		t.Run(role, func(t *testing.T) {
			file, err := os.Open(os.DevNull)
			require.NoError(t, err)
			defer file.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, self, "verify-run", role, t.TempDir(), t.TempDir())
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			cmd.ExtraFiles = []*os.File{file}
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			require.ErrorAs(t, err, &exit)
			assert.Equal(t, 1, exit.ExitCode())
			assert.Contains(t, string(out), "requires the read end of a control pipe")
		})
	}
}

// TestStopRequestKeepsTheResultOfAReapedExecutor covers cancellation between
// Wait reaping the executor and the supervisor closing its exit channel.
func TestStopRequestKeepsTheResultOfAReapedExecutor(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "true")
	require.NoError(t, cmd.Run())
	signals := make(chan os.Signal, 1)
	signals <- syscall.SIGTERM
	exited, done := make(chan struct{}), make(chan struct{})
	defer close(exited)
	stopped := make(chan string, 1)
	go func() {
		defer close(done)
		stopOnRequest(cmd.Process, 0, signals, exited, stopped)
	}()
	select {
	case <-done:
		assert.Empty(t, stopped)
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation waited for an executor that had already exited")
	}
}

// helper runs one role of the test binary and returns its exit status.
func helper(role, dir string) int {
	var err error
	switch role {
	case "supervise":
		// A supervisor holds the private copy its server passed until it
		// ends, as highbay verify-run does.
		if _, err = selfexe.Adopt(); err == nil {
			err = errors.Join(Supervise(dir, []string{os.Args[0]}, os.Args[4]), selfexe.Release())
		}
	case "execute":
		err = Execute(dir, fakeRun, os.Stdout, os.Stderr)
	case "live":
		err = Live(dir, fakePrepare, fakeLiveProvider, os.Stdout, os.Stderr)
	default:
		err = fmt.Errorf("unknown role %q", role)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// startFromCopy starts a run in the current fake mode from a process that
// runs a private copy of this test binary in copies, as a macOS project
// server does. It prints the run's ID and its supervisor's PID, then
// releases its copy and exits as a stopping server does, leaving the
// supervisor running.
func startFromCopy(copies, root, reports, cache string) int {
	pinned, err := selfexe.Adopt()
	if err == nil && !pinned {
		err = selfexe.Pin(copies, os.Args[1:], os.Environ(), syscall.Exec)
	}
	var command []string
	if err == nil {
		command, err = selfexe.Command()
	}
	runID := NewRunID()
	var supervisor Supervisor
	if err == nil {
		supervisor, err = Start(root, fakeRequest(root, reports, runID, time.Hour), command, nil, cache)
	}
	if err == nil {
		_, err = fmt.Println(runID, supervisor.PID)
	}
	if err == nil {
		err = selfexe.Release()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// fakeRequest is a run of the evaluator under root that saves its report in
// reports, with fields the fake executor does not read set to fixed values.
func fakeRequest(root, reports, runID string, timeout time.Duration) Request {
	return Request{
		RunID: runID, Owner: "alice", ChangeID: "chg", AcceptedAt: time.Now().UTC(), Timeout: timeout,
		Plan: verify.Plan{
			CandidateCommit: strings.Repeat("a", 40), RequestRevision: "rev-1",
			SuiteCommit: strings.Repeat("b", 40), ReportDir: reports,
			WorkDir: filepath.Join(root, runID, "work"), Tests: verify.TestsEvaluator,
		},
	}
}

// evaluatorPlan is the plan of a run or live target whose fields these tests
// do not read: the operator's evaluator, the one test source that keeps the
// caller's environment.
var evaluatorPlan = verify.Plan{Tests: verify.TestsEvaluator}

// fakeRun stands in for verify.Run according to fakeModeEnv.
func fakeRun(
	ctx context.Context, plan verify.Plan, environ []string, values map[string]string,
	record verify.ProgressRecorder, download verify.DownloadRunner,
) (verify.Report, error) {
	switch os.Getenv(fakeModeEnv) {
	case "workspace-preparation":
		return verify.RunWithStartup(ctx, plan, environ, values, os.Args[4], record, download)
	case "startup-failure":
		total := 12
		if err := record(verify.Progress{Stage: verify.StageStartup, ScenarioTotal: &total}); err != nil {
			return verify.Report{}, err
		}
		failure := &suite.StartupFailure{
			Resource: "postgres", Kind: suite.StartupDependency, Cause: suite.StartupEngineUnavailable,
		}
		return verify.Report{}, &verify.StageError{
			Stage: verify.StageStartup, Summary: failure.Error(), Err: failure, Startup: failure,
		}
	case "startup-values":
		judge, _ := lookupEnv(verify.ProgramEnv(plan, environ, plan.WorkDir), "ANTHROPIC_API_KEY")
		_, copied := lookupEnv(environ, "VERIFYRUN_TEST_STARTUP")
		passed := judge == "sentinel-judge" && !copied &&
			values["ANTHROPIC_API_KEY"] == "sentinel-development" &&
			values["VERIFYRUN_TEST_STARTUP"] == "sentinel-startup-only" && len(values) == 2
		return saveReport(plan, passed)
	case "judge":
		// An operator's suite whose judge needs its provider key: preparation
		// runs in this process, the suite from environ.
		if err := writeSettingsReport(filepath.Join(filepath.Dir(plan.WorkDir), "prepare-report"), os.Environ()); err != nil {
			return verify.Report{}, err
		}
		if err := writeSettingsReport(filepath.Join(filepath.Dir(plan.WorkDir), "suite-report"), verify.ProgramEnv(plan, environ, plan.WorkDir)); err != nil {
			return verify.Report{}, err
		}
		programEnv := verify.ProgramEnv(plan, environ, plan.WorkDir)
		toolsDir, _ := lookupEnv(programEnv, verify.BuildToolsDirEnv)
		if err := os.WriteFile(filepath.Join(filepath.Dir(plan.WorkDir), "suite-tools-dir"), []byte(toolsDir), 0o600); err != nil {
			return verify.Report{}, err
		}
		_, judged := lookupEnv(programEnv, "ANTHROPIC_API_KEY")
		return saveReport(plan, judged)
	case "pass":
		if err := os.MkdirAll(filepath.Join(plan.WorkDir, "candidate-bin"), 0o700); err != nil {
			return verify.Report{}, err
		}
		return saveReport(plan, true)
	case "failing":
		return saveReport(plan, false)
	case "fail":
		return verify.Report{}, &verify.StageError{Stage: verify.StageBuild, Summary: "The candidate did not build.",
			Err: errors.New("compile error in /private/secret/path")}
	case "hang":
		total := 2
		if err := record(verify.Progress{Stage: verify.StageSuite, ScenarioTotal: &total}); err != nil {
			return verify.Report{}, err
		}
		store := filepath.Join(plan.WorkDir, "store")
		if err := os.MkdirAll(store, 0o700); err != nil {
			return verify.Report{}, err
		}
		child := exec.Command("sleep", "300")
		if err := child.Start(); err != nil {
			return verify.Report{}, err
		}
		if err := writePIDs(plan, os.Getpid(), child.Process.Pid); err != nil {
			return verify.Report{}, err
		}
		<-ctx.Done()
		if err := os.RemoveAll(store); err != nil {
			return verify.Report{}, err
		}
		return verify.Report{}, &verify.StageError{Stage: verify.StageSuite, Summary: "The evaluator suite ended without a report.", Err: ctx.Err()}
	case "stop-with-report":
		// Like a suite that saves a partial report when it is stopped.
		if err := writePIDs(plan, os.Getpid(), os.Getpid()); err != nil {
			return verify.Report{}, err
		}
		<-ctx.Done()
		return saveReport(plan, false)
	}
	return verify.Report{}, errors.New("no fake mode")
}

// saveReport assembles a report for plan whose one scenario passed or failed
// and saves it where verify.Run would.
func saveReport(plan verify.Plan, passed bool) (verify.Report, error) {
	binding := verify.Binding{
		CandidateCommit: plan.CandidateCommit, RequestRevision: plan.RequestRevision,
		SuiteID: "starter", SuiteCommit: plan.SuiteCommit, Environment: "sim",
		Artifacts: map[string]string{"app": strings.Repeat("d", 64)},
	}
	suite := verify.Suite{ID: "starter", Environment: "sim", Scenarios: []verify.Scenario{{ID: "smoke"}}}
	check := eval.Check{Name: "ok", Passed: true}
	if !passed {
		check = eval.Check{Name: "ok", Diagnostic: "wrong answer"}
	}
	evidence := eval.Report{SuiteID: "starter", Scenarios: []eval.ScenarioReport{{
		ID: "smoke", StartedAt: time.Now(), Passed: passed,
		Result: &eval.Result{
			Checks:    []eval.Check{check},
			Artifacts: []eval.Artifact{{Name: "candidate:app", URI: "sha256:" + strings.Repeat("d", 64)}},
		},
	}}}
	report, err := verify.Assemble(binding, suite, evidence, 0)
	if err != nil {
		return verify.Report{}, err
	}
	b, err := json.Marshal(report)
	if err != nil {
		return verify.Report{}, err
	}
	return report, os.WriteFile(filepath.Join(plan.ReportDir, report.Digest+".json"), b, 0o600)
}

// start accepts a run in fake mode and returns its root, ID and supervisor.
func start(t *testing.T, mode string) (string, string, Supervisor) {
	t.Helper()
	t.Setenv(fakeModeEnv, mode)
	root, reports := t.TempDir(), t.TempDir()
	runID := NewRunID()
	timeout := time.Hour
	if v := os.Getenv(fakeTimeoutEnv); v != "" {
		d, err := time.ParseDuration(v)
		require.NoError(t, err)
		timeout = d
	}
	supervisor, err := Start(root, fakeRequest(root, reports, runID, timeout), []string{os.Args[0]}, nil, t.TempDir())
	require.NoError(t, err)
	return root, runID, supervisor
}

// writePIDs records the executor and child PIDs of a fake run in the run's
// "pids" file. It writes a temporary file and renames it, so hangingPIDs never
// reads a file that exists but is not yet written.
func writePIDs(plan verify.Plan, executor, child int) error {
	path := filepath.Join(filepath.Dir(plan.WorkDir), "pids")
	if err := os.WriteFile(path+".tmp", []byte(fmt.Sprintf("%d %d", executor, child)), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// hangingPIDs waits up to 30s for a hanging run to record its executor and
// child PIDs.
func hangingPIDs(t *testing.T, root, runID string) (executor, child int) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		raw, err := os.ReadFile(filepath.Join(root, runID, "pids"))
		if err == nil {
			fields := strings.Fields(string(raw))
			require.Len(t, fields, 2)
			executor, err = strconv.Atoi(fields[0])
			require.NoError(t, err)
			child, err = strconv.Atoi(fields[1])
			require.NoError(t, err)
			return executor, child
		}
		require.True(t, time.Now().Before(deadline), "the hanging run never recorded its PIDs")
		time.Sleep(20 * time.Millisecond)
	}
}

// assertGone waits up to 10s for pid to stop existing.
func assertGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		require.True(t, time.Now().Before(deadline), "process %d outlived the run", pid)
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRunThatProducesAReportReadsAsCompleted(t *testing.T) {
	root, runID, supervisor := start(t, "pass")
	select {
	case <-supervisor.Exited:
	case <-time.After(10 * time.Second):
		t.Fatal("verification supervisor did not signal its exit")
	}
	req, state, err := Read(root, runID)
	require.NoError(t, err)
	assert.Equal(t, "alice", req.Owner)
	require.Equal(t, StateCompleted, state.Kind)
	assert.True(t, state.Report.Passed)
	assert.DirExists(t, filepath.Join(root, runID, "work", "candidate-bin"),
		"the caller owns the work directory; its built binaries stay readable after the run")
}

// TestStartupValuesStaySeparateFromEvaluatorSettings proves that the accepted
// run receives only approved launch values from the server's environment,
// even when the evaluator settings override a variable with the same name.
func TestStartupValuesStaySeparateFromEvaluatorSettings(t *testing.T) {
	t.Setenv(fakeModeEnv, "startup-values")
	t.Setenv("ANTHROPIC_API_KEY", "sentinel-development")
	t.Setenv("VERIFYRUN_TEST_STARTUP", "sentinel-startup-only")
	t.Setenv("VERIFYRUN_TEST_UNUSED_STARTUP", "sentinel-unused")
	settings, err := modelsettings.New("anthropic", map[string]string{"ANTHROPIC_API_KEY": "sentinel-judge"})
	require.NoError(t, err)

	root := t.TempDir()
	runID := NewRunID()
	dir := filepath.Join(root, runID)
	startup := verify.ServiceStartup{
		ID: NewRunID(), SourceCommit: strings.Repeat("a", 40),
		SourceBlobs: map[string]string{"dev.env.example": strings.Repeat("c", 40)},
		Commands:    map[string]string{"orders": "cmd/orders"},
		Launch: suite.LaunchSetup{Services: map[string]suite.ServiceLaunch{
			"orders": {
				Env: map[string]suite.LaunchValue{
					"DEV_KEY": {{DevelopmentEnv: "ANTHROPIC_API_KEY"}},
					"TOKEN":   {{DevelopmentEnv: "VERIFYRUN_TEST_STARTUP"}},
				},
				Listeners: []suite.ListenerKind{suite.HTTPListener},
				Readiness: suite.LaunchReadiness{Listener: suite.HTTPListener, Probe: suite.ProbeTCP},
				Sources:   []suite.StartupCitation{{File: "dev.env.example", Section: "development variables"}},
			},
		}},
	}
	req := Request{
		RunID: runID, Owner: "alice", AcceptedAt: time.Now().UTC(), Timeout: 10 * time.Second,
		Plan: verify.Plan{
			CandidateCommit: strings.Repeat("a", 40), SuiteCommit: strings.Repeat("b", 40),
			ReportDir: t.TempDir(), WorkDir: filepath.Join(dir, "work"),
			Tests: verify.TestsEvaluator, Startup: &startup,
		},
	}
	_, err = Start(root, req, []string{os.Args[0]}, []modelsettings.Settings{settings}, t.TempDir())
	require.NoError(t, err)
	require.NoError(t, Wait(root, runID))
	saved, state, err := Read(root, runID)
	require.NoError(t, err)
	require.Equal(t, StateCompleted, state.Kind, "%+v", state.Result)
	assert.True(t, state.Report.Passed)
	assert.Equal(t, &startup, saved.Plan.Startup)
	for _, name := range []string{requestFile, resultFile, "executor.log", "supervisor.log"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "sentinel-", name)
	}
}

func TestRunWhoseReportFailedReadsAsCompleted(t *testing.T) {
	root, runID, _ := start(t, "failing")
	require.NoError(t, Wait(root, runID))
	_, state, err := Read(root, runID)
	require.NoError(t, err)
	require.Equal(t, StateCompleted, state.Kind)
	assert.False(t, state.Report.Passed)
}

func TestFailedStepReadsAsExecutionFailedWithoutItsOutput(t *testing.T) {
	root, runID, _ := start(t, "fail")
	require.NoError(t, Wait(root, runID))
	_, state, err := Read(root, runID)
	require.NoError(t, err)
	assert.Equal(t, State{Kind: StateNotCompleted, Result: Result{
		Kind: ResultNoReport, Failure: FailureExecution, Stage: "build", Summary: "The candidate did not build.",
	}}, state)
	saved, err := os.ReadFile(filepath.Join(root, runID, "result.json"))
	require.NoError(t, err)
	assert.NotContains(t, string(saved), "/private/secret/path")
	evidence, err := os.ReadFile(filepath.Join(root, runID, "executor.log"))
	require.NoError(t, err)
	assert.Contains(t, string(evidence), "/private/secret/path", "the full error stays with the evaluator")
}

// TestStartupFailureRetainsItsDeclaredScenarioCount reads the terminal run
// left by the supervisor after approved services fail to start.
func TestStartupFailureRetainsItsDeclaredScenarioCount(t *testing.T) {
	root, runID, _ := start(t, "startup-failure")
	require.NoError(t, Wait(root, runID))
	_, state, err := Read(root, runID)
	require.NoError(t, err)
	assert.Equal(t, StateNotCompleted, state.Kind)
	require.NotNil(t, state.Result.Startup)
	assert.Equal(t, "postgres", state.Result.Startup.Resource)
	assert.Equal(t, verify.StageStartup, state.Progress.Stage)
	require.NotNil(t, state.Progress.ScenarioTotal)
	assert.Equal(t, 12, *state.Progress.ScenarioTotal)
}

func TestKilledExecutorIsInterruptedAndLeavesNoProcesses(t *testing.T) {
	root, runID, _ := start(t, "hang")
	executor, child := hangingPIDs(t, root, runID)
	_, state, err := Read(root, runID)
	require.NoError(t, err)
	assert.Equal(t, StateRunning, state.Kind)
	total := 2
	assert.Equal(t, verify.Progress{Stage: verify.StageSuite, ScenarioTotal: &total}, state.Progress)

	require.NoError(t, syscall.Kill(executor, syscall.SIGKILL))
	require.NoError(t, Wait(root, runID))
	assertGone(t, child)
	_, state, err = Read(root, runID)
	require.NoError(t, err)
	assert.Equal(t, interrupted(summaryExecutorDied), state.Result)
	assert.DirExists(t, filepath.Join(root, runID, "work"), "an interrupted run keeps its work directory as evidence")
}

func TestKilledSupervisorStopsTheRunAndLeavesNoProcesses(t *testing.T) {
	root, runID, supervisor := start(t, "hang")
	executor, child := hangingPIDs(t, root, runID)

	require.NoError(t, syscall.Kill(supervisor.PID, syscall.SIGKILL))
	require.NoError(t, Wait(root, runID))
	assertGone(t, executor)
	assertGone(t, child)
	_, state, err := Read(root, runID)
	require.NoError(t, err)
	assert.Equal(t, interrupted(summarySupervisorDied), state.Result)
}

func TestCanceledRunStopsGracefullyAndLeavesNoProcesses(t *testing.T) {
	root, runID, supervisor := start(t, "hang")
	executor, child := hangingPIDs(t, root, runID)

	require.NoError(t, syscall.Kill(supervisor.PID, syscall.SIGTERM))
	require.NoError(t, Wait(root, runID))
	assertGone(t, executor)
	assertGone(t, child)
	assert.NoDirExists(t, filepath.Join(root, runID, "work", "store"), "the executor got to clean up before the group was killed")
	_, state, err := Read(root, runID)
	require.NoError(t, err)
	assert.Equal(t, interrupted(summaryCanceled), state.Result)
}

func TestRunStoppedWhileItsSuiteReportsIsInterruptedNotFailed(t *testing.T) {
	t.Setenv(fakeTimeoutEnv, "2s")
	root, runID, _ := start(t, "stop-with-report")
	hangingPIDs(t, root, runID)
	require.NoError(t, Wait(root, runID))
	_, state, err := Read(root, runID)
	require.NoError(t, err)
	assert.Equal(t, FailureInterrupted, state.Result.Failure,
		"a partial report from a stopped suite would read as failed scenarios")
	assert.Equal(t, summaryTimedOut, state.Result.Summary)
	req, _, err := Read(root, runID)
	require.NoError(t, err)
	partial, err := LoadReport(req.Plan.ReportDir, state.Result.PartialReportDigest)
	require.NoError(t, err, "the stopped outcome names the partial report")
	assert.False(t, partial.Passed)
}

func TestRunPastItsTimeoutIsStopped(t *testing.T) {
	t.Setenv(fakeTimeoutEnv, "2s")
	root, runID, _ := start(t, "hang")
	executor, child := hangingPIDs(t, root, runID)

	require.NoError(t, Wait(root, runID))
	assertGone(t, executor)
	assertGone(t, child)
	_, state, err := Read(root, runID)
	require.NoError(t, err)
	assert.Equal(t, interrupted(summaryTimedOut), state.Result)
}

func TestReadAndStartRejectInvalidRuns(t *testing.T) {
	root := t.TempDir()
	_, _, err := Read(root, "../escape")
	assert.ErrorContains(t, err, "is not 32 lowercase hex characters")
	_, _, err = Read(root, NewRunID())
	assert.ErrorContains(t, err, "read run request")

	runID := NewRunID()
	require.NoError(t, os.MkdirAll(filepath.Join(root, runID), 0o700))
	_, err = Start(root, Request{
		RunID:      runID,
		Owner:      "alice",
		AcceptedAt: time.Now().UTC(),
		Timeout:    time.Minute,
		Plan:       verify.Plan{WorkDir: "w", Tests: verify.TestsEvaluator},
	}, []string{os.Args[0]}, nil, t.TempDir())
	assert.ErrorContains(t, err, "create run directory", "a run directory is never reused")
	_, err = Start(root, Request{RunID: NewRunID(), Timeout: -time.Second}, []string{os.Args[0]}, nil, t.TempDir())
	assert.ErrorContains(t, err, "must not be negative")
	_, err = Start(root, Request{RunID: NewRunID(), Timeout: time.Minute}, []string{os.Args[0]}, nil, t.TempDir())
	assert.ErrorContains(t, err, "work directory is required")
	_, err = Start(root, Request{RunID: NewRunID(), Timeout: time.Minute, Plan: verify.Plan{WorkDir: "w"}}, []string{os.Args[0]}, nil, t.TempDir())
	assert.ErrorContains(t, err, "run owner is required")
	_, err = Start(root, Request{RunID: NewRunID(), Owner: "alice", Timeout: time.Minute, Plan: verify.Plan{WorkDir: "w"}}, []string{os.Args[0]}, nil, t.TempDir())
	assert.ErrorContains(t, err, "run accepted_at time is required")
}

func TestReadRequestValidationPreservesCLIAndRejectsCorruptRecords(t *testing.T) {
	root := t.TempDir()
	writeRawRun := func(t *testing.T, runID, requestBody, resultBody string) {
		t.Helper()
		dir := filepath.Join(root, runID)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, requestFile), []byte(requestBody), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, lockFile), nil, 0o600))
		if resultBody != "" {
			require.NoError(t, os.WriteFile(filepath.Join(dir, resultFile), []byte(resultBody), 0o600))
		}
	}

	// Standalone CLI requests have Owner="cli" and ChangeID="" and must remain valid.
	cliRunID := NewRunID()
	cliReq, err := json.Marshal(Request{
		RunID:      cliRunID,
		Owner:      "cli",
		ChangeID:   "",
		AcceptedAt: time.Date(2026, 10, 31, 12, 0, 0, 100_000_000, time.UTC),
		Plan:       evaluatorPlan,
	})
	require.NoError(t, err)
	writeRawRun(t, cliRunID, string(cliReq), `{"kind":"no_report","failure":"execution_failed","stage":"build","summary":"Failed"}`)
	gotCLI, gotState, err := Read(root, cliRunID)
	require.NoError(t, err)
	assert.Equal(t, "cli", gotCLI.Owner)
	assert.Empty(t, gotCLI.ChangeID)
	assert.Equal(t, StateNotCompleted, gotState.Kind)

	for _, tc := range []struct {
		name      string
		buildBody func(runID string) string
		wantErr   string
		wantOwner string
		// atAcceptance marks test-source policy: reading accepts the shape
		// and Plan.Tests.Check (run by Start) refuses it.
		atAcceptance bool
	}{
		{
			name:      "empty JSON object",
			buildBody: func(_ string) string { return `{}` },
			wantErr:   "does not match directory",
		},
		{
			name:      "JSON null",
			buildBody: func(_ string) string { return `null` },
			wantErr:   "does not match directory",
		},
		{
			name: "mismatched run_id preserves decoded owner",
			buildBody: func(_ string) string {
				return `{"run_id":"` + NewRunID() + `","owner":"bob","change_id":"chg","accepted_at":"2026-10-31T12:00:00Z"}`
			},
			wantErr:   "does not match directory",
			wantOwner: "bob",
		},
		{
			name: "blank owner",
			buildBody: func(runID string) string {
				return `{"run_id":"` + runID + `","owner":"   ","change_id":"chg","accepted_at":"2026-10-31T12:00:00Z"}`
			},
			wantErr: "owner is required",
		},
		{
			name: "zero accepted_at preserves decoded owner",
			buildBody: func(runID string) string {
				return `{"run_id":"` + runID + `","owner":"bob","change_id":"chg"}`
			},
			wantErr:   "accepted_at is required",
			wantOwner: "bob",
		},
		{
			name: "no test source preserves decoded owner",
			buildBody: func(runID string) string {
				return `{"run_id":"` + runID + `","owner":"bob","change_id":"chg","accepted_at":"2026-10-31T12:00:00Z","story_context":{"state":"not_recorded"}}`
			},
			wantErr:      `unknown test source ""`,
			wantOwner:    "bob",
			atAcceptance: true,
		},
		{
			name: "unknown test source preserves decoded owner",
			buildBody: func(runID string) string {
				return `{"run_id":"` + runID + `","owner":"bob","change_id":"chg","accepted_at":"2026-10-31T12:00:00Z","story_context":{"state":"not_recorded"},"plan":{"Tests":"agents"}}`
			},
			wantErr:      `unknown test source "agents"`,
			wantOwner:    "bob",
			atAcceptance: true,
		},
		{
			name: "trailing JSON data preserves decoded owner",
			buildBody: func(runID string) string {
				return `{"run_id":"` + runID + `","owner":"bob","change_id":"chg","accepted_at":"2026-10-31T12:00:00Z"}{}`
			},
			wantErr:   "unexpected trailing data",
			wantOwner: "bob",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runID := NewRunID()
			writeRawRun(t, runID, tc.buildBody(runID), "")
			req, _, err := Read(root, runID)
			if tc.atAcceptance {
				require.NoError(t, err, "reading checks shape and identity only")
				assert.Equal(t, tc.wantOwner, req.Owner)
				assert.ErrorContains(t, req.Plan.Tests.Check(), tc.wantErr)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
			assert.Equal(t, tc.wantOwner, req.Owner)
		})
	}
}

func TestListFiltersByOwnerAndChangeBeforeReadingStateAndSortsDeterministically(t *testing.T) {
	missingRoot := filepath.Join(t.TempDir(), "not-created-yet")
	runs, damaged, err := List(missingRoot, "alice", "chg-1")
	require.NoError(t, err)
	assert.Empty(t, runs, "missing root returns no runs before any run is started")
	assert.Empty(t, damaged)

	_, _, err = List(missingRoot, "", "chg-1")
	assert.ErrorContains(t, err, "run owner is required")
	_, _, err = List(missingRoot, "alice", "")
	assert.ErrorContains(t, err, "change_id is required")

	root := t.TempDir()
	writeRun := func(t *testing.T, runID, owner, changeID string, acceptedAt time.Time, resultBody string) {
		t.Helper()
		writeListedRun(t, root, runID, owner, changeID, acceptedAt, resultBody)
	}

	// Unaccepted directory without request.json (e.g. Start publication window) is skipped cleanly.
	unacceptedID := NewRunID()
	require.NoError(t, os.MkdirAll(filepath.Join(root, unacceptedID), 0o700))
	// Non-run directory entry is ignored.
	require.NoError(t, os.MkdirAll(filepath.Join(root, "not-a-run-id"), 0o700))

	// Foreign principal run and another card's run have corrupt result.json;
	// List for (alice, chg-1) must skip them before reading result.json.
	writeRun(t, NewRunID(), "bob", "chg-1", time.Date(2026, 10, 31, 12, 5, 0, 0, time.UTC), `{corrupt-foreign-result`)
	writeRun(t, NewRunID(), "alice", "chg-other", time.Date(2026, 10, 31, 12, 5, 0, 0, time.UTC), `{corrupt-other-card-result`)

	// Matching runs for (alice, chg-1), including sub-second precision and same-timestamp tie-break by RunID.
	idTieB := "22222222222222222222222222222222"
	idTieA := "11111111111111111111111111111111"
	idOlder := "33333333333333333333333333333333"
	idNewest := "00000000000000000000000000000000"
	sameTime := time.Date(2026, 10, 31, 12, 0, 0, 100_000_000, time.UTC)
	newerSubSec := time.Date(2026, 10, 31, 12, 0, 0, 900_000_000, time.UTC)
	olderTime := time.Date(2026, 10, 31, 11, 59, 0, 0, time.UTC)
	okResult := `{"kind":"no_report","failure":"execution_failed","stage":"build","summary":"Stopped at build."}`

	writeRun(t, idTieB, "alice", "chg-1", sameTime, okResult)
	writeRun(t, idOlder, "alice", "chg-1", olderTime, "")
	writeRun(t, idTieA, "alice", "chg-1", sameTime, okResult)
	writeRun(t, idNewest, "alice", "chg-1", newerSubSec, okResult)

	runs, damaged, err = List(root, "alice", "chg-1")
	require.NoError(t, err)
	require.Len(t, runs, 4)
	assert.Empty(t, damaged, "foreign and other-change runs are left out before their state is read")
	assert.Equal(t, []string{idNewest, idTieA, idTieB, idOlder}, []string{
		runs[0].Request.RunID,
		runs[1].Request.RunID,
		runs[2].Request.RunID,
		runs[3].Request.RunID,
	})
	assert.Equal(t, newerSubSec, runs[0].Request.AcceptedAt)

	// A published request.json that is {} or corrupt is reported as damaged
	// beside the readable runs instead of failing the listing.
	corruptID := NewRunID()
	corruptDir := filepath.Join(root, corruptID)
	require.NoError(t, os.MkdirAll(corruptDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(corruptDir, requestFile), []byte(`{}`), 0o600))
	runs, damaged, err = List(root, "alice", "chg-1")
	require.NoError(t, err)
	require.Len(t, runs, 4, "readable runs are still listed")
	require.Len(t, damaged, 1)
	assert.Equal(t, corruptID, damaged[0].RunID)
	assert.ErrorContains(t, damaged[0].Err, "does not match directory")
}

// TestLatestByChangeReadsEachChangesNewestRunOnly checks that LatestByChange
// returns each of an owner's changes' newest run, with List's tie-break, reads
// the state of those runs only, leaves out other owners' runs, and reports a
// damaged request beside the readable latest runs instead of failing.
func TestLatestByChangeReadsEachChangesNewestRunOnly(t *testing.T) {
	latest, damaged, err := LatestByChange(filepath.Join(t.TempDir(), "not-created-yet"), "alice")
	require.NoError(t, err)
	assert.Empty(t, latest, "missing root has no runs before any run is started")
	assert.Empty(t, damaged)
	_, _, err = LatestByChange(t.TempDir(), "")
	assert.ErrorContains(t, err, "run owner is required")

	root := t.TempDir()
	okResult := `{"kind":"no_report","failure":"execution_failed","stage":"build","summary":"Stopped at build."}`
	sameTime := time.Date(2026, 10, 31, 12, 0, 0, 100_000_000, time.UTC)
	// chg-1's newest runs tie on time; the lower RunID wins, as in List.
	writeListedRun(t, root, "22222222222222222222222222222222", "alice", "chg-1", sameTime, okResult)
	writeListedRun(t, root, "11111111111111111111111111111111", "alice", "chg-1", sameTime, okResult)
	// An older run's damaged result is never read: only newest runs are.
	writeListedRun(t, root, "33333333333333333333333333333333", "alice", "chg-1", sameTime.Add(-time.Minute), `{corrupt-older-result`)
	writeListedRun(t, root, "44444444444444444444444444444444", "alice", "chg-2", sameTime.Add(-time.Hour), "")
	// Another owner's runs are left out before their state is read.
	writeListedRun(t, root, "55555555555555555555555555555555", "bob", "chg-1", sameTime.Add(time.Hour), `{corrupt-foreign-result`)
	require.NoError(t, os.MkdirAll(filepath.Join(root, NewRunID()), 0o700))

	latest, damaged, err = LatestByChange(root, "alice")
	require.NoError(t, err)
	assert.Empty(t, damaged, "another owner's damaged-adjacent runs are left out")
	require.Len(t, latest, 2)
	assert.Equal(t, "11111111111111111111111111111111", latest["chg-1"].Request.RunID)
	assert.Equal(t, StateNotCompleted, latest["chg-1"].State.Kind, "the newest run's own result was read")
	assert.Equal(t, "44444444444444444444444444444444", latest["chg-2"].Request.RunID)

	corruptDir := filepath.Join(root, NewRunID())
	require.NoError(t, os.MkdirAll(corruptDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(corruptDir, requestFile), []byte(`{}`), 0o600))
	latest, damaged, err = LatestByChange(root, "alice")
	require.NoError(t, err, "a damaged request is not fatal")
	require.Len(t, latest, 2)
	assert.Empty(t, damaged, "a record naming no change holds nothing and is not reported here; List still reports it")
}

// TestListBuildReportsOnlyDamageNamingTheBuild checks that a build's
// damaged list contains only records whose identity names that exact build:
// damage naming another build, a standalone run naming no build, and a torn
// record naming nothing never appear on this build's history.
func TestListBuildReportsOnlyDamageNamingTheBuild(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	startedAt := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	ok := `{"kind":"no_report","failure":"execution_failed","stage":"build","summary":"Stopped at build."}`
	write := func(runID string, req Request, retired bool) {
		t.Helper()
		dir := filepath.Join(root, runID)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		raw, err := json.Marshal(req)
		require.NoError(t, err)
		if retired {
			raw = bytes.Replace(raw, []byte(`"plan":`), []byte(`"plan":"retired-shape","old_plan":`), 1)
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, requestFile), raw, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, lockFile), nil, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, resultFile), []byte(ok), 0o600))
	}
	base := func(runID string, number int) Request {
		return Request{
			RunID: runID, Owner: "alice", ChangeID: "chg-1", AcceptedAt: startedAt.Add(time.Hour),
			Plan:         evaluatorPlan,
			StoryContext: StoryContext{TargetID: "target-1", BuildNumber: number, BuildStartedAt: startedAt},
		}
	}
	write("11111111111111111111111111111111", base("11111111111111111111111111111111", 1), false)
	write("22222222222222222222222222222222", base("22222222222222222222222222222222", 2), true)
	standalone := base("33333333333333333333333333333333", 0)
	standalone.StoryContext = StoryContext{}
	write("33333333333333333333333333333333", standalone, true)
	tornDir := filepath.Join(root, "44444444444444444444444444444444")
	require.NoError(t, os.MkdirAll(tornDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tornDir, requestFile), []byte(`{not-json`), 0o600))

	_, damaged, err := ListBuild(root, "alice", 1, startedAt)
	require.NoError(t, err)
	assert.Empty(t, damaged, "only damage naming build 1 belongs on build 1's history")

	write("55555555555555555555555555555555", base("55555555555555555555555555555555", 1), true)
	_, damaged, err = ListBuild(root, "alice", 1, startedAt)
	require.NoError(t, err)
	require.Len(t, damaged, 1)
	assert.Equal(t, "55555555555555555555555555555555", damaged[0].RunID)
	assert.Equal(t, 1, damaged[0].BuildNumber)

	// Corrupting an issued report leaves its request usable for attribution.
	const changedID = "66666666666666666666666666666666"
	changed := base(changedID, 1)
	changed.AcceptedAt = changed.AcceptedAt.Add(time.Minute)
	changed.StoryContext.TargetID = "target-2"
	changed.Plan.CandidateCommit = strings.Repeat("a", 40)
	changed.Plan.SuiteCommit = strings.Repeat("b", 40)
	changed.Plan.RequestRevision = strings.Repeat("c", 64)
	changed.Plan.ReportDir = t.TempDir()
	report, err := saveReport(changed.Plan, true)
	require.NoError(t, err)
	write(changedID, changed, false)
	body, err := json.Marshal(Result{Kind: ResultReport, ReportDigest: report.Digest})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, changedID, resultFile), body, 0o600))
	_, state, err := Read(root, changedID)
	require.NoError(t, err)
	require.Equal(t, StateCompleted, state.Kind)
	assert.True(t, state.Report.Passed)

	report.SuiteExit = 1
	body, err = json.Marshal(report)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(changed.Plan.ReportDir, report.Digest+".json"), body, 0o600))
	request, _, err := Read(root, changedID)
	require.ErrorContains(t, err, "content differs from its issued digest")
	assert.Equal(t, changed, request)
	runs, damaged, err := ListBuild(root, "alice", 1, startedAt)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, "11111111111111111111111111111111", runs[0].Request.RunID)
	require.Len(t, damaged, 2)
	index := slices.IndexFunc(damaged, func(record DamagedRun) bool { return record.RunID == changedID })
	require.NotEqual(t, -1, index)
	assert.Equal(t, damagedRunOf(changed, damaged[index].Err), damaged[index])
	assert.ErrorContains(t, damaged[index].Err, "content differs from its issued digest")
	assert.True(t, TargetLatestUnknown(runs, damaged, "target-2"))
	assert.False(t, TargetLatestUnknown(runs, damaged, "target-1"))
}

// TestDamagedReplayHoldsNothing checks that a damaged replay is skipped
// like a readable one: replays are never primary runs, so even a newer
// damaged replay holds neither its change nor its target.
func TestDamagedReplayHoldsNothing(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	at := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	ok := `{"kind":"no_report","failure":"execution_failed","stage":"build","summary":"Stopped at build."}`
	write := func(runID string, req Request, retired bool) {
		t.Helper()
		dir := filepath.Join(root, runID)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		raw, err := json.Marshal(req)
		require.NoError(t, err)
		if retired {
			raw = bytes.Replace(raw, []byte(`"plan":`), []byte(`"plan":"retired-shape","old_plan":`), 1)
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, requestFile), raw, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, lockFile), nil, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, resultFile), []byte(ok), 0o600))
	}
	primary := Request{
		RunID: "11111111111111111111111111111111", Owner: "alice", ChangeID: "chg-1", AcceptedAt: at,
		Plan: evaluatorPlan, StoryContext: StoryContext{TargetID: "target-1"},
	}
	write(primary.RunID, primary, false)
	replay := primary
	replay.RunID = "22222222222222222222222222222222"
	replay.AcceptedAt = at.Add(time.Hour)
	replay.ReplaysRunID = primary.RunID
	write(replay.RunID, replay, true)

	latest, damaged, err := LatestByChange(root, "alice")
	require.NoError(t, err)
	assert.Empty(t, damaged, "a damaged replay is skipped, not reported")
	assert.Equal(t, primary.RunID, latest["chg-1"].Request.RunID)
	_, found, err := LatestTargetRequest(root, "alice", "target-1")
	require.NoError(t, err, "a damaged replay must not refuse approval")
	assert.True(t, found)
}

// TestTargetLatestUnknown checks the shared latest-result predicate: a
// damaged run naming the target newer than its newest readable run (or
// with none left) makes the latest result unknown; damage naming another
// target, naming no target, or older than a readable run never does.
func TestTargetLatestUnknown(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	run := func(id, target string, accepted time.Time) Run {
		return Run{Request: Request{
			RunID: id, AcceptedAt: accepted,
			StoryContext: StoryContext{TargetID: target},
		}}
	}
	damaged := func(id, target string, accepted time.Time) DamagedRun {
		return DamagedRun{RunID: id, TargetID: target, AcceptedAt: accepted}
	}
	readable := []Run{run("11111111111111111111111111111111", "target-1", at)}
	cases := []struct {
		name    string
		runs    []Run
		damaged []DamagedRun
		want    bool
	}{
		{name: "no damage", runs: readable},
		{name: "newer damage names the target", runs: readable,
			damaged: []DamagedRun{damaged("22222222222222222222222222222222", "target-1", at.Add(time.Hour))}, want: true},
		{name: "older damage names the target", runs: readable,
			damaged: []DamagedRun{damaged("22222222222222222222222222222222", "target-1", at.Add(-time.Hour))}},
		{name: "newer damage names another target", runs: readable,
			damaged: []DamagedRun{damaged("22222222222222222222222222222222", "target-2", at.Add(time.Hour))}},
		{name: "newer damage names no target", runs: readable,
			damaged: []DamagedRun{damaged("22222222222222222222222222222222", "", at.Add(time.Hour))}},
		{name: "damage with no readable run of the target", runs: []Run{run("11111111111111111111111111111111", "target-2", at)},
			damaged: []DamagedRun{damaged("22222222222222222222222222222222", "target-1", at)}, want: true},
		{name: "newest readable run of the target governs", runs: []Run{
			run("11111111111111111111111111111111", "target-1", at),
			run("33333333333333333333333333333333", "target-1", at.Add(2*time.Hour)),
		}, damaged: []DamagedRun{damaged("22222222222222222222222222222222", "target-1", at.Add(time.Hour))}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, TargetLatestUnknown(tc.runs, tc.damaged, "target-1"))
		})
	}
}

// writeListedRun saves a run under root as Start publishes it: request.json
// naming owner, changeID, and acceptedAt, the run's lock file, and, when
// resultBody is not empty, result.json.
func writeListedRun(t *testing.T, root, runID, owner, changeID string, acceptedAt time.Time, resultBody string) {
	t.Helper()
	dir := filepath.Join(root, runID)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	rawReq, err := json.Marshal(Request{
		RunID:      runID,
		Owner:      owner,
		ChangeID:   changeID,
		AcceptedAt: acceptedAt,
		Plan:       evaluatorPlan,
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, requestFile), rawReq, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, lockFile), nil, 0o600))
	if resultBody != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, resultFile), []byte(resultBody), 0o600))
	}
}

// TestOneDamagedRunHoldsOnlyItsOwnChange pins the hold predicate shared by
// LatestByChange and LatestTargetRequest: a damaged run holds only its own
// change/target, and only while it is newer than that change's newest
// readable run. A record that is not valid JSON at all names nothing, holds
// nothing, and never refuses approval; it is still reported in the owner's
// damaged lists. (Probe from the B66 design review, #8664/#8672.)
func TestOneDamagedRunHoldsOnlyItsOwnChange(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	at := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	ok := `{"kind":"no_report","failure":"execution_failed","stage":"build","summary":"Stopped at build."}`
	write := func(runID, changeID, targetID string, acceptedAt time.Time, retired bool) {
		t.Helper()
		dir := filepath.Join(root, runID)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		raw, err := json.Marshal(Request{
			RunID: runID, Owner: "alice", ChangeID: changeID, AcceptedAt: acceptedAt,
			Plan: evaluatorPlan, StoryContext: StoryContext{TargetID: targetID},
		})
		require.NoError(t, err)
		if retired { // a plan saved in a shape a later build no longer reads
			raw = bytes.Replace(raw, []byte(`"plan":`), []byte(`"plan":"retired-shape","old_plan":`), 1)
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, requestFile), raw, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, lockFile), nil, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, resultFile), []byte(ok), 0o600))
	}
	write("11111111111111111111111111111111", "chg-1", "target-1", at, false)
	// chg-2's only run is newer than chg-1's and was saved in a retired shape
	// (a wrong type, so it stays damaged once unknown fields are ignored).
	write("22222222222222222222222222222222", "chg-2", "target-2", at.Add(time.Hour), true)

	_, found, err := LatestTargetRequest(root, "alice", "target-1")
	assert.NoError(t, err, "chg-2's damaged run must not refuse approval of chg-1")
	assert.True(t, found)
	_, found, err = LatestTargetRequest(root, "alice", "target-2")
	assert.ErrorIs(t, err, ErrTargetLatestDamaged, "a newer damaged run on target-2 is classified as target-latest damage")
	assert.False(t, found)
	_, damaged, err := List(root, "alice", "chg-1")
	require.NoError(t, err)
	assert.Empty(t, damaged, "chg-2's damaged run is not one of chg-1's unreadable runs")
	latest, damaged, err := LatestByChange(root, "alice")
	require.NoError(t, err)
	require.Len(t, damaged, 1)
	assert.Equal(t, "chg-2", damaged[0].ChangeID, "the damaged run is attributed to its own change")
	assert.Contains(t, latest, "chg-1")
	assert.NotContains(t, latest, "chg-2", "chg-2 is held while its damaged run is its newest")

	// Recovery: chg-2 is verified again; the newer readable run clears the hold.
	write("33333333333333333333333333333333", "chg-2", "target-2", at.Add(2*time.Hour), false)
	latest, damaged, err = LatestByChange(root, "alice")
	require.NoError(t, err)
	assert.Equal(t, "33333333333333333333333333333333", latest["chg-2"].Request.RunID)
	assert.Empty(t, damaged, "the older damaged run no longer holds chg-2")
	_, found, err = LatestTargetRequest(root, "alice", "target-2")
	assert.NoError(t, err, "a newer readable run lets approval proceed")
	assert.True(t, found)

	// A record that is not valid JSON names no change or target: it never
	// refuses approval, but the owner's lists still report it.
	tornID := NewRunID()
	tornDir := filepath.Join(root, tornID)
	require.NoError(t, os.MkdirAll(tornDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tornDir, requestFile), []byte(`{not-json`), 0o600))
	_, found, err = LatestTargetRequest(root, "alice", "target-1")
	assert.NoError(t, err, "a torn record must never refuse approval")
	assert.True(t, found)
	_, damaged, err = List(root, "alice", "chg-1")
	require.NoError(t, err)
	require.Len(t, damaged, 1)
	assert.Equal(t, tornID, damaged[0].RunID)
	assert.Empty(t, damaged[0].ChangeID, "the torn record names no change")

	// A genuine runs-directory read error stays distinct from per-target damage.
	notDir := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(notDir, []byte("file"), 0o600))
	_, found, err = LatestTargetRequest(notDir, "alice", "target-1")
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrTargetLatestDamaged)
	assert.False(t, found)
}

func TestStartCleansUpRunDirectoryWhenSupervisorFailsToStart(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	runID := NewRunID()
	plan := evaluatorPlan
	plan.WorkDir = filepath.Join(root, runID, "work")
	_, err := Start(root, Request{
		RunID:      runID,
		Owner:      "alice",
		ChangeID:   "chg-1",
		AcceptedAt: time.Now().UTC(),
		Timeout:    time.Minute,
		Plan:       plan,
	}, []string{"/nonexistent-highbay-verifier-binary"}, nil, t.TempDir())
	require.Error(t, err)

	runs, _, listErr := List(root, "alice", "chg-1")
	require.NoError(t, listErr)
	assert.Empty(t, runs, "a failed supervisor launch must not leave an unstarted run directory behind")
	_, statErr := os.Stat(filepath.Join(root, runID))
	assert.True(t, os.IsNotExist(statErr), "run directory should be removed when supervisor fails to start")
}
