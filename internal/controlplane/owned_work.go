// This file keeps the finite work that a project server admits and drains.
package controlplane

import (
	"context"
	"sync"

	"github.com/goadesign/highbay/internal/verifyrun"
)

type (
	// ProjectWork names an operation that needs the project server to keep running.
	ProjectWork string

	// WorkGeneration identifies the finite work admitted by this server so far.
	// Two idle observations with different generations had work start between them.
	WorkGeneration uint64

	// workKind preserves the shutdown order of checks, build starts and Story refreshes.
	workKind int

	// workBatch groups the calls that must finish before their resources can close.
	workBatch struct {
		// running is the number of calls currently using those resources.
		running int
		// drained closes when this group next has no work.
		drained chan struct{}
	}

	// ownedWork tracks actual work once for both idle detection and shutdown.
	ownedWork struct {
		// mu protects admissions, counts, and each batch's current drain channel.
		mu sync.Mutex
		// generation advances before newly admitted work can run.
		generation WorkGeneration
		// batches preserve the independent lifetimes of each kind of work.
		batches [workKindCount]workBatch
	}
)

const (
	// NoProjectWork means no owned operation prevented the host's stop decision.
	NoProjectWork ProjectWork = ""
	// InitializingProject covers the initialization operation.
	InitializingProject ProjectWork = "initialization"
	// RunningLiveTarget includes live target startup, service, and shutdown.
	RunningLiveTarget ProjectWork = "live_target"
	// RunningVerification covers a supervisor holding its run lock.
	RunningVerification ProjectWork = "verification"
)

const (
	// checkWork includes checks, repository delivery, test repair and legacy cleanup.
	checkWork workKind = iota
	// buildStartWork covers preparation of an accepted build.
	buildStartWork
	// storyRefreshWork covers the design evaluation of an accepted refresh.
	storyRefreshWork
	// reportWork covers judging a test report and starting its verification.
	reportWork
	// workKindCount is the number of distinct draining lifetimes.
	workKindCount
)

// projectWorkNames describes the same owned batches that ordered shutdown drains.
var projectWorkNames = [workKindCount]ProjectWork{
	checkWork:        "check",
	buildStartWork:   "build_preparation",
	storyRefreshWork: "story_refresh",
	reportWork:       "test_report",
}

// StopWhileIdle calls stop while no accepted background work, live target or
// verification run needs the server. It passes the work generation under the
// admission lock. The host rechecks it and request activity before stopping.
// The result names the first owned operation that blocked the decision.
func (c *ControlPlane) StopWhileIdle(
	ctx context.Context, stop func(WorkGeneration) bool,
) (bool, ProjectWork, error) {
	if err := ctx.Err(); err != nil {
		return false, NoProjectWork, err
	}
	c.work.mu.Lock()
	defer c.work.mu.Unlock()
	work, release := c.holdIdleLocked()
	if work != NoProjectWork {
		return false, work, nil
	}
	defer release()
	if c.runsDir != "" {
		inUse, err := verifyrun.RunsInUse(c.runsDir)
		if err != nil {
			return false, NoProjectWork, err
		}
		if inUse {
			return false, RunningVerification, nil
		}
	}
	return stop(c.work.generation), NoProjectWork, nil
}

// ReplaceWhileIdle calls replace while no work this process owns would be
// interrupted by replacing it with another build, then ends admission of new
// work and of model changes, so the replacement interrupts nothing and the
// next server starts with the model state replace received. Verification
// runs do not block it: each runs in its own process and finishes on its
// original build, and the next server reads its run directory. The host's
// callback rechecks its own state and either passes model on and starts the
// replacement and returns true, or returns false and nothing changes. It
// returns the first owned operation that blocked the replacement, when there
// is one.
//
// Every request that admits work checks the server lifetime while it holds
// workspaceMu for reading, the protocol Close relies on, and every model
// change checks it while it holds modelMu. Holding workspaceMu exclusively
// and modelMu while the work is checked, replace runs and the lifetime ends
// makes the decision atomic with those admissions: a request already
// admitted is counted, a model change already made is in model, and every
// later one, including one that was waiting for modelMu, is refused as the
// server shutting down. A request that holds workspaceMu, such as a draft
// edit, finishes first.
func (c *ControlPlane) ReplaceWhileIdle(replace func(model ModelState) bool) (bool, ProjectWork) {
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	c.work.mu.Lock()
	defer c.work.mu.Unlock()
	work, release := c.holdIdleLocked()
	if work != NoProjectWork {
		return false, work
	}
	defer release()
	c.modelMu.Lock()
	defer c.modelMu.Unlock()
	if !replace(c.modelStateLocked()) {
		return false, NoProjectWork
	}
	c.cancelServer()
	return true, NoProjectWork
}

// InterruptedWork names the first work that replacing this process now would
// interrupt, or NoProjectWork. It neither waits for that work nor blocks new
// work, so an update can read it before installing anything; ReplaceWhileIdle
// decides again when the replacement starts.
func (c *ControlPlane) InterruptedWork() ProjectWork {
	c.work.mu.Lock()
	defer c.work.mu.Unlock()
	work, release := c.holdIdleLocked()
	if work == NoProjectWork {
		release()
	}
	return work
}

// holdIdleLocked returns the first owned work that ending this process would
// interrupt. When there is none, it keeps a live target from starting until
// release is called, so the caller decides before one can start. The caller
// holds c.work.mu.
func (c *ControlPlane) holdIdleLocked() (work ProjectWork, release func()) {
	for kind, batch := range c.work.batches {
		if batch.running > 0 {
			return projectWorkNames[kind], nil
		}
	}
	if c.initPhase.Load() != nil {
		return InitializingProject, nil
	}
	if !c.liveMu.TryLock() {
		return RunningLiveTarget, nil
	}
	if c.owned != nil {
		c.liveMu.Unlock()
		return RunningLiveTarget, nil
	}
	return NoProjectWork, c.liveMu.Unlock
}

// begin admits work before the caller starts it.
func (w *ownedWork) begin(kind workKind) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.generation++
	batch := &w.batches[kind]
	if batch.running == 0 {
		batch.drained = make(chan struct{})
	}
	batch.running++
}

// finish releases work only after the caller completes or cleans up.
func (w *ownedWork) finish(kind workKind) {
	w.mu.Lock()
	defer w.mu.Unlock()
	batch := &w.batches[kind]
	if batch.running == 0 {
		panic("finished project work that was not admitted")
	}
	batch.running--
	if batch.running == 0 {
		close(batch.drained)
		batch.drained = nil
	}
}

// start admits a background call before starting its goroutine.
func (w *ownedWork) start(kind workKind, work func()) {
	w.begin(kind)
	go func() {
		defer w.finish(kind)
		work()
	}()
}

// wait drains the work of kind after its owner has closed admission.
func (w *ownedWork) wait(kind workKind) {
	w.mu.Lock()
	drained := w.batches[kind].drained
	w.mu.Unlock()
	if drained != nil {
		<-drained
	}
}
