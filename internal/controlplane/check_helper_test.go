// This file verifies the native check helper's lifetime and tracing across
// processes, including shutdown after the project server disappears.
package controlplane

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
	"golang.org/x/sys/unix"
)

type (
	// spanFileExporter appends one JSON line per ended span to path, so a
	// test can read the spans a check helper process recorded.
	spanFileExporter struct {
		// path is the file the lines are appended to.
		path string
	}

	// exportedSpan is one line spanFileExporter writes.
	exportedSpan struct {
		// Name is the span name.
		Name string
		// TraceID, SpanID and ParentSpanID link the span into its trace.
		TraceID, SpanID, ParentSpanID string
		// Step names the phase recorded on a Go command span.
		Step string
		// Events are the names of the span's events.
		Events []string
	}

	// helperGate holds a check helper of this test binary at one point of
	// its operation until the test releases it: inside its first manifest
	// write, while it holds that directory's lock, or while it reads the Go
	// settings. TestMain's check-run role joins the gate whose directory the
	// point's environment variable names: it opens dir/release for reading,
	// opens dir/in-write for writing, which returns once held's reader is
	// there, and waits for one byte on dir/release.
	helperGate struct {
		// dir holds the two FIFOs.
		dir string
		// held is closed once a helper reports that it is held.
		held chan struct{}
		// release sends the byte a held helper waits for; it is idempotent.
		release func() error
	}
)

const (
	// checkHelperSpansEnv names the file TestMain's check-run role writes
	// its spans to, when set.
	checkHelperSpansEnv = "CONTROLPLANE_TEST_HELPER_SPANS"
	// checkHelperPublishGateEnv names the directory of the helperGate
	// TestMain's check-run role joins in its first manifest write, when set.
	checkHelperPublishGateEnv = "CONTROLPLANE_TEST_PUBLISH_GATE"
	// checkHelperGoSettingsGateEnv names the directory of the helperGate
	// TestMain's check-run role joins while it reads the Go settings, when
	// set. Once released, the read waits for the operation to end, then fails
	// because it ended, as a killed go env does, or, with
	// checkHelperGoUnavailableEnv, for its own reason.
	checkHelperGoSettingsGateEnv = "CONTROLPLANE_TEST_GO_SETTINGS_GATE"
	// checkHelperGoUnavailableEnv makes TestMain's check-run role fail to
	// read the Go settings, as a machine without Go does, when set.
	checkHelperGoUnavailableEnv = "CONTROLPLANE_TEST_GO_UNAVAILABLE"
	// checkHelperExitReportEnv names the killed-host fixture's report
	// directory. Its lock lives until the orphaned test helper exits.
	checkHelperExitReportEnv = "CONTROLPLANE_TEST_HELD_HELPER_REPORTS"
	// checkHelperScratchFaultEnv makes TestMain's check-run role fail its
	// own removal of the check's files, as failCheckScratchRemoval says,
	// when set.
	checkHelperScratchFaultEnv = "CONTROLPLANE_TEST_SCRATCH_FAULT"
	// checkScratchFaultFilesLeft fails the removal after the active marker,
	// leaving the files and their receipt for the server's recovery.
	checkScratchFaultFilesLeft = "files left"
	// checkScratchFaultReceiptRemoved fails the removal after the active
	// marker and the receipt, leaving files the server cannot find.
	checkScratchFaultReceiptRemoved = "receipt removed"
	// checkScratchFaultReplaced fails the removal after the active marker,
	// with the check's temporary folder moved aside and another operation's
	// folder at its name, both of which the server's recovery leaves alone.
	checkScratchFaultReplaced = "replaced"
	// checkScratchFaultMoved fails the removal after the active marker,
	// with the check's temporary folder moved aside and nothing at its
	// name, so the server's recovery finds the receipt but not the folder.
	checkScratchFaultMoved = "moved"
	// checkScratchFaultOwnerRemoved leaves an owned, nonempty directory whose
	// missing owner record prevents the server from removing its contents.
	checkScratchFaultOwnerRemoved = "owner record removed"
	// checkScratchMovedSuffix ends the name the replaced and moved faults
	// move the check's own temporary folder to.
	checkScratchMovedSuffix = ".moved"
	// checkScratchReplacementOwner is the owner record of the other
	// operation's folder the replaced fault puts at the check's name.
	checkScratchReplacementOwner = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	// checkScratchFault is the error the failed removal reports.
	checkScratchFault = "unlinkat src: directory not empty"
)

// TestCheckHelperFinishesTheOperationWhenItsServerIsKilled verifies that the
// helper stops an in-flight native Go process and preserves output after its
// owner's process disappears.
func TestCheckHelperFinishesTheOperationWhenItsServerIsKilled(t *testing.T) {
	checkGo := newFakeCheckGo(t)
	started, stopped := make(chan struct{}), make(chan struct{})
	checkGo.setBeforeRun(func(ctx context.Context, verb string) {
		if verb == "test" {
			close(started)
			<-ctx.Done()
			close(stopped)
		}
	})
	self, err := os.Executable()
	require.NoError(t, err)
	cards, workspace := filepath.Join(realTempDir(t), "cards"), newShopModule(t, nil)
	cp := openCheckCP(t, cards, workspace, checkGo.checkHelper(t))
	readCheckBuilderFixture(t, cp)
	require.NoError(t, cp.Close())
	ctx, cancel := context.WithTimeout(t.Context(), lifecycleWaitTimeout)
	defer cancel()
	reports := checkHelperRaceReports(t)
	host := exec.CommandContext(ctx, self, "check-host", cards, workspace, checkToolProject)
	host.Env = append(os.Environ(), "GORACE="+checkRaceOptions(reports), checkHelperExitReportEnv+"="+reports,
		testGoExecutableEnv+"="+checkGo.command)
	var hostLog bytes.Buffer
	host.Stdout, host.Stderr = &hostLog, &hostLog
	require.NoError(t, host.Start())
	done := make(chan error, 1)
	go func() { done <- host.Wait() }()
	select {
	case <-started:
		// The helper acquired the report lock before it started Go.
	case err := <-done:
		t.Fatalf("the check host exited before testing: %v\n%s", err, hostLog.String())
	case <-ctx.Done():
		t.Fatal("the Go command did not start")
	}
	require.NoError(t, host.Process.Kill())
	require.Error(t, <-done)
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("the Go command outlived its check helper")
	}
	dir := onlyOperationDir(t, cards)
	waitForUnlock(t, ctx, reports)
	waitForUnlock(t, ctx, dir)
	assert.NoDirExists(t, filepath.Join(dir, "src"))
	commands := checkGo.recorded()
	require.NotEmpty(t, commands)
	assert.NoDirExists(t, commands[len(commands)-1].Tmp)
	assert.NoDirExists(t, commands[len(commands)-1].source())
	assert.NoFileExists(t, filepath.Join(dir, checkScratchFile))
	assert.FileExists(t, filepath.Join(dir, outputFile))
	assert.FileExists(t, filepath.Join(dir, outputMetaFile))
}

// TestSavedDependencyCheckStopsGoWhenItsServerIsKilled starts a request on
// an API-only project without an adoption choice. The dependency command stops
// when the server dies, leaving its folder idle for the next server to read.
func TestSavedDependencyCheckStopsGoWhenItsServerIsKilled(t *testing.T) {
	t.Parallel()
	checkGo, bin := newFakeEvaluatorGo(t)
	started, stopped := make(chan struct{}), make(chan struct{})
	checkGo.setBeforeRun(func(ctx context.Context, verb string) {
		if verb == "list" {
			close(started)
			<-ctx.Done()
			close(stopped)
		}
	})
	repo := newCommittedDesignModule(t)
	self, err := os.Executable()
	require.NoError(t, err)
	cards := filepath.Join(realTempDir(t), "cards")
	ctx, cancel := context.WithTimeout(t.Context(), lifecycleWaitTimeout)
	defer cancel()
	reports := checkHelperRaceReports(t)
	host := exec.CommandContext(ctx, self, "dependency-check-host", cards, repo)
	host.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GORACE="+checkRaceOptions(reports), checkHelperExitReportEnv+"="+reports,
		testGoExecutableEnv+"="+checkGo.command)
	var hostLog bytes.Buffer
	host.Stdout, host.Stderr = &hostLog, &hostLog
	require.NoError(t, host.Start())
	done := make(chan error, 1)
	go func() { done <- host.Wait() }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("the server exited before Go resolved the dependencies: %v\n%s", err, hostLog.String())
	case <-ctx.Done():
		t.Fatalf("Go did not start resolving the dependencies\n%s", hostLog.String())
	}
	require.NoError(t, host.Process.Kill())
	require.Error(t, <-done)
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("the Go command outlived its server")
	}
	// The helper releases the check's folder only after its Go commands
	// stopped, and leaves no marker that they may still run.
	dir := onlyOperationDir(t, cards)
	waitForUnlock(t, ctx, reports)
	waitForUnlock(t, ctx, dir)
	assert.NoFileExists(t, filepath.Join(dir, activeCheckFile))
	assert.NoFileExists(t, filepath.Join(dir, checkScratchFile))
}

// newFakeEvaluatorGo installs the controlled Go command as the go a design
// evaluator finds on the returned PATH folder and as the go of the GOROOT that
// go env reports. Any command other than go env fails unless the test holds
// it with setBeforeRun.
func newFakeEvaluatorGo(t *testing.T) (*fakeCheckGo, string) {
	t.Helper()
	checkGo := newFakeCheckGo(t)
	goroot, bin, modCache := filepath.Join(realTempDir(t), "goroot"), realTempDir(t), realTempDir(t)
	// The evaluator runs Go without TMPDIR, which the controlled command needs.
	script := "#!/bin/sh\nTMPDIR=" + shellQuoteForTest(realTempDir(t)) + " exec " +
		shellQuoteForTest(checkGo.command) + " \"$@\"\n"
	require.NoError(t, os.MkdirAll(filepath.Join(goroot, "bin"), 0o700))
	for _, dir := range []string{bin, filepath.Join(goroot, "bin")} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o700))
	}
	checkGo.setOnRun(func(command *checkGoCommand) (string, string, int) {
		if command.Args[0] == "env" {
			return goroot + "\n" + modCache + "\n", "", 0
		}
		return "", "unexpected go " + command.Args[0], 2
	})
	return checkGo, bin
}

// newCommittedDesignModule returns a new Git checkout of its own whose one
// commit holds a Goa design module with resolved manifests.
func newCommittedDesignModule(t *testing.T) string {
	t.Helper()
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, testmodule.Module(t, "example.com/shop", "", map[string]string{
		"design/design.go": "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = API(\"shop\", func() {})\n",
	}))
	require.True(t, commitPlainFixtureTree(t, repo), "the design module holds only directories and regular files")
	return repo
}

// TestCheckHelperWithoutASpecStartsNoGoCommand covers invalid operation input
// before the helper can touch its source or run a command.
func TestCheckHelperWithoutASpecStartsNoGoCommand(t *testing.T) {
	checkGo := newFakeCheckGo(t)
	id := strings.Repeat("ab", 16)
	evidence := filepath.Join(realTempDir(t), id)
	spec := checkHelperSpec{
		Tool: checkToolProject, OpID: id, Dir: evidence, ScratchDir: evidence,
		GrantRoot: realTempDir(t), WorkspaceRel: "../sibling", CheckTimeout: time.Minute,
	}
	outside, err := json.Marshal(spec)
	require.NoError(t, err)
	for _, tc := range []struct{ input, want string }{
		{"", "read the check helper spec"},
		{string(outside), "is not inside the grant"},
	} {
		cmd := checkGo.checkHelper(t)()
		cmd.Stdin = strings.NewReader(tc.input)
		out, err := cmd.CombinedOutput()
		require.Error(t, err)
		assert.Contains(t, string(out), tc.want)
	}
	assert.Empty(t, checkGo.recorded())
}

// TestCheckReclaimsScratchWhenTheHelperExitsBeforeStarting covers the gap
// between the server exporting a commit and the helper accepting its files.
func TestCheckReclaimsScratchWhenTheHelperExitsBeforeStarting(t *testing.T) {
	cp := newControlPlane(t, Options{
		CardsDir: filepath.Join(realTempDir(t), "project data", "cards"),
		CheckHelper: func() *exec.Cmd {
			return exec.Command("/bin/sh", "-c", "exit 1")
		},
		CheckTimeout: time.Minute,
	})
	var scratch string
	var external bool
	id := newOperationID()
	_, err := cp.runExportedModuleCheck(t.Context(), id, checkToolBaseline, nil, func(source string, evidence *os.Root) (string, error) {
		scratch = filepath.Dir(source)
		external = scratch != evidence.Name()
		if external {
			t.Cleanup(func() { assert.NoError(t, os.RemoveAll(scratch)) })
			_, err := evidence.Stat(checkScratchFile)
			require.NoError(t, err)
		}
		require.NoError(t, os.WriteFile(filepath.Join(source, "go.mod"), []byte("module example.test/source\n"), 0o600))
		return "", nil
	})
	require.ErrorContains(t, err, "ended without a result")
	assert.NotContains(t, err.Error(), "read_check_output")
	builderFailure := withCheckOutputReference(err, id)
	assert.ErrorContains(t, builderFailure, "ended without a result")
	assert.ErrorContains(t, builderFailure, fmt.Sprintf("read_check_output(op_id: %q)", id))
	assert.Equal(t, 1, strings.Count(builderFailure.Error(), "read_check_output"))
	if !external {
		t.Skip("the test host has no short executable directory on the data volume")
	}
	assert.NoDirExists(t, scratch)
	entries, err := os.ReadDir(filepath.Join(cp.checkWorkDir, id))
	if !os.IsNotExist(err) {
		require.NoError(t, err)
		assert.Empty(t, entries, "there is no saved output or remaining scratch")
	}
}

// TestCheckLaunchFailureUnlocksBeforeAnInheritedDescriptorCloses models a
// sibling process between fork and exec. It can keep a copy of the server's
// close-on-exec descriptor even though the intended helper failed to start.
func TestCheckLaunchFailureUnlocksBeforeAnInheritedDescriptorCloses(t *testing.T) {
	cards := realTempDir(t)
	work := filepath.Join(cards, checkWorkFolder)
	require.NoError(t, os.Mkdir(work, 0o700))
	id := newOperationID()
	dir := filepath.Join(work, id)
	lock, err := lockNewOperationDir(dir)
	require.NoError(t, err)
	inherited, err := dupDirectory(int(lock.Fd()), "inherited operation lock")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, inherited.Close()) })
	source, err := os.Open(realTempDir(t))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, source.Close()) })
	op := &checkOperation{id: id, dir: dir, grantFD: int(source.Fd()), workspaceFD: int(source.Fd())}
	cp := &ControlPlane{checkHelper: func() *exec.Cmd {
		return exec.Command(filepath.Join(t.TempDir(), "missing-helper"))
	}}
	recovered, err := RecoverCheckOperations(cards)
	require.NoError(t, err)
	require.True(t, recovered.InUse, "the operation is locked before the launch")
	_, err = cp.startCheckHelper(t.Context(), checkHelperSpec{Tool: checkToolProject, OpID: id, Dir: dir}, lock, op)
	require.ErrorContains(t, err, "start the check helper")
	assert.ErrorContains(t, err, fmt.Sprintf("read_check_output(op_id: %q)", id))
	assert.Equal(t, 1, strings.Count(err.Error(), "read_check_output"))
	_, err = inherited.Stat()
	require.NoError(t, err, "the simulated sibling has not reached exec")
	recovered, err = RecoverCheckOperations(cards)
	require.NoError(t, err)
	assert.False(t, recovered.InUse, "the failed launch releases the lock while the sibling descriptor is still open")
}

func TestCheckHelperSpansJoinTheServerTrace(t *testing.T) {
	checkGo := newFakeCheckGo(t)
	spansFile := filepath.Join(realTempDir(t), "spans.jsonl")
	t.Setenv(checkHelperSpansEnv, spansFile)
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, tp.Shutdown(context.Background())) })
	cp := newControlPlane(t, Options{
		CardsDir: filepath.Join(realTempDir(t), "cards"), WorkspaceDir: newShopModule(t, nil),
		CheckHelper: checkGo.checkHelper(t), CheckTimeout: time.Minute, TracerProvider: tp,
	})
	readCheckBuilderFixture(t, cp)
	res, err := cp.CheckProject(WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder}))
	require.NoError(t, err)
	require.True(t, requireCheckCompleted(t, res).Passed)

	var serve trace.SpanContext
	for _, s := range exporter.GetSpans() {
		if s.Name == "highbay.controlplane.check_project" {
			serve = s.SpanContext
		}
	}
	require.True(t, serve.IsValid())
	spans := readExportedSpans(t, spansFile)
	byName := map[string][]exportedSpan{}
	for _, s := range spans {
		byName[s.Name] = append(byName[s.Name], s)
	}
	require.Len(t, byName["highbay.check.helper"], 1)
	root := byName["highbay.check.helper"][0]
	assert.Equal(t, serve.TraceID().String(), root.TraceID)
	assert.Equal(t, serve.SpanID().String(), root.ParentSpanID)
	var steps []string
	for _, command := range byName["highbay.check.go"] {
		assert.Equal(t, root.SpanID, command.ParentSpanID)
		steps = append(steps, command.Step)
	}
	assert.Equal(t, []string{"telemetry", "download", "test"}, steps)
}

// onlyOperationDir returns the single operation directory under cards.
func onlyOperationDir(t *testing.T, cards string) string {
	t.Helper()
	workDir := filepath.Join(cards, "check-work")
	names := dirEntryNames(t, workDir)
	require.Len(t, names, 1)
	return filepath.Join(workDir, names[0])
}

// waitForUnlock waits, bounded by ctx, until no process holds dir's lock,
// which happens once the helper that owns the operation has exited.
func waitForUnlock(t *testing.T, ctx context.Context, dir string) {
	t.Helper()
	fd, err := unix.Open(dir, openDirFlags, 0)
	require.NoError(t, err)
	defer func() { assert.NoError(t, unix.Close(fd)) }()
	for ctx.Err() == nil {
		err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return
		}
		require.ErrorIs(t, err, unix.EWOULDBLOCK)
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the check helper still holds the operation directory")
}

// newHelperGate creates a helper gate and points the check helpers this
// test starts at it through env. Its cleanup releases a held helper and ends
// the wait for one that never came.
func newHelperGate(t *testing.T, env string) *helperGate {
	t.Helper()
	dir := realTempDir(t)
	for _, name := range []string{"in-write", "release"} {
		require.NoError(t, unix.Mkfifo(filepath.Join(dir, name), 0o600))
	}
	t.Setenv(env, dir)
	g := &helperGate{dir: dir, held: make(chan struct{})}
	go func() {
		// Opening the FIFO for reading returns once a helper opens it to
		// report that it is held.
		f, err := os.Open(filepath.Join(dir, "in-write"))
		if err != nil {
			return
		}
		if err := f.Close(); err != nil {
			return
		}
		close(g.held)
	}()
	g.release = sync.OnceValue(func() error {
		// A held helper has the release FIFO open for reading; without one,
		// a non-blocking open finds no reader and there is nothing to do.
		f, err := os.OpenFile(filepath.Join(dir, "release"), os.O_WRONLY|unix.O_NONBLOCK, 0)
		if errors.Is(err, unix.ENXIO) {
			return nil
		}
		if err != nil {
			return err
		}
		_, err = f.Write([]byte{1})
		return errors.Join(err, f.Close())
	})
	t.Cleanup(func() {
		assert.NoError(t, g.release())
		// A helper that never came leaves the reader of in-write waiting.
		if f, err := os.OpenFile(filepath.Join(dir, "in-write"), os.O_WRONLY|unix.O_NONBLOCK, 0); err == nil {
			assert.NoError(t, f.Close())
		}
	})
	return g
}

// holdAtHelperGate holds this check helper at the helper gate in dir; see
// helperGate.
func holdAtHelperGate(dir string) error {
	release, err := os.OpenFile(filepath.Join(dir, "release"), os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer release.Close()
	inWrite, err := os.OpenFile(filepath.Join(dir, "in-write"), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if err := inWrite.Close(); err != nil {
		return err
	}
	_, err = release.Read(make([]byte, 1))
	return err
}

// readExportedSpans reads the lines spanFileExporter wrote to path.
func readExportedSpans(t *testing.T, path string) []exportedSpan {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()
	var spans []exportedSpan
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var s exportedSpan
		require.NoError(t, json.Unmarshal(scanner.Bytes(), &s))
		spans = append(spans, s)
	}
	require.NoError(t, scanner.Err())
	return spans
}

// checkClaimsShortScratch reports whether this test host can give a helper a
// short executable scratch folder on the operation's data volume.
func checkClaimsShortScratch(t *testing.T, workDir string) bool {
	t.Helper()
	opID := newOperationID()
	probe := &checkOperation{id: opID, dir: filepath.Join(workDir, opID)}
	require.NoError(t, os.MkdirAll(workDir, 0o700))
	lock, err := lockNewOperationDir(probe.dir)
	require.NoError(t, err)
	require.NoError(t, probe.prepareScratch(lock, ""))
	require.NoError(t, discardUnstartedCheck(lock))
	return probe.scratchDir != ""
}

// ownHeldCheckScratch returns the short folder of a fixture-owned operation
// and takes responsibility for removing it when the test ends.
func ownHeldCheckScratch(t *testing.T, opID string) string {
	t.Helper()
	parent, err := abspath.Eval(tempLinkRoot)
	require.NoError(t, err)
	scratch := filepath.Join(parent, checkScratchLeaf(opID))
	t.Cleanup(func() { assert.NoError(t, os.RemoveAll(scratch)) })
	return scratch
}

// failCheckScratchRemoval is a check helper's removal of the files of the
// operation lock holds that fails as fault says: it removes the active
// marker, as the removal does first, then reports checkScratchFault. For
// checkScratchFaultReceiptRemoved it removes the receipt too. For
// checkScratchFaultMoved it moves the temporary folder aside, and for
// checkScratchFaultReplaced it also puts a folder of another operation at
// its name.
func failCheckScratchRemoval(lock *os.File, fault string) error {
	fd := int(lock.Fd())
	if err := unix.Unlinkat(fd, activeCheckFile, 0); err != nil {
		return err
	}
	switch fault {
	case checkScratchFaultFilesLeft:
	case checkScratchFaultReceiptRemoved:
		if err := unix.Unlinkat(fd, checkScratchFile, 0); err != nil {
			return err
		}
	case checkScratchFaultMoved, checkScratchFaultReplaced, checkScratchFaultOwnerRemoved:
		parent, err := abspath.Eval(tempLinkRoot)
		if err != nil {
			return err
		}
		dir := filepath.Join(parent, checkScratchLeaf(filepath.Base(lock.Name())))
		if fault == checkScratchFaultOwnerRemoved {
			return errors.Join(os.Remove(filepath.Join(dir, checkScratchOwner)), fmt.Errorf("%s: %s", checkScratchFault, dir))
		}
		if err := os.Rename(dir, dir+checkScratchMovedSuffix); err != nil {
			return err
		}
		if fault == checkScratchFaultMoved {
			break
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, checkScratchOwner), []byte(checkScratchReplacementOwner), 0o600); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown scratch fault %q", fault)
	}
	return errors.New(checkScratchFault)
}

// TestHelperCleanupErrorAccompaniesAResult decodes the helper's report of
// files it could not remove. It is accepted beside a result, which it leaves
// as it is, and refused alone or beside an error.
func TestHelperCleanupErrorAccompaniesAResult(t *testing.T) {
	t.Parallel()
	const refusal = "the check helper reported a cleanup failure without a result"
	cases := []struct {
		name, raw, err string
	}{
		{"beside a verdict", `{"baseline":{"state":"passed","message":"ok"},"cleanup_error":"rmdir: not empty"}`, ""},
		{"alone", `{"cleanup_error":"rmdir: not empty"}`, refusal},
		{"beside an error", `{"error":{"name":"","message":"failed","timeout":false,"temporary":false,"fault":false},` +
			`"cleanup_error":"rmdir: not empty"}`, refusal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := decodeCheckHelperResult([]byte(tc.raw), checkToolBaseline)
			if tc.err != "" {
				assert.EqualError(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "passed", result.Baseline.State)
			assert.Equal(t, "rmdir: not empty", result.CleanupError)
		})
	}
}

// runTestCheckHelper is TestMain's check-run role: the check helper with the
// native Go runner, recording spans to checkHelperSpansEnv, joining the helper
// gates of checkHelperPublishGateEnv and checkHelperGoSettingsGateEnv, and
// failing to read the Go settings for checkHelperGoUnavailableEnv, when they
// are set. With checkHelperStandInEnv set, it is standInCheckHelper's stand-in.
func runTestCheckHelper() int {
	if result := os.Getenv(checkHelperStandInEnv); result != "" {
		return runStandInCheckHelper(result)
	}
	if dir := os.Getenv(checkHelperExitReportEnv); dir != "" {
		if err := holdCheckHelperExitReport(dir); err != nil {
			fmt.Fprintln(os.Stderr, "hold check helper exit report:", err)
			return 1
		}
	}
	var tp trace.TracerProvider = noop.NewTracerProvider()
	if path := os.Getenv(checkHelperSpansEnv); path != "" {
		tp = sdktrace.NewTracerProvider(sdktrace.WithSyncer(spanFileExporter{path: path}))
	}
	if gate := os.Getenv(checkHelperPublishGateEnv); gate != "" {
		prior := fsyncDir
		var once sync.Once
		fsyncDir = func(fd int) error {
			var err error
			once.Do(func() { err = holdAtHelperGate(gate) })
			return errors.Join(err, prior(fd))
		}
	}
	if fault := os.Getenv(checkHelperScratchFaultEnv); fault != "" {
		removeCheckScratch = func(lock *os.File) (bool, error) { return false, failCheckScratchRemoval(lock, fault) }
	}
	resolveGo := testGoToolchain
	unavailable := os.Getenv(checkHelperGoUnavailableEnv) != ""
	if unavailable {
		resolveGo = func(context.Context) (CheckGo, error) {
			return CheckGo{}, errors.New("read the local Go settings: go: command not found")
		}
	}
	if gate := os.Getenv(checkHelperGoSettingsGateEnv); gate != "" {
		resolveGo = func(ctx context.Context) (CheckGo, error) {
			if err := holdAtHelperGate(gate); err != nil {
				return CheckGo{}, err
			}
			// The helper's context ends only after the server stopped the
			// operation, so the server already holds that end.
			<-ctx.Done()
			if unavailable {
				return CheckGo{}, errors.New("read the local Go settings: go: command not found")
			}
			return CheckGo{}, fmt.Errorf("read the local Go settings: %w", context.Cause(ctx))
		}
	}
	if err := RunCheckHelper(resolveGo, tp, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// checkHost is TestMain's check-host role: a server on cardsDir bound to
// workspace, as highbay serve is, that runs tool once. Tests kill it while the
// operation runs.
func checkHost(cardsDir, workspace, tool string) int {
	self, err := os.Executable()
	if err != nil {
		fmt.Println("executable:", err)
		return 2
	}
	cp, err := newControlPlaneFixture(Options{
		Team:     testTeamBinding(),
		CardsDir: cardsDir, WorkspaceDir: workspace,
		CheckHelper:  func() *exec.Cmd { return checkRunCommand(self, raceOptionsWithoutExitPause()) },
		CheckTimeout: time.Minute,
	})
	if err != nil {
		fmt.Println("new:", err)
		return 2
	}
	ctx := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder})
	switch tool {
	case checkToolProject:
		_, err = cp.CheckProject(ctx)
	case checkToolDependencies:
		_, err = cp.UpdateDependencies(ctx)
	}
	fmt.Println("result:", errors.Join(err, cp.Close()))
	return 0
}

// dependencyCheckHost is TestMain's dependency-check-host role: a server on
// cardsDir bound to the committed module in workspace that starts the saved
// dependency check, as saving a request in Discover does. Tests kill it while
// Go resolves the module graph.
func dependencyCheckHost(cardsDir, workspace string) int {
	self, err := os.Executable()
	if err != nil {
		fmt.Println("executable:", err)
		return 2
	}
	team := testTeamBinding()
	cp, err := newControlPlaneFixture(Options{
		Team: team, CardsDir: cardsDir, WorkspaceDir: workspace, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper:  func() *exec.Cmd { return checkRunCommand(self, raceOptionsWithoutExitPause()) },
		CheckTimeout: time.Minute,
	})
	if err != nil {
		fmt.Println("new:", err)
		return 2
	}
	user := WithPrincipal(context.Background(), Principal{ID: team.Owner, Kind: CallerUser})
	_, target, err := cp.inspectAdoption(user)
	if err == nil {
		_, err = cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
			Progress: "start", SubmissionKey: "113a042a-aff9-46d1-8074-f67e1358062c",
			Commit: target.Commit, Brief: "Add a catalog lookup.",
			Attachments: []*genhighbay.TeamMessageAttachment{},
		})
		cp.work.wait(checkWork)
	}
	fmt.Println("result:", errors.Join(err, cp.Close()))
	return 0
}

// holdCheckHelperExitReport keeps a test-owned lock until process exit
// closes the descriptor. The operation retains its normal production lock.
func holdCheckHelperExitReport(dir string) error {
	fd, err := unix.Open(dir, openDirFlags, 0)
	if err != nil {
		return err
	}
	if err := unix.Flock(fd, unix.LOCK_EX); err != nil {
		return errors.Join(err, unix.Close(fd))
	}
	return nil
}

// ExportSpans appends spans to e.path, one JSON line each.
func (e spanFileExporter) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	f, err := os.OpenFile(e.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	for _, s := range spans {
		line := exportedSpan{
			Name:         s.Name(),
			TraceID:      s.SpanContext().TraceID().String(),
			SpanID:       s.SpanContext().SpanID().String(),
			ParentSpanID: s.Parent().SpanID().String(),
		}
		for _, attr := range s.Attributes() {
			if attr.Key == "highbay.check.step" {
				line.Step = attr.Value.AsString()
				break
			}
		}
		for _, ev := range s.Events() {
			line.Events = append(line.Events, ev.Name)
		}
		if err := enc.Encode(line); err != nil {
			return errors.Join(err, f.Close())
		}
	}
	return f.Close()
}

// Shutdown implements sdktrace.SpanExporter; there is nothing to flush.
func (spanFileExporter) Shutdown(context.Context) error {
	return nil
}
