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
		// mu protects all counts and each batch's current drain channel.
		mu sync.Mutex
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

// StopWhileIdle calls stop while no accepted background work or live target
// needs the server. The host's callback must recheck request admission before
// cancelling the server lifetime. It returns the first owned operation that
// blocked the decision, when there is one.
func (c *ControlPlane) StopWhileIdle(ctx context.Context, stop func() bool) (bool, ProjectWork, error) {
	if err := ctx.Err(); err != nil {
		return false, NoProjectWork, err
	}
	c.work.mu.Lock()
	defer c.work.mu.Unlock()
	for kind, batch := range c.work.batches {
		if batch.running > 0 {
			return false, projectWorkNames[kind], nil
		}
	}
	if c.initPhase.Load() != nil {
		return false, InitializingProject, nil
	}
	if !c.liveMu.TryLock() {
		return false, RunningLiveTarget, nil
	}
	defer c.liveMu.Unlock()
	if c.owned != nil {
		return false, RunningLiveTarget, nil
	}
	if c.runsDir != "" {
		inUse, err := verifyrun.RunsInUse(c.runsDir)
		if err != nil {
			return false, NoProjectWork, err
		}
		if inUse {
			return false, RunningVerification, nil
		}
	}
	return stop(), NoProjectWork, nil
}

// begin admits work before the caller starts it.
func (w *ownedWork) begin(kind workKind) {
	w.mu.Lock()
	defer w.mu.Unlock()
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
