// This file owns the Tester copy's saved check admission and recovery.
package controlplane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// testerCheckOperation binds one report check, or one preparation of the
// required tests before the first report, to the operation that owns the
// project's Tester copy. A newer report, target or build never replaces the
// operation while its process cleanup is unconfirmed.
type testerCheckOperation struct {
	// ID names the private directory holding the operation lock and marker.
	ID string `json:"id"`
	// BuildNumber is the numbered build the owner sees in the recovery notice.
	BuildNumber int `json:"build_number"`
	// Report identifies the verdict this judgment could publish. Report 0
	// marks a preparation of the required tests before the first report.
	Report reportIdentity `json:"report"`
	// Attempt is the assignment's attempt on Report.Target that a
	// preparation ran for (testWriterAssignment.Attempt); 0 for a report
	// check. With Report it names exactly one preparation.
	Attempt int `json:"attempt,omitzero"`
	// StartedAt is when the server admitted the operation, before any commands.
	StartedAt time.Time `json:"started_at"`
	// Confirmed records the owner's decision before any marker is removed.
	// The operation remains discoverable until cleanup is durable.
	Confirmed bool `json:"confirmed,omitempty"`
}

// testerCheckReading is what one request learned about the saved Tester
// check operation. Every view the request renders (the paused check notice,
// the build's tests and the Tester's result) uses the same reading, so they
// agree on who acts next.
type testerCheckReading struct {
	// op is the saved operation, nil when none is saved.
	op *testerCheckOperation
	// status is op's folder as testerCheckState read it. It is read only
	// when op is set and a view needs it (readTesterCheck).
	status checkOperationState
}

// testerNext is who takes the next step on a stopped test check and the
// step itself, as GetBuild and the Tester's result report them.
type testerNext struct {
	// actor is the TestsCouldNotRun next_actor value: user, highbay or
	// test_writer.
	actor string
	// step is the sentence the views page and the Tester read.
	step string
	// preparation is the typed repair and next action of a preparation that
	// failed before the first report, nil for a report's check.
	preparation *genhighbay.TestPreparationRecovery
}

// The TestsCouldNotRun next_actor values testerCheckReading.next returns.
const (
	// nextActorUser: the user takes the step.
	nextActorUser = "user"
	// nextActorHighbay: Highbay still holds the earlier check's files.
	nextActorHighbay = "highbay"
	// nextActorTestWriter: Highbay gave the Tester its assignment again.
	nextActorTestWriter = "test_writer"
)

// errTesterCheckHeld tells a caller recovery owns the Tester copy.
var errTesterCheckHeld = errors.New("the project owner must confirm the earlier test check stopped")

// validate checks the operation before a project build record can supply work.
func (op *testerCheckOperation) validate() error {
	if op == nil {
		return nil
	}
	if !opIDPattern.MatchString(op.ID) || op.BuildNumber < 1 || op.StartedAt.IsZero() ||
		op.Report.ChangeID == "" || op.Report.Revision == "" || op.Report.StartedAt.IsZero() || op.Report.Report < 0 ||
		op.Attempt < 0 || op.Attempt > 0 && op.Report.Report > 0 ||
		op.Report.Report == 0 && op.Report.Target == "" {
		return errors.New("the project has an invalid Tester check operation")
	}
	return nil
}

// testerCheckDir locates the operation in the existing project check work.
func (c *ControlPlane) testerCheckDir(id string) string {
	return filepath.Join(c.cards.dir, checkWorkFolder, id)
}

// testerCheckState reads the saved operation's lock and marker without
// cleaning its files. Only the runner or an owner confirmation does that.
func (c *ControlPlane) testerCheckState(op *testerCheckOperation) (checkOperationState, error) {
	if op == nil {
		return checkOperationIdle, nil
	}
	lock, held, err := openCheckOperation(c.testerCheckDir(op.ID), unix.LOCK_SH)
	switch {
	case held:
		return checkOperationHeld, err
	case err != nil:
		return checkOperationUnconfirmed, err
	case lock == nil:
		return checkOperationIdle, nil
	}
	active, err := activeCheckEvidence(lock)
	err = errors.Join(err, releaseCheckLock(lock))
	if active || err != nil {
		return checkOperationUnconfirmed, err
	}
	return checkOperationIdle, nil
}

// startTesterCheck saves a new operation and active marker before each check,
// including a retry of the same report. An owner confirmation requires a
// fresh report even after cleanup. The caller holds workingCopyTurn and keeps
// the returned lock through the judgment.
func (c *ControlPlane) startTesterCheck(
	ctx context.Context, id reportIdentity, buildNumber int,
) (*testerCheckOperation, *os.File, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil || state.Current == nil || reportIdentityOf(*state.Current) != id ||
		!c.usableBuild(*state.Current) || state.Current.TestWriter.State != testsReported {
		return nil, nil, err
	}
	provenance, found, err := c.cards.loadMadeFrom()
	if err != nil || found && buildDropped(provenance, *state.Current) {
		return nil, nil, err
	}
	previous := state.TesterCheck
	if previous != nil && previous.Confirmed {
		return nil, nil, errTesterCheckHeld
	}
	switch status, err := c.testerCheckState(previous); status {
	case checkOperationHeld:
		return nil, nil, errors.Join(errors.New("the earlier test check's files are in use"), err)
	case checkOperationUnconfirmed:
		return nil, nil, errors.Join(errTesterCheckHeld, err)
	}
	op := &testerCheckOperation{ID: newOperationID(), BuildNumber: buildNumber, Report: id, StartedAt: time.Now().UTC()}
	lock, err := c.saveTesterOperation(ctx, state, op)
	if err != nil {
		return nil, nil, err
	}
	return op, lock, nil
}

// saveTesterOperation saves op as the project's Tester operation, then
// creates its folder with the lock and the active marker, all durable before
// the operation runs a command. The caller holds c.mu and keeps the returned
// lock while the operation runs.
func (c *ControlPlane) saveTesterOperation(
	ctx context.Context, state projectBuilds, op *testerCheckOperation,
) (*os.File, error) {
	state.TesterCheck = op
	if err := c.cards.commitProjectBuilds(ctx, state); err != nil {
		return nil, err
	}
	dir := c.testerCheckDir(op.ID)
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, err
	}
	lock, err := lockNewOperationDir(dir)
	if err != nil {
		return nil, err
	}
	root, err := openCheckEvidence(lock)
	if err == nil {
		err = errors.Join(root.WriteFile(activeCheckFile, nil, 0o600), root.Close())
	}
	if err == nil {
		err = errors.Join(c.cards.syncBuildDir(lock), syncDir(parent), c.cards.syncBuildRecord())
	}
	if err != nil {
		return nil, errors.Join(err, c.cards.clearTesterCheckEvidence(lock), releaseCheckLock(lock))
	}
	return lock, nil
}

// readTesterCheck reads op's lock and marker once for a request. A read
// error leaves the operation unconfirmed, as testerCheckState reports it, so
// recovery stays available; the error goes on the request's span.
func (c *ControlPlane) readTesterCheck(ctx context.Context, op *testerCheckOperation) testerCheckReading {
	status, err := c.testerCheckState(op)
	if err != nil {
		trace.SpanFromContext(ctx).RecordError(err)
	}
	return testerCheckReading{op: op, status: status}
}

// readTesterStep reads op only for a could_not_run verdict under an
// unconfirmed operation, the one case where next depends on op's folder.
// A request that shows no paused check notice calls it instead of
// readTesterCheck.
func (c *ControlPlane) readTesterStep(ctx context.Context, build buildFile, op *testerCheckOperation) testerCheckReading {
	if op == nil || op.Confirmed || build.TestWriter.State != testsCouldNotRun {
		return testerCheckReading{op: op}
	}
	return c.readTesterCheck(ctx, op)
}

// readTesterAssignmentCheck reads state.TesterCheck once when a ready build
// has an unconfirmed saved operation that could hold an actionable Tester
// assignment's working copy. Callers that already called readTesterCheck
// pass that reading directly instead of calling this helper.
func (c *ControlPlane) readTesterAssignmentCheck(
	ctx context.Context, state projectBuilds,
) testerCheckReading {
	op := state.TesterCheck
	if op == nil || op.Confirmed || state.Current == nil ||
		state.Current.TargetSetup.State != "ready" || state.copyUpdate(testerCopySlot) != nil ||
		!testerBuildUsesWriter(*state.Current, c.storedEvaluator()) ||
		!(testerCycleSnapshot{state: state.Current.TestWriter.State}).work("").carriesAssignment() {
		return testerCheckReading{op: op}
	}
	return c.readTesterCheck(ctx, op)
}

// recovery reports the operation awaiting confirmation or durable cleanup.
// A failed verdict write cannot hide the recovery action.
// Its confirmation is testerConfirmationEffect against current, the open
// build, so the notice says what confirming does now.
func (r testerCheckReading) recovery(current *buildFile) *genhighbay.TesterCheckRecovery {
	op := r.op
	if op == nil || r.status != checkOperationUnconfirmed && !op.Confirmed {
		return nil
	}
	return &genhighbay.TesterCheckRecovery{
		OpID: op.ID, BuildNumber: op.BuildNumber, ReportNumber: op.Report.Report,
		StartedAt: op.StartedAt.Format(time.RFC3339Nano), Confirmation: testerConfirmationEffect(op, current),
	}
}

// next is the one owner of who acts next on build's test check while
// verdictState is could_not_run. While a saved operation holds the Tester's
// working copy, its state decides, as admission does: a confirmed or an
// unconfirmed operation refuses every report, whichever report it checked
// (checkTesterReportAdmission, ReportTestsFinished), and a held one refuses
// confirmation (confirmTesterCheckStopped). A reissued assignment is the
// Tester's to act on. Otherwise the step the verdict saved applies, and it
// is always the user's: confirming, fixing the project or building again,
// with or without asking the Tester to report again. A preparation that
// failed before the first report has its own derivation (preparationNext).
func (r testerCheckReading) next(build buildFile) testerNext {
	tw := build.TestWriter
	if tw.State == testsCouldNotRun && build.ReportNumber == 0 {
		return r.preparationNext(build)
	}
	switch {
	case tw.State == testsReadyToResubmit:
		return testerNext{actor: nextActorTestWriter, step: stepTesterAskedForReport}
	case tw.State == testsAwaitingCheckCleanup, r.op != nil && r.op.Confirmed:
		return testerNext{actor: nextActorUser, step: stepConfirmTesterCheckAgain}
	case r.op != nil && r.status == checkOperationHeld:
		return testerNext{actor: nextActorHighbay, step: stepTesterCheckFinishing}
	case r.op != nil && r.status == checkOperationUnconfirmed:
		return testerNext{actor: nextActorUser, step: stepConfirmTesterCheckStop}
	}
	return testerNext{actor: nextActorUser, step: tw.Step}
}

// copyWaitReason explains why the read Tester check operation still holds the
// Tester's working copy, or returns "" when the copy is available.
func (r testerCheckReading) copyWaitReason() string {
	switch {
	case r.op == nil:
		return ""
	case r.op.Confirmed:
		return stepConfirmTesterCheckAgain
	case r.status == checkOperationHeld && r.op.preparation():
		return stepTesterPreparationFinishing
	case r.status == checkOperationHeld:
		return stepTesterCheckFinishing
	case r.status == checkOperationUnconfirmed && r.op.preparation():
		return stepConfirmTesterCheckStop
	case r.status == checkOperationUnconfirmed:
		return errTesterCheckHeld.Error()
	default:
		return ""
	}
}

// checkTesterCopyAvailable reports whether a saved Tester check still owns or
// awaits confirmation on the Tester working copy. The caller holds c.mu.
func (c *ControlPlane) checkTesterCopyAvailable(op *testerCheckOperation) error {
	if op != nil && op.Confirmed {
		return errTesterCheckHeld
	}
	status, err := c.testerCheckState(op)
	if status != checkOperationIdle {
		return errors.Join(errTesterCheckHeld, err)
	}
	return err
}

// requireTesterCopyAvailable is checked under workingCopyTurn before touching
// the Tester copy. Its gate is the project slot, even if someone renamed the
// earlier copy or created another directory at the usual path.
func (c *ControlPlane) requireTesterCopyAvailable() error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	return c.checkTesterCopyAvailable(state.TesterCheck)
}

// makeTesterCopy prepares the numbered copy after checking its saved report
// and check. The caller holds the Tester's working-copy turn through setup.
// While a report of this build waits for its check, setup keeps the copy at
// the Tester's path as it is, and never makes a new one there. With nothing
// at the path it refuses: it wakes the report checker, which records that it
// could not check the report, or, while the owner's review of the Tester's
// copy holds the report, names that review's Check again, which records it.
func (c *ControlPlane) makeTesterCopy(
	ctx context.Context, workspace string, number int, commit string,
) (testwriter.WorkingCopy, error) {
	// Report admission rereads the build under the card lock before saving.
	// Setup is already marked as preparing, so this state includes every
	// report that was accepted for the preceding assignment.
	c.mu.RLock()
	state, err := c.cards.loadProjectBuilds()
	if err == nil {
		err = c.checkTesterCopyAvailable(state.TesterCheck)
	}
	c.mu.RUnlock()
	if err != nil {
		return testwriter.WorkingCopy{}, err
	}
	current := state.Current
	if current != nil && current.Number == number && current.TestWriter.State == testsReported &&
		state.copyUpdate(testerCopySlot) == nil {
		copy, found, err := testwriter.OpenCopy(ctx, workspace, testwriter.TestsRole)
		if err != nil || found {
			return copy, err
		}
		if current.testerCopyReviewBlocks() {
			return testwriter.WorkingCopy{}, errors.New(
				"The Tester's working copy is missing while it waits for your review in Needs you. " +
					"Select Check again there, then retry build setup.",
			)
		}
		select {
		case c.reportWake <- struct{}{}:
		default: // The checker already has work to read after setup releases the copy.
		}
		return testwriter.WorkingCopy{}, errors.New(
			"The Tester's working copy is missing. Wait for Highbay to record that it could not check the earlier report, then retry build setup.",
		)
	}
	return c.prepareWorkingCopy(ctx, workspace, testwriter.TestsRole.Branch(number), commit, testwriter.TestsRole, testerCopySlot, "")
}

// clearTesterCheckEvidence removes the marker after a proven stop. The
// runner leaves any diagnostics outside this operation directory to their
// owner; a path replacement cannot redirect this cleanup.
func (s *cardStore) clearTesterCheckEvidence(lock *os.File) error {
	_, err := removeOperationScratch(lock)
	return errors.Join(err, s.syncBuildDir(lock))
}

// confirmTesterCheckStopped handles the existing confirmation action for a
// Tester operation. The owner decision is durable before active evidence can
// disappear. An older queued report never acquires permission from cleanup.
// What the confirmation does to the open build (none when the owner dropped
// it) is testerConfirmationEffect, read under c.mu with the saved
// operation: while the build whose
// assignment the operation prepared is paused, it is refused with conflict
// and nothing changes.
func (c *ControlPlane) confirmTesterCheckStopped(ctx context.Context, id string) (bool, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil || state.TesterCheck == nil || state.TesterCheck.ID != id {
		return false, nil
	}
	if c.serverCtx.Err() != nil {
		return true, genhighbay.MakeUnavailable(errors.New("the project server is shutting down"))
	}
	op := state.TesterCheck
	provenance, _, err := c.cards.loadMadeFrom()
	if err != nil {
		return true, testerConfirmationError(ctx, err)
	}
	effect := testerConfirmationEffect(op, state.savedOpenBuild(provenance))
	if effect == confirmationResumeFirst {
		return true, genhighbay.MakeConflict(errors.New(
			"The build whose tests were being prepared is paused. Resume the build, then confirm. Nothing changed.",
		))
	}
	lock, held, err := lockCheckOperation(c.testerCheckDir(id))
	if held {
		return true, genhighbay.MakeConflict(errors.New("Highbay still holds the test check's files. Confirm after the check ends."))
	}
	if err != nil {
		return true, testerConfirmationError(ctx, err)
	}
	if lock == nil {
		if op.Confirmed {
			return true, c.retireTesterConfirmation(ctx, state, effect)
		}
		return true, genhighbay.MakeConflict(errors.New("this test check no longer waits for confirmation"))
	}
	defer func() {
		if err := releaseCheckLock(lock); err != nil {
			trace.SpanFromContext(ctx).RecordError(err)
		}
	}()
	active, err := activeCheckEvidence(lock)
	if err != nil {
		return true, testerConfirmationError(ctx, err)
	}
	if !active && !op.Confirmed {
		return true, genhighbay.MakeConflict(errors.New("this test check no longer waits for confirmation"))
	}
	if !op.Confirmed {
		op.Confirmed = true
		if current := state.Current; effect == confirmationFreshReport {
			switch current.TestWriter.State {
			case testsReported:
				current.TestWriter.State = testsAwaitingCheckCleanup
				current.TestWriter.CheckedAt = time.Now().UTC()
				current.TestWriter.Reason = "Highbay had no saved verdict for this report when the owner confirmed the earlier commands ended."
			case testsCouldNotRun:
				current.TestWriter.State = testsAwaitingCheckCleanup
				current.TestWriter.Step = ""
			}
		}
	}
	// A failed directory sync can leave a prior decision readable. Save it
	// successfully before removing evidence, including on a repeated call.
	if err := c.cards.saveProjectBuilds(state); err != nil {
		if savePublished(err) {
			return true, testerConfirmationFault(ctx, err,
				"Highbay accepted your confirmation. A disk error interrupted saving it. Check project storage, then confirm again.")
		}
		return true, testerConfirmationError(ctx, err)
	}
	if err := c.cards.clearTesterCheckEvidence(lock); err != nil {
		if active, readErr := activeCheckEvidence(lock); !active && readErr == nil {
			return true, testerConfirmationFault(ctx, err,
				"Highbay saved your confirmation. A disk error interrupted temporary file cleanup. Confirm again to finish.")
		}
		return true, testerConfirmationError(ctx, err)
	}
	return true, c.retireTesterConfirmation(ctx, state, effect)
}

// retireTesterConfirmation releases the project slot after its evidence is
// durably cleared. The confirmed decision and settled queued report are
// already saved, so a crash can only restore an operation safe to retire.
// effect is what the confirmation does to the open build: a report in
// cleanup is reopened for a fresh report, and a preparation of the current
// assignment gives that assignment again as the next attempt.
func (c *ControlPlane) retireTesterConfirmation(ctx context.Context, state projectBuilds, effect string) error {
	state.TesterCheck = nil
	switch current := state.Current; {
	case effect == confirmationPrepareTests:
		current.reissuePreparation()
	case current != nil && current.TestWriter.State == testsAwaitingCheckCleanup:
		current.TestWriter.State = testsReadyToResubmit
		current.TestWriter.Read = false
		current.TestWriter.OutcomeRead = false
	}
	err := c.cards.saveProjectBuilds(state)
	if err == nil {
		return nil
	}
	if savePublished(err) {
		return testerConfirmationFault(ctx, err,
			"You confirmed the earlier test commands stopped. The Tester's working copy is available again. "+
				"A disk error means Highbay may ask you to confirm again after this computer restarts.")
	}
	return testerConfirmationError(ctx, err)
}

// deriveTesterCleanupAssignment recognizes a stopped report the owner already
// settled while the confirmed operation still holds cleanup: an earlier
// server saved could_not_run before removing the evidence, for either the
// checked report or a later report queued against the same target. No
// current writer saves could_not_run under a confirmed operation: report
// admission and startTesterCheck refuse while it is confirmed, and the
// confirmation itself moves this report's could_not_run to cleanup.
// A confirmed preparation never moves its failure to cleanup: retirement
// gives the Tester its assignment again instead (retireTesterConfirmation).
func (build *buildFile) deriveTesterCleanupAssignment(op *testerCheckOperation) {
	if op == nil || !op.Confirmed || op.preparation() || op.BuildNumber != build.Number ||
		build.TestWriter.State != testsCouldNotRun {
		return
	}
	report := op.Report
	report.Report = build.ReportNumber
	if build.ReportNumber < op.Report.Report || reportIdentityOf(*build) != report {
		return
	}
	build.TestWriter.State = testsAwaitingCheckCleanup
	build.TestWriter.Step = ""
}

// testerConfirmationError keeps filesystem details in the server trace and
// gives the owner a way to repeat the same confirmation after recovery.
func testerConfirmationError(ctx context.Context, err error) error {
	return testerConfirmationFault(ctx, err, "Highbay could not finish confirming this test check. Check project storage, then confirm again.")
}

// testerConfirmationFault records storage failure and reports the action the
// owner can take from the state that is already visible.
func testerConfirmationFault(ctx context.Context, err error, message string) error {
	span := trace.SpanFromContext(ctx)
	span.RecordError(err)
	span.SetStatus(codes.Error, "persist test check confirmation")
	return goa.Fault("%s", message)
}
