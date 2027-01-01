package verifyrun

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"goa.design/goa-ai/runtime/agent/model"

	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/modelsettings"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/verify/candidate"
	"github.com/goadesign/highbay/verify/suite"
)

// A live target is a candidate commit an evaluator suite runs for interactive
// CP3 prompt drafts. It lives no longer than the process that started it.
//
// LaunchLive, called by `highbay serve`, creates a directory under the live root
// and starts `highbay verify-run live <dir> <build-cache-dir>` as the leader of a new process
// group, with the read end of a control pipe on its descriptor 3 and TMPDIR
// set inside the directory. The executor (Live) watches that pipe before it
// does anything else, then runs verify.PrepareLive and the suite's --live mode in
// its own group and relays the suite's ready line. Every process the session
// starts begins in that group. Preparation keeps its checkouts, scratch,
// outputs and evidence in the directory, and uses the explicitly supplied
// retained package cache alongside the module cache and selected toolchain.
// Programs run as the user and can write elsewhere with that user's access.
//
// Any terminal event ends the whole group at once: when preparation fails,
// when the suite prints no valid ready line, or when the suite exits, the
// executor prints at most one safe line and kills its own group, itself
// included. It never removes anything. LiveProcess.Stop, run by serve outside
// the group, is the only cleanup: it gives an interrupted preparation time
// to finish stopping downloads, kills the group if it still exists,
// waits until it is empty and the executor is reaped, and only then removes
// the directory. If serve dies, the kernel closes the pipe and the
// executor kills its whole group, itself included, so no process outlives
// serve; the directory is then left for the operator. LaunchLive returns as
// soon as the executor runs, so its caller owns the process group from then
// on; AwaitReady waits for the ready line and never cleans anything up.

type (
	// LiveRequest is the record of one live target, saved as live.json in
	// its directory before the executor starts. It holds no credential.
	LiveRequest struct {
		// Plan is the build plan: the candidate and suite repositories and
		// exact commits, the binaries and the suite command. Its WorkDir is
		// inside the live directory; ReportDir and RequestRevision are unused.
		Plan verify.Plan `json:"plan"`
	}

	// LiveProcess is a started live target, owned by the process that
	// called LaunchLive.
	LiveProcess struct {
		// URL is the candidate's loopback origin from the suite's ready line.
		URL string
		// Environment is the dependency profile reported in the suite's ready line.
		Environment string
		// Services holds the ready service origins and prompt IDs from a
		// multi-service suite's ready line; nil for single-binary suites.
		Services map[string]suite.LiveService
		// dir is the live directory Stop removes.
		dir string
		// startupWorkDir names the snapshot of the approved startup, when used.
		startupWorkDir string
		// pgid is the executor's process group.
		pgid int
		// executor is the process Stop can signal during preparation.
		executor *os.Process
		// control is serve's end of the control pipe; closing it makes the
		// executor kill its group.
		control *os.File
		// exited is closed once the executor has been reaped; waitErr is
		// its exit error.
		exited  chan struct{}
		waitErr error
		// ended is closed when executor output ends. Its descendants may
		// still exist until the owner calls Stop and confirms group cleanup.
		ended chan struct{}
		// lines delivers the executor's first line to AwaitReady.
		lines chan liveLine
		// reported closes when the executor reports readiness or failure or
		// ends. At that point it has no active dependency download.
		reported chan struct{}
		// readerDone is closed once the reader of the executor's output has
		// closed the pipe.
		readerDone chan struct{}
		// settings are the provider request settings the target was given;
		// startError protects the log excerpt it returns against them.
		settings []modelsettings.Settings
		// summary is the fixed startup guidance for this target's test source.
		summary string
		// stopOnce owns ending the process group and reaping the executor.
		stopOnce sync.Once
		// stopErr reports a group that could still own running processes.
		stopErr error
		// controlCloseErr is reported after cleanup can safely proceed.
		controlCloseErr error
		// cleanupMu serializes cleanup attempts after group shutdown.
		cleanupMu sync.Mutex
	}

	// liveLine is the one line the executor prints: the target's URL (and
	// optional multi-service registry) once it listens, or a summary safe to
	// show builders when it could not start.
	liveLine struct {
		// URL is the ready target's origin.
		URL string `json:"url,omitempty"`
		// Environment is the suite's dependency profile when reported.
		Environment string `json:"environment,omitempty"`
		// Services is the ready multi-service target registry.
		Services map[string]suite.LiveService `json:"services,omitempty"`
		// Error is why the target could not start.
		Error string `json:"error,omitempty"`
		// FailedStep is the step Error describes, set exactly when Error is.
		FailedStep LiveStartStep `json:"failed_step,omitempty"`
	}
)

const (
	// liveRequestFile, liveWorkDir and liveTmpDir are entries of a live
	// directory.
	liveRequestFile = "live.json"
	liveWorkDir     = "work"
	liveTmpDir      = "tmp"
	// liveDirPrefix names live directories inside the live root.
	liveDirPrefix = "live-"
	// liveStopTimeout bounds how long Stop waits for the group to empty.
	liveStopTimeout = 30 * time.Second
	// livePreparationStopGrace bounds the time from a stop request to the
	// forced stop, allowing the executor to handle the signal, give Git its
	// download grace, and report the preparation failure.
	livePreparationStopGrace = 2 * verify.DownloadStopGrace
	// maxLiveLine bounds the executor's line, large enough for multi-service
	// readiness payloads carrying loopback URLs and prompt registries.
	maxLiveLine = 64 << 10
	// summaryLiveSuite describes a suite that did not report a ready target
	// and what the operator can check.
	summaryLiveSuite = "The evaluator suite did not start a live target. Check that its suite.Command sets Live " +
		"and that a model is configured in Highbay."
	// maxLiveDetail bounds the executor log excerpt kept in a
	// LiveStartError after its directory is removed.
	maxLiveDetail = 8 << 10
)

// ErrLiveEnded reports a live target whose processes ended before Stop.
var ErrLiveEnded = errors.New("live target ended")

// LiveStartStep is the step of a live start that failed.
type LiveStartStep string

const (
	// LiveStepPrepare obtains the candidate, the accepted tests and their
	// dependencies.
	LiveStepPrepare LiveStartStep = "prepare"
	// LiveStepBuild compiles the candidate's services and the test program.
	LiveStepBuild LiveStartStep = "build"
	// LiveStepStart covers everything else, from launching the executor to the
	// running program's ready line.
	LiveStepStart LiveStartStep = "start"
)

// LiveStartError is why a launched live target did not become ready. Summary
// is safe to show builders. Detail is the end of the executor's log, read
// while the live directory still existed; it may quote command output, paths
// and provider errors, so it is only for the operator's private diagnostics.
// Err is the cause: ctx.Err() when the wait was canceled or timed out,
// ErrLiveEnded when the executor ended first, or nil when the executor
// reported the failure itself.
type LiveStartError struct {
	// Summary describes the failure in one sentence.
	Summary string
	// Step is the step that failed.
	Step LiveStartStep
	// Detail is the protected tail of executor.log, bounded to maxLiveDetail
	// bytes after modelsettings.ProtectExcerpt replaces held settings. A
	// character cut at either edge is left out, so exporters receive UTF-8.
	Detail string
	// Err is the underlying cause, or nil.
	Err error
}

// Error returns the summary.
func (e *LiveStartError) Error() string {
	return e.Summary
}

// Unwrap returns the cause.
func (e *LiveStartError) Unwrap() error {
	return e.Err
}

// LeftoverLiveDirs returns the names of the live directories under root. It
// only lists names: it does not check whether a directory belongs to a
// running target or whether its processes have stopped.
func LeftoverLiveDirs(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list live directories: %w", err)
	}
	var matches []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), liveDirPrefix) {
			matches = append(matches, filepath.Join(root, entry.Name()))
		}
	}
	return matches, nil
}

// AppID identifies the app that LaunchLive starts from plan: everything that
// decides what runs, and nothing that belongs to one check. So a live target
// has the identity of each check that ran the same commits, programs, tests
// and service startup, whoever started it.
func AppID(plan verify.Plan) (string, error) {
	encoded, err := json.Marshal(livePlan(plan))
	if err != nil {
		return "", fmt.Errorf("encode live target plan: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

// LaunchLive starts a live target for plan under root and returns as soon as
// its executor runs; AwaitReady then waits until the suite reports the target
// listening. From the moment LaunchLive returns a process, the caller owns it
// and must eventually call Stop. key is the target's credential: it
// reaches the executor and the suite only through the environment
// (suite.LiveKeyEnv), and the suite passes it to the candidate. env is the
// executor's environment; LaunchLive replaces its TMPDIR and key and drops
// every provider family from it. For written tests settings reach only
// the executor's standard input as NUL-terminated NAME=value entries; the
// executor serves that model through its loopback gateway, which has no
// authentication: any local process can use it while this target runs,
// without receiving the provider key. An operator's
// evaluator keeps the environment delivery of its settings. Neither path
// writes settings in arguments or live.json. command runs this program. When
// LaunchLive fails, no process was started and the directory it created is
// removed. The allocated directory and child TMPDIR are absolute and
// symlink-free, so preparation and suite processes can change directories
// without changing them. buildCacheDir is required, absolute and passed only to the
// internal executor, independently of operation scratch and saved live records.
func LaunchLive(
	root string,
	plan verify.Plan,
	key string,
	command, env []string,
	settings []modelsettings.Settings,
	buildCacheDir string,
) (*LiveProcess, error) {
	if buildCacheDir == "" {
		return nil, errors.New("build cache directory is required")
	}
	if !filepath.IsAbs(buildCacheDir) {
		return nil, errors.New("build cache directory must be absolute")
	}
	if key == "" {
		return nil, errors.New("live target key is required")
	}
	if err := plan.Tests.Check(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("create live root: %w", err)
	}
	resolvedRoot, err := abspath.Eval(root)
	if err != nil {
		return nil, fmt.Errorf("resolve live root symlinks: %w", err)
	}
	dir, err := os.MkdirTemp(resolvedRoot, liveDirPrefix+"*")
	if err != nil {
		return nil, fmt.Errorf("create live directory: %w", err)
	}
	plan = livePlan(plan)
	plan.WorkDir = filepath.Join(dir, liveWorkDir)
	tmp := filepath.Join(dir, liveTmpDir)
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return nil, errors.Join(fmt.Errorf("create live temporary directory: %w", err), os.RemoveAll(dir))
	}
	if err := writeJSON(dir, liveRequestFile, LiveRequest{Plan: plan}); err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	logFile, err := os.OpenFile(filepath.Join(dir, "executor.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("create executor log: %w", err), os.RemoveAll(dir))
	}
	defer logFile.Close()
	control, keep, err := os.Pipe()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("create control pipe: %w", err), os.RemoveAll(dir))
	}
	stdout, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("create executor output pipe: %w", err), control.Close(), keep.Close(), os.RemoveAll(dir))
	}
	cmd := exec.Command(command[0], append(command[1:], "verify-run", "live", dir, buildCacheDir)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.ExtraFiles = []*os.File{control}
	var readValues, writeValues *os.File
	var values map[string]string
	if plan.Startup != nil {
		env, values = verify.SeparateDevelopmentValues(env, plan.Startup.Launch.DevelopmentEnvironment())
		readValues, writeValues, err = os.Pipe()
		if err != nil {
			return nil, errors.Join(err, control.Close(), keep.Close(), stdout.Close(), stdoutW.Close(), os.RemoveAll(dir))
		}
		cmd.ExtraFiles = append(cmd.ExtraFiles, readValues)
	}
	cmd.Env = append(liveEnv(env), "TMPDIR="+tmp, suite.LiveKeyEnv+"="+key)
	if plan.Tests == verify.TestsWritten {
		var input bytes.Buffer
		for _, held := range settings {
			for _, entry := range held.Environ() {
				input.WriteString(entry)
				input.WriteByte(0)
			}
		}
		cmd.Stdin = &input
	} else {
		for _, held := range settings {
			cmd.Env = append(cmd.Env, held.Environ()...)
		}
	}
	cmd.Stdout = stdoutW
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		if readValues != nil {
			err = errors.Join(err, readValues.Close(), writeValues.Close())
		}
		return nil, errors.Join(fmt.Errorf("start live executor: %w", err), control.Close(), keep.Close(),
			stdout.Close(), stdoutW.Close(), os.RemoveAll(dir))
	}
	if readValues != nil {
		if err := readValues.Close(); err != nil {
			fmt.Fprintln(logFile, err)
		}
		go writeDevelopmentValues(writeValues, values)
	}
	control.Close()
	stdoutW.Close()
	p := &LiveProcess{
		dir: dir, pgid: cmd.Process.Pid, executor: cmd.Process, control: keep, exited: make(chan struct{}),
		ended: make(chan struct{}), lines: make(chan liveLine, 1), reported: make(chan struct{}),
		readerDone: make(chan struct{}),
		settings:   settings, summary: liveSuiteSummary(plan),
	}
	if plan.Startup != nil {
		p.startupWorkDir = plan.WorkDir
	}
	go p.readOutput(stdout)
	go func() {
		p.waitErr = cmd.Wait()
		close(p.exited)
	}()
	return p, nil
}

// Live runs as `highbay verify-run live <dir> <build-cache-dir>`, the target's process-group
// leader. It starts watching its parent's control pipe before reading stdin,
// then removes provider families so preparation receives no held setting.
// Written tests receive a gateway: after preparation the executor applies
// stdin's settings to itself and calls newProvider, supplied by the command
// composition root. An operator's evaluator keeps the held starting settings
// in its environment and needs no constructor. The suite's --live mode and
// gateway live only as long as this executor; every terminal event ends the
// whole group. Only its owner removes the directory after confirmed cleanup.
// out gets one builder-safe ready/failure line; errLog keeps private details.
func Live(
	dir string,
	prepare func(context.Context, verify.Plan, verify.DownloadRunner) (verify.Prepared, error),
	newProvider func(string, string, []modelsettings.Settings) (model.Provider, error),
	out, errLog io.Writer,
) error {
	ctx, stop, err := executorContext()
	if err != nil {
		return err
	}
	defer stop()

	input, err := readLiveSettings(os.Stdin)
	if err != nil {
		return reportLive(out, errLog, LiveStepStart, "The live target's model settings could not be read; restart Highbay.", err)
	}
	providers, err := takeProviderFamilies()
	if err != nil {
		return reportLive(out, errLog, LiveStepStart, summaryLiveSuite, err)
	}
	var req LiveRequest
	if err := decodeLiveRequest(dir, &req); err != nil {
		return reportLive(out, errLog, LiveStepStart, "The live target request could not be read.", err)
	}
	values, err := readDevelopmentValues(req.Plan)
	if err != nil {
		return reportLive(out, errLog, LiveStepStart, "The selected development values could not be read.", err)
	}
	prep, err := prepare(ctx, req.Plan, runExecutorDownload)
	if err != nil {
		summary := summaryLiveSuite
		var stage *verify.StageError
		if errors.As(err, &stage) {
			summary = stage.Summary
		}
		step := livePreparationStep(stage)
		if req.Plan.Tests == verify.TestsWritten {
			summary = writtenLivePreparationSummary(step)
		}
		return reportLive(out, errLog, step, summary, err)
	}
	programEnv := append(os.Environ(), providers...)
	if req.Plan.Tests == verify.TestsWritten {
		if provider := os.Getenv(verify.LiveModelProviderEnv); provider != "" {
			for _, held := range input {
				for _, entry := range held.Environ() {
					name, value, _ := strings.Cut(entry, "=")
					if err := os.Setenv(name, value); err != nil {
						return reportLive(out, errLog, LiveStepStart, liveSettingsSummary(provider), err)
					}
				}
			}
			p, err := newProvider(provider, os.Getenv(verify.LiveModelNameEnv), input)
			if err != nil {
				return reportLive(out, errLog, LiveStepStart, liveSettingsSummary(provider), err)
			}
			address, err := serveLiveModel(p, provider)
			if err != nil {
				return reportLive(out, errLog, LiveStepStart, liveSettingsSummary(provider), err)
			}
			programEnv = append(programEnv, verify.LiveModelGatewayEnv+"="+address)
		}
	}
	suiteOut, suiteOutW, err := os.Pipe()
	if err != nil {
		return reportLive(out, errLog, LiveStepStart, liveSuiteSummary(req.Plan), err)
	}
	wait, err := verify.StartLiveSuite(ctx, req.Plan, prep, programEnv, values, suiteOutW, errLog)
	if err != nil {
		summary := liveSuiteSummary(req.Plan)
		var stage *verify.StageError
		if errors.As(err, &stage) && stage.Startup != nil {
			summary = stage.Summary
		}
		return errors.Join(reportLive(out, errLog, LiveStepStart, summary, err), suiteOutW.Close(), suiteOut.Close())
	}
	suiteOutW.Close()
	first := make(chan liveLine, 1)
	go func() {
		line, err := readFirstLine(suiteOut)
		if err != nil {
			fmt.Fprintln(errLog, err)
		}
		first <- line
	}()
	exited := make(chan error, 1)
	go func() { exited <- wait() }()
	select {
	case line := <-first:
		if line.URL == "" {
			return reportLive(out, errLog, LiveStepStart, liveSuiteSummary(req.Plan), errors.New("suite printed no valid ready line"))
		}
		if err := json.NewEncoder(out).Encode(line); err != nil {
			fmt.Fprintln(errLog, err)
			return endGroup()
		}
		fmt.Fprintln(errLog, "suite exited:", <-exited)
		return endGroup()
	case err := <-exited:
		return reportLive(out, errLog, LiveStepStart, liveSuiteSummary(req.Plan), fmt.Errorf("suite exited before it was ready: %v", err))
	}
}

// AwaitReady waits until the target reports it is listening and sets URL.
// Its one source is the executor's first line, which readOutput always
// delivers (a zero line when the output ends first), so the end of the output
// can never replace the safe summary the executor wrote before it ended. ctx
// bounds the wait. Every failure is a *LiveStartError whose Detail was read
// before any cleanup; AwaitReady never stops the target, which stays the
// caller's to stop.
func (p *LiveProcess) AwaitReady(ctx context.Context) error {
	select {
	case line := <-p.lines:
		switch {
		case line.Error != "":
			return p.startError(line.FailedStep, line.Error, nil)
		case line.URL == "":
			return p.startError(LiveStepStart, p.summary, fmt.Errorf("%w before it was ready", ErrLiveEnded))
		}
		p.URL = line.URL
		p.Environment = line.Environment
		p.Services = line.Services
		return nil
	case <-ctx.Done():
		return p.startError(LiveStepStart, p.summary, ctx.Err())
	}
}

// startError returns a *LiveStartError with the executor log's current tail,
// read with the context before it that modelsettings.ProtectExcerpt needs,
// which replaces every byte of a setting the target was given, whoever
// wrote the line, including one the tail's start cuts or the log's end
// leaves unfinished. The log itself is the suite's own output and stays as
// written.
func (p *LiveProcess) startError(step LiveStartStep, summary string, cause error) *LiveStartError {
	text, start := logTail(filepath.Join(p.dir, "executor.log"), maxLiveDetail, modelsettings.ExcerptContext)
	detail := modelsettings.ProtectExcerpt(text, start, p.settings...)
	if len(detail) > maxLiveDetail {
		start := len(detail) - maxLiveDetail
		for start < len(detail) && !utf8.RuneStart(detail[start]) {
			start++
		}
		detail = detail[start:]
	}
	return &LiveStartError{Summary: summary, Step: step, Detail: detail, Err: cause}
}

// Dir returns the live directory, which Stop removes.
func (p *LiveProcess) Dir() string {
	return p.dir
}

// Done is closed once the target has ended or been stopped. The session's
// processes may still exist until Stop, which the owner must then call.
func (p *LiveProcess) Done() <-chan struct{} {
	return p.ended
}

// Stop ends the target: it first gives canceled preparation time to stop any
// download. Then it closes the control pipe, kills the whole group, waits
// until the group is empty and the executor is reaped,
// and only then removes the live directory. A group that does not empty in
// time keeps the directory, and the error names it. Stop is idempotent.
func (p *LiveProcess) Stop() error {
	p.stopOnce.Do(func() {
		p.stopPreparing()
		p.controlCloseErr = p.control.Close()
		if err := procgroup.Stop(p.pgid, liveStopTimeout); err != nil {
			p.stopErr = fmt.Errorf("stop live target; kept %s: %w", p.dir, err)
			return
		}
		<-p.exited
		<-p.readerDone
	})
	if p.stopErr != nil {
		return errors.Join(p.controlCloseErr, p.stopErr)
	}
	p.cleanupMu.Lock()
	defer p.cleanupMu.Unlock()
	if p.startupWorkDir != "" {
		if err := verify.CleanupServiceStartup(p.startupWorkDir); err != nil {
			return errors.Join(p.controlCloseErr, err)
		}
		p.startupWorkDir = ""
	}
	return errors.Join(p.controlCloseErr, candidate.RemoveStore(p.dir))
}

// stopPreparing keeps the control pipe open until the executor finishes
// stopping preparation or the grace ends. A target that has reported ready
// or failed can go directly to the forced stop.
func (p *LiveProcess) stopPreparing() {
	select {
	case <-p.reported:
		return
	case <-p.exited:
		return
	default:
	}
	if err := p.executor.Signal(syscall.SIGTERM); err != nil {
		if !errors.Is(err, os.ErrProcessDone) {
			fmt.Fprintln(os.Stderr, "stop live preparation:", err)
		}
		return
	}
	deadline := time.NewTimer(livePreparationStopGrace)
	defer deadline.Stop()
	select {
	case <-p.reported:
	case <-p.exited:
	case <-deadline.C:
	}
}

// livePlan returns what a live target uses of plan. It works in its own folder
// and writes no report, so it has no use for the folders of a check or for the
// request revision that the report names.
func livePlan(plan verify.Plan) verify.Plan {
	plan.WorkDir, plan.ReportDir, plan.RequestRevision = "", "", ""
	return plan
}

// reportLive prints the failed step and its summary as the executor's one line,
// writes the full error to errLog and ends the group, so nothing the failed
// step started remains.
func reportLive(out, errLog io.Writer, step LiveStartStep, summary string, err error) error {
	fmt.Fprintln(errLog, err)
	if err := json.NewEncoder(out).Encode(liveLine{Error: summary, FailedStep: step}); err != nil {
		fmt.Fprintln(errLog, err)
	}
	return endGroup()
}

// endGroup kills the executor's whole process group, the executor included.
// The line already written stays readable in the pipe. It returns only if
// the kill failed.
func endGroup() error {
	if err := syscall.Kill(0, syscall.SIGKILL); err != nil {
		return fmt.Errorf("end live process group: %w", err)
	}
	// SIGKILL to the own group is delivered before the kill call returns to
	// a running process, so this is not reached.
	return errors.New("live process group survived SIGKILL")
}

// readOutput owns the executor's stdout: it delivers the first line to
// AwaitReady, a zero line when the output ends first or the line does not
// decode, closes ended when the output ends, and closes the pipe before
// closing readerDone.
func (p *LiveProcess) readOutput(r *os.File) {
	defer close(p.readerDone)
	defer r.Close()
	defer close(p.ended)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, maxLiveLine), maxLiveLine)
	var line liveLine
	if sc.Scan() {
		decoded, err := decodeLiveLine(sc.Text())
		if err == nil {
			line = decoded
		}
	}
	close(p.reported)
	p.lines <- line
	// The executor writes nothing after its line; read to EOF, which comes
	// when its group is killed.
	for sc.Scan() {
		continue
	}
}

// readFirstLine reads the suite's ready line from r and validates it against
// suite.DecodeLiveReady, then keeps draining r in the background until the
// suite closes it so the suite never blocks on a full pipe. A missing or
// malformed line is a zero line and an error.
func readFirstLine(r *os.File) (liveLine, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, maxLiveLine), maxLiveLine)
	if !sc.Scan() {
		return liveLine{}, errors.Join(errors.New("suite printed no ready line"), sc.Err(), r.Close())
	}
	ready, err := suite.DecodeLiveReady([]byte(sc.Text()))
	var line liveLine
	if err == nil {
		line = liveLine{URL: ready.URL, Environment: ready.Environment, Services: ready.Services}
	}
	go func() {
		// Discard the suite's later output; its lines carry nothing the
		// executor reports.
		for sc.Scan() {
			continue
		}
		r.Close()
	}()
	return line, err
}

// decodeLiveLine decodes one line from the live executor, rejecting unknown
// fields and validating any readiness line against suite.DecodeLiveReady.
func decodeLiveLine(text string) (liveLine, error) {
	var line liveLine
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&line); err != nil {
		return liveLine{}, fmt.Errorf("decode live line: %w", err)
	}
	if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return liveLine{}, errors.New("decode live line: trailing data")
	}
	if line.Error != "" {
		if line.URL != "" || line.Environment != "" || line.Services != nil {
			return liveLine{}, errors.New("decode live line: error line must not carry readiness fields")
		}
		if line.FailedStep == "" {
			return liveLine{}, errors.New("decode live line: error line must name the failed step")
		}
		return line, nil
	}
	if line.URL != "" || line.Environment != "" || line.Services != nil {
		ready, err := suite.DecodeLiveReady([]byte(text))
		if err != nil {
			return liveLine{}, fmt.Errorf("decode live line: %w", err)
		}
		return liveLine{URL: ready.URL, Environment: ready.Environment, Services: ready.Services}, nil
	}
	return line, nil
}

// logTail reads the tail of the file at path, its last n bytes, together
// with up to context bytes before it, bounded by the file's start. It
// returns what it read and where the tail starts in it, or a note saying
// why the file could not be read, which is all tail.
func logTail(path string, n, context int64) (string, int) {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Sprintf("(executor log unreadable: %v)", err), 0
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Sprintf("(executor log unreadable: %v)", err), 0
	}
	tail := max(info.Size()-n, 0)
	from := max(tail-context, 0)
	b := make([]byte, info.Size()-from)
	if _, err := f.ReadAt(b, from); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Sprintf("(executor log unreadable: %v)", err), 0
	}
	return string(b), int(tail - from)
}

// decodeLiveRequest reads live.json, rejecting trailing data
// and a plan without a declared test source.
func decodeLiveRequest(dir string, req *LiveRequest) error {
	f, err := os.Open(filepath.Join(dir, liveRequestFile))
	if err != nil {
		return fmt.Errorf("open live request: %w", err)
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	if err := dec.Decode(req); err != nil {
		return fmt.Errorf("decode live request: %w", err)
	}
	if dec.More() {
		return errors.New("decode live request: trailing data")
	}
	if err := req.Plan.Tests.Check(); err != nil {
		return fmt.Errorf("decode live request: %w", err)
	}
	return nil
}

// liveEnv returns env without TMPDIR, the live key or any provider family,
// which LaunchLive sets from its own arguments.
func liveEnv(env []string) []string {
	_, rest := modelsettings.Split(env)
	out := make([]string, 0, len(rest))
	for _, kv := range rest {
		name, _, _ := strings.Cut(kv, "=")
		if name == "TMPDIR" || name == suite.LiveKeyEnv {
			continue
		}
		out = append(out, kv)
	}
	return out
}
