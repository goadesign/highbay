// This file resumes repair state whose owning project server stopped.
package controlplane

import (
	"context"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel"
)

// resumeFirstUseWork recovers the accepted operations of a project's setup:
// those of its first use, and after a landing those of a migration whose
// checks still run (migrationRecovery). It runs after check and team
// configuration on every start.
// The saved dependency check comes first: while its Go commands may still
// run, it holds the slot every other check needs. A baseline verdict waiting
// for its files then settles before the saved requests read it. When the saved adoption
// cannot be read, the pass that first reads it resumes the import scan.
func (c *ControlPlane) resumeFirstUseWork() {
	c.resumeDiscardedReopens()
	c.resumeDiscardedMoves()
	c.resumeDependencyCheck()
	c.resumeHeldBaseline()
	if err := c.resumeAdoptionImports(); err != nil && !expectedRequestRefusal(err) {
		otel.Handle(err)
	}
	c.resumeRepositoryBriefs()
	c.resumeTestRepair()
	c.resumeLegacyCleanup()
}

// resumeTestRepair keeps checked evidence on disk and settles abandoned
// running states. Unfinished Git writes reconcile only their saved identity.
func (c *ControlPlane) resumeTestRepair() {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	repair, found, err := c.loadTestRepairDiscardState()
	if err != nil {
		otel.Handle(err)
		return
	}
	if !found {
		return
	}
	if repair.State != "discarded" && repair.State != "discarding" && repair.State != "merged" && repair.State != "merging" {
		if err := c.verifyResumedDiscardedCopy(string(repair.ID), repair.checkout(c.cards.dir)); err != nil {
			repair.State, repair.Message = "setup_failed", err.Error()
			if err := c.cards.saveTestRepair(repair); err != nil {
				otel.Handle(err)
			}
			return
		}
	}
	switch repair.State {
	case "working", "preparing":
		if err := c.requireRepositoryWorkWorkspace(repair.Target, "repair"); err != nil {
			repair.State, repair.Message = "setup_failed", err.Error()
			if err := c.cards.saveTestRepair(repair); err != nil {
				otel.Handle(err)
			}
			return
		}
		repair.State = "preparing"
		if err := c.cards.saveTestRepair(repair); err != nil {
			otel.Handle(err)
			return
		}
		c.startRepositoryWork(c.serverCtx, string(repair.ID), func(ctx context.Context) { c.prepareTestRepair(ctx, repair) })
	case "checking":
		repair.interruptCheck()
		if err := c.cards.saveTestRepair(repair); err != nil {
			otel.Handle(err)
		}
	case "merging", "discarding":
		c.work.start(checkWork, func() { c.reconcileRepairWrite(repair) })
	}
}

// interruptCheck settles only the execution that lacked a saved verdict.
// Any check that already published its result keeps that result and its log.
func (repair *testRepairRecord) interruptCheck() {
	repair.State = "interrupted"
	repair.Message = "Highbay has no saved result for the repair check. Resume the repair to check this candidate again."
	for _, check := range []*genhighbay.RepairCheck{repair.Candidate.CandidateCheck, repair.Candidate.OriginalTestProof} {
		if check != nil && check.State == "running" {
			check.State, check.Message = "interrupted", &repair.Message
		}
	}
}

// reconcileRepairWrite uses the saved owner decision if this is still the
// same pending operation. Interactive approval and discard share workspaceMu.
func (c *ControlPlane) reconcileRepairWrite(expected testRepairRecord) {
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	c.mu.RLock()
	current, found, err := c.loadTestRepairDiscardState()
	c.mu.RUnlock()
	if err != nil {
		otel.Handle(err)
		return
	}
	if !found || current.ID != expected.ID || current.State != expected.State {
		return
	}
	ctx, cancel := context.WithTimeout(c.serverCtx, mergeWriteTimeout)
	defer cancel()
	if current.State == "merging" {
		_, err = c.applyTestRepair(ctx, current, true)
		if err != nil {
			otel.Handle(c.settleRepairMergeError(ctx, current, err))
		}
		return
	}
	_, err = c.finishRepairDiscard(ctx, current)
	if err != nil {
		c.updateTestRepair(current.ID, current.State, func(repair *testRepairRecord) {
			repair.Message = err.Error()
		})
		otel.Handle(err)
	}
}
