// This file keeps a Tester report on the working copy it was made in.
// report_tests_finished pins the copy's folder and its Git registration
// folder when it accepts a report (testwriter.CopyPin), and the report
// checker holds that pin while the report waits, takes it to check the
// report, and releases it once a saved record no longer holds the report
// waiting. A check, its carry onto a newer target and its record run only on
// the pinned copy, so a folder put at the copy's path in the meantime, even an
// exact copy with the same .git file, branch and files, is never judged or
// written to. Pins last only while this server runs: a report still waiting
// after a restart has none, so nothing shows which folder it was made in, and
// Highbay saves its could_not_run verdict without opening that path.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sync"

	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/shquote"
	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// reportCopySlot holds the pin of the one report that waits for its
	// check. The report checker owns it. Its mutex is taken after the card
	// lock, never before it.
	reportCopySlot struct {
		// mu guards the fields below.
		mu sync.Mutex
		// waiting is the report the pin was taken for. pin is nil when no pin
		// waits: none was taken in this server's run, a judgment or Check
		// again holds it, or it was released.
		waiting reportIdentity
		pin     *testwriter.CopyPin
		// closed is set when the checker's run ends; a pin handed over
		// afterwards is released at once.
		closed bool
	}

	// reportCopyOrigin says which copy a waiting report is checked in.
	reportCopyOrigin int
)

const (
	// reportCopyPinned is the copy report_tests_finished pinned for the
	// report.
	reportCopyPinned reportCopyOrigin = iota + 1
	// reportCopyLost is no copy: this server holds no pin for the report,
	// because an earlier server run accepted it or the pin was released, so
	// nothing shows which folder it was made in.
	reportCopyLost
)

const (
	// stepReturnReportCopy is the user's step when the reported copy's
	// folder is away from its path while Git still registers it there.
	stepReturnReportCopy = "Return the test writer's working copy to the .highbay-tests folder of the project, " +
		"then ask the test writer to report again."
	// stepReportFromCurrentCopy is the user's step when the reported copy was
	// replaced: another folder is at its path.
	stepReportFromCurrentCopy = "Ask the test writer to check the tests in the .highbay-tests folder of the project " +
		"and report again."
	// stepUnverifiedReportCopy is the user's step when Highbay holds no pin
	// for the report, so it does not know whether the reported copy is still
	// at its path, was moved away, or was replaced.
	stepUnverifiedReportCopy = "If the test writer's working copy was moved out of the .highbay-tests folder " +
		"of the project, return it there. Then ask the test writer to check its tests and report again."
)

var (
	// errReportCopyLost refuses a check of a report whose pin this server
	// does not hold.
	errReportCopyLost = errors.New("Highbay couldn't verify the folder this report came from, so it didn't run the checks")
	// errReportChangedBeforeCheck refuses Check again when the report its
	// review holds was replaced, ended or dropped before the copy was checked.
	errReportChangedBeforeCheck = errors.New(
		"The Tester's report changed while Highbay waited for its working copy. Select Check again.",
	)
)

// holdReportCopy keeps pin for id, the report report_tests_finished has just
// published, and releases the pin an earlier report left. The caller holds
// the card lock.
func (r *reportChecker) holdReportCopy(id reportIdentity, pin *testwriter.CopyPin) {
	r.copies.mu.Lock()
	released := r.copies.pin
	if r.copies.closed {
		released, pin = pin, nil
	}
	r.copies.waiting, r.copies.pin = id, pin
	r.copies.mu.Unlock()
	r.closeReportCopy(released)
}

// takeReportCopy hands the caller, a judgment or Check again of id holding
// the Tester's working-copy turn, the pin id waits with, which the caller
// returns with returnReportCopy. A report without its pin, such as one an
// earlier server run accepted, is reportCopyLost.
func (r *reportChecker) takeReportCopy(id reportIdentity) (*testwriter.CopyPin, reportCopyOrigin) {
	r.copies.mu.Lock()
	defer r.copies.mu.Unlock()
	if r.copies.pin == nil || r.copies.waiting != id {
		return nil, reportCopyLost
	}
	pin := r.copies.pin
	r.copies.pin = nil
	return pin, reportCopyPinned
}

// returnReportCopy gives pin back to the slot while id still waits for its
// check, as after a retry, a held copy or a working copy review, and
// releases it once a verdict, a newer report or the end of the build replaced
// id. When the record cannot be read, pin is kept unless a newer report's pin
// waits; the next published record releases it if id no longer waits. A nil
// pin does nothing.
func (r *reportChecker) returnReportCopy(id reportIdentity, pin *testwriter.CopyPin) {
	if pin == nil {
		return
	}
	r.cp.mu.RLock()
	waits, err := r.stillWaits(id)
	r.copies.mu.Lock()
	keep := r.copies.pin == nil && !r.copies.closed && (waits || err != nil)
	if keep {
		r.copies.waiting, r.copies.pin = id, pin
	}
	r.copies.mu.Unlock()
	r.cp.mu.RUnlock()
	if !keep {
		r.closeReportCopy(pin)
	}
}

// buildsSaved releases the waiting pin once a build record the card store
// published no longer holds its report waiting. The card store calls it
// under the card lock for every record it publishes, including one whose
// directory sync then fails.
func (r *reportChecker) buildsSaved(state projectBuilds) {
	var id reportIdentity
	if state.Current != nil && state.Current.TestWriter.State == testsReported {
		id = reportIdentityOf(*state.Current)
	}
	r.copies.mu.Lock()
	var released *testwriter.CopyPin
	if r.copies.pin != nil && r.copies.waiting != id {
		released, r.copies.pin = r.copies.pin, nil
	}
	r.copies.mu.Unlock()
	r.closeReportCopy(released)
}

// releaseEndedReportCopy releases the waiting pin when the open build no
// longer holds its report waiting: after a drop, which saves the project's
// provenance record rather than a build record buildsSaved sees. A record
// that cannot be read releases nothing. The caller holds the card lock.
func (r *reportChecker) releaseEndedReportCopy() {
	r.copies.mu.Lock()
	var released *testwriter.CopyPin
	if r.copies.pin != nil {
		if waits, err := r.stillWaits(r.copies.waiting); err == nil && !waits {
			released, r.copies.pin = r.copies.pin, nil
		}
	}
	r.copies.mu.Unlock()
	r.closeReportCopy(released)
}

// closeReportCopies releases the waiting pin when the checker's run ends,
// and any pin handed over later.
func (r *reportChecker) closeReportCopies() {
	r.copies.mu.Lock()
	released := r.copies.pin
	r.copies.pin, r.copies.closed = nil, true
	r.copies.mu.Unlock()
	r.closeReportCopy(released)
}

// checkWaitingReportCopy reports whether id's copy is still the folder its
// report was made in, before Check again clears the working copy review id
// waits behind: the waiting pin's Check, and errReportCopyLost without one.
// The caller holds the card lock.
func (r *reportChecker) checkWaitingReportCopy(id reportIdentity) error {
	r.copies.mu.Lock()
	defer r.copies.mu.Unlock()
	if r.copies.pin == nil || r.copies.waiting != id {
		return errReportCopyLost
	}
	return r.copies.pin.Check()
}

// recheckReportedTesterCopy is Check again of the Tester's working copy
// review while the report it holds waits for its check, under the Tester's
// working-copy turn. It observes the report's pinned copy. When that copy is
// gone, the review stays: a folder away from its path is refused until it
// returns, and a replaced copy, or a report without its pin, saves the
// report's could_not_run verdict with its coverage. Any other failure to read
// the copy is the check's own read failure: span records it, and retry names
// the control that repeats the check.
func (c *ControlPlane) recheckReportedTesterCopy(
	ctx context.Context, span trace.Span, workspace string, build buildFile, review selectedCopyReview,
	retry string,
) error {
	// reportMu first: a verdict saved here is serialized with the checker's,
	// and no report is accepted until it is released. A report accepted while
	// the owner waited for the copy turn replaced the one build holds.
	c.reportMu.Lock()
	defer c.reportMu.Unlock()
	id := reportIdentityOf(build)
	c.mu.RLock()
	waits, err := c.reports.stillWaits(id)
	c.mu.RUnlock()
	if err != nil {
		return genhighbay.MakeUnavailable(err)
	}
	if !waits {
		return genhighbay.MakeConflict(errReportChangedBeforeCheck)
	}
	pin, origin := c.reports.takeReportCopy(id)
	if origin == reportCopyLost {
		return c.refuseGoneReportCopy(ctx, id, review, retry, errReportCopyLost)
	}
	err = pin.Check()
	var observation workingCopyObservation
	if err == nil {
		var facts testwriter.CopyFacts
		facts, err = reviewCopyFacts(ctx, pin.Copy(), review)
		switch {
		case err != nil && expectedRequestRefusal(err):
			observation, err = workingCopyObservation{busy: err}, nil
		case err == nil:
			observation, err = observeOpenedCopyReview(ctx, pin.Copy(), facts, build, review)
		}
	}
	// The report waits with its pin again before the review is saved, which
	// checks it once more (checkWaitingReportCopy).
	c.reports.returnReportCopy(id, pin)
	switch {
	case reportCopyGone(err):
		return c.refuseGoneReportCopy(ctx, id, review, retry, err)
	case err != nil:
		return workingCopyReadFailure(span, review.workerName(), review.role().Folder, retry, err)
	}
	return c.refuseGoneReportCopy(ctx, id, review, retry, c.finishWorkingCopyReview(ctx, workspace, review, observation))
}

// refuseGoneReportCopy answers Check again of review when err says the copy
// the waiting report id was made in is gone (reportCopyGone), keeping the
// review: a folder away from its path gets the same missing-copy refusal as
// any review, naming retry, until it returns, and any other gone copy saves
// id's could_not_run verdict and answers with its reason, which the page
// shows after reading the build again. A verdict whose save published but
// did not finish (savePublished) is a fault (buildEffectFault) naming the
// same reason and the risk the failure leaves (publishedSaveCaveat), so the
// page reads the build again instead of taking it as a refusal. Any
// other err returns as it is. The caller holds reportMu.
func (c *ControlPlane) refuseGoneReportCopy(
	ctx context.Context, id reportIdentity, review selectedCopyReview, retry string, err error,
) error {
	switch {
	case !reportCopyGone(err):
		return err
	case errors.Is(err, testwriter.ErrCopyTemporarilyMissing):
		return genhighbay.MakeUnavailable(missingWorkingCopy(review.workerName(), review.role().Folder, "select "+retry))
	}
	verdict := reportCopyVerdict(err)
	_, current, saveErr := c.reports.saveVerdict(id, verdict, "", false)
	switch {
	case current && saveErr != nil:
		return buildEffectFault(ctx, saveErr, verdict.Reason+" Highbay saved this result, but "+publishedSaveCaveat(saveErr)+".")
	case current:
		return genhighbay.MakeConflict(errors.New(verdict.Reason))
	case saveErr != nil:
		return genhighbay.MakeUnavailable(saveErr)
	}
	return genhighbay.MakeConflict(errReportChangedBeforeCheck)
}

// stillWaits reports whether the open build still holds id waiting for its
// check. The caller holds the card lock.
func (r *reportChecker) stillWaits(id reportIdentity) (bool, error) {
	saved, found, err := r.cp.cards.loadOpenBuild()
	if err != nil || !found || reportIdentityOf(saved) != id || saved.TestWriter.State != testsReported {
		return false, err
	}
	provenance, hasProvenance, err := r.cp.cards.loadMadeFrom()
	if err != nil {
		return false, err
	}
	return !hasProvenance || !buildDropped(provenance, saved), nil
}

// closeReportCopy releases pin's folders, recording a failure on a span of
// its own: no saved state depends on it. A nil pin does nothing.
func (r *reportChecker) closeReportCopy(pin *testwriter.CopyPin) {
	if pin == nil {
		return
	}
	if err := pin.Close(); err != nil {
		_, span := r.cp.tracer("highbay/controlplane").Start(r.cp.serverCtx, "highbay.controlplane.release_report_copy")
		recordJudgeFailure(span, err, "release the report's working copy")
		span.End()
	}
}

// reportCopyRefusal is report_tests_finished's answer when the copy's pin
// cannot be taken because nothing, or something other than a folder, is at
// the copy's path or its registration's, or the pin finds the copy away from
// its path or replaced while the report is read: nothing is saved, and the
// Tester reports again from the copy now in its folder. Any other error
// returns as it is.
func reportCopyRefusal(folder string, err error) error {
	switch {
	case errors.Is(err, testwriter.ErrCopyTemporarilyMissing) || errors.Is(err, fs.ErrNotExist) ||
		errors.Is(err, testwriter.ErrFolderInUse):
		return genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
			"The test writer's folder %s is missing: ask the user to build this change again on the views page.",
			shquote.Quote(folder),
		))
	case errors.Is(err, testwriter.ErrCopyReplaced):
		return genhighbay.MakeConflict(errors.New(
			"The test writer's working copy was replaced while Highbay read this report, so Highbay saved nothing. " +
				"Report again from the working copy now in its folder.",
		))
	}
	return err
}

// reportCopyGone reports whether err says the reported copy is no longer at
// its path: moved away, replaced, or no longer held.
func reportCopyGone(err error) bool {
	return errors.Is(err, testwriter.ErrCopyTemporarilyMissing) || errors.Is(err, testwriter.ErrCopyReplaced) ||
		errors.Is(err, errReportCopyLost)
}

// reportCopyVerdict is the could_not_run verdict of a report whose copy is
// gone (reportCopyGone): saveVerdict keeps the report's coverage.
func reportCopyVerdict(err error) testWriterAssignment {
	if errors.Is(err, testwriter.ErrCopyTemporarilyMissing) {
		return testWriterAssignment{
			State: testsCouldNotRun,
			Reason: "The test writer's working copy is not in its folder, " +
				"and Git still registers it there, so Highbay could not check the report.",
			Step: stepReturnReportCopy,
		}
	}
	if errors.Is(err, errReportCopyLost) {
		return testWriterAssignment{
			State:  testsCouldNotRun,
			Reason: errReportCopyLost.Error() + ".",
			Step:   stepUnverifiedReportCopy,
		}
	}
	return testWriterAssignment{
		State: testsCouldNotRun,
		Reason: "The test writer's working copy is no longer the folder this report was made in, " +
			"so Highbay did not check or record it.",
		Step: stepReportFromCurrentCopy,
	}
}
