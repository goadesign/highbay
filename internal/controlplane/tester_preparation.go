// This file owns the preparation of the required tests before the Tester's
// first report as work the project owner can recover on the same build: the
// operation Highbay saves while preparing, the repair a failure saves, the
// owner's request to prepare the tests again, and the one next step every
// view derives from them.
package controlplane

import (
	"context"
	"errors"
	"os"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/goadesign/highbay/internal/testwriter"
)

// The testWriterAssignment.Repair values a preparation failure saves: what
// the project needs before the tests are prepared again.
const (
	// preparationRepairNone needs no repair, such as after a time limit or
	// an unconfirmed stop.
	preparationRepairNone = "none"
	// preparationRepairDependencies: Go could not download the test
	// module's dependencies where Highbay runs (testwriter.ErrDependencies).
	preparationRepairDependencies = "dependencies"
	// preparationRepairWorkingCopy: Highbay could not write the generated
	// tests into the Tester's working copy (testwriter.ErrWriteGenerated).
	preparationRepairWorkingCopy = "working_copy"
)

// The TesterCheckRecovery confirmation values testerConfirmationEffect
// returns: what confirming an operation's stop does to the current build.
const (
	// confirmationFreshReport: the current build's report moves to cleanup
	// and the Tester then reports again.
	confirmationFreshReport = "fresh_report"
	// confirmationPrepareTests: the operation prepared the current build's
	// assignment; confirming gives the Tester that assignment again.
	confirmationPrepareTests = "prepare_tests"
	// confirmationResumeFirst: as prepare_tests, but the build is paused, so
	// confirming is refused until the owner resumes it.
	confirmationResumeFirst = "resume_first"
	// confirmationReleaseCopy: the operation belongs to an earlier report,
	// target, attempt or build; confirming only releases the Tester copy.
	confirmationReleaseCopy = "release_copy"
)

// The user's steps on a preparation that failed before the first report.
// testerCheckReading.preparationNext derives them on every read; no record
// saves them.
const (
	// stepPrepareAgain ends every step whose next action is prepare_again.
	stepPrepareAgain = "Prepare the tests again on the views page."
	// stepResumeThenPrepare ends the step while the build is paused.
	stepResumeThenPrepare = "Resume the build, then prepare the tests again on the views page."
	// stepResumeThenConfirm applies while the build is paused and the
	// failed preparation's commands may still run, or the owner confirmed
	// that they ended and their files' cleanup failed.
	stepResumeThenConfirm = "Resume the build, then confirm in the paused check notice " +
		"that the earlier preparation's commands ended."
	// stepTesterPreparationFinishing applies while Highbay still holds the
	// preparation's lock, so a confirmation is refused until it returns it.
	stepTesterPreparationFinishing = "Highbay is still preparing the required tests."
	// stepEarlierVersionPreparation applies to a preparation failure saved
	// before v0.5.0, whose saved step this version does not offer: the
	// reason stays readable and highbay update explains such project state.
	stepEarlierVersionPreparation = "An earlier Highbay version saved this failure, so this version cannot " +
		"prepare the tests again on this build. See highbay update for project state saved before v0.5.0."
)

// PrepareTestsAgain gives the Tester its assignment again, unread, as the
// next attempt on the same target, after Highbay could not prepare the
// required tests before the Tester's first report. The project owner calls
// it with the target and attempt of the build's prepare_again action
// (testerCheckReading.preparationNext); the Tester's next read prepares the
// tests, and Highbay wakes the Tester for the unread assignment. Nothing
// changes on a refusal, always conflict: when the build's current failure is
// another attempt or target, or none, it says so; when that same failure
// cannot be prepared again now, such as while the build is paused or for a
// failure an earlier Highbay version saved, it gives the step every view
// shows for it.
func (c *ControlPlane) PrepareTestsAgain(ctx context.Context, p *genhighbay.PrepareTestsAgainPayload) error {
	if _, err := c.ownedTeam(ctx); err != nil {
		return err
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.prepare_tests_again", trace.WithAttributes(
		attribute.String("highbay.target_id", string(p.TargetID)),
		attribute.Int("highbay.tests_attempt", p.Attempt),
	))
	defer span.End()
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.serverCtx.Err() != nil {
		return genhighbay.MakeUnavailable(errors.New("the project server is shutting down"))
	}
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return recordBuildError(span, err, "load build")
	}
	provenance, found, err := c.cards.loadMadeFrom()
	if err != nil {
		return recordBuildError(span, err, "load made-from records")
	}
	current := state.Current
	stale := genhighbay.MakeConflict(errors.New(
		"Nothing changed. This failure is no longer the build's current one.",
	))
	if current == nil || !c.usableBuild(*current) || found && buildDropped(provenance, *current) {
		return stale
	}
	if !current.preparationFailed() || string(p.TargetID) != reportIdentityOf(*current).Target ||
		p.Attempt != current.TestWriter.Attempt {
		return stale
	}
	next := c.readTesterStep(ctx, *current, state.TesterCheck).next(*current)
	if next.preparation == nil || next.preparation.Next.Kind() != genhighbay.TestPreparationNextKindPrepareAgain {
		return genhighbay.MakeConflict(errors.New("Nothing changed. " + next.step))
	}
	current.reissuePreparation()
	if err := c.cards.saveProjectBuilds(state); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "save build")
		if savePublished(err) {
			return goa.Fault("Highbay gave the Tester its assignment again. A disk error means Highbay may " +
				"show the earlier failure again after this computer restarts.")
		}
		return goa.Fault("Highbay could not save your request. Check project storage, then prepare the tests again.")
	}
	return nil
}

// startTesterPreparation saves the operation that prepares saved's required
// tests, with its lock and active marker, before the preparation runs any
// command, so a crash or an unconfirmed stop leaves an operation the owner
// can confirm. It returns a nil operation when the build or its assignment
// changed since saved was read, and working_copy_busy naming the wait while
// an earlier operation still holds the Tester's working copy. The caller
// holds workingCopyTurn and keeps the returned lock through the preparation.
func (c *ControlPlane) startTesterPreparation(
	ctx context.Context, saved buildFile,
) (*testerCheckOperation, *os.File, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return nil, nil, err
	}
	current := state.Current
	if current == nil || current.Number != saved.Number || reportIdentityOf(*current) != reportIdentityOf(saved) ||
		current.TestWriter.State != testsAssigned || current.TestWriter.Attempt != saved.TestWriter.Attempt ||
		!c.usableBuild(*current) {
		return nil, nil, nil
	}
	provenance, found, err := c.cards.loadMadeFrom()
	if err != nil || found && buildDropped(provenance, *current) {
		return nil, nil, err
	}
	if reason := c.readTesterCheck(ctx, state.TesterCheck).copyWaitReason(); reason != "" {
		return nil, nil, genhighbay.MakeWorkingCopyBusy(errors.New(reason))
	}
	op := &testerCheckOperation{
		ID: newOperationID(), BuildNumber: current.Number, Report: reportIdentityOf(*current),
		Attempt: current.TestWriter.Attempt, StartedAt: time.Now().UTC(),
	}
	lock, err := c.saveTesterOperation(ctx, state, op)
	if err != nil {
		return nil, nil, err
	}
	return op, lock, nil
}

// validPreparationRepair reports whether repair is one of the
// preparationRepair values.
func validPreparationRepair(repair string) bool {
	switch repair {
	case preparationRepairNone, preparationRepairDependencies, preparationRepairWorkingCopy:
		return true
	}
	return false
}

// preparationRepairOf returns the wire repair for a saved preparationRepair
// value and the sentence that names it first in the user's step, "" when
// nothing needs repair.
func preparationRepairOf(repair string) (genhighbay.TestPreparationRepair, string) {
	switch repair {
	case preparationRepairDependencies:
		return genhighbay.NewTestPreparationRepairDependencyDownload(&genhighbay.DependencyDownloadCheck{
			Folder: scaffold.SuiteDir, Command: dependencyDownloadCommand,
		}), stepDependencies + ". "
	case preparationRepairWorkingCopy:
		return genhighbay.NewTestPreparationRepairWorkingCopy(&genhighbay.WritableTestModuleRepair{
			Folder: testwriter.Folder,
		}), stepWriteCopy + ". "
	default:
		return genhighbay.NewTestPreparationRepairNone(&genhighbay.NoRepairNeeded{}), ""
	}
}

// preparation reports whether op prepares the required tests before the
// first report rather than checking a report.
func (op *testerCheckOperation) preparation() bool {
	return op.Report.Report == 0
}

// preparationFailed reports whether the build's current Tester verdict is a
// failure to prepare the required tests before the first report, the one
// failure prepare_tests_again can retry.
func (build buildFile) preparationFailed() bool {
	return build.TestWriter.State == testsCouldNotRun && build.ReportNumber == 0
}

// preparesCurrent reports whether op prepared build's current assignment:
// the same build, target and attempt, before any report, with that
// assignment or its failure still current. Only then can confirming op give
// the Tester the assignment again.
func (op *testerCheckOperation) preparesCurrent(build buildFile) bool {
	tw := build.TestWriter
	return op.preparation() && op.BuildNumber == build.Number && reportIdentityOf(build) == op.Report &&
		op.Attempt == tw.Attempt && (tw.State == testsAssigned || tw.State == testsCouldNotRun)
}

// reissuePreparation gives the Tester its assignment again, unread, as the
// next attempt on the same target, so its next read prepares the tests and
// a click or a confirmation that named the earlier attempt no longer
// matches. Callers hold c.mu and save the build.
func (build *buildFile) reissuePreparation() {
	build.TestWriter = testWriterAssignment{State: testsAssigned, Attempt: build.TestWriter.Attempt + 1}
}

// preparationNext is next for a preparation that failed before the first
// report (could_not_run at report 0). It derives the user's step, who takes
// it and the typed next action together, so get_build, the Tester's result
// and prepare_tests_again's admission agree. A failure saved before v0.5.0
// has a saved step and no repair: it stays readable with its reason, and
// Highbay offers no recovery for it, so it has no preparation. No version
// from v0.5.0 on records a new failure of that shape, but every later save
// of the build carries an existing one forward, beside the work saved since.
// Delete this read with stepEarlierVersionPreparation and the step-only
// preparation failure that validateOpenBuild accepts only once no project
// state Highbay supports can still hold one; deleting them earlier would
// refuse that whole build record.
func (r testerCheckReading) preparationNext(build buildFile) testerNext {
	tw := build.TestWriter
	if tw.Repair == "" {
		return testerNext{actor: nextActorUser, step: stepEarlierVersionPreparation}
	}
	repair, repairStep := preparationRepairOf(tw.Repair)
	next := func(actor, step string, action genhighbay.TestPreparationNext) testerNext {
		return testerNext{
			actor: actor, step: step,
			preparation: &genhighbay.TestPreparationRecovery{Repair: repair, Next: action},
		}
	}
	confirm := func(op *testerCheckOperation) genhighbay.TestPreparationNext {
		return genhighbay.NewTestPreparationNextConfirmStopped(&genhighbay.StoppedCommandsConfirmation{OpID: op.ID})
	}
	resume := genhighbay.NewTestPreparationNextResumeFirst(&genhighbay.PausedBuildResume{})
	switch op := r.op; {
	case op != nil && (op.Confirmed || r.status == checkOperationUnconfirmed) && build.Paused:
		// Confirming, or confirming again after a failed cleanup, waits for
		// Resume build (testerConfirmationEffect).
		return next(nextActorUser, stepResumeThenConfirm, resume)
	case op != nil && op.Confirmed:
		return next(nextActorUser, stepConfirmTesterCheckAgain, confirm(op))
	case op != nil && r.status == checkOperationHeld:
		return next(nextActorHighbay, stepTesterPreparationFinishing, confirm(op))
	case op != nil && r.status == checkOperationUnconfirmed:
		return next(nextActorUser, stepConfirmTesterCheckStop, confirm(op))
	case build.Paused:
		return next(nextActorUser, repairStep+stepResumeThenPrepare, resume)
	}
	return next(nextActorUser, repairStep+stepPrepareAgain, genhighbay.NewTestPreparationNextPrepareAgain(
		&genhighbay.TestPreparationRetry{
			TargetID: genhighbay.BuildTargetID(reportIdentityOf(build).Target), Attempt: tw.Attempt,
		},
	))
}

// testerConfirmationEffect is the one owner of what confirming op's stop
// does to current, the open build (nil when none is open or the owner
// dropped it): confirmTesterCheckStopped applies it and the paused check
// notice shows it. A report waiting for its check, which the held copy kept
// from running whichever operation held it, a matching report check that
// could not run, or a report already in cleanup gets a fresh report. A
// preparation of current's assignment gives that assignment again, unless
// current is paused. Anything else only releases the Tester copy: it never
// changes another target's or attempt's assignment, or a saved verdict of
// another report.
func testerConfirmationEffect(op *testerCheckOperation, current *buildFile) string {
	if current == nil {
		return confirmationReleaseCopy
	}
	switch tw := current.TestWriter; {
	case tw.State == testsReported, tw.State == testsAwaitingCheckCleanup,
		!op.preparation() && tw.State == testsCouldNotRun && reportIdentityOf(*current) == op.Report:
		return confirmationFreshReport
	case op.preparesCurrent(*current) && current.Paused:
		return confirmationResumeFirst
	case op.preparesCurrent(*current):
		return confirmationPrepareTests
	}
	return confirmationReleaseCopy
}
