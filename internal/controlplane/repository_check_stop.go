// This file stops the first-use repository check the owner sees running in
// Discover, and starts it again when the owner restarts it.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// Check names the first-use checks the owner can stop.
const (
	// stoppedDependencies is the design dependency check.
	stoppedDependencies = "dependencies"
	// stoppedBaseline is the baseline check.
	stoppedBaseline = "baseline"
)

// stoppedCheck is the project owner's decision to stop one first-use check
// on one checkout. It is saved before Highbay signals the check and outlives
// the check's own record, which a check of another commit can replace. While
// it is saved, neither a restart nor a saved request starts a check on that
// checkout: only the owner's retry_repository_check with OpID does, and it
// removes the entry in the same save that records the new check. Each
// checkout has at most one entry. An entry never holds the check slot: the
// stopped check's operation holds it until its commands end.
type stoppedCheck struct {
	// Target is the checkout the stopped check read, from its own record.
	Target adoptionTarget `json:"target"`
	// Check is stoppedDependencies or stoppedBaseline.
	Check string `json:"check"`
	// OpID names the stopped check's operation.
	OpID string `json:"op_id"`
}

// errCheckStoppedByOwner is the cause a check's context carries once the
// owner stopped it.
var errCheckStoppedByOwner = errors.New("the project owner stopped the check")

// baselineStoppedMessage is the saved message of a baseline the owner
// stopped. It names the owner's action, not whether the tests' commands have
// ended: a baseline that could not confirm that saves cleanup_failed instead.
const baselineStoppedMessage = "You stopped this baseline check. Restart it to test the same commit."

// unfollowedCheckMessage explains why the current server cannot stop a check
// whose earlier helper still holds its files.
const unfollowedCheckMessage = "Highbay can't stop this check: it started before this Highbay server started, " +
	"and this server can't reach its commands. Discover will update once the check's files are released."

// unsavedCheckMessage refuses Stop for a check whose result this server keeps
// trying to save. Whether its commands ended is the saved result's to say.
const unsavedCheckMessage = "You can't stop this check while Highbay retries saving its result."

// StopRepositoryCheck stops the running first-use check named by p.OpID: the
// design dependency check or the baseline check. Under the card lock it saves
// the owner's decision for the checkout the check's own record names, then
// signals the check. The check keeps the slot until its commands return, so
// no other check overlaps them. A check that finished, is already stopping,
// or was replaced by another one is refused as a conflict. A running check
// an earlier server started, and one whose result this server keeps trying
// to save, each have their own refusal. A save that fails
// before its rename signals nothing; one whose rename published the stop
// signals the check as usual and answers with a fault that says so
// (unflushedAdoptionFault).
func (c *ControlPlane) StopRepositoryCheck(ctx context.Context, p *genhighbay.StopRepositoryCheckPayload) error {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.serverCtx.Err() != nil {
		return genhighbay.MakeUnavailable(errors.New("the project server is shutting down"))
	}
	notRunning := genhighbay.MakeConflict(errors.New(
		"This check is no longer running: it finished, is already stopping, or another check replaced it."))
	if !c.canStopRepositoryCheck(p.OpID) {
		if c.activeAdoptionBaseline != p.OpID {
			return notRunning
		}
		if c.runningCheck.Load().unsavedResult(p.OpID) != nil {
			return genhighbay.MakeConflict(errors.New(unsavedCheckMessage))
		}
		return c.unfollowedStopRefusal(p.OpID, notRunning)
	}
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return err
	}
	// unflushed is the answer when the stop is published but not flushed.
	var (
		entry     stoppedCheck
		unflushed string
	)
	switch {
	case saved.Dependencies != nil && saved.Dependencies.OpID == p.OpID:
		entry = stoppedCheck{Target: saved.Dependencies.Target, Check: stoppedDependencies, OpID: p.OpID}
		unflushed = "Highbay is stopping the dependency check. A disk error means a saved request may start it " +
			"again after this computer restarts."
	case saved.Baseline != nil && saved.Baseline.OpID == p.OpID:
		entry = stoppedCheck{Target: saved.BaselineTarget, Check: stoppedBaseline, OpID: p.OpID}
		unflushed = "Highbay is stopping the baseline tests. A disk error means a saved request may start them " +
			"again after this computer restarts."
	default:
		return notRunning
	}
	saved.Stopped = append(c.withoutStoppedCheck(saved.Stopped, entry.Target), entry)
	err = c.cards.saveAdoption(saved)
	if !savePublished(err) {
		return err
	}
	c.stopActiveCheck(errCheckStoppedByOwner)
	c.stopActiveCheck = nil
	if err != nil {
		return unflushedAdoptionFault(ctx, err, unflushed)
	}
	return nil
}

// RetryRepositoryCheck starts again the check the owner stopped on the
// checked-out commit, named by the stopped check's operation ID. It holds the
// workspace read lock across the inspection and the start, and the card
// lock. It refuses an operation ID that is not the checkout's saved stopped
// check, as from a stale page after a later stop, and any start while a
// check holds the slot, including one that waits for the owner's
// confirmation. The new check goes through the same start as the first one:
// the dependency check's claim or the baseline's admission, which removes
// the entry in the save that records the new check, and only then.
func (c *ControlPlane) RetryRepositoryCheck(ctx context.Context, p *genhighbay.RetryRepositoryCheckPayload) error {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return err
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	insp, target, err := c.inspectBaselineCheck(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return err
	}
	entry, stopped := c.stoppedCheckOf(saved, target)
	if !stopped || entry.OpID != p.OpID {
		return genhighbay.MakeConflict(errors.New(
			"The checked-out commit has no stopped check with this operation ID. Reload Discover for the current step."))
	}
	if c.activeAdoptionBaseline != "" {
		return genhighbay.MakeConflict(errors.New(
			"Another repository check is still running; restart this one when it finishes."))
	}
	if entry.Check == stoppedBaseline {
		_, err := c.admitBaselineCheck(ctx, insp, target, target.Commit, true, entry.OpID)
		return err
	}
	if err := c.requireFirstUseCheck(ctx, insp, target); err != nil {
		return err
	}
	// The checkout's own step keeps blockers ahead of the restart, as they
	// are ahead of a saved request's first check.
	if c.adoptionForDesign(insp, target, saved, "").NextAction != "restart_check" {
		return genhighbay.MakeUnprocessable(errors.New("resolve the repository setup shown in Discover before restarting this check"))
	}
	return c.claimAdoptionDependencyCheck(ctx, insp, target, entry.OpID)
}

// unflushedAdoptionFault is the answer to an owner's call whose adoption save
// published the new state but could not flush it (unflushedSaveError).
// message says, in the owner's words, what took effect or did not start,
// what a restart of the computer before the next save can undo, and what to
// do next. err, which names the cards folder, goes only to the call's span
// and the error handler.
func unflushedAdoptionFault(ctx context.Context, err error, message string) error {
	span := trace.SpanFromContext(ctx)
	span.RecordError(err)
	span.SetStatus(codes.Error, message)
	otel.Handle(fmt.Errorf("flush the saved repository setup: %w", err))
	return goa.Fault("%s", message)
}

// validateStoppedChecks checks the saved stops before a gate compares their
// operation IDs or a restart selects their checkout: an entry without a valid
// ID would match a start that names no stop and lift the stop unasked.
func validateStoppedChecks(entries []stoppedCheck) error {
	for _, entry := range entries {
		switch {
		case !opIDPattern.MatchString(entry.OpID):
			return errors.New("saved stop has an invalid operation ID")
		case entry.Check != stoppedDependencies && entry.Check != stoppedBaseline:
			return fmt.Errorf("saved stop names an unknown check %q", entry.Check)
		}
		if err := validateSavedTarget(entry.Target); err != nil {
			return fmt.Errorf("saved stop has %w", err)
		}
	}
	return nil
}

// stoppedCheckSubject names, in the owner's words, the check the owner
// stopped when that stop is the checkout's own step, from the checkout's
// readiness: while the stop still finishes and once it has. Every request
// saved on that commit waits for the owner's restart of that check. It
// returns "" when no stop is the step, also while repository blockers or a
// check to confirm come first.
func stoppedCheckSubject(adoption *genhighbay.WorkspaceAdoption) string {
	dependencies := adoption.DependencyCheck
	switch checkoutSetupStep(adoption) {
	case "checking_design_dependencies":
		if dependencies != nil && dependencies.State == "stopping" {
			return "the dependency check"
		}
	case "wait_for_baseline":
		if adoption.Baseline != nil && adoption.Baseline.State == "stopping" {
			return "the tests"
		}
	case "restart_check":
		if dependencies != nil && dependencies.State == "stopped" {
			return "the dependency check"
		}
		return "the tests"
	}
	return ""
}

// repairRefusal refuses a test repair on the stopped checkout before any Go
// command starts: the repair would resolve the commit's dependencies, the work
// the stop ended. next is the step Discover shows the owner: restart_check, or
// resolve_findings while a project blocker hides the restart. A check that
// still holds the slot refuses the repair before this.
func (entry stoppedCheck) repairRefusal(next genhighbay.WorkspaceNextAction) error {
	check := "the dependency check"
	if entry.Check == stoppedBaseline {
		check = "the tests"
	}
	if next == "restart_check" {
		return genhighbay.MakeUnprocessable(fmt.Errorf("restart %s in Discover before starting a test repair", check))
	}
	return genhighbay.MakeUnprocessable(fmt.Errorf(
		"resolve the repository setup shown in Discover, then restart %s before starting a test repair", check))
}

// stoppedCheckOf returns the owner's saved stop for the checkout target.
func (c *ControlPlane) stoppedCheckOf(saved savedAdoption, target adoptionTarget) (stoppedCheck, bool) {
	i := slices.IndexFunc(saved.Stopped, func(entry stoppedCheck) bool {
		return c.sameAdoptionTarget(entry.Target, target)
	})
	if i < 0 {
		return stoppedCheck{}, false
	}
	return saved.Stopped[i], true
}

// withoutStoppedCheck returns a copy of entries without the one for target,
// so a checkout keeps at most one entry.
func (c *ControlPlane) withoutStoppedCheck(entries []stoppedCheck, target adoptionTarget) []stoppedCheck {
	return slices.DeleteFunc(slices.Clone(entries), func(entry stoppedCheck) bool {
		return c.sameAdoptionTarget(entry.Target, target)
	})
}

// canStopRepositoryCheck reports whether this server holds the cancel handle
// for the operation. The workspace and Stop use this under the card lock.
func (c *ControlPlane) canStopRepositoryCheck(opID string) bool {
	return c.activeAdoptionBaseline == opID && c.stopActiveCheck != nil
}

// unfollowedStopRefusal names an earlier server's check only when its saved
// record is still running and no stop has reached it. The caller holds mu.
func (c *ControlPlane) unfollowedStopRefusal(opID string, notRunning error) error {
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return err
	}
	stopped := slices.ContainsFunc(saved.Stopped, func(entry stoppedCheck) bool { return entry.OpID == opID })
	baseline, dependencies := saved.Baseline, saved.Dependencies
	runningBaseline := baseline != nil && baseline.OpID == opID && baseline.State == "running"
	runningDependencies := dependencies != nil && dependencies.OpID == opID && dependencies.State == "checking"
	if !stopped && (runningBaseline || runningDependencies) {
		return genhighbay.MakeConflict(errors.New(unfollowedCheckMessage))
	}
	return notRunning
}
