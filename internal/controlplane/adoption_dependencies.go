// This file selects dependencies after the owner saves a repository request.
package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/repoclass"
)

type (
	// adoptionDependencies records the current dependency check for one
	// committed module. A different module, commit, or compatibility policy
	// needs its own check.
	adoptionDependencies struct {
		Target adoptionTarget `json:"target"`
		Policy string         `json:"policy"`
		// OpID names the operation folder of the check that saved this record.
		OpID string `json:"op_id"`
		// StartedAt is when the claim started the check. Discover shows it
		// to the owner who confirms that a check's commands ended.
		StartedAt time.Time `json:"started_at"`
		// State is checking while the operation folder OpID may hold its
		// running check; passed, update, missing_manifest, unreadable_manifest
		// or failed once it finished; stopped once the owner stopped it
		// (see stoppedCheck);
		// cleanup_failed when its Go commands were never confirmed stopped.
		// A cleanup_failed check holds the check slot until the owner
		// confirms its commands ended (confirm_check_stopped).
		State string `json:"state"`
		// Block keeps the exact observed versions for an update. A failed
		// check with a Block cannot offer that update before a fresh check.
		Block   *genhighbay.DependencyFloorBlock `json:"block,omitempty"`
		Message string                           `json:"message,omitempty"`
	}

	// moduleFloorsOutcome is what the check helper's dependency check found
	// in the committed module. An update reports the selected versions and an
	// unreadable manifest reports the parser's line in the committed go.mod.
	moduleFloorsOutcome struct {
		State string                           `json:"state"`
		Block *genhighbay.DependencyFloorBlock `json:"block,omitempty"`
		// ManifestLine is the one-based go.mod line only on unreadable_manifest.
		ManifestLine int `json:"manifest_line,omitempty"`
	}
)

// heldCheckPollInterval is how often a server that found a check folder held
// by a check helper from its previous run looks again.
const heldCheckPollInterval = 250 * time.Millisecond

// savedCheckUnread holds the check slot while the saved adoption cannot be
// read, so no repository check starts before Highbay knows whether a saved
// check's Go commands may still run. It is not an operation ID, which is 32
// hexadecimal digits, so no saved record, folder, view or confirmation ever
// matches it.
const savedCheckUnread = "saved dependency check unread"

// ConfirmCheckStopped records the project owner's confirmation that the
// named check's commands ended. The Tester copy and service import scan
// own their recovery and the retry they make available.
//
// For a dependency check or baseline, it holds the workspace read lock and
// card lock throughout.
// Before removing anything it refuses a check that is not the saved
// cleanup_failed one, as from a stale page, one from another workspace, one
// that does not hold the slot yet because Highbay has not read it since a
// restart, and one whose folder a check helper holds. It then removes that
// check's active marker and scratch, saves the check as unfinished so its
// commit offers the owner's retry, and frees the slot: a dependency check as
// failed, which only the owner retries, and a baseline as interrupted with
// cleanup_confirmed, which only the owner's run_baseline_check starts again
// (admitBaselineCheck). A check the owner had stopped stays stopped (see
// stoppedCheck). A crash between those two steps, or a save that fails
// before its rename, leaves the check unconfirmed, and confirming again
// finishes. Once the save is published, requests saved on the current
// checkout take their next step, which on the check's own checkout waits for
// the owner; a published save whose flush failed does the same and answers
// with a fault that says so (unflushedAdoptionFault). Nothing is stopped or
// signaled.
func (c *ControlPlane) ConfirmCheckStopped(ctx context.Context, p *genhighbay.ConfirmCheckStoppedPayload) error {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return err
	}
	if matched, err := c.confirmTesterCheckStopped(ctx, p.OpID); matched {
		return err
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	_, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.serverCtx.Err() != nil {
		return genhighbay.MakeUnavailable(errors.New("the project server is shutting down"))
	}
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return err
	}
	// The requested check must be the saved one, have read this project
	// folder, and hold the slot.
	check := saved.Dependencies
	dependencies := check != nil && check.State == "cleanup_failed" && check.OpID == p.OpID &&
		c.sameAdoptionWorkspace(check.Target, target)
	baseline := unconfirmedBaseline(saved) && saved.Baseline.OpID == p.OpID &&
		c.sameAdoptionWorkspace(saved.BaselineTarget, target)
	if !dependencies && !baseline {
		if c.checkWorkDir != "" && saved.needsDesignCheck() &&
			c.sameAdoptionWorkspace(saved.BaselineTarget, target) {
			return c.confirmServiceImportStop(ctx, saved, p.OpID)
		}
		return genhighbay.MakeConflict(errors.New(
			"no check with this operation ID waits for confirmation; reload Discover for the current step"))
	}
	if c.activeAdoptionBaseline != p.OpID {
		// Only savedCheckUnread holds the slot instead, until the next pass
		// reads the saved check.
		return genhighbay.MakeConflict(errors.New(
			"Highbay is still reading this check's saved state after a restart; confirm again in a minute"))
	}
	if err := clearConfirmedCheck(filepath.Join(c.checkWorkDir, p.OpID)); err != nil {
		return err
	}
	if dependencies {
		confirmed := *check
		confirmed.State, confirmed.Message = "failed", "The dependency check did not finish on this commit."
		saved.Dependencies = &confirmed
	} else {
		confirmed := *saved.Baseline
		confirmed.FailureReason = new(genhighbay.BaselineFailureReason("cleanup_confirmed"))
		confirmed.Message = new("The baseline tests did not finish on this commit.")
		saved.Baseline = &confirmed
	}
	err = c.cards.saveAdoption(saved)
	if !savePublished(err) {
		return err
	}
	c.activeAdoptionBaseline = ""
	c.work.start(checkWork, func() { c.advanceBriefsAfterCheckoutChange("") })
	if err != nil {
		return unflushedAdoptionFault(ctx, err, "You confirmed the earlier commands stopped. You can continue now. "+
			"A disk error means Highbay may ask you again after this computer restarts.")
	}
	return nil
}

// adoptionDependencyResult returns the recorded check only for its inputs.
func (c *ControlPlane) adoptionDependencyResult(saved savedAdoption, target adoptionTarget) *adoptionDependencies {
	result := saved.Dependencies
	if result != nil && c.sameAdoptionTarget(result.Target, target) && result.Policy == c.moduleFloorPolicy {
		return result
	}
	return nil
}

// retriedByPerson reports whether only the person's retry starts this
// commit's check again because it failed. Discover offers that retry, and
// accepting it clears the record.
func (d *adoptionDependencies) retriedByPerson() bool {
	return d.State == "failed"
}

// failureMessage keeps the held versions visible in the retry step without
// presenting them as a dependency update the owner can start.
func (d *adoptionDependencies) failureMessage() string {
	if d.Block == nil {
		return d.Message
	}
	var message strings.Builder
	message.WriteString(d.Message)
	for _, module := range d.Block.Modules {
		fmt.Fprintf(&message, "\n%s uses %s. Highbay would update it to %s.", module.Module, module.ResolvedVersion, module.Floor)
	}
	return message.String()
}

// validateSavedDependencyCheck checks the saved inputs, the folder identity
// and the metadata each outcome needs. A repair can save a passed check
// without a start time. Only a check that may still hold the slot needs one.
func validateSavedDependencyCheck(check *adoptionDependencies) error {
	switch {
	case !opIDPattern.MatchString(check.OpID):
		return errors.New("saved dependency check has an invalid operation ID")
	case strings.TrimSpace(check.Policy) == "":
		return errors.New("saved dependency check has no policy")
	}
	if err := validateSavedTarget(check.Target); err != nil {
		return fmt.Errorf("saved dependency check has %w", err)
	}
	switch check.State {
	case "checking", "cleanup_failed":
		if check.StartedAt.IsZero() {
			return errors.New("saved dependency check has no start time")
		}
	case "update", "failed":
		if check.State == "update" || check.Block != nil {
			if err := genhighbay.ValidateDependencyFloorBlockValue(check.Block); err != nil {
				return fmt.Errorf("invalid saved dependency update: %w", err)
			}
		}
	case "unreadable_manifest":
		if strings.TrimSpace(check.Message) == "" {
			return errors.New("saved unreadable manifest has no guidance")
		}
	case "passed", "missing_manifest", "stopped":
	default:
		return fmt.Errorf("invalid dependency check state %q", check.State)
	}
	return nil
}

// dependencyRetryTarget identifies the unchanged repository authorized by
// Start when its dependency check is missing, failed or interrupted, on the
// caller's inspection (insp, target) of the checkout. The caller holds the
// card lock and has confirmed that no check is live.
func (c *ControlPlane) dependencyRetryTarget(
	ctx context.Context, insp repoclass.Inspection, target adoptionTarget,
	brief briefRecord, saved savedAdoption,
) (*adoptionTarget, error) {
	if !insp.Class.IsGoa() || !insp.ScanComplete || target.Commit != brief.Delivery.Commit {
		return nil, nil
	}
	if result := c.adoptionDependencyResult(saved, target); result != nil &&
		!result.retriedByPerson() && result.State != "checking" {
		return nil, nil
	}
	if err := c.requireFirstUseRequest(ctx, insp, target, brief.ChangeID); err != nil {
		return nil, err
	}
	if err := c.requireCurrentAdoption(ctx, target); err != nil {
		return nil, err
	}
	return &target, nil
}

// claimAdoptionDependencyCheck saves and starts the check while the caller
// holds the workspace read lock and the card lock, so a request saved in the
// same hold reads as checking from its first response. The commit is rechecked
// immediately before the claim, and again before the result is saved. It
// starts nothing on a checkout the owner stopped a check of, unless resume is
// that stop's operation ID (RetryRepositoryCheck): then the save that records
// the new check removes the stop. The new check's operation is the one the
// owner can stop (StopRepositoryCheck). Like the baseline's start, it starts
// the check only once its save is flushed: a published save whose flush
// failed leaves a checking record no helper holds, which Discover offers to
// check again, and answers with a fault that says so.
func (c *ControlPlane) claimAdoptionDependencyCheck(
	ctx context.Context, insp repoclass.Inspection, target adoptionTarget, resume string,
) error {
	saved, err := c.cards.loadAdoption()
	if err != nil || c.activeAdoptionBaseline != "" {
		return err
	}
	if entry, stopped := c.stoppedCheckOf(saved, target); stopped && entry.OpID != resume {
		return nil
	}
	// A check saved as checking with a free slot stopped with its folder
	// idle: its save failed other than in storage, or startup found its
	// folder idle (resumeDependencyCheck). Its saved request starts it
	// afresh. The owner's retry replaces the check it stopped.
	if result := c.adoptionDependencyResult(saved, target); result != nil && result.State != "checking" && resume == "" {
		return nil
	}
	if err := c.requireBaselineRunner(); err != nil {
		return err
	}
	if err := c.requireCurrentAdoption(ctx, target); err != nil {
		return err
	}
	check := adoptionDependencies{
		Target: target, Policy: c.moduleFloorPolicy, OpID: newOperationID(), StartedAt: time.Now().UTC(), State: "checking",
	}
	saved.Dependencies = &check
	saved.Stopped = c.withoutStoppedCheck(saved.Stopped, target)
	if saved.BaselineTarget.VolumeID == "" && c.sameAdoptionTarget(saved.BaselineTarget, target) {
		// Retain proof on this authorized write only if the existing check
		// still matches its original device, directory and committed module.
		saved.BaselineTarget.VolumeID = target.VolumeID
	}
	if err := c.cards.saveAdoption(saved); err != nil {
		if savePublished(err) {
			return unflushedAdoptionFault(ctx, err, "Highbay did not start the dependency check because of a "+
				"disk error. Start it again from the saved request.")
		}
		return err
	}
	operation, stop := context.WithCancelCause(context.WithoutCancel(ctx))
	c.activeAdoptionBaseline, c.stopActiveCheck = check.OpID, stop
	c.beginRunningCheck(check.OpID, checkStepDependencySource)
	c.work.start(checkWork, func() {
		defer stop(nil)
		if err := c.finishAdoptionDependencyCheck(operation, insp, check); err != nil &&
			!expectedRequestRefusal(err) && !errors.Is(err, context.Canceled) {
			otel.Handle(err)
		}
	})
	return nil
}

// finishAdoptionDependencyCheck resolves the graph without holding storage or
// workspace locks. Only a saved result for the accepted commit can release it.
// The check has no time limit of its own: on first use Go downloads every
// module the design needs, which takes as long as the network does. It runs
// until Go finishes, the owner stops it (ctx), or the server stops.
func (c *ControlPlane) finishAdoptionDependencyCheck(
	ctx context.Context, insp repoclass.Inspection, check adoptionDependencies,
) error {
	defer c.advanceBriefsAfterCheckoutChange(check.Target.Commit)
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.check_design_dependencies")
	operation, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.serverCtx, cancel)
	found, unconfirmed, err := c.runModuleFloorsHelper(operation, insp, check)
	stop()
	cancel()
	endCheckRequestSpan(span, err)
	var kept *checkFilesKept
	needsFreshCheck := errors.As(err, &kept) && kept.cause == nil
	if needsFreshCheck {
		found = kept.result.ModuleFloors
	}
	switch {
	case unconfirmed:
		// Neither the owner's stop nor shutdown stops Go commands nobody
		// could confirm stopped, so this outranks both.
		check.State = "cleanup_failed"
	case err != nil && !needsFreshCheck:
		check.State = "failed"
		check.Message = "Highbay could not run the dependency check on this commit."
	case found.State == "missing_manifest":
		check.State = "missing_manifest"
		check.Message = "Commit go.mod and go.sum for the selected module, then reopen the saved request in Discover."
	case found.State == "unreadable_manifest":
		check.State = "unreadable_manifest"
		check.Message = fmt.Sprintf(
			"Highbay couldn’t read line %d. Commit a fix, then check again.",
			found.ManifestLine,
		)
	case found.State == "go_missing":
		check.State = "failed"
		check.Message = "Highbay could not find Go. Make the project’s Go toolchain available, then retry the dependency check."
	case found.State == "unresolved":
		check.State = "failed"
		check.Message = "Highbay couldn’t load this commit’s Go dependencies. " +
			"Check that Go can load them on the machine running Highbay."
	case found.State == "update":
		check.State, check.Block = "update", found.Block
	default:
		check.State = "passed"
	}
	if needsFreshCheck {
		switch check.State {
		case "passed":
			check.Message = "Go selected compatible design dependencies."
		case "update":
			check.Message = "Go selected versions below Highbay's design requirements."
		case "unreadable_manifest":
			check.Message = fmt.Sprintf("Highbay couldn’t read line %d of go.mod.", found.ManifestLine)
		}
		check.State = "failed"
		check.Message += " " + unverifiedCheckCleanup + " Design needs a fresh dependency check."
	}
	if c.serverCtx.Err() != nil && check.State != "cleanup_failed" && !needsFreshCheck {
		// Startup resumes an interrupted check. A returned verdict whose
		// cleanup could not be verified still needs to reach Discover.
		return c.serverCtx.Err()
	}
	// The owner's stop ends the operation, never the save of its outcome.
	passed, err := c.saveDependencyCheckResult(check)
	if !savePublished(err) && check.State == "cleanup_failed" {
		// The check keeps the slot; saving it is retried until the owner
		// can be asked to confirm. A published save, flushed or not, already
		// asks: the owner's confirmation alone frees the slot, so nothing
		// may act on it later.
		c.work.start(checkWork, func() { c.awaitSavedDependencyCheck(true) })
	}
	if !savePublished(err) {
		return err
	}
	if passed {
		// The passed check still holds the slot, so Discover keeps showing it
		// until its follow-up starts the baseline or releases it. A pass
		// whose save was published but not flushed hands off too, and err
		// reports the flush. A pass the owner's stop replaced was saved as
		// stopped and hands off nothing.
		c.advanceRepositoryBriefs(c.serverCtx, check.Target.Commit, check.OpID)
	}
	return err
}

// saveDependencyCheckResult saves check, the outcome the check reached
// (saveAdoptionDependencyResult). While a save that failed in storage keeps
// the slot, it waits checkRecoveryRetry without a lock and saves the same
// outcome again, reporting each failure. It returns the last save's result
// once a save is published, refused or failed for good, after the first save
// of a cleanup_failed outcome (awaitSavedDependencyCheck retries that one),
// or with the server's error when the server stops. The outcome is the one
// value the check's goroutine already holds; a retry never runs the check
// again.
func (c *ControlPlane) saveDependencyCheckResult(check adoptionDependencies) (passed bool, err error) {
	for {
		passed, err = c.saveAdoptionDependencyResult(check)
		if check.State == "cleanup_failed" || savePublished(err) || !storageFailed(err) {
			return passed, err
		}
		otel.Handle(err)
		if !c.waitCheckRecovery(c.serverCtx) {
			return false, c.serverCtx.Err()
		}
	}
}

// saveAdoptionDependencyResult rechecks the check's saved identity before
// replacing the outcome that Discover and brief delivery read. The outcome
// describes the commit the check read, so it is saved for that commit's
// target wherever the checkout is now: only the follow-up step a pass hands
// the slot to acts on the checkout, and that step starts nothing unless the
// checkout is still the checked commit. Deciding the outcome ends the
// owner's chance to stop the check, under the card lock the stop takes: a
// stop accepted before then saves stopped in place of any verdict the check
// reached since, but never in place of cleanup_failed, whose commands may
// still run whoever ended the check. A published pass keeps the slot for its
// follow-up step, which passed reports: the saved outcome, never a pass the
// stop replaced. A cleanup_failed outcome keeps the slot, even when its save
// fails, until the owner confirms its commands ended, and any other outcome
// keeps it while its save failed in storage (storageFailed), for the caller
// to save again; the workspace reports a failed save meanwhile. Any other end
// releases it: a published outcome other than a pass, invalid saved content
// or a record that names another check. A pass whose save was published but
// not flushed (unflushedSaveError, returned as is) keeps the slot like a
// saved one.
func (c *ControlPlane) saveAdoptionDependencyResult(check adoptionDependencies) (passed bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.activeAdoptionBaseline != check.OpID {
		return false, errors.New("the design dependency check lost its active operation")
	}
	c.stopActiveCheck = nil
	// check is the outcome this save decides, a stop included, so the slot
	// follows what was saved. While the check keeps the slot for its result,
	// the workspace shows whether that result is saved yet.
	defer func() {
		switch {
		case check.State == "cleanup_failed" || !savePublished(err) && storageFailed(err):
			c.recordCheckResultSave(check.OpID, err)
		case savePublished(err) && check.State == "passed":
			c.endRunningCheck(check.OpID)
			passed = true
		default:
			c.endRunningCheck(check.OpID)
			c.activeAdoptionBaseline = ""
		}
	}()
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return false, err
	}
	if entry, stopped := c.stoppedCheckOf(saved, check.Target); stopped && entry.OpID == check.OpID &&
		check.State != "cleanup_failed" {
		check.State, check.Block, check.Message = "stopped", nil, ""
	}
	current := c.adoptionDependencyResult(saved, check.Target)
	if current == nil || current.OpID != check.OpID {
		return false, errors.New("the design dependency check lost its saved operation")
	}
	saved.Dependencies = &check
	return false, c.cards.saveAdoption(saved)
}

// resumeDependencyCheck settles the dependency check an earlier run of the
// server saved, before this run admits any repository check, so a check whose
// Go commands may still run keeps every other check waiting; see
// settleSavedDependencyCheck. When that first pass leaves the check
// unsettled, the one wait loop takes over.
func (c *ControlPlane) resumeDependencyCheck() {
	if c.checkWorkDir == "" {
		return
	}
	settled, err := c.settleSavedDependencyCheck()
	if err != nil {
		otel.Handle(err)
	}
	if !settled {
		failed := err != nil
		c.work.start(checkWork, func() { c.awaitSavedDependencyCheck(failed) })
	}
}

// awaitSavedDependencyCheck repeats settleSavedDependencyCheck, the one owner
// of the saved check's recovery, until the check is settled or the server
// stops. It waits heldCheckPollInterval while a helper holds the check's
// folder and checkRecoveryRetry after a failed read or save; failed says how
// the pass before the loop ended. Every failure is reported. The wait only
// observes the folder and never signals the helper, and no lock is held
// between passes.
func (c *ControlPlane) awaitSavedDependencyCheck(failed bool) {
	for {
		wait := heldCheckPollInterval
		if failed {
			wait = c.checkRecoveryRetry()
		}
		timer := time.NewTimer(wait)
		select {
		case <-c.serverCtx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		settled, err := c.settleSavedDependencyCheck()
		if err != nil {
			otel.Handle(err)
		}
		if settled {
			return
		}
		failed = err != nil
	}
}

// settleSavedDependencyCheck reads the saved dependency and baseline checks,
// whatever commit they checked, and settles the check slot for them under the
// workspace read lock and the card lock. It reports false, keeping the slot,
// while a check is not settled:
//   - The saved adoption cannot be read: a free slot gets savedCheckUnread,
//     so no check starts beside the saved one's commands.
//   - A helper still holds a check saved as running (checking for the
//     dependency check): the slot is its op.
//   - Saving a check as cleanup_failed was refused before the save was
//     published: the slot is its op.
//
// Otherwise it reports true:
//   - A cleanup_failed check holds the slot until the owner confirms.
//   - A check saved as running whose folder keeps its active marker or
//     cannot be read is saved as cleanup_failed and holds the slot, also
//     when that published save could not be flushed: the owner can confirm
//     it from then on, so no later pass may act on the slot.
//   - A baseline saved as running whose folder is idle shows as interrupted.
//     A later pass that found its helper holding the folder frees the slot,
//     and the requests on the current checkout take their turn.
//   - A check saved as checking whose folder is idle is left to its saved
//     requests. At startup they take their turn as startup resumes them; a
//     later pass hands the slot to the next step on the check's commit, which
//     starts the check afresh, and then to the requests on the current
//     checkout if that is another commit.
//   - With no check to wait for, a later pass frees the slot and the requests
//     on the current checkout take their turn.
//
// When startup could not read the saved adoption, the pass that first reads
// it also resumes the deferred import scan, once. err joins every failure it
// met, including a folder read's failure or the marker's description when the
// save succeeded, for the caller to report.
func (c *ControlPlane) settleSavedDependencyCheck() (settled bool, err error) {
	c.workspaceMu.RLock()
	c.mu.Lock()
	before := c.activeAdoptionBaseline
	saved, err := c.cards.loadAdoption()
	if err != nil {
		if before == "" {
			c.activeAdoptionBaseline = savedCheckUnread
		}
		c.mu.Unlock()
		c.workspaceMu.RUnlock()
		return false, fmt.Errorf("read the saved dependency check: %w", err)
	}
	var idle *adoptionDependencies
	freed := false
	check := saved.Dependencies
	// The dependency check and the baseline share the slot, so at most one of
	// them ran last; a record saved as running can still be older, left by a
	// check whose result save was refused.
	var checkState, baselineState checkOperationState
	if check != nil && check.State == "checking" {
		checkState, err = readCheckOperation(filepath.Join(c.checkWorkDir, check.OpID))
	}
	baseline := saved.Baseline
	if baseline != nil && baseline.State == "running" {
		var readErr error
		baselineState, readErr = readCheckOperation(filepath.Join(c.checkWorkDir, baseline.OpID))
		err = errors.Join(err, readErr)
	}
	importGeneration, importHeld, importErr := c.readServiceImportGeneration(saved)
	err = errors.Join(err, importErr)
	switch {
	case check != nil && check.State == "cleanup_failed":
		c.activeAdoptionBaseline = check.OpID
		settled = true
	case unconfirmedBaseline(saved):
		c.activeAdoptionBaseline = baseline.OpID
		settled = true
	case importGeneration != nil || importHeld || importErr != nil:
		c.activeAdoptionBaseline = baseline.OpID
		settled = true
	case checkState == checkOperationHeld:
		c.activeAdoptionBaseline = check.OpID
	case baselineState == checkOperationHeld:
		c.activeAdoptionBaseline = baseline.OpID
	case checkState == checkOperationUnconfirmed:
		saveErr := c.saveUnconfirmedDependencyCheck(saved, *check)
		settled, err = savePublished(saveErr), errors.Join(err, saveErr)
	case baselineState == checkOperationUnconfirmed:
		saveErr := c.saveUnconfirmedBaseline(saved)
		settled, err = savePublished(saveErr), errors.Join(err, saveErr)
	case check != nil && check.State == "checking":
		// Its folder is idle. The error, if any, says only that scratch
		// remains.
		settled = true
		if before != "" {
			// The slot passes to the check's next step, which frees it.
			c.activeAdoptionBaseline = check.OpID
			idle = check
		}
	default:
		settled = true
		if before != "" {
			c.activeAdoptionBaseline, freed = "", true
		}
	}
	c.mu.Unlock()
	c.workspaceMu.RUnlock()
	if before == savedCheckUnread {
		if importsErr := c.resumeAdoptionImports(); importsErr != nil && !expectedRequestRefusal(importsErr) {
			err = errors.Join(err, importsErr)
		}
	}
	switch {
	case idle != nil:
		c.advanceRepositoryBriefs(c.serverCtx, idle.Target.Commit, idle.OpID)
		c.advanceBriefsAfterCheckoutChange(idle.Target.Commit)
	case freed:
		c.advanceBriefsAfterCheckoutChange("")
	}
	return settled, err
}

// saveUnconfirmedDependencyCheck saves check, the one saved as checking in
// saved, as cleanup_failed, and keeps the slot for it even when the save
// fails, which the workspace then reports (recordCheckResultSave). The caller
// holds the card lock and found the check's folder keeping its active marker,
// or unreadable, with no helper holding it.
func (c *ControlPlane) saveUnconfirmedDependencyCheck(saved savedAdoption, check adoptionDependencies) error {
	check.State = "cleanup_failed"
	saved.Dependencies = &check
	c.activeAdoptionBaseline = check.OpID
	err := c.cards.saveAdoption(saved)
	c.recordCheckResultSave(check.OpID, err)
	return err
}

// saveUnconfirmedBaseline saves the baseline saved as running in saved as
// interrupted with cleanup_failed, and keeps the slot for it even when the
// save fails, which the workspace then reports (recordCheckResultSave). The
// caller holds the card lock and found the baseline's folder keeping its
// active marker, or unreadable, with no helper holding it.
func (c *ControlPlane) saveUnconfirmedBaseline(saved savedAdoption) error {
	unconfirmed := *saved.Baseline
	unconfirmed.State, unconfirmed.FailureReason = "interrupted", new(genhighbay.BaselineFailureReason("cleanup_failed"))
	message, _ := stopUnconfirmed(errCheckCommandsMayRun, "baseline check")
	unconfirmed.Message = &message
	saved.Baseline = &unconfirmed
	c.activeAdoptionBaseline = unconfirmed.OpID
	err := c.cards.saveAdoption(saved)
	c.recordCheckResultSave(unconfirmed.OpID, err)
	return err
}

// unconfirmedBaseline reports whether the saved baseline ended without
// Highbay confirming that its Go commands exited. It holds the check slot
// until the owner confirms they ended (confirm_check_stopped).
func unconfirmedBaseline(saved savedAdoption) bool {
	baseline := saved.Baseline
	return baseline != nil && baseline.FailureReason != nil && *baseline.FailureReason == "cleanup_failed"
}

// checkRecoveryRetry is how long a saved check that keeps the slot waits
// before reading again after a failed read or save: retryAfterFailure, or
// the shorter dependencyRecoveryRetry a test sets.
func (c *ControlPlane) checkRecoveryRetry() time.Duration {
	return cmp.Or(c.dependencyRecoveryRetry, retryAfterFailure)
}

// waitCheckRecovery waits checkRecoveryRetry before a check's next try to save
// its result. The caller holds no lock. It reports false, at once, when ctx
// ends first: the server's context, or an operation's own when its owner can
// end the retry.
func (c *ControlPlane) waitCheckRecovery(ctx context.Context) bool {
	timer := time.NewTimer(c.checkRecoveryRetry())
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// runModuleFloorsHelper runs check in a check helper, in the operation folder
// named by check.OpID, so its Go commands stop with the operation even when
// this server dies. The helper reads the commit the check saved, in the Git
// repository that contains the checkout's verified folder. unconfirmed
// reports that, once the helper exited, the folder still says the check's Go
// commands may be running: the helper could not confirm they stopped, or it
// ended without saying.
func (c *ControlPlane) runModuleFloorsHelper(
	ctx context.Context, insp repoclass.Inspection, check adoptionDependencies,
) (_ *moduleFloorsOutcome, unconfirmed bool, retErr error) {
	op := &checkOperation{id: check.OpID, dir: filepath.Join(c.checkWorkDir, check.OpID), grantFD: -1, workspaceFD: -1}
	lock, err := lockNewOperationDir(op.dir)
	if err != nil {
		return nil, false, err
	}
	if err := op.prepareScratch(lock, ""); err != nil {
		return nil, false, errors.Join(err, discardUnstartedCheck(lock))
	}
	if err := c.openCheckedRepository(op, insp, check.Target); err != nil {
		return nil, false, errors.Join(err, op.closeLive(), discardUnstartedCheck(lock))
	}
	defer func() { retErr = errors.Join(retErr, op.closeLive()) }()
	spec := checkHelperSpec{
		Tool: checkToolModuleFloors, OpID: op.id, Dir: op.dir,
		GrantRoot: op.grantRoot, WorkspaceRel: op.workspaceRel,
		WorkspaceDev: op.workspaceID.dev, WorkspaceIno: op.workspaceID.ino,
		Commit: string(check.Target.Commit), TraceContext: map[string]string{},
	}
	propagation.TraceContext{}.Inject(ctx, propagation.MapCarrier(spec.TraceContext))
	c.observeCheckProgress(check.OpID, checkHelperProgress{Step: checkStepDependencies})
	result, err := c.startCheckHelper(ctx, spec, lock, op)
	if op.keepScratch {
		return nil, true, err
	}
	return result.ModuleFloors, false, err
}

// openCheckedRepository holds insp's Git repository as op's grant and the
// checkout's folder, at insp.ModulePrefix inside it, as op's workspace. The
// folder must be the one target saved, so the repository is the one that
// contains it even if a path was replaced since the checkout was inspected.
func (c *ControlPlane) openCheckedRepository(
	op *checkOperation, insp repoclass.Inspection, target adoptionTarget,
) error {
	root, err := c.openBoundAdoptionRoot(target)
	if err != nil {
		return err
	}
	dev, ino, _, err := statWorkspaceRoot(root)
	if err := errors.Join(err, root.Close()); err != nil {
		return err
	}
	if err := op.openExportedSliceTree(insp.GitRoot, insp.ModulePrefix); err != nil {
		return err
	}
	if op.workspaceID != (fileID{dev: dev, ino: ino}) {
		return genhighbay.MakeUnprocessable(fmt.Errorf("the selected workspace changed: %w", ErrWorkspaceReplaced))
	}
	return nil
}

// checkModuleFloors is the check helper's dependency check. It reads the
// module at op.workspaceRel in commit of the Git repository held as the grant
// and checks its committed dependency graph against Highbay's minimums with
// an evaluator of its own under the operation's scratch. The active marker is
// saved before Go starts and removed only once every Go command the check
// started is confirmed stopped; otherwise the check's files and the marker
// stay, and the server reads that from the folder.
func (op *checkOperation) checkModuleFloors(ctx context.Context, commit string) (*moduleFloorsOutcome, error) {
	// Git reads the repository through the directory the server verified,
	// never through a path that could since name another repository.
	if err := unix.Fchdir(op.grantFD); err != nil {
		return nil, op.finish(fmt.Errorf("enter the checked repository: %w", err))
	}
	if err := op.evidenceFiles.WriteFile(activeCheckFile, nil, 0o600); err != nil {
		return nil, op.finish(err)
	}
	if err := op.evidenceLock.Sync(); err != nil {
		return nil, op.finish(err)
	}
	prefix := op.workspaceRel
	if prefix == "." {
		prefix = ""
	}
	ev := designeval.NewEvaluatorInDir(op.workPath("eval"))
	block, err := committedModuleFloors(ctx, ev, ".", prefix, commit)
	closeErr := ev.Close()
	if goCommandsMayRun(err) {
		op.keepScratch = true
		return nil, op.finish(err)
	}
	if cause := context.Cause(ctx); cause != nil {
		return nil, op.finish(errors.Join(fmt.Errorf("the dependency check stopped before it finished: %w", cause), closeErr))
	}
	if closeErr != nil {
		return nil, op.finish(closeErr)
	}
	if err := op.complete(); err != nil {
		return nil, err
	}
	var manifest *designeval.ModuleManifestParseError
	switch {
	case errors.Is(err, errCommittedModuleManifestMissing):
		return &moduleFloorsOutcome{State: "missing_manifest"}, nil
	case errors.As(err, &manifest):
		return &moduleFloorsOutcome{State: "unreadable_manifest", ManifestLine: manifest.Line}, nil
	case errors.Is(err, exec.ErrNotFound):
		return &moduleFloorsOutcome{State: "go_missing"}, nil
	case err != nil:
		return &moduleFloorsOutcome{State: "unresolved"}, nil
	case block != nil:
		return &moduleFloorsOutcome{State: "update", Block: block}, nil
	}
	return &moduleFloorsOutcome{State: "passed"}, nil
}

// validate requires a line only for a parse failure and version rows only
// for an update.
func (o *moduleFloorsOutcome) validate() error {
	if o.ManifestLine < 0 || (o.ManifestLine > 0) != (o.State == "unreadable_manifest") {
		return errors.New("the dependency check reported an invalid manifest line")
	}
	switch o.State {
	case "update":
		if o.Block == nil {
			return errors.New("the dependency check reported an update without the requirements to change")
		}
		return genhighbay.ValidateDependencyFloorBlockValue(o.Block)
	case "passed", "missing_manifest", "unreadable_manifest", "go_missing", "unresolved":
		if o.Block == nil {
			return nil
		}
	}
	return fmt.Errorf("the check helper did not return a valid dependency check outcome %q", o.State)
}
