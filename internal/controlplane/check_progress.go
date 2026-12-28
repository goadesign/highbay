// This file carries what a running check reports before its result: the
// helper writes progress records ahead of its one result record on stdout,
// highbay serve reads them as they arrive, and the workspace shows the latest
// one for the running repository check. Progress lives only in memory: no record of
// it is saved, and a restarted server observes nothing of an earlier run.
package controlplane

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

type (
	// checkHelperProgress is one progress record. The helper sends the
	// module and test steps. The server reports the work it owns before the
	// helper starts, including export and evaluation of a dependency update.
	checkHelperProgress struct {
		// Step names the work this check has reached.
		Step string `json:"step"`
		// Packages reports go test's package results. Present exactly when Step is
		// checkStepTests.
		Packages *goTestProgress `json:"packages,omitempty"`
	}

	// goTestProgress holds the package counts and their latest terminal result
	// as one observation from go test's JSON events.
	goTestProgress struct {
		// Finished counts package-level pass, fail and skip events.
		Finished int `json:"finished"`
		// Failed counts package-level fail events.
		Failed int `json:"failed"`
		// LastCompleted is absent before the first package result.
		LastCompleted *goTestPackageResult `json:"last_completed,omitempty"`
	}

	// goTestPackageResult identifies the package and terminal action Go reported.
	goTestPackageResult struct {
		// Package is Go's import name for the checked package.
		Package string `json:"package"`
		// Action is Go's package-level pass, fail, or skip event.
		Action string `json:"action"`
	}

	// checkHelperStream receives a helper's stdout while the helper runs:
	// progress records, then the one result record. It keeps only the line
	// being read and the result, so stdout never accumulates, and it never
	// fails a write, so the helper never blocks on its output: a protocol
	// error is kept for the caller, which reads it once the helper exited.
	checkHelperStream struct {
		// mu orders writes from the command's copy goroutine against the
		// caller's read after Wait.
		mu sync.Mutex
		// tool is the helper operation the stream accepts progress from.
		tool string
		// observe receives each valid progress record; nil drops them. It
		// runs under mu and must not block.
		observe func(checkHelperProgress)
		// line holds the bytes of the line being read.
		line []byte
		// result holds the result record and anything written after it.
		result []byte
		// err is the first invalid progress record's error.
		err error
	}

	// checkProgressReporter writes the helper's progress records and then its
	// result to stdout under one lock, so no progress follows the result. A
	// step goes out at once. Package counts go out at most once per interval;
	// counts that change sooner go out when the interval ends, so a quiet
	// period after a burst still publishes the latest counts in time.
	checkProgressReporter struct {
		// mu serializes records and guards the fields below.
		mu sync.Mutex
		// out is the helper's stdout.
		out io.Writer
		// interval is the least time between two package-count records.
		interval time.Duration
		// latest is the last progress the check reported.
		latest checkHelperProgress
		// sent records that latest was written.
		sent bool
		// countsAt is when package counts were last written; zero before
		// the first, which goes out at once.
		countsAt time.Time
		// timer writes latest when the interval ends; nil when none waits.
		timer *time.Timer
		// closed stops progress once the result is written or the helper
		// returns, and after a failed write.
		closed bool
	}

	// runningCheckObservation is the latest progress of the first-use check this
	// server's runner holds, keyed by its operation ID so a record from an
	// earlier operation cannot describe a later one. Once a save of the
	// check's result fails while the check keeps the slot, it reports that
	// failure instead, until a save of that result is published.
	runningCheckObservation struct {
		// opID is the operation ID of the observed check.
		opID string
		// progress is what the check reported last.
		progress checkHelperProgress
		// unsaved is why the latest save of the check's result failed. It is
		// set only after the check's helper returned, so no progress follows.
		unsaved *genhighbay.UnsavedRepositoryCheck
	}

	// runningRepairCheck carries one operation's progress for the running
	// repository task. Only callbacks from this operation hold its pointer.
	runningRepairCheck struct {
		// opID names this candidate or original test execution.
		opID string
		// observation is this operation's latest report for the owner.
		observation atomic.Pointer[genhighbay.RepositoryCheckObservation]
	}
)

const (
	// checkStepSource is the server's export of the committed module and its
	// service import scan, before the helper starts.
	checkStepSource = "source"
	// checkStepModules is the helper's dependency download.
	checkStepModules = "modules"
	// checkStepTests is the helper's go test run.
	checkStepTests = "tests"
	// checkStepDependencySource prepares the verified repository for the helper.
	checkStepDependencySource = "dependency_source"
	// checkStepDependencies checks the selected commit's dependency graph.
	checkStepDependencies = "dependencies"
	// checkStepRepairDesign is the server's evaluation of the update's design.
	checkStepRepairDesign = "repair_design"
	// checkProgressInterval is the least time between two package-count
	// records, which bounds how often a running check changes the workspace.
	checkProgressInterval = 5 * time.Second
)

// newCheckProgressReporter returns a reporter that writes to out.
func newCheckProgressReporter(out io.Writer, interval time.Duration) *checkProgressReporter {
	return &checkProgressReporter{out: out, interval: interval}
}

// step reports a new step of the check at once.
func (r *checkProgressReporter) step(step string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.latest, r.sent = checkHelperProgress{Step: step}, false
	if step == checkStepTests {
		r.latest.Packages = &goTestProgress{}
	}
	r.send()
}

// packages reports go test's latest package observation, at once when the
// interval since the last record has passed and otherwise when it ends.
func (r *checkProgressReporter) packages(progress goTestProgress) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.latest = checkHelperProgress{Step: checkStepTests, Packages: &progress}
	r.sent = false
	if r.closed || r.timer != nil {
		return
	}
	if wait := r.interval - time.Since(r.countsAt); wait > 0 {
		r.timer = time.AfterFunc(wait, r.flush)
		return
	}
	r.sendCounts()
}

// finish stops progress and writes the result record, which ends the stream.
func (r *checkProgressReporter) finish(result []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stop()
	_, err := r.out.Write(result)
	return err
}

// close stops progress without writing a result, for a helper that returns
// early. It is safe to call after finish.
func (r *checkProgressReporter) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stop()
}

// flush writes counts that waited for the interval to end.
func (r *checkProgressReporter) flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.timer = nil
	r.sendCounts()
}

// sendCounts writes latest's package counts and starts the next interval.
// The caller holds mu.
func (r *checkProgressReporter) sendCounts() {
	if r.send() {
		r.countsAt = time.Now()
	}
}

// send writes latest unless it was written or progress stopped, and reports
// whether it wrote. A failed write means serve is gone; the helper stops
// reporting and its result write reports the failure. The caller holds mu.
func (r *checkProgressReporter) send() bool {
	if r.closed || r.sent {
		return false
	}
	raw, err := json.Marshal(checkHelperResult{Progress: &r.latest})
	if err == nil {
		_, err = r.out.Write(append(raw, '\n'))
	}
	if err != nil {
		r.stop()
		return false
	}
	r.sent = true
	return true
}

// stop ends progress and its waiting timer. The caller holds mu.
func (r *checkProgressReporter) stop() {
	r.closed = true
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
}

// Write reads complete lines as they arrive. It reports every byte as
// written.
func (s *checkHelperStream) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(p)
	for len(p) != 0 {
		end := bytes.IndexByte(p, '\n')
		if end < 0 {
			s.line = append(s.line, p...)
			break
		}
		s.line = append(s.line, p[:end+1]...)
		s.record(s.line)
		s.line = s.line[:0]
		p = p[end+1:]
	}
	return n, nil
}

// output returns the result record and anything after it, with a final line
// that has no newline, and the first invalid progress record's error. Call it
// after the helper exited.
func (s *checkHelperStream) output() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append(s.result, s.line...), s.err
}

// record handles one complete line. Before the result, a line holding only
// a valid progress record goes to observe; the first other line starts the
// result, which decodeCheckHelperResult judges with everything after it.
func (s *checkHelperStream) record(line []byte) {
	if s.result != nil || s.err != nil {
		s.result = append(s.result, line...)
		return
	}
	// A record with any other field is not progress: it is the result,
	// which decodeCheckHelperResult refuses if it also carries progress.
	var record struct {
		Progress *checkHelperProgress `json:"progress"`
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if dec.Decode(&record) != nil || record.Progress == nil {
		s.result = append([]byte(nil), line...)
		return
	}
	if s.tool != checkToolBaseline && s.tool != checkToolRepair && s.tool != checkToolOriginalTests {
		s.err = fmt.Errorf("a %s helper reports no progress", s.tool)
		return
	}
	if err := record.Progress.validate(); err != nil {
		s.err = err
		return
	}
	if s.observe != nil {
		s.observe(*record.Progress)
	}
}

// validate checks a progress record a helper sent.
func (p checkHelperProgress) validate() error {
	switch p.Step {
	case checkStepModules:
		if p.Packages != nil {
			return errors.New("progress for the module download carries package counts")
		}
	case checkStepTests:
		progress := p.Packages
		if progress == nil || progress.Failed < 0 || progress.Failed > progress.Finished {
			return errors.New("progress for go test needs valid package counts")
		}
		last := progress.LastCompleted
		if progress.Finished == 0 {
			if last != nil {
				return errors.New("progress for go test reports a package before any finished")
			}
			return nil
		}
		if last == nil || last.Package == "" {
			return errors.New("progress for go test lacks a named completed package")
		}
		switch last.Action {
		case "pass", "skip":
			if progress.Failed == progress.Finished {
				return errors.New("the latest go test package result disagrees with the package counts")
			}
		case "fail":
			if progress.Failed == 0 {
				return errors.New("the latest go test package result disagrees with the package counts")
			}
		default:
			return errors.New("progress for go test needs a terminal package action")
		}
	default:
		return fmt.Errorf("unknown check progress step %q", p.Step)
	}
	return nil
}

// view returns the progress as the workspace shows it.
func (p checkHelperProgress) view() genhighbay.RepositoryCheckProgress {
	if counts := p.Packages; counts != nil {
		return genhighbay.NewRepositoryCheckProgressTesting(&genhighbay.GoTestPackages{
			Finished: counts.Finished, Failed: counts.Failed,
		})
	}
	return genhighbay.NewRepositoryCheckProgressPreparing(&genhighbay.RepositoryCheckPreparation{
		Step: genhighbay.RepositoryCheckStep(p.Step),
	})
}

// lastCompletedPackage returns the named result only for owner observations.
// The progress counts shared with the Architect are projected separately.
func (p checkHelperProgress) lastCompletedPackage() *genhighbay.GoTestPackageResult {
	if p.Packages == nil || p.Packages.LastCompleted == nil {
		return nil
	}
	last := p.Packages.LastCompleted
	var result string
	switch last.Action {
	case "pass":
		result = "passed"
	case "fail":
		result = "failed"
	case "skip":
		result = "skipped"
	}
	return &genhighbay.GoTestPackageResult{Package: last.Package, Result: result}
}

// beginRunningCheck starts observing the operation at its first preparation step.
// The caller holds mu and has saved the check as running.
func (c *ControlPlane) beginRunningCheck(opID, step string) {
	c.runningCheck.Store(&runningCheckObservation{opID: opID, progress: checkHelperProgress{Step: step}})
}

// observeCheckProgress records progress for opID while it is
// the observed one. A record that arrives after the check settled, or that
// belongs to an earlier operation, changes nothing. It never blocks, so the
// helper's stdout keeps draining.
func (c *ControlPlane) observeCheckProgress(opID string, progress checkHelperProgress) {
	next := &runningCheckObservation{opID: opID, progress: progress}
	for {
		current := c.runningCheck.Load()
		if current == nil || current.opID != opID || c.runningCheck.CompareAndSwap(current, next) {
			return
		}
	}
}

// endRunningCheck stops observing opID. The caller holds mu
// while it settles that check.
func (c *ControlPlane) endRunningCheck(opID string) {
	if current := c.runningCheck.Load(); current != nil && current.opID == opID {
		c.runningCheck.CompareAndSwap(current, nil)
	}
}

// recordCheckResultSave settles the observation of opID, a check that keeps
// the slot until a save of its result is published, after one such save. A
// published save ends the observation, also when its flush failed, because
// every later read returns the saved result. Any other failure makes the
// workspace report its kind, never its text, and Stop refuse until a later
// save is published. The caller holds mu.
func (c *ControlPlane) recordCheckResultSave(opID string, err error) {
	if savePublished(err) {
		c.endRunningCheck(opID)
		return
	}
	c.runningCheck.Store(&runningCheckObservation{opID: opID, unsaved: &genhighbay.UnsavedRepositoryCheck{
		Reason: checkSaveFailure(err),
	}})
}

// runningCheckProgress returns the progress the workspace shows for the
// running opID from observed, one load of runningCheck. A check the current
// server can stop has a live observation, and one whose result this server is
// retrying to save reports that. A check's helper reports progress without
// mu, so a caller that shows the same observation twice passes one load to
// both. The caller holds mu so the stop handle and projected progress agree.
func (c *ControlPlane) runningCheckProgress(
	observed *runningCheckObservation, opID string,
) genhighbay.RepositoryCheckProgress {
	switch {
	case observed == nil || observed.opID != opID:
	case observed.unsaved != nil:
		return genhighbay.NewRepositoryCheckProgressUnsaved(observed.unsaved)
	case c.canStopRepositoryCheck(opID):
		return observed.progress.view()
	}
	return genhighbay.NewRepositoryCheckProgressUnobserved(&genhighbay.UnobservedRepositoryCheck{})
}

// stoppingCheckProgress is what the workspace reports of opID, a check the
// owner stopped that keeps the slot until its result is saved, from observed,
// one load of runningCheck: only that Highbay retries saving that result, and
// nil otherwise. Its last step would contradict the stop. The caller holds mu.
func (c *ControlPlane) stoppingCheckProgress(
	observed *runningCheckObservation, opID string,
) *genhighbay.RunningRepositoryCheck {
	unsaved := observed.unsavedResult(opID)
	if unsaved == nil {
		return nil
	}
	return &genhighbay.RunningRepositoryCheck{
		OpID: opID, Progress: genhighbay.NewRepositoryCheckProgressUnsaved(unsaved),
	}
}

// unsavedResult is why the latest save of opID's result failed, from
// observed, one load of runningCheck, or nil when observed follows another
// operation or opID's result is not waiting to be saved. A failed save stores
// it and a published save ends the observation, both under mu, so a reader
// holding mu sees it together with the saved checks and the slot's operation.
func (observed *runningCheckObservation) unsavedResult(
	opID string,
) *genhighbay.UnsavedRepositoryCheck {
	if observed == nil || observed.opID != opID {
		return nil
	}
	return observed.unsaved
}

// checkSaveFailure names what kept a save of a check's result from
// succeeding: a full disk or quota, which freeing space fixes, or any other
// storage failure.
func checkSaveFailure(err error) genhighbay.RepositoryCheckSaveFailure {
	if errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) {
		return "no_space"
	}
	return "storage"
}

// newRunningRepairCheck starts reporting when a committed check begins its
// private export. The task drops the observation when the operation settles.
func newRunningRepairCheck(opID string) *runningRepairCheck {
	check := &runningRepairCheck{opID: opID}
	check.observe(checkHelperProgress{Step: checkStepSource})
	return check
}

// observe replaces this operation's report without blocking its helper.
func (check *runningRepairCheck) observe(progress checkHelperProgress) {
	check.observation.Store(&genhighbay.RepositoryCheckObservation{
		OpID: check.opID, Progress: progress.view(), LastCompleted: progress.lastCompletedPackage(),
	})
}

// reportUnsaved replaces progress after this check reaches a result that
// could not be published. The check's helper has already returned.
func (check *runningRepairCheck) reportUnsaved(err error) {
	check.observation.Store(&genhighbay.RepositoryCheckObservation{
		OpID: check.opID,
		Progress: genhighbay.NewRepositoryCheckProgressUnsaved(&genhighbay.UnsavedRepositoryCheck{
			Reason: checkSaveFailure(err),
		}),
	})
}

// runningRepairProgress describes the operation still running in the saved
// repair. A superseded report cannot describe a different check. Caller holds mu.
func (c *ControlPlane) runningRepairProgress(repair testRepairRecord) *genhighbay.RepositoryCheckObservation {
	running := repair.recordedRunningCheck()
	if running == nil {
		return nil
	}
	task := c.repositoryTask(string(repair.ID))
	if task == nil || task.repairCheck == nil || task.repairCheck.opID != running.OpID {
		return nil
	}
	return task.repairCheck.observation.Load()
}
