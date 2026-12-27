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
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/repoclass"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"golang.org/x/sys/unix"
)

// serviceCheckFailure explains a failure after the runner confirmed all its
// commands stopped. An unconfirmed check instead keeps its generation record.
func serviceCheckFailure(ctx context.Context, message string) string {
	switch {
	case errors.Is(context.Cause(ctx), errCheckTimeLimit):
		return "The service boundary check timed out."
	case ctx.Err() != nil:
		return "The service boundary check stopped before it finished."
	case message == "":
		return "Highbay could not finish checking the service inventory."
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
	if delivery == nil || delivery.DesignTarget == nil || !delivery.DesignTarget.Class.IsGoa() {
		return nil
	}
	return c.clearDesignCheckFailure(*delivery.DesignTarget)
}

// clearDesignCheckFailure releases the failed check of an authorized target
// for another attempt. The caller holds the card lock.
func (c *ControlPlane) clearDesignCheckFailure(target adoptionTarget) error {
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return err
	}
	changed := false
	if result := c.adoptionDependencyResult(saved, target); result != nil && result.retriedByPerson() {
		saved.Dependencies = nil
		changed = true
	}
	if saved.needsDesignCheck() && saved.ImportCheckFailure != nil &&
		c.sameAdoptionTarget(saved.BaselineTarget, target) &&
		c.activeAdoptionBaseline != saved.Baseline.OpID {
		saved.ImportCheckFailure = nil
		changed = true
	}
	if !changed {
		return nil
	}
	return c.cards.saveAdoption(saved)
}

// readServiceImportGeneration distinguishes a live check from a saved check
// the owner can confirm. The passed baseline supplies the operation and its
// target. A read failure gives no permission to reuse its files or slot.
func (c *ControlPlane) readServiceImportGeneration(saved savedAdoption) (*serviceImportGeneration, bool, error) {
	if c.checkWorkDir == "" || !saved.needsDesignCheck() {
		return nil, false, nil
	}
	if !opIDPattern.MatchString(saved.Baseline.OpID) {
		return nil, false, errors.New("the service check has an invalid operation ID")
	}
	dir := filepath.Join(c.checkWorkDir, saved.Baseline.OpID)
	lock, held, err := openCheckOperation(dir, unix.LOCK_SH)
	if held || err != nil {
		return nil, held, err
	}
	if lock == nil {
		return nil, false, errors.New("the service check's operation directory is missing")
	}
	scan, err := readServiceImportsAt(int(lock.Fd()))
	if err == nil && scan.Outcome == "" {
		err = errors.New("the service check's operation scan is missing")
	}
	return scan.Generation, false, errors.Join(err, releaseCheckLock(lock))
}

// confirmServiceImportStop matches the owner's confirmation to the attempt
// saved under the passed baseline's lock. A failed cleanup or retry save leaves the
// confirmation available for another call. Confirmation never starts a check.
// The caller holds both the workspace and card locks.
func (c *ControlPlane) confirmServiceImportStop(
	ctx context.Context, saved savedAdoption, attemptID string,
) (retErr error) {
	baselineID := saved.Baseline.OpID
	if !opIDPattern.MatchString(baselineID) {
		return errors.New("the service check has an invalid baseline operation ID")
	}
	dir := filepath.Join(c.checkWorkDir, baselineID)
	lock, held, err := lockCheckOperation(dir)
	if err != nil {
		return err
	}
	if held {
		return genhighbay.MakeConflict(errors.New("the service check still holds its files; wait for it to finish"))
	}
	if lock == nil {
		return genhighbay.MakeConflict(errors.New("no service check with this operation ID waits for confirmation"))
	}
	defer func() {
		if err := releaseCheckLock(lock); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}()
	scan, err := readServiceImportsAt(int(lock.Fd()))
	if err != nil {
		return err
	}
	if scan.Generation == nil || scan.Generation.ID != attemptID {
		return genhighbay.MakeConflict(errors.New("no service check with this operation ID waits for confirmation"))
	}
	c.activeAdoptionBaseline = baselineID
	if !scan.Generation.Confirmed {
		scan.Generation.Confirmed = true
		if err := scan.saveLocked(lock); err != nil {
			return err
		}
	} else if err := lock.Sync(); err != nil {
		// A prior confirmation can be visible after its directory flush
		// failed. Flush it before touching any generation files.
		return err
	}
	saved.ImportCheckFailure = &genhighbay.ServiceImportCheckFailure{
		Message: "The service boundary check did not finish on this commit.",
	}
	if err := c.cards.saveAdoption(saved); err != nil {
		return err
	}
	if _, err := removeOperationScratch(lock); err != nil {
		return err
	}
	err = c.clearServiceImportGeneration(lock, baselineID)
	if err != nil && c.activeAdoptionBaseline == "" {
		return unflushedAdoptionFault(ctx, err,
			"You confirmed the service boundary check's commands stopped. You can continue now. "+
				"A disk error means Highbay may ask you to confirm again after this computer restarts.")
	}
	return err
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
	dir := filepath.Join(c.checkWorkDir, opID)
	lock, held, err := lockCheckOperation(dir)
	if err != nil || held {
		c.activeAdoptionBaseline = opID
		return err
	}
	if lock == nil {
		c.activeAdoptionBaseline = opID
		return errors.New("the service check's operation directory is missing")
	}
	scan, err := readServiceImportsAt(int(lock.Fd()))
	if err != nil || scan.Generation != nil {
		c.activeAdoptionBaseline = opID
		return errors.Join(err, releaseCheckLock(lock))
	}
	checkID := opID
	if scan.Outcome != importsChecked {
		if scan.Outcome != needsDesignInventory {
			c.activeAdoptionBaseline = opID
			return errors.Join(errors.New("the baseline has no design import scan"), releaseCheckLock(lock))
		}
		// A baseline save can publish before its directory flush fails.
		// Make the link from that baseline to this operation durable first.
		if err := c.cards.syncAdoptionDir(c.cards.dir); err != nil {
			return errors.Join(err, releaseCheckLock(lock))
		}
		checkID = newOperationID()
		scan.Generation = &serviceImportGeneration{ID: checkID, StartedAt: time.Now().UTC()}
		if err := scan.saveLocked(lock); err != nil {
			// A failed flush can leave the generation visible. No commands
			// started, so restore the initial scan if the storage now allows it.
			clearErr := c.clearServiceImportGeneration(lock, opID)
			return errors.Join(err, clearErr, releaseCheckLock(lock))
		}
	}
	c.activeAdoptionBaseline = opID
	c.work.start(checkWork, func() {
		err := c.finishDesignImports(context.WithoutCancel(ctx), insp, target, opID, checkID, lock)
		if savePublished(err) {
			// A published summary is visible even if its directory flush
			// failed. Give requests saved during generation their next step.
			c.notifyQueuedBriefs(c.serverCtx, target.Commit)
		}
		if err != nil && !expectedRequestRefusal(err) {
			otel.Handle(err)
		}
	})
	return nil
}

// finishDesignImports runs without holding either workspace or card locks.
// It publishes a report only while the same operation still owns the checkout.
func (c *ControlPlane) finishDesignImports(
	ctx context.Context, insp repoclass.Inspection, target adoptionTarget, baselineID, checkID string, lock *os.File,
) (retErr error) {
	defer c.advanceBriefsAfterCheckoutChange(target.Commit)
	ctx, cancel := c.checkDeadline(ctx)
	defer cancel()
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.check_design_imports")
	span.SetAttributes(attribute.String("highbay.check.op_id", checkID))
	defer func() { endCheckRequestSpan(span, retErr) }()
	scan, message, failure := c.generateDesignImports(ctx, insp, target, lock)
	return c.settleDesignImports(ctx, target, baselineID, lock, scan, message, failure)
}

// settleDesignImports publishes the result for the passed baseline and its
// authorized checkout. The generation record already holds the slot if Go
// commands may still run. Once the commands are known stopped, the runner
// can retire that record even when the checkout moved or the result save fails.
func (c *ControlPlane) settleDesignImports(
	ctx context.Context, target adoptionTarget, opID string, lock *os.File,
	scan serviceImportScan, message string, failure error,
) (retErr error) {
	// A different checkout or a request whose owner chose a new scope
	// cannot inherit either a report or permission to start design.
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	// Release the filesystem lock within this card-lock hold, so the next
	// admission cannot see a free slot beside the finishing check's lock.
	defer func() {
		if err := releaseCheckLock(lock); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}()
	if _, unconfirmed := stopUnconfirmed(failure, "service check"); unconfirmed {
		return failure
	}
	defer func() {
		if err := c.clearServiceImportGeneration(lock, opID); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}()
	current, err := c.cards.loadAdoption()
	if err != nil {
		return err
	}
	if !c.sameAdoptionTarget(current.BaselineTarget, target) || current.Baseline == nil || current.Baseline.OpID != opID {
		return adoptionNotReady()
	}
	if err := c.requireDesignStart(c.serverCtx, target); err != nil {
		return err
	}
	if failure == nil {
		evidence, err := openCheckEvidence(lock)
		if err != nil {
			return err
		}
		failure = errors.Join(scan.publishTo(evidence), evidence.Close())
		message = "Highbay checked the service boundaries but could not save the findings. Retry the service check."
	}
	if failure != nil {
		current.ImportCheckFailure = &genhighbay.ServiceImportCheckFailure{Message: serviceCheckFailure(ctx, message)}
		return errors.Join(failure, c.cards.saveAdoption(current))
	}
	_, err = c.saveCheckedAdoption(current)
	return err
}

// clearServiceImportGeneration releases the slot once the operation no longer
// has a generation to recover. The caller holds the card and operation locks
// and knows this attempt's commands stopped or never started.
func (c *ControlPlane) clearServiceImportGeneration(lock *os.File, opID string) error {
	scan, err := readServiceImportsAt(int(lock.Fd()))
	if err == nil && scan.Outcome == "" {
		err = errors.New("the service check's operation scan is missing")
	}
	if err == nil && scan.Generation != nil {
		scan.Generation = nil
		err = scan.saveLocked(lock)
		if err != nil {
			// A rename followed by a failed flush is still visible. The
			// next admission flushes its new record before running anything.
			current, readErr := readServiceImportsAt(int(lock.Fd()))
			if readErr == nil && current.Generation == nil {
				c.activeAdoptionBaseline = ""
				return err
			}
			err = errors.Join(err, readErr)
		}
	}
	if err != nil {
		c.activeAdoptionBaseline = opID
	} else {
		c.activeAdoptionBaseline = ""
	}
	return err
}

// requireDesignStart checks both the current physical module and an owner
// request naming it, before execution and again before publishing evidence:
// a saved request whose own Start saved this checkout as its design target
// (startedOn). Like startCoversCheckout it reads every saved request, those
// with a Change Card included, since a request keeps its Start after it
// becomes a change. The caller holds the workspace and card locks.
func (c *ControlPlane) requireDesignStart(ctx context.Context, target adoptionTarget) error {
	if err := c.requireCurrentAdoption(ctx, target); err != nil {
		return err
	}
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, nil, nil)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(briefs.pending, func(brief briefRecord) bool { return c.startedOn(brief.Delivery, target) }) {
		return adoptionNotReady()
	}
	return nil
}

// startedOn reports whether the person's own Start of delivery authorized
// design on checkout: an unplanned start that saved checkout's folder,
// module, class and commit as its design target. Design checks run only for
// such a Start. A started request that fails it, because it was started
// before Highbay saved the folder of every Go request or on a folder since
// replaced at the same path, offers the person Start again (authorizedOn).
func (c *ControlPlane) startedOn(delivery *briefDelivery, checkout adoptionTarget) bool {
	return delivery != nil && !delivery.Planning && delivery.DesignTarget != nil &&
		c.sameAdoptionTarget(*delivery.DesignTarget, checkout)
}

// authorizedOn reports whether design may continue for brief on checkout,
// the one checkout decision behind the request's action (briefNextAction),
// the admission of the person's Start, and the request's notices. See
// authorizedTarget for the checkout each request's Start covers.
func (c *ControlPlane) authorizedOn(
	brief briefRecord, active migrationAuthorization, checkout adoptionTarget,
) bool {
	target := brief.authorizedTarget(active)
	return target != nil && c.sameAdoptionTarget(*target, checkout)
}

// authorizedTarget is the checkout whose design a Start authorized for
// brief, or nil. The request the Architect framed for the active migration
// (active) holds the person's Start migration, so it names the migration's
// saved checkout; no other request inherits it, and a checkout moved since
// matches nothing. Any other request names the design target of its own
// unplanned Start (startedOn).
func (brief briefRecord) authorizedTarget(active migrationAuthorization) *adoptionTarget {
	if active.frames(brief) {
		return &active.binding.Target
	}
	if delivery := brief.Delivery; delivery != nil && !delivery.Planning {
		return delivery.DesignTarget
	}
	return nil
}

// generateDesignImports loads package ownership from a private export. The
// evaluator stages its own compiler inputs. None of its outputs are published
// into the project or the source tree scanned for existing imports. A failed
// step returns a message for the workspace and keeps its original error for
// operator diagnostics.
func (c *ControlPlane) generateDesignImports(
	ctx context.Context, insp repoclass.Inspection, target adoptionTarget, lock *os.File,
) (_ serviceImportScan, _ string, retErr error) {
	// A restart can find completed operation evidence before the workspace
	// summary was saved. Never evaluate a second time in that case.
	scan, err := readServiceImportsAt(int(lock.Fd()))
	if err != nil {
		return serviceImportScan{}, "Highbay could not read the saved service check evidence.", err
	}
	if scan.Outcome == importsChecked {
		return scan, "", nil
	}
	if scan.Generation == nil || scan.Generation.Confirmed {
		return serviceImportScan{}, "", errors.New("no active generation owns this service check")
	}
	const prepare = "Highbay could not prepare the committed Go module for the service boundary check."
	if err := verifyCheckEvidenceName(lock); err != nil {
		return serviceImportScan{}, prepare, err
	}
	snapshot, err := os.MkdirTemp(lock.Name(), "committed-design-")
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
	designDir, err := repoclass.GoaDesignEntry(files)
	if err != nil {
		message := "Highbay could not select a Goa design in the committed module. Check that the module has a design/ entry or a single Goa design package, and commit any fixes."
		return serviceImportScan{}, message, err
	}
	generated, err := c.evaluator.GenerateRepositoryWithScratch(ctx, lock.Name(), root, designeval.ModuleSnapshot{
		Files: files, Source: designeval.SourceFromRoot(root),
	}, designDir)
	if err != nil {
		message := designeval.GenerationDiagnosticSummary(err)
		if designeval.FailedOnModule(err) {
			message += "\nCommit any fixes to the design module."
		}
		return serviceImportScan{}, message, err
	}
	raw, ok := generated[importguard.InventoryPath]
	if !ok {
		message := "Generation finished without a service inventory. Check the system diagram and service declarations."
		return serviceImportScan{}, message, fmt.Errorf("the committed design did not generate %s", importguard.InventoryPath)
	}
	scan, err = checkServiceSources(ctx, snapshot, designDir, raw)
	if err != nil {
		return serviceImportScan{}, "Highbay could not check the generated inventory against the committed service files.", err
	}
	return scan, "", nil
}
