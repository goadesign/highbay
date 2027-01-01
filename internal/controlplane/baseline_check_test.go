// These tests cover baseline outcomes when a helper fails or is interrupted.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBaselineLocalWorkBudget holds one Go step of a real baseline at a time
// and checks the result the owner reads from the server: only the dependency
// download may outlast the local limit. The Go command is a shell script, so
// starting a command costs the budget almost nothing, as it does for Go. Each
// command records that it started, the test command with its proxy setting,
// and a held command records that it ran to the end. A held step that stops
// honoring the limit ends on its own after holdBound, so the case fails
// instead of waiting. The limit also covers the check's own work before its
// first Go command, such as exporting the commit and reading the Go settings:
// about a second, and up to two and a half on a loaded machine. The limit
// leaves room for that, so each case reaches the step it holds. The cases run
// in parallel, each with its own repository and server. Each server names its
// Go command in its helper's environment, where testGoToolchain reads it, so
// no case changes the environment of the test process.
func TestBaselineLocalWorkBudget(t *testing.T) {
	t.Parallel()
	const limit, holdBound = 5 * time.Second, 20 * time.Second
	timeLimit := new(genhighbay.BaselineFailureReason("time_limit"))
	for _, tc := range []struct {
		name   string
		hold   string
		delay  time.Duration
		events []string
		state  string
		reason *genhighbay.BaselineFailureReason
	}{
		{
			name: "download can take longer than the local limit", hold: "mod", delay: limit + limit/4,
			events: []string{"start telemetry", "start mod", "done mod", "start test GOPROXY=off"}, state: "passed",
		},
		{
			name: "telemetry setup uses the local limit", hold: "telemetry", delay: holdBound,
			events: []string{"start telemetry"}, state: "interrupted", reason: timeLimit,
		},
		{
			name: "offline tests use the local limit", hold: "test", delay: holdBound,
			events: []string{"start telemetry", "start mod", "start test GOPROXY=off"}, state: "interrupted",
			reason: timeLimit,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := realTempDir(t)
			writeTree(t, repo, map[string]string{
				"go.mod":  "module example.com/shop\n\ngo 1.27\n",
				"main.go": "package main\n\nfunc main() {}\n",
			})
			require.NoError(t, initCommittedFixtureGit(repo))
			commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
			dir := t.TempDir()
			events := filepath.Join(dir, "events")
			goCommand := filepath.Join(dir, "go")
			quoted := "'" + strings.ReplaceAll(events, "'", `'"'"'`) + "'"
			script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = test ]; then echo "start $1 GOPROXY=$GOPROXY" >> %[1]s; else echo "start $1" >> %[1]s; fi
if [ "$1" = %[2]s ]; then sleep %[3]s; echo "done $1" >> %[1]s; fi
`, quoted, tc.hold, strconv.FormatFloat(tc.delay.Seconds(), 'f', -1, 64))
			require.NoError(t, os.WriteFile(goCommand, []byte(script), 0o700))
			team := testTeamBinding()
			cp := newControlPlane(t, Options{
				CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
				CheckHelper:  goCheckHelper(t, goCommand),
				CheckTimeout: limit,
			})
			owner := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
			accepted, err := cp.RunBaselineCheck(owner, &genhighbay.RunBaselineCheckPayload{Commit: commit})
			require.NoError(t, err)
			settleChecks(t, cp)
			view, err := cp.GetWorkspace(owner)
			require.NoError(t, err)
			require.NotNil(t, view.Adoption)
			require.NotNil(t, view.Adoption.Baseline)
			result := view.Adoption.Baseline
			assert.Equal(t, accepted.OpID, result.OpID)
			assert.Equal(t, commit, result.Commit)
			raw, err := os.ReadFile(events)
			require.NoError(t, err)
			assert.Equal(t, tc.events, strings.Split(strings.TrimSpace(string(raw)), "\n"))
			assert.Equal(t, tc.state, result.State)
			assert.Equal(t, tc.reason, result.FailureReason)
		})
	}
}

// TestBaselineShowsProgressWhileTestsRun holds a baseline's Go tests after
// one package finished and reads the workspace through the page's own wait:
// the running check shows the finished package while the tests are quiet,
// and once they end the saved verdict replaces it. The Go command is a shell
// script that reports one passing package, then waits until the test writes
// to a pipe, then reports a failing one.
func TestBaselineShowsProgressWhileTestsRun(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	writeTree(t, repo, map[string]string{
		"go.mod":  "module example.com/shop\n\ngo 1.27\n",
		"main.go": "package main\n\nfunc main() {}\n",
	})
	require.NoError(t, initCommittedFixtureGit(repo))
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	dir := t.TempDir()
	release := filepath.Join(dir, "release")
	require.NoError(t, syscall.Mkfifo(release, 0o600))
	goCommand := filepath.Join(dir, "go")
	const completedPackage = "example.com/shop/internal/orders"
	script := fmt.Sprintf(`#!/bin/sh
[ "$1" = test ] || exit 0
echo '{"Action":"start","Package":%[1]q}'
echo '{"Action":"pass","Package":%[1]q}'
read line < '%[2]s'
echo '{"Action":"output","Package":"example.com/shop/report","Test":"TestReport","Output":"report failed\\n"}'
echo '{"Action":"fail","Package":"example.com/shop/report","Test":"TestReport"}'
echo '{"Action":"fail","Package":"example.com/shop/report"}'
exit 1
`, completedPackage, strings.ReplaceAll(release, "'", `'"'"'`))
	require.NoError(t, os.WriteFile(goCommand, []byte(script), 0o700))
	team := testTeamBinding()
	cp := newControlPlane(t, Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: goCheckHelper(t, goCommand), CheckTimeout: time.Minute,
	})
	owner := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	accepted, err := cp.RunBaselineCheck(owner, &genhighbay.RunBaselineCheckPayload{Commit: commit})
	require.NoError(t, err)

	waiting, cancel := context.WithTimeout(owner, time.Minute)
	defer cancel()
	for {
		view, err := cp.GetWorkspace(owner)
		require.NoError(t, err)
		require.NotNil(t, view.Adoption)
		running := view.Adoption.RunningCheck
		require.NotNil(t, running, "the check runs until the test releases it")
		assert.Equal(t, accepted.OpID, running.OpID)
		if counted, ok := running.Progress.AsTesting(); ok && counted.Finished > 0 {
			assert.Equal(t, genhighbay.GoTestPackages{Finished: 1, Failed: 0}, *counted)
			break
		}
		_, err = cp.WaitForChanges(waiting, &genhighbay.WaitForChangesPayload{Since: view.Version})
		require.NoError(t, err, "the finished package reaches the workspace while the tests are quiet")
	}
	server := roleServer(t, cp)
	status, body := httpCall(t, server.URL, "user", http.MethodGet, "/workspace/overview", "")
	require.Equal(t, http.StatusOK, status, body)
	workspace, err := genhighbay.DecodeWorkspaceOverview([]byte(body))
	require.NoError(t, err)
	require.Len(t, workspace.Activity, 1)
	require.Len(t, workspace.Activity[0].Work, 1)
	check, ok := workspace.Activity[0].Work[0].Actor.AsRepositoryCheck()
	require.True(t, ok)
	activity, ok := check.State.AsProgress()
	require.True(t, ok)
	assert.Equal(t, accepted.OpID, activity.Observation.OpID)
	counts, ok := activity.Observation.Progress.AsTesting()
	require.True(t, ok)
	assert.Equal(t, &genhighbay.GoTestPackages{Finished: 1}, counts)
	assert.Equal(t, &genhighbay.GoTestPackageResult{Package: completedPackage, Result: "passed"}, activity.Observation.LastCompleted)
	status, body = httpCall(t, server.URL, "guide", http.MethodGet, "/workspace/overview", "")
	require.Equal(t, http.StatusForbidden, status, body)

	toolErr, begunRaw := mcpToolCall(t, server.URL, "guide", "begin_change", `{"brief":"Show open orders"}`)
	require.Empty(t, toolErr)
	begun, err := testchange.OpenedRequest(genhighbay.DecodeBegunChange(begunRaw))
	require.NoError(t, err)
	toolErr, briefRaw := mcpToolCall(t, server.URL, "guide", "get_brief", fmt.Sprintf(`{"change_id":%q}`, begun.ChangeID))
	require.Empty(t, toolErr)
	brief, err := genhighbay.DecodeArchitectBrief(briefRaw)
	require.NoError(t, err)
	for _, projection := range []struct {
		body     []byte
		adoption *genhighbay.WorkspaceAdoption
	}{
		{body: begunRaw, adoption: begun.Adoption},
		{body: briefRaw, adoption: brief.Adoption},
	} {
		assert.NotContains(t, string(projection.body), completedPackage)
		assert.NotContains(t, string(projection.body), "last_completed")
		require.NotNil(t, projection.adoption)
		require.NotNil(t, projection.adoption.RunningCheck)
		assert.Equal(t, accepted.OpID, projection.adoption.RunningCheck.OpID)
		architectCounts, ok := projection.adoption.RunningCheck.Progress.AsTesting()
		require.True(t, ok)
		assert.Equal(t, counts, architectCounts)
	}

	// Opening the pipe for writing waits for the script's read, which comes
	// right after the package it reported.
	pipe, err := os.OpenFile(release, os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = pipe.WriteString("go on\n")
	require.NoError(t, errors.Join(err, pipe.Close()))
	settleChecks(t, cp)

	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption)
	assert.Nil(t, view.Adoption.RunningCheck, "the saved verdict replaces the progress")
	require.NotNil(t, view.Adoption.Baseline)
	assert.Equal(t, accepted.OpID, view.Adoption.Baseline.OpID)
	assert.Equal(t, "tests_failed", view.Adoption.Baseline.State)
}

// TestInterruptedBaselineKeepsNamedFailures reopens a canceled check after
// an earlier failed verdict, then retries without reusing either verdict.
func TestInterruptedBaselineKeepsNamedFailures(t *testing.T) {
	repo := realTempDir(t)
	const testSource = "package main\nimport \"testing\"\nfunc TestShop(t *testing.T) {}\n"
	writeTree(t, repo, map[string]string{
		"go.mod":       "module example.com/shop\n\ngo 1.27\n",
		"main.go":      "package main\nfunc main() {}\n",
		"main_test.go": testSource,
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", ".")
	adoptionTestGit(t, repo, "commit", "-m", "Starting module")
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))

	fake := newFakeCheckGo(t)
	fake.setOnRun(func(cmd *checkGoCommand) (string, string, int) {
		if cmd.Args[0] != "test" {
			return "", "", 0
		}
		return `{"Action":"start","Package":"example.com/shop"}
{"Action":"fail","Package":"example.com/shop","Test":"TestShop/earlier"}
{"Action":"fail","Package":"example.com/shop"}
`, "", 1
	})
	team := testTeamBinding()
	owner := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: fake.checkHelper(t), CheckTimeout: time.Minute,
	}
	cp := newControlPlane(t, opts)
	request := &genhighbay.RunBaselineCheckPayload{Commit: commit}
	earlier, err := cp.RunBaselineCheck(owner, request)
	require.NoError(t, err)
	cp.work.wait(checkWork)

	// Let the real helper capture an observed subtest failure. The command
	// never supplies a package exit or complete Go verdict before cancellation.
	heldGo := filepath.Join(t.TempDir(), "held-go")
	require.NoError(t, os.WriteFile(heldGo, []byte(`#!/bin/sh
if [ "$1" != test ]; then exit 0; fi
cat <<'EVENTS'
{"Action":"start","Package":"example.com/shop"}
{"Action":"output","Package":"example.com/shop","Test":"TestShop/currency","Output":"saw a failed subtest\n"}
{"Action":"fail","Package":"example.com/shop","Test":"TestShop/currency"}
{"Action":"output","Package":"example.com/shop","Output":"holding after the subtest\n"}
EVENTS
while :; do sleep 1; done
`), 0o700))
	cp.checkHelper = goCheckHelper(t, heldGo)
	accepted, err := cp.RerunBaselineCheck(owner, &genhighbay.RerunBaselineCheckPayload{OpID: earlier.OpID})
	require.NoError(t, err)
	logPath := filepath.Join(cp.checkWorkDir, accepted.OpID, outputFile)
	require.Eventually(t, func() bool {
		log, err := os.ReadFile(logPath)
		return err == nil && strings.Contains(string(log), "holding after the subtest")
	}, 10*time.Second, 20*time.Millisecond)
	cp.cancelServer()
	cp.work.wait(checkWork)
	require.NoError(t, cp.Close())

	fake.setOnRun(nil)
	cp = newControlPlane(t, opts)
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption)
	require.NotNil(t, view.Adoption.Baseline)
	assert.Equal(t, accepted.OpID, view.Adoption.Baseline.OpID)
	assert.Equal(t, "interrupted", view.Adoption.Baseline.State)
	assert.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), view.Adoption.NextAction)
	require.NotNil(t, view.Adoption.PreviousBaseline)
	assert.Equal(t, earlier.OpID, view.Adoption.PreviousBaseline.OpID)
	assert.Equal(t, "tests_failed", view.Adoption.PreviousBaseline.State)
	_, err = cp.StartTestRepair(owner, &genhighbay.StartTestRepairPayload{Commit: commit})
	assert.Equal(t, "unprocessable", goaErrorName(err))

	pageRequest := &genhighbay.GetBaselineTestFailuresPayload{OpID: accepted.OpID}
	page, err := cp.GetBaselineTestFailures(owner, pageRequest)
	require.NoError(t, err)
	assert.Equal(t, "partial", page.Capture)
	require.Len(t, page.Failures, 1)
	subtest := page.Failures[0]
	assert.Equal(t, "TestShop/currency", subtest.Test)
	require.NotNil(t, subtest.OutputCursor)
	log, err := cp.ReadCheckOutput(owner, &genhighbay.ReadCheckOutputPayload{Cursor: subtest.OutputCursor})
	require.NoError(t, err)
	assert.Contains(t, log.Text, "saw a failed subtest")

	sourceRequest := &genhighbay.GetBaselineTestSourcePayload{OpID: accepted.OpID, Package: subtest.Package, Test: subtest.Test}
	source, err := cp.GetBaselineTestSource(owner, sourceRequest)
	require.NoError(t, err)
	assert.Equal(t, commit, source.Commit)
	require.Len(t, source.Files, 1)
	assert.Equal(t, "main_test.go", source.Files[0].Path)
	assert.Equal(t, testSource, source.Files[0].Text)

	// A retry whose admission is published but not flushed runs no tests,
	// since a restart of the computer could bring back the record before it.
	restore := failAdoptionFlushes(t, cp, everyAdoption)
	_, err = cp.RunBaselineCheck(owner, request)
	restore()
	assertRefusalSays(t, err, "fault", "did not start the baseline tests")
	view, err = cp.GetWorkspace(owner)
	require.NoError(t, err)
	unflushed := view.Adoption.Baseline
	assert.NotEqual(t, accepted.OpID, unflushed.OpID)
	assert.Equal(t, "interrupted", unflushed.State)
	assert.Equal(t, new("Highbay has no result for this check."), unflushed.Message)
	assert.NoDirExists(t, filepath.Join(cp.checkWorkDir, unflushed.OpID), "no helper ran")
	assert.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), view.Adoption.NextAction)

	retry, err := cp.RunBaselineCheck(owner, request)
	require.NoError(t, err)
	assert.Equal(t, "running", retry.State)
	assert.NotEqual(t, accepted.OpID, retry.OpID)
	cp.work.wait(checkWork)
	view, err = cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption)
	require.NotNil(t, view.Adoption.Baseline)
	assert.Equal(t, retry.OpID, view.Adoption.Baseline.OpID)
	assert.Equal(t, "passed", view.Adoption.Baseline.State)
	_, err = cp.GetBaselineTestFailures(owner, pageRequest)
	assert.Equal(t, "not_found", goaErrorName(err), "an incomplete operation is not retained as a past failed verdict")
}

// TestBaselineKeepsAMissingGoWhenTheServerStops holds the helper in its Go
// settings read, stops the server, and reads the saved baseline. A read the
// stop ended is an interruption. A read that failed for its own reason, as on
// a machine without Go, is a setup failure that names that reason, although
// the server stopped before the outcome was saved. When the helper cannot
// remove its own temporary folder, cleanup holds that same setup failure.
func TestBaselineKeepsAMissingGoWhenTheServerStops(t *testing.T) {
	for _, tc := range []struct {
		// name is how the Go settings read ends.
		name string
		// unavailable makes the read fail for its own reason.
		unavailable bool
		// removeOwner makes the nonempty scratch directory fail removal.
		removeOwner bool
		// state is the saved baseline state.
		state string
	}{
		{name: "ended by the stop", state: "interrupted"},
		{name: "Go unavailable", unavailable: true, state: "setup_failed"},
		{name: "Go unavailable with files kept", unavailable: true, removeOwner: true, state: "cleanup_pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unavailable {
				t.Setenv(checkHelperGoUnavailableEnv, "1")
			}
			gate := newHelperGate(t, checkHelperGoSettingsGateEnv)
			repo := realTempDir(t)
			writeTree(t, repo, map[string]string{
				"go.mod":                   "module example.com/shop\n\ngo 1.27\n",
				"main.go":                  "package main\nfunc main() {}\n",
				"gen/highbay_imports.json": shopInventoryFixture,
				"services/shop/shop.go":    "package shop\n",
			})
			adoptionTestGit(t, repo, "init", "--initial-branch=main")
			adoptionTestGit(t, repo, "add", ".")
			adoptionTestGit(t, repo, "commit", "-m", "Existing service")
			team := testTeamBinding()
			cp := newControlPlane(t, Options{
				CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
				CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
			})
			if tc.removeOwner && !checkClaimsShortScratch(t, cp.checkWorkDir) {
				t.Skip("the test host has no short executable directory on the data volume")
			}
			user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
			commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
			accepted, err := cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: commit})
			require.NoError(t, err)
			var scratch string
			if tc.removeOwner {
				scratch = ownHeldCheckScratch(t, accepted.OpID)
			}
			go func() {
				select {
				case <-gate.held:
					if scratch != "" {
						ownerPath := filepath.Join(scratch, checkScratchOwner)
						owner, err := os.ReadFile(ownerPath)
						if assert.NoError(t, err) && assert.Equal(t, accepted.OpID, string(owner)) {
							assert.NoError(t, os.Remove(ownerPath))
						}
					}
					cp.cancelServer()
					assert.NoError(t, gate.release())
				case <-t.Context().Done():
				}
			}()
			cp.work.wait(checkWork)
			// The check ended only after the server stopped: the helper
			// waited at the gate until then.
			assert.ErrorIs(t, cp.serverCtx.Err(), context.Canceled)
			saved, err := cp.cards.loadAdoption()
			require.NoError(t, err)
			require.NotNil(t, saved.Baseline)
			assert.Equal(t, accepted.OpID, saved.Baseline.OpID)
			assert.Equal(t, tc.state, saved.Baseline.State)
			assert.Nil(t, saved.Baseline.FailureReason)
			if tc.removeOwner {
				assert.Equal(t, new(genhighbay.BaselineVerdict("setup_failed")), saved.Baseline.Verdict)
				assert.DirExists(t, filepath.Join(scratch, "src"))
				assert.FileExists(t, filepath.Join(cp.checkWorkDir, accepted.OpID, checkHeldFile))
			} else {
				assert.Nil(t, saved.Baseline.Verdict)
			}
			require.NotNil(t, saved.Baseline.Message)
			if tc.unavailable {
				assert.Contains(t, *saved.Baseline.Message, "go: command not found")
			} else {
				assert.Contains(t, *saved.Baseline.Message, "check was canceled while reading the local Go settings")
			}
			if tc.removeOwner {
				assert.Contains(t, *saved.Baseline.Message, "the check execution directory lost its owner record")
			}
			assert.NotContains(t, *saved.Baseline.Message, "read_check_output")
		})
	}
}

// TestSettleBaselineOutcomeKeepsTheOwnerCause checks the parent cause with a
// controlled context, independently of when a child process reports failure.
func TestSettleBaselineOutcomeKeepsTheOwnerCause(t *testing.T) {
	t.Parallel()
	helperDiagnostic := errors.New("check was canceled during test of .: context canceled")
	for _, tc := range []struct {
		name    string
		cause   error
		result  *baselineOutcome
		err     error
		state   string
		reason  *genhighbay.BaselineFailureReason
		message string
	}{
		{
			name: "owner time limit", cause: errCheckTimeLimit, err: helperDiagnostic,
			state: "interrupted", reason: new(genhighbay.BaselineFailureReason("time_limit")),
			message: helperDiagnostic.Error(),
		},
		{
			name: "other cancellation", cause: context.Canceled, err: helperDiagnostic,
			state: "interrupted", message: helperDiagnostic.Error(),
		},
		{
			name: "unknown cause", err: helperDiagnostic, state: "setup_failed",
			message: helperDiagnostic.Error(),
		},
		{
			name: "completed test failure precedes deadline", cause: errCheckTimeLimit,
			result: &baselineOutcome{State: "tests_failed", Message: "Go reported a test failure"},
			state:  "tests_failed", message: "Go reported a test failure",
		},
		{
			name: "helper reached dependency preparation verdict", cause: errCheckTimeLimit,
			result: &baselineOutcome{State: "setup_failed", Message: "module download failed"},
			state:  "setup_failed", reason: new(genhighbay.BaselineFailureReason("dependency_preparation")),
			message: "module download failed",
		},
		{
			name: "specific refusal survives deadline", cause: errCheckTimeLimit,
			err:   genhighbay.MakeUnavailable(errors.New("Go is unavailable")),
			state: "setup_failed", message: "Go is unavailable",
		},
		{
			name: "Go commands that may still run outrank the deadline", cause: errCheckTimeLimit,
			err: errCheckCommandsMayRun, state: "interrupted",
			reason: new(genhighbay.BaselineFailureReason("cleanup_failed")),
			message: "Highbay could not confirm that the baseline check's Go commands stopped, so it kept their files. " +
				"Make sure none of them is still running, then retry the baseline check.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			if tc.cause != nil {
				cancel(tc.cause)
			}
			result := settleBaselineOutcome(ctx, tc.result, tc.err)
			require.NotNil(t, result)
			assert.Equal(t, tc.state, result.State)
			assert.Equal(t, tc.reason, result.FailureReason)
			assert.Contains(t, result.Message, tc.message)
			assert.True(t, validBaselineFailureReason(result.State, result.FailureReason))
		})
	}
}
