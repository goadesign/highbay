// This file prepares the import review for a committed system that has never
// published an inventory. Only a saved owner request can run its design.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/repoclass"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
)

// serviceCheckFailure is what the workspace says about a service check that
// ended in failure, under the check's ctx, after its step explained it with
// message. Go commands that may still be running outrank the time limit that
// usually ended them, since they change what the person checks before a retry.
func serviceCheckFailure(ctx context.Context, failure error, message string) string {
	if stuck, unconfirmed := stopUnconfirmed(failure, "service check"); unconfirmed {
		return stuck
	}
	switch {
	case errors.Is(context.Cause(ctx), errCheckTimeLimit):
		return "The service check timed out. Retry the check on this commit."
	case ctx.Err() != nil:
		return "The service check stopped before it finished. Retry the check on this commit."
	case message == "":
		return "Highbay could not finish checking the service inventory. Retry the check on this commit."
	}
	return message
}

// needsDesignCheck keeps evaluation separate from the static baseline scan.
func (saved savedAdoption) needsDesignCheck() bool {
	return saved.Baseline != nil && saved.Baseline.State == "passed" &&
		saved.BaselineTarget.Class.IsGoa() && saved.ImportScan == needsDesignInventory
}

// startAcceptedBrief schedules the work whose scope and retry decision are
// saved for a request the owner just started. pickup reports that the request
// still needs the first-use step; otherwise its first check already started
// in the acceptance hold. Either way, while a check of the request's checkout
// then runs, the Architect is told about the request; see deliverEarly.
func (c *ControlPlane) startAcceptedBrief(ctx context.Context, brief briefRecord, pickup bool) {
	commit := brief.Delivery.Commit
	if target := brief.Delivery.DesignTarget; target != nil {
		commit = target.Commit
	}
	ctx = context.WithoutCancel(ctx)
	c.work.start(checkWork, func() {
		if pickup {
			c.advanceRepositoryBriefs(ctx, commit, "")
		}
		c.deliverEarly(ctx, brief.ChangeID)
	})
}

// acceptDesignCheckRetry clears the exact operation's failure while the caller
// still holds the card lock. The brief already stores the owner's authorization.
// Startup can resume it even if the server stops before the worker is scheduled.
func (c *ControlPlane) acceptDesignCheckRetry(delivery *briefDelivery) error {
	if delivery == nil || delivery.DesignTarget == nil {
		return nil
	}
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return err
	}
	changed := false
	if result := c.adoptionDependencyResult(saved, *delivery.DesignTarget); result != nil && result.retriedByPerson() {
		saved.Dependencies = nil
		changed = true
	}
	if saved.ImportCheckFailure != nil && c.sameAdoptionTarget(saved.BaselineTarget, *delivery.DesignTarget) {
		saved.ImportCheckFailure = nil
		changed = true
	}
	if !changed {
		return nil
	}
	return c.cards.saveAdoption(saved)
}

// claimDesignImports claims one generation for the existing operation while
// the caller holds the workspace read lock and the card lock, so a request
// saved in the same hold reads as checking from its first response.
func (c *ControlPlane) claimDesignImports(
	ctx context.Context, insp repoclass.Inspection, target adoptionTarget, opID string,
) error {
	if !opIDPattern.MatchString(opID) || c.checkWorkDir == "" {
		return errors.New("missing service import check operation")
	}
	saved, err := c.cards.loadAdoption()
	if err != nil || c.activeAdoptionBaseline != "" || !saved.needsDesignCheck() ||
		!c.sameAdoptionTarget(saved.BaselineTarget, target) || saved.Baseline.OpID != opID || saved.ImportCheckFailure != nil {
		return err
	}
	if err := c.requireDesignStart(ctx, target); err != nil {
		return err
	}
	c.activeAdoptionBaseline = opID
	c.work.start(checkWork, func() {
		err := c.finishDesignImports(context.WithoutCancel(ctx), insp, target, opID)
		if err == nil {
			// Include any requests that joined during generation.
			c.notifyQueuedBriefs(c.serverCtx, target.Commit)
		} else if !expectedRequestRefusal(err) {
			otel.Handle(err)
		}
	})
	return nil
}

// finishDesignImports runs without holding either workspace or card locks.
// It publishes a report only while the same operation still owns the checkout.
func (c *ControlPlane) finishDesignImports(
	ctx context.Context, insp repoclass.Inspection, target adoptionTarget, opID string,
) (retErr error) {
	defer c.advanceBriefsAfterCheckoutChange(target.Commit)
	ctx, cancel := c.checkDeadline(ctx)
	defer cancel()
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.check_design_imports")
	span.SetAttributes(attribute.String("highbay.check.op_id", opID))
	defer func() { endCheckRequestSpan(span, retErr) }()
	dir := filepath.Join(c.checkWorkDir, opID)
	scan, message, failure := c.generateDesignImports(ctx, insp, target, dir)
	return c.settleDesignImports(ctx, target, opID, dir, scan, message, failure)
}

// settleDesignImports saves what the check of opID found, under ctx, the
// check's own context: its report, or its failure with the step's message.
// It releases the check's slot. The saved baseline must still be opID's on
// target, so a replacement is never overwritten. A report or an ordinary
// failure also needs the checkout and an owner request naming target, read
// now: during shutdown that read fails and nothing is saved, so the next
// server runs the check again. A failure whose Go commands may still run is
// saved without that read, so no server starts the check on its own again
// while they may still use its files; only an owner's retry clears it.
func (c *ControlPlane) settleDesignImports(
	ctx context.Context, target adoptionTarget, opID, dir string,
	scan serviceImportScan, message string, failure error,
) error {
	// A different checkout or a request whose owner chose a new scope
	// cannot inherit either a report or permission to start design.
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	defer func() { c.activeAdoptionBaseline = "" }()
	current, err := c.cards.loadAdoption()
	if err != nil {
		return err
	}
	if !c.sameAdoptionTarget(current.BaselineTarget, target) || current.Baseline == nil || current.Baseline.OpID != opID {
		return adoptionNotReady()
	}
	if _, unconfirmed := stopUnconfirmed(failure, "service check"); !unconfirmed {
		if err := c.requireDesignStart(c.serverCtx, target); err != nil {
			return err
		}
	}
	if failure == nil {
		failure = scan.publish(dir)
		message = "Highbay checked the service boundaries but could not save the findings. Retry the service check."
	}
	if failure != nil {
		current.ImportCheckFailure = &genhighbay.ServiceImportCheckFailure{Message: serviceCheckFailure(ctx, failure, message)}
		return errors.Join(failure, c.cards.saveAdoption(current))
	}
	_, err = c.saveCheckedAdoption(current)
	return err
}

// requireDesignStart checks both the current physical module and an owner
// request naming it, before execution and again before publishing evidence.
// The caller holds the workspace and card locks.
func (c *ControlPlane) requireDesignStart(ctx context.Context, target adoptionTarget) error {
	if err := c.requireCurrentAdoption(ctx, target); err != nil {
		return err
	}
	cards, unreadable, err := c.cards.scan()
	if err != nil {
		return err
	}
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, cards, unreadable)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(briefs.pending, func(brief briefRecord) bool {
		d := brief.Delivery
		return d != nil && d.DesignTarget != nil && c.sameAdoptionTarget(*d.DesignTarget, target)
	}) {
		return adoptionNotReady()
	}
	return nil
}

// generateDesignImports loads package ownership from a private export. The
// evaluator stages its own compiler inputs. None of its outputs are published
// into the project or the source tree scanned for existing imports. A failed
// step returns a message for the workspace and keeps its original error for
// operator diagnostics.
func (c *ControlPlane) generateDesignImports(
	ctx context.Context, insp repoclass.Inspection, target adoptionTarget, dir string,
) (_ serviceImportScan, _ string, retErr error) {
	// A restart can find completed operation evidence before the workspace
	// summary was saved. Never evaluate a second time in that case.
	scan, err := readServiceImports(dir)
	if err != nil {
		return serviceImportScan{}, "Highbay could not read the saved service check evidence.", err
	}
	if scan.Outcome == importsChecked {
		return scan, "", nil
	}
	const prepare = "Highbay could not prepare the committed Go module for the service check. Check the checkout, then retry."
	snapshot, err := os.MkdirTemp(dir, "committed-design-")
	if err != nil {
		return serviceImportScan{}, prepare, err
	}
	defer func() { retErr = releaseExport(snapshot, retErr) }()
	if err := exportBaselineModule(ctx, insp.GitRoot, insp.ModulePrefix, string(target.Commit), snapshot); err != nil {
		return serviceImportScan{}, prepare, err
	}
	root, err := os.OpenRoot(snapshot)
	if err != nil {
		return serviceImportScan{}, prepare, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	files, err := designeval.ReadModuleSnapshotFromRoot(ctx, snapshot, root)
	if err != nil {
		return serviceImportScan{}, prepare, err
	}
	generated, err := c.evaluator.GenerateRepository(ctx, root, designeval.ModuleSnapshot{
		Files: files, Source: designeval.SourceFromRoot(root),
	})
	if err != nil {
		remedy := "\nRetry the check on this commit."
		if designeval.FailedOnModule(err) {
			remedy = "\nCommit any fixes, then retry."
		}
		return serviceImportScan{}, designeval.GenerationDiagnosticSummary(err) + remedy, err
	}
	raw, ok := generated[importguard.InventoryPath]
	if !ok {
		message := "Generation finished without a service inventory. Check the system diagram and service declarations, then retry."
		return serviceImportScan{}, message, fmt.Errorf("the committed design did not generate %s", importguard.InventoryPath)
	}
	scan, err = checkServiceSources(ctx, snapshot, raw)
	if err != nil {
		return serviceImportScan{}, "Highbay could not check the generated inventory against the committed service files.", err
	}
	return scan, "", nil
}
