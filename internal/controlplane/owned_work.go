// This file keeps the finite work that a project server admits and drains.
package controlplane

import (
	"context"
	"sync"

	"github.com/goadesign/highbay/internal/verifyrun"
)

type (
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

// StopWhileIdle calls stop while no accepted background work or live target
// needs the server. The host's callback must recheck request admission before
// cancelling the server lifetime. A refused decision leaves work admissible.
func (c *ControlPlane) StopWhileIdle(ctx context.Context, stop func() bool) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	c.work.mu.Lock()
	defer c.work.mu.Unlock()
	for _, batch := range c.work.batches {
		if batch.running > 0 {
			return false, nil
		}
	}
	if c.initPhase.Load() != nil || !c.liveMu.TryLock() {
		return false, nil
	}
	defer c.liveMu.Unlock()
	if c.owned != nil {
		return false, nil
	}
	if c.runsDir != "" {
		inUse, err := verifyrun.RunsInUse(c.runsDir)
		if err != nil || inUse {
			return false, err
		}
	}
	return stop(), nil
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
