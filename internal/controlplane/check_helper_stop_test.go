// This file supplies the check helpers that leave an operation's active
// marker, so a test can follow the project server's answer when the helper's
// Go commands may still be running: a helper killed while Go runs, and a
// stand-in that keeps the marker and returns a result, as a helper that could
// not confirm a stop does.
package controlplane

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	goa "goa.design/goa/v3/pkg"
)

// checkHelperStandInEnv holds the JSON checkHelperResult TestMain's check-run
// role returns as the stand-in helper, when set.
const checkHelperStandInEnv = "CONTROLPLANE_TEST_STAND_IN_RESULT"

// killCheckHelperDuringGo kills cp's next check helper with SIGKILL while the
// fake Go command verb runs, so the helper dies after saving its operation's
// active marker and before it reports. The test signals only the helper it
// started; the orphaned Go command waits until the test's cleanup, then exits
// on its own. The returned channel is closed once the helper was killed.
func killCheckHelperDuringGo(
	t *testing.T, cp *ControlPlane, checkGo *fakeCheckGo, verb string,
) <-chan struct{} {
	t.Helper()
	start := cp.checkHelper
	var (
		mu     sync.Mutex
		helper *exec.Cmd
		once   sync.Once
	)
	cp.checkHelper = func() *exec.Cmd {
		cmd := start()
		mu.Lock()
		defer mu.Unlock()
		if helper == nil {
			helper = cmd
		}
		return cmd
	}
	killed, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	checkGo.setBeforeRun(func(_ context.Context, got string) {
		if got != verb {
			return
		}
		once.Do(func() {
			mu.Lock()
			cmd := helper
			mu.Unlock()
			assert.NoError(t, cmd.Process.Kill())
			close(killed)
		})
		<-release
	})
	return killed
}

// standInCheckHelper makes every check helper cp starts a stand-in: it reads
// the operation spec, saves the operation's active marker as a helper does
// before its Go commands start, writes result as its whole output and exits
// 0. That is what a helper sends after a stop it could not confirm, which no
// real Go command can produce here, since one would have to outlive SIGKILL.
func standInCheckHelper(t *testing.T, cp *ControlPlane, result checkHelperResult) {
	t.Helper()
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	start := testCheckHelper(t)
	cp.checkHelper = func() *exec.Cmd {
		cmd := start()
		cmd.Env = append(cmd.Env, checkHelperStandInEnv+"="+string(raw))
		return cmd
	}
}

// runStandInCheckHelper is TestMain's check-run role for standInCheckHelper.
// result is the JSON it returns.
func runStandInCheckHelper(result string) int {
	line, err := bufio.NewReader(os.Stdin).ReadBytes('\n')
	if err != nil {
		fmt.Fprintln(os.Stderr, "read the check spec:", err)
		return 1
	}
	var spec checkHelperSpec
	if err := json.Unmarshal(line, &spec); err != nil {
		fmt.Fprintln(os.Stderr, "decode the check spec:", err)
		return 1
	}
	if err := os.WriteFile(filepath.Join(spec.Dir, activeCheckFile), nil, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "save the active marker:", err)
		return 1
	}
	if _, err := fmt.Println(result); err != nil {
		fmt.Fprintln(os.Stderr, "write the check result:", err)
		return 1
	}
	return 0
}

// TestHelperResultStandsOnceItsFilesAreRecovered verifies the project
// server's answer when a check helper's verdict was ready but the helper
// could not remove the check's files. Once the helper exits, the server's
// settlement removes the files the helper left and the verdict stands, with
// the helper's failure on the trace and no receipt left. Otherwise the
// verdict is held, not used: the caller gets the failure with the verdict and
// whether a retry can still verify the cleanup. Without the receipt that
// names the folder, nothing can. When another operation's folder took the
// check's name, the settlement leaves that folder and its owner record as
// they are, and the check's own folder where it was moved, and keeps a held
// receipt for a retry. A folder that moved away with nothing at its name
// keeps its files and a held receipt, which can no longer verify them.
func TestHelperResultStandsOnceItsFilesAreRecovered(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{
		checkScratchFaultFilesLeft, checkScratchFaultReceiptRemoved, checkScratchFaultReplaced, checkScratchFaultMoved,
	} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			checkGo := newFakeCheckGo(t)
			cp := newControlPlane(t, Options{
				CardsDir: filepath.Join(realTempDir(t), "cards"), CheckHelper: checkGo.checkHelper(t), CheckTimeout: time.Minute,
			})
			start := cp.checkHelper
			cp.checkHelper = func() *exec.Cmd {
				cmd := start()
				cmd.Env = append(cmd.Env, checkHelperScratchFaultEnv+"="+fault)
				return cmd
			}
			exporter := tracetest.NewInMemoryExporter()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
			ctx, span := tp.Tracer("test").Start(t.Context(), "check")
			id := newOperationID()
			var scratch string
			result, err := cp.runExportedModuleCheck(ctx, id, checkToolBaseline, func(source string, evidence *os.Root) (string, error) {
				if dir := filepath.Dir(source); dir != evidence.Name() {
					scratch = dir
					t.Cleanup(func() {
						assert.NoError(t, os.RemoveAll(dir))
						assert.NoError(t, os.RemoveAll(dir+checkScratchMovedSuffix))
					})
				}
				return "", os.WriteFile(filepath.Join(source, "go.mod"), []byte("module example.test/source\n"), 0o600)
			})
			span.End()
			if scratch == "" {
				t.Skip("the test host has no short executable directory on the data volume")
			}
			opDir := filepath.Join(cp.checkWorkDir, id)
			held := func(cleanup checkCleanup) {
				t.Helper()
				var kept *checkFilesKept
				require.ErrorAs(t, err, &kept)
				assert.Equal(t, cleanup, kept.cleanup)
				require.NotNil(t, kept.result.Baseline, "the verdict waits with the cleanup")
				assert.Equal(t, "passed", kept.result.Baseline.State)
				assert.Equal(t, checkHelperResult{}, result, "no verdict is accepted")
			}
			switch fault {
			case checkScratchFaultReceiptRemoved:
				require.ErrorContains(t, err, "could not remove its files: "+checkScratchFault)
				held(checkFilesUnverified)
				assert.DirExists(t, scratch, "the files the helper left remain")
				for _, receipt := range checkReceiptFiles[claimedCheckReceipt:] {
					assert.NoFileExists(t, filepath.Join(opDir, receipt), "no receipt names a folder nothing recorded")
				}
				return
			case checkScratchFaultMoved:
				require.ErrorContains(t, err, "could not remove its files: "+checkScratchFault)
				held(checkFilesUnverified)
				assert.NoDirExists(t, scratch, "nothing took the folder's name")
				assert.DirExists(t, filepath.Join(scratch+checkScratchMovedSuffix, "src"), "the check's own files remain")
				assert.FileExists(t, filepath.Join(opDir, checkHeldFile), "the held receipt still names the folder")
				assert.NoFileExists(t, filepath.Join(opDir, checkScratchFile))
				return
			case checkScratchFaultReplaced:
				require.ErrorContains(t, err, "no longer matches its receipt")
				held(checkFilesPending)
				owner, readErr := os.ReadFile(filepath.Join(scratch, checkScratchOwner))
				require.NoError(t, readErr, "the other operation's folder remains")
				assert.Equal(t, checkScratchReplacementOwner, string(owner), "its owner record is not overwritten")
				assert.DirExists(t, filepath.Join(scratch+checkScratchMovedSuffix, "src"), "the check's own files remain")
				assert.FileExists(t, filepath.Join(opDir, checkHeldFile), "the held receipt keeps the cleanup")
				assert.NoFileExists(t, filepath.Join(opDir, checkScratchFile))
				return
			}
			require.NoError(t, err)
			require.NotNil(t, result.Baseline)
			assert.Equal(t, "passed", result.Baseline.State, "the verdict stands")
			assert.NoDirExists(t, scratch)
			for _, receipt := range checkReceiptFiles[claimedCheckReceipt:] {
				assert.NoFileExists(t, filepath.Join(opDir, receipt), "a verified cleanup leaves no receipt")
			}
			spans := exporter.GetSpans()
			require.Len(t, spans, 1)
			var recorded []string
			for _, event := range spans[0].Events {
				for _, kv := range event.Attributes {
					if kv.Key == "exception.message" {
						recorded = append(recorded, kv.Value.Emit())
					}
				}
			}
			assert.Contains(t, recorded, "check "+id+" could not remove its files: "+checkScratchFault)
		})
	}
}

// TestRepairSetupVerdictStandsOnceItsFilesAreRecovered runs the original
// test proof when Go cannot download a module's dependencies: the starting
// commit's module, then the tested one. The helper cannot remove the check's
// files once the setup verdict is ready; the project server's recovery
// removes them and the verdict stands, as the baseline's does.
func TestRepairSetupVerdictStandsOnceItsFilesAreRecovered(t *testing.T) {
	t.Parallel()
	for _, failing := range []string{"base", repairHybridModule} {
		t.Run(failing, func(t *testing.T) {
			t.Parallel()
			checkGo := newFakeCheckGo(t)
			checkGo.setOnRun(func(command *checkGoCommand) (string, string, int) {
				manifest, err := os.ReadFile(filepath.Join(command.Dir, "go.mod"))
				if command.Args[0] == "mod" && err == nil && string(manifest) == "module example.test/"+failing+"\n" {
					return "", "the module's dependencies are unavailable\n", 1
				}
				return "", "", 0
			})
			cp := newControlPlane(t, Options{
				CardsDir: filepath.Join(realTempDir(t), "cards"), CheckHelper: checkGo.checkHelper(t), CheckTimeout: time.Minute,
			})
			start := cp.checkHelper
			cp.checkHelper = func() *exec.Cmd {
				cmd := start()
				cmd.Env = append(cmd.Env, checkHelperScratchFaultEnv+"="+checkScratchFaultFilesLeft)
				return cmd
			}
			var scratch string
			result, err := cp.runExportedModuleCheck(t.Context(), newOperationID(), checkToolOriginalTests,
				func(source string, evidence *os.Root) (string, error) {
					if dir := filepath.Dir(source); dir != evidence.Name() {
						scratch = dir
						t.Cleanup(func() { assert.NoError(t, os.RemoveAll(dir)) })
					}
					for _, module := range []string{"base", repairHybridModule} {
						writeTree(t, filepath.Join(source, module), map[string]string{"go.mod": "module example.test/" + module + "\n"})
					}
					return "", nil
				})
			if scratch == "" {
				t.Skip("the test host has no short executable directory on the data volume")
			}
			require.NoError(t, err)
			require.NotNil(t, result.Repair)
			assert.Equal(t, "setup_failed", result.Repair.State, "the verdict stands")
			require.NotNil(t, result.Repair.Message)
			assert.Contains(t, *result.Repair.Message, "could not prepare this snapshot's Go dependencies")
			assert.NoDirExists(t, scratch)
		})
	}
}

// TestKeptActiveMarkerOutranksTheHelpersReport verifies the project server's
// answer once a check helper exits. A kept active marker means the check's Go
// commands may still run, whatever the helper sent. Only the trace reads the
// helper's errors, with what the helper sent, and never its verdict. A check
// whose Go command stopped keeps its ordinary answer and its marker is gone.
func TestKeptActiveMarkerOutranksTheHelpersReport(t *testing.T) {
	t.Parallel()
	const private, verdict = "/private/kept-folder", "a verdict only the result holds"
	cases := []struct {
		name string
		tool string
		// arrange installs the helper and returns the channel closed once the
		// test should cancel the check, or nil.
		arrange func(t *testing.T, cp *ControlPlane, checkGo *fakeCheckGo) <-chan struct{}
		// report is what the trace says the helper sent; empty for a check
		// whose Go commands stopped.
		report string
	}{
		{"a helper killed while Go runs", checkToolBaseline, func(t *testing.T, cp *ControlPlane, checkGo *fakeCheckGo) <-chan struct{} {
			killCheckHelperDuringGo(t, cp, checkGo, "test")
			return nil
		}, "none"},
		{"a kept marker with a passing verdict", checkToolBaseline, func(t *testing.T, cp *ControlPlane, _ *fakeCheckGo) <-chan struct{} {
			standInCheckHelper(t, cp, checkHelperResult{Baseline: &baselineOutcome{State: "passed", Message: verdict}})
			return nil
		}, "result"},
		{"a kept marker with a named refusal", checkToolBaseline, func(t *testing.T, cp *ControlPlane, _ *fakeCheckGo) <-chan struct{} {
			standInCheckHelper(t, cp, checkHelperResult{Error: &checkHelperError{Name: "unprocessable", Message: private}})
			return nil
		}, "error"},
		{"a kept marker with an interrupted repair", checkToolRepair, func(t *testing.T, cp *ControlPlane, _ *fakeCheckGo) <-chan struct{} {
			interrupted := repairSetupFailure(newOperationID(), verdict)
			interrupted.State = "interrupted"
			standInCheckHelper(t, cp, checkHelperResult{Repair: interrupted})
			return nil
		}, "result"},
		{"a canceled check whose Go command stopped", checkToolBaseline, func(t *testing.T, cp *ControlPlane, checkGo *fakeCheckGo) <-chan struct{} {
			started := make(chan struct{})
			var once sync.Once
			checkGo.setBeforeRun(func(ctx context.Context, verb string) {
				if verb == "test" {
					once.Do(func() { close(started) })
					<-ctx.Done()
				}
			})
			return started
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkGo := newFakeCheckGo(t)
			cp := newControlPlane(t, Options{
				CardsDir: filepath.Join(realTempDir(t), "cards"), CheckHelper: checkGo.checkHelper(t), CheckTimeout: time.Minute,
			})
			cancelAt := tc.arrange(t, cp, checkGo)
			exporter := tracetest.NewInMemoryExporter()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
			ctx, span := tp.Tracer("test").Start(t.Context(), "check")
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			if cancelAt != nil {
				go func() {
					<-cancelAt
					cancel()
				}()
			}
			id := newOperationID()
			result, err := cp.runExportedModuleCheck(ctx, id, tc.tool, func(source string, _ *os.Root) (string, error) {
				return "", os.WriteFile(filepath.Join(source, "go.mod"), []byte("module example.test/source\n"), 0o600)
			})
			span.End()
			marker := filepath.Join(cp.checkWorkDir, id, activeCheckFile)
			if tc.report == "" {
				require.Error(t, err)
				assert.False(t, goCommandsMayRun(err), "a stopped command is an ordinary cancellation: %v", err)
				assert.NoFileExists(t, marker)
				return
			}
			require.ErrorIs(t, err, errCheckCommandsMayRun)
			assert.Equal(t, checkHelperResult{}, result, "no verdict is accepted")
			assert.False(t, errors.As(err, new(*goa.ServiceError)), "the helper's refusal does not name the answer")
			assert.NotContains(t, err.Error(), private)
			assert.FileExists(t, marker, "the check's files are kept")
			spans := exporter.GetSpans()
			require.Len(t, spans, 1)
			require.NotEmpty(t, spans[0].Events)
			kept := spans[0].Events[len(spans[0].Events)-1]
			attrs := map[string]string{}
			for _, kv := range kept.Attributes {
				attrs[string(kv.Key)] = kv.Value.Emit()
			}
			assert.Contains(t, attrs["exception.message"], "kept its files")
			assert.Equal(t, tc.report, attrs["highbay.check.helper_report"])
			assert.NotContains(t, attrs["exception.message"], verdict, "the trace never holds the verdict")
			if tc.report == "error" {
				assert.Contains(t, attrs["exception.message"], private, "the trace keeps the helper's error")
			}
		})
	}
}
