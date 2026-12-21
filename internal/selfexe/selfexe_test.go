// This file proves, with real processes, that a server and a supervisor it
// starts keep running the build they started with while an install replaces
// the server's executable, and that the processes an Image starts run the
// file it bound whatever later happens to the installed path. On macOS it
// also proves which copies a later server's cleanup keeps and removes.
package selfexe

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type (
	// processReport is what a server or child role reports about the build
	// it runs.
	processReport struct {
		// Executable is the path the process started from.
		Executable string `json:"executable"`
		// Command is the program Command names.
		Command string `json:"command"`
		// Digest is what Digest returns.
		Digest string `json:"digest"`
		// Installed is what Installed returns.
		Installed string `json:"installed"`
		// CopyVariable reports whether the copy variable is still in the
		// process's environment.
		CopyVariable bool `json:"copy_variable"`
		// LockInherited reports whether a program this process starts
		// without Pass would inherit the copy's lock: it is true when the
		// lock descriptor lacks close-on-exec.
		LockInherited bool `json:"lock_inherited"`
		// Pinned is what Adopt reported.
		Pinned bool `json:"pinned"`
		// Error is why the role failed, when it did.
		Error string `json:"error,omitempty"`
	}

	// testServer is a running server role and the pipes the test drives it
	// through.
	testServer struct {
		cmd    *exec.Cmd
		input  io.WriteCloser
		output *bufio.Scanner
	}
)

const (
	// roleVariable names the role a test process plays: server, supervisor
	// or child. Without it the process runs the tests.
	roleVariable = "SELFEXE_TEST_ROLE"
	// copiesVariable names the copies folder a server role pins into.
	copiesVariable = "SELFEXE_TEST_COPIES"
	// reportsVariable names the folder where a supervisor waits for its go
	// file and writes its child's report.
	reportsVariable = "SELFEXE_TEST_REPORTS"
	// installedTestVariable names the installed executable a binder role
	// binds.
	installedTestVariable = "SELFEXE_TEST_INSTALLED"
	// processWait bounds each wait for a role process.
	processWait = time.Minute
)

// pathChanges are the ways an install changes the installed path after an
// update bound the executable there: one moves the bound file aside and
// writes another build at the path, and one unlinks it. Linux names a running
// file by the path it has now, so os.Executable names the moved file but
// still names the installed path once the file was unlinked: each case proves
// on its own that the installed path comes from the Image.
var pathChanges = []struct {
	name   string
	change func(t *testing.T, installed string)
	// running is the path os.Executable names on Linux in a process that runs
	// the bound file after the change.
	running func(installed string) string
}{
	{
		name: "moved aside",
		change: func(t *testing.T, installed string) {
			require.NoError(t, os.Rename(installed, installed+".old"))
			require.NoError(t, os.WriteFile(installed, []byte("another build"), 0o755))
		},
		running: func(installed string) string { return installed + ".old" },
	},
	{
		name:    "unlinked",
		change:  func(t *testing.T, installed string) { require.NoError(t, os.Remove(installed)) },
		running: func(installed string) string { return installed },
	},
}

// TestMain runs the role a process test started this binary for, and the
// tests otherwise.
func TestMain(m *testing.M) {
	switch role := os.Getenv(roleVariable); role {
	case "":
		os.Exit(m.Run())
	case "server":
		os.Exit(runServerRole())
	case "supervisor":
		os.Exit(runSupervisorRole())
	case "child":
		os.Exit(runChildRole())
	case "binder":
		os.Exit(runBinderRole())
	case "bound":
		os.Exit(runBoundRole())
	default:
		fmt.Fprintf(os.Stderr, "unknown role %q\n", role)
		os.Exit(2)
	}
}

// TestServerAndSupervisorKeepTheirBuild follows one server through an
// install that replaces its executable. The server reports the build it
// started with, starts a supervisor that outlives it, and the supervisor
// starts a child after the install, which still runs that build. On macOS
// the copy survives the server's stop and a later server's start and stop
// while the supervisor holds it, and the supervisor removes it as it ends.
// Each process is a copy of this test binary (about 50 ms to start); nothing
// cheaper observes which build a replaced process runs.
func TestServerAndSupervisorKeepTheirBuild(t *testing.T) {
	dir := t.TempDir()
	installed := filepath.Join(dir, "bin", "highbay")
	require.NoError(t, os.Mkdir(filepath.Dir(installed), 0o700))
	copyTestBinary(t, installed)
	original := fileDigest(t, installed)
	copies := filepath.Join(dir, "executables")
	reports := filepath.Join(dir, "reports")
	require.NoError(t, os.Mkdir(reports, 0o700))

	server := startServer(t, installed, copies, reports)
	first := server.report(t)
	assert.Equal(t, original, first.Digest)
	assert.Equal(t, installed, first.Installed)
	assert.False(t, first.CopyVariable, "the server kept the copy variable in its environment")
	assert.False(t, first.LockInherited, "programs the server starts without Pass would inherit its copy's lock")
	held := ""
	if runtime.GOOS == "darwin" {
		held = filepath.Dir(first.Executable)
		assert.True(t, sameFile(t, copies, filepath.Dir(held)), "the server runs %s, not a copy in %s", first.Executable, copies)
		assert.Equal(t, first.Executable, first.Command)
	} else {
		assert.Equal(t, "/proc/self/exe", first.Command)
	}

	// An install replaces the file the server started from.
	require.NoError(t, os.WriteFile(installed+".next", []byte("a newer build"), 0o755))
	require.NoError(t, os.Rename(installed+".next", installed))
	assert.Equal(t, original, server.report(t).Digest, "the server reported the build that replaced its executable")
	server.supervise(t)
	server.stop(t)

	if runtime.GOOS == "darwin" {
		assert.DirExists(t, held, "the server removed the copy its running supervisor holds")
		// A later server's cleanup keeps the copy the supervisor holds, and
		// that server removes its own copy as it stops.
		later := startServer(t, os.Args[0], copies, reports)
		laterCopy := filepath.Dir(later.report(t).Executable)
		later.stop(t)
		assert.DirExists(t, held, "a later server removed the copy a running supervisor holds")
		assert.NoDirExists(t, laterCopy, "a server that stopped kept a copy no process holds")
	}

	// The supervisor starts its child only now, after the install and the
	// cleanup.
	require.NoError(t, os.WriteFile(filepath.Join(reports, "go"), nil, 0o600))
	child := waitChildReport(t, reports)
	require.Empty(t, child.Error)
	assert.Equal(t, original, child.Digest, "the supervisor's child ran the build that replaced the server's executable")
	assert.False(t, child.CopyVariable, "the supervisor passed the copy variable to its child")
	if runtime.GOOS != "darwin" {
		return
	}
	assert.Equal(t, first.Executable, child.Executable, "the child did not run the server's copy")
	// The supervisor, the copy's last holder, removes it as it ends.
	waitRemoved(t, held)
}

// TestImageCommandRunsTheFileItBound binds an installed executable, as an
// update binds the release it checked, and then changes the installed path
// before the Image starts a command, as another install can. The Image's
// digest still names the bound build. The command runs the bound build and
// reports the installed path, not the path of the file it runs. On macOS the copy stays while the command runs and goes when the
// Image closes. Each command starts a copy of this test binary.
func TestImageCommandRunsTheFileItBound(t *testing.T) {
	for _, change := range pathChanges {
		t.Run(change.name, func(t *testing.T) {
			dir := t.TempDir()
			installed := filepath.Join(dir, "bin", "highbay")
			require.NoError(t, os.Mkdir(filepath.Dir(installed), 0o700))
			copyTestBinary(t, installed)
			original := fileDigest(t, installed)
			copies := filepath.Join(dir, "executables")
			file, err := os.Open(installed)
			require.NoError(t, err)
			image, err := Bind(copies, installed, file)
			require.NoError(t, err)
			change.change(t, installed)
			digest, err := image.Digest()
			require.NoError(t, err)
			assert.Equal(t, original, digest, "the Image reports what the installed path holds now")

			cmd := image.Command(t.Context(), append(withRole(os.Environ(), "bound"), copiesVariable+"="+copies))
			cmd.Stderr = os.Stderr
			out, err := cmd.Output()
			require.NoError(t, err)
			var report processReport
			require.NoError(t, json.Unmarshal(out, &report))
			require.Empty(t, report.Error)
			assert.Equal(t, original, report.Digest, "the command ran what the installed path holds now")
			assert.Equal(t, installed, report.Installed, "the command learned another installed path")
			assert.Equal(t, runtime.GOOS == "darwin", report.Pinned)
			if runtime.GOOS != "darwin" {
				assert.Equal(t, change.running(installed), report.Executable)
				require.NoError(t, image.Close())
				return
			}
			held := filepath.Dir(report.Executable)
			assert.True(t, sameFile(t, copies, filepath.Dir(held)), "the command runs %s, not a copy in %s", report.Executable, copies)
			assert.DirExists(t, held, "the command removed the copy the Image holds")
			require.NoError(t, image.Close())
			assert.NoDirExists(t, held, "closing the Image kept a copy no process holds")
		})
	}
}

// TestImageBecomeRunsTheFileItBound follows a server that an update replaces
// with the release it checked: the server binds the installed executable, the
// installed path changes, and the server becomes the Image. The process it
// becomes runs the bound build and reports the installed path. On macOS the
// server ran from its own copy, which the process it became removes as it
// pins, and that process removes its own copy as it releases it.
func TestImageBecomeRunsTheFileItBound(t *testing.T) {
	for _, change := range pathChanges {
		t.Run(change.name, func(t *testing.T) {
			dir := t.TempDir()
			installed := filepath.Join(dir, "bin", "highbay")
			require.NoError(t, os.Mkdir(filepath.Dir(installed), 0o700))
			copyTestBinary(t, installed)
			original := fileDigest(t, installed)
			copies := filepath.Join(dir, "executables")
			server := startRole(t, os.Args[0], "binder", copiesVariable+"="+copies, installedTestVariable+"="+installed)
			replaced := server.read(t, "the executable it runs")
			change.change(t, installed)

			var report processReport
			require.NoError(t, json.Unmarshal([]byte(server.send(t, "become")), &report))
			require.Empty(t, report.Error)
			assert.Equal(t, original, report.Digest, "the server became what the installed path holds now")
			assert.Equal(t, installed, report.Installed, "the server learned another installed path")
			assert.Equal(t, runtime.GOOS == "darwin", report.Pinned)
			server.stop(t)
			if runtime.GOOS != "darwin" {
				assert.Equal(t, change.running(installed), report.Executable)
				return
			}
			assert.True(t, sameFile(t, copies, filepath.Dir(filepath.Dir(replaced))), "the replaced server ran %s, not a copy", replaced)
			assert.NotEqual(t, filepath.Dir(replaced), filepath.Dir(report.Executable))
			assert.NoDirExists(t, filepath.Dir(replaced), "the server an update became kept the replaced server's copy")
			assert.NoDirExists(t, filepath.Dir(report.Executable), "the server kept its copy after releasing it")
		})
	}
}

// runServerRole serves as a project server does: it runs from its private
// copy on macOS, answers the test's commands on standard input until that
// closes, and then releases its copy. "report" reports the build it runs;
// "supervise" starts a supervisor role that holds its copy.
func runServerRole() int {
	pinned, err := Adopt()
	if err != nil {
		return roleFailed(err)
	}
	if !pinned {
		if err := Pin(os.Getenv(copiesVariable), nil, os.Environ(), syscall.Exec); err != nil {
			return roleFailed(err)
		}
	}
	input := bufio.NewScanner(os.Stdin)
	for input.Scan() {
		var err error
		switch input.Text() {
		case "report":
			err = json.NewEncoder(os.Stdout).Encode(currentReport())
		case "supervise":
			err = startSupervisor()
			if err == nil {
				_, err = fmt.Println("supervising")
			}
		default:
			err = fmt.Errorf("unknown command %q", input.Text())
		}
		if err != nil {
			return roleFailed(err)
		}
	}
	if err := Release(); err != nil {
		return roleFailed(err)
	}
	return 0
}

// startSupervisor starts a supervisor role that outlives this process, with
// two descriptors already in its ExtraFiles as verification runs pass them,
// so Pass must name the descriptor after them.
func startSupervisor() error {
	command, err := Command()
	if err != nil {
		return err
	}
	first, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	defer first.Close()
	second, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	defer second.Close()
	cmd := exec.Command(command[0])
	cmd.Env = withRole(os.Environ(), "supervisor")
	cmd.ExtraFiles = []*os.File{first, second}
	Pass(cmd)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd.Start()
}

// runSupervisorRole holds the copy its server passed, waits for the test's
// go file and then starts a child role from Command, whose report it saves
// as child.json, and releases the copy as it ends.
func runSupervisorRole() int {
	reports := os.Getenv(reportsVariable)
	pinned, err := Adopt()
	if err == nil && pinned != (runtime.GOOS == "darwin") {
		err = fmt.Errorf("Adopt reported %t on %s", pinned, runtime.GOOS)
	}
	if err == nil {
		err = waitGoFile(filepath.Join(reports, "go"))
	}
	var child processReport
	if err == nil {
		child, err = runChild()
	}
	if err != nil {
		child = processReport{Error: err.Error()}
	}
	raw, err := json.Marshal(child)
	if err == nil {
		err = os.WriteFile(filepath.Join(reports, "child.json.next"), raw, 0o600)
	}
	if err == nil {
		err = os.Rename(filepath.Join(reports, "child.json.next"), filepath.Join(reports, "child.json"))
	}
	if err == nil {
		err = Release()
	}
	if err != nil {
		return roleFailed(err)
	}
	return 0
}

// runBinderRole serves as a project server that an update replaces: on macOS
// it runs from its own copy. It binds the installed executable the test
// names, as an update binds the release it checked, and writes the path of
// the executable it runs. When the test sends "become", after it changed the
// installed path, it becomes the Image as a bound role.
func runBinderRole() int {
	copies := os.Getenv(copiesVariable)
	pinned, err := Adopt()
	if err != nil {
		return roleFailed(err)
	}
	if !pinned {
		if err := Pin(copies, nil, os.Environ(), syscall.Exec); err != nil {
			return roleFailed(err)
		}
	}
	running, err := os.Executable()
	if err != nil {
		return roleFailed(err)
	}
	installed := os.Getenv(installedTestVariable)
	file, err := os.Open(installed)
	if err != nil {
		return roleFailed(err)
	}
	image, err := Bind(copies, installed, file)
	if err != nil {
		return roleFailed(err)
	}
	input := bufio.NewScanner(os.Stdin)
	if _, err := fmt.Println(running); err != nil || !input.Scan() || input.Text() != "become" {
		return roleFailed(errors.Join(errors.New("the test did not ask to become the Image"), err, input.Err(), image.Close()))
	}
	err = image.Become(nil, withRole(os.Environ(), "bound"), syscall.Exec)
	return roleFailed(errors.Join(err, image.Close()))
}

// runBoundRole serves as a process an Image started: it adopts what the Image
// passed and pins as a server does, which on macOS removes the copies no
// process holds. It then reports the build it runs and releases its copy.
func runBoundRole() int {
	pinned, err := Adopt()
	if err != nil {
		return roleFailed(err)
	}
	refuse := func(string, []string, []string) error { return errors.New("Pin replaced a process an Image started") }
	if err := Pin(os.Getenv(copiesVariable), nil, os.Environ(), refuse); err != nil {
		return roleFailed(err)
	}
	report := currentReport()
	report.Pinned = pinned
	if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
		return roleFailed(err)
	}
	if err := Release(); err != nil {
		return roleFailed(err)
	}
	return 0
}

// runChildRole reports the build it runs on standard output.
func runChildRole() int {
	if err := json.NewEncoder(os.Stdout).Encode(currentReport()); err != nil {
		return roleFailed(err)
	}
	return 0
}

// runChild starts a child role from Command, as a supervisor starts its
// executor, and returns its report.
func runChild() (processReport, error) {
	command, err := Command()
	if err != nil {
		return processReport{}, err
	}
	cmd := exec.Command(command[0])
	cmd.Env = withRole(os.Environ(), "child")
	out, err := cmd.Output()
	if err != nil {
		return processReport{}, fmt.Errorf("the child failed: %w", err)
	}
	var report processReport
	return report, json.Unmarshal(out, &report)
}

// currentReport describes the build this process runs.
func currentReport() processReport {
	report := processReport{}
	var err error
	if report.Executable, err = os.Executable(); err != nil {
		return processReport{Error: err.Error()}
	}
	command, err := Command()
	if err != nil {
		return processReport{Error: err.Error()}
	}
	report.Command = command[0]
	if report.Digest, err = Digest(); err != nil {
		return processReport{Error: err.Error()}
	}
	if report.Installed, err = Installed(); err != nil {
		return processReport{Error: err.Error()}
	}
	_, report.CopyVariable = os.LookupEnv(copyVariable)
	report.LockInherited = lockInherited()
	return report
}

// waitGoFile waits until the test creates path.
func waitGoFile(path string) error {
	deadline := time.Now().Add(processWait)
	for {
		_, err := os.Stat(path)
		if err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) || time.Now().After(deadline) {
			return fmt.Errorf("wait for %s: %w", path, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// withRole returns env with role as this binary's role.
func withRole(env []string, role string) []string {
	next := []string{roleVariable + "=" + role}
	for _, entry := range env {
		if !strings.HasPrefix(entry, roleVariable+"=") {
			next = append(next, entry)
		}
	}
	return next
}

// roleFailed reports err and returns the role's failing exit status.
func roleFailed(err error) int {
	fmt.Fprintln(os.Stderr, err)
	return 1
}

// startServer starts a server role from program, pinning into copies.
func startServer(t *testing.T, program, copies, reports string) *testServer {
	t.Helper()
	return startRole(t, program, "server", copiesVariable+"="+copies, reportsVariable+"="+reports)
}

// startRole starts program as role, with env added to this process's
// environment, and returns the pipes the test drives it through.
func startRole(t *testing.T, program, role string, env ...string) *testServer {
	t.Helper()
	cmd := exec.Command(program)
	cmd.Env = append(withRole(os.Environ(), role), env...)
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	require.NoError(t, err)
	output, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	server := &testServer{cmd: cmd, input: input, output: bufio.NewScanner(output)}
	t.Cleanup(func() {
		if server.cmd.ProcessState == nil {
			assert.NoError(t, server.cmd.Process.Kill())
			assert.Error(t, server.cmd.Wait())
		}
	})
	return server
}

// report asks the server for the build it runs.
func (s *testServer) report(t *testing.T) processReport {
	t.Helper()
	var report processReport
	require.NoError(t, json.Unmarshal([]byte(s.send(t, "report")), &report))
	require.Empty(t, report.Error)
	return report
}

// supervise asks the server to start a supervisor role.
func (s *testServer) supervise(t *testing.T) {
	t.Helper()
	require.Equal(t, "supervising", s.send(t, "supervise"))
}

// kill ends the server at once, as a crash or SIGKILL does.
func (s *testServer) kill(t *testing.T) {
	t.Helper()
	require.NoError(t, s.cmd.Process.Kill())
	require.Error(t, s.cmd.Wait())
}

// stop closes the server's input and waits for it to exit.
func (s *testServer) stop(t *testing.T) {
	t.Helper()
	require.NoError(t, s.input.Close())
	exited := make(chan error, 1)
	go func() { exited <- s.cmd.Wait() }()
	select {
	case err := <-exited:
		require.NoError(t, err)
	case <-time.After(processWait):
		t.Fatal("the server role did not exit")
	}
}

// send writes command to the server and returns the line it answers.
func (s *testServer) send(t *testing.T, command string) string {
	t.Helper()
	_, err := io.WriteString(s.input, command+"\n")
	require.NoError(t, err)
	return s.read(t, fmt.Sprintf("its answer to %q", command))
}

// read returns the next line the role writes, which the test waits for as
// what.
func (s *testServer) read(t *testing.T, what string) string {
	t.Helper()
	answered := make(chan bool, 1)
	go func() { answered <- s.output.Scan() }()
	select {
	case ok := <-answered:
		require.True(t, ok, "the role ended before writing %s: %v", what, s.output.Err())
	case <-time.After(processWait):
		t.Fatalf("the role did not write %s", what)
	}
	return s.output.Text()
}

// waitChildReport waits for the supervisor role to save its child's report.
func waitChildReport(t *testing.T, reports string) processReport {
	t.Helper()
	deadline := time.Now().Add(processWait)
	for {
		raw, err := os.ReadFile(filepath.Join(reports, "child.json"))
		if err == nil {
			var report processReport
			require.NoError(t, json.Unmarshal(raw, &report))
			return report
		}
		require.ErrorIs(t, err, os.ErrNotExist)
		require.True(t, time.Now().Before(deadline), "the supervisor role saved no child report")
		time.Sleep(10 * time.Millisecond)
	}
}

// waitRemoved waits until nothing is at path.
func waitRemoved(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(processWait)
	for {
		_, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		require.NoError(t, err)
		require.True(t, time.Now().Before(deadline), "%s stayed after its last holder ended", path)
		time.Sleep(10 * time.Millisecond)
	}
}

// copyTestBinary copies this test binary to path as an installed executable.
func copyTestBinary(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(os.Args[0])
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0o755))
}

// fileDigest returns the hex SHA-256 of the file at path.
func fileDigest(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// sameFile reports whether the paths a and b name one file.
func sameFile(t *testing.T, a, b string) bool {
	t.Helper()
	first, err := os.Stat(a)
	require.NoError(t, err)
	second, err := os.Stat(b)
	require.NoError(t, err)
	return os.SameFile(first, second)
}
