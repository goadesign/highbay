// This file keeps a Tester report on the working copy it was made in.
// report_tests_finished pins the copy's folder and its Git registration
// folder when it accepts a report (testwriter.CopyPin), and the report
// checker holds that pin while the report waits, takes it to check the
// report, and releases it once a saved record no longer holds the report
// waiting. A check, its carry onto a newer target and its record run only on
// the pinned copy, so a folder put at the copy's path in the meantime, even an
// exact copy with the same .git file, branch and files, is never judged or
// written to. A report saved before this server started has no pin, and its
// copy is opened by its path as before.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sync"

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
		// waits: none was taken, a judgment or Check again holds it, or it
		// was released.
		waiting reportIdentity
		pin     *testwriter.CopyPin
		// beforeStart is the one report this server found waiting, saved
		// before it started, whose copy is opened by its path; the zero
		// identity when there is none.
		beforeStart reportIdentity
		// settled is set once beforeStart is decided: by the first take,
		// which finds the report saved before this server started, or by the
		// first report this server accepts, which replaces that one.
		settled bool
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
	// reportCopyBeforeStart is the copy at the Tester's path, for the report
	// saved before this server started.
	reportCopyBeforeStart
	// reportCopyLost is no copy: this server accepted the report but no
	// longer holds its pin, so nothing shows which folder it was made in.
	reportCopyLost
)

const (
	// stepReturnReportCopy is the Tester's step when the reported copy's
	// folder is away from its path while Git still registers it there.
	stepReturnReportCopy = "Return the test writer's working copy to the .highbay-tests folder of the project, " +
		"then ask the test writer to report again."
	// stepReportFromCurrentCopy is the Tester's step when the reported copy
	// was replaced or can no longer be shown to be the one reported from.
	stepReportFromCurrentCopy = "Ask the test writer to review the tests in its current working copy, " +
		"then report again."
)

var (
	// errReportCopyLost refuses a check of a report this server accepted when
	// it no longer holds the report's pin.
	errReportCopyLost = errors.New("Highbay no longer holds the working copy this report was made in")
	// errReportChangedBeforeCheck refuses Check again when the report its
	// review holds was replaced, ended or dropped before the copy was checked.
	errReportChangedBeforeCheck = errors.New(
		"The Tester's report changed while Highbay waited for its working copy. Select Check again.",
	)
)

// holdReportCopy keeps pin for id, the report report_tests_finished has just
// published, and releases the pin an earlier report left. A nil pin comes
// only from a report admitted without a Tester copy through
// buildCopyFactory, whose check opens what the factory stands in for, as for
// the report saved before this server started. The caller holds the card
// lock.
func (r *reportChecker) holdReportCopy(id reportIdentity, pin *testwriter.CopyPin) {
	r.copies.mu.Lock()
	r.copies.settled = true
	released := r.copies.pin
	if r.copies.closed {
		released, pin = pin, nil
	}
	r.copies.waiting, r.copies.pin = id, pin
	if pin == nil && !r.copies.closed {
		r.copies.beforeStart = id
	}
	r.copies.mu.Unlock()
	r.closeReportCopy(released)
}

// takeReportCopy hands the caller, a judgment or Check again of id holding
// the Tester's working-copy turn, the pin id waits with, which the caller
// returns with returnReportCopy. A report saved before this server started
// has none and is reportCopyBeforeStart; any other report without its pin is
// reportCopyLost.
func (r *reportChecker) takeReportCopy(id reportIdentity) (*testwriter.CopyPin, reportCopyOrigin) {
	r.copies.mu.Lock()
	defer r.copies.mu.Unlock()
	if !r.copies.settled {
		// This server has accepted no report yet, so id was saved before it
		// started.
		r.copies.settled, r.copies.beforeStart = true, id
	}
	switch {
	case r.copies.pin != nil && r.copies.waiting == id:
		pin := r.copies.pin
		r.copies.pin = nil
		return pin, reportCopyPinned
	case r.copies.beforeStart == id:
		return nil, reportCopyBeforeStart
	}
	return nil, reportCopyLost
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

// buildsSaved releases the waiting pin, and forgets the report saved before
// this server started, once a build record the card store published no
// longer holds that report waiting. The card store calls it under the card
// lock for every record it publishes, including one whose directory sync
// then fails.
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
	if r.copies.beforeStart != id {
		r.copies.beforeStart = reportIdentity{}
	}
	r.copies.mu.Unlock()
	r.closeReportCopy(released)
}

// releaseEndedReportCopy releases the waiting pin, and forgets the report
// saved before this server started, when the open build no longer holds that
// report waiting: after a drop, which saves the project's provenance record
// rather than a build record buildsSaved sees. A record that cannot be read
// releases nothing. The caller holds the card lock.
func (r *reportChecker) releaseEndedReportCopy() {
	r.copies.mu.Lock()
	var released *testwriter.CopyPin
	if r.copies.pin != nil {
		if waits, err := r.stillWaits(r.copies.waiting); err == nil && !waits {
			released, r.copies.pin = r.copies.pin, nil
		}
	}
	if r.copies.beforeStart != (reportIdentity{}) {
		if waits, err := r.stillWaits(r.copies.beforeStart); err == nil && !waits {
			r.copies.beforeStart = reportIdentity{}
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
// waits behind: the waiting pin's Check, nothing for the report saved before
// this server started, and errReportCopyLost otherwise. The caller holds the
// card lock.
func (r *reportChecker) checkWaitingReportCopy(id reportIdentity) error {
	r.copies.mu.Lock()
	defer r.copies.mu.Unlock()
	switch {
	case r.copies.pin != nil && r.copies.waiting == id:
		return r.copies.pin.Check()
	case r.copies.beforeStart == id:
		return nil
	}
	return errReportCopyLost
}

// recheckReportedTesterCopy is Check again of the Tester's working copy
// review while the report it holds waits for its check, under the Tester's
// working-copy turn. It observes the copy the report was made in: the
// report's pinned copy, or the copy at the Tester's path for a report saved
// before this server started. When that copy is gone, the review stays: a
// folder away from its path is refused until it returns, and a replaced
// copy saves the report's could_not_run verdict with its coverage.
func (c *ControlPlane) recheckReportedTesterCopy(
	ctx context.Context, workspace string, build buildFile, review selectedCopyReview,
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
	if origin == reportCopyBeforeStart {
		observation, err := c.observeWorkingCopyReview(ctx, workspace, build, review)
		if err != nil {
			return genhighbay.MakeUnavailable(err)
		}
		return c.refuseGoneReportCopy(id, c.finishWorkingCopyReview(ctx, workspace, review, observation))
	}
	if origin == reportCopyLost {
		return c.refuseGoneReportCopy(id, errReportCopyLost)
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
		return c.refuseGoneReportCopy(id, err)
	case err != nil:
		return genhighbay.MakeUnavailable(err)
	}
	return c.refuseGoneReportCopy(id, c.finishWorkingCopyReview(ctx, workspace, review, observation))
}

// refuseGoneReportCopy answers Check again when err says the copy the
// waiting report id was made in is gone (reportCopyGone), keeping the
// review: a folder away from its path is refused until it returns, and any
// other gone copy saves id's could_not_run verdict. Any other err returns as
// it is. The caller holds reportMu.
func (c *ControlPlane) refuseGoneReportCopy(id reportIdentity, err error) error {
	switch {
	case !reportCopyGone(err):
		return err
	case errors.Is(err, testwriter.ErrCopyTemporarilyMissing):
		return genhighbay.MakeConflict(errors.New(
			"The Tester's working copy is not in the .highbay-tests folder of the project. " +
				"Return it there, then select Check again.",
		))
	}
	verdict := reportCopyVerdict(err)
	_, current, saveErr := c.reports.saveVerdict(id, verdict, "", false)
	switch {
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
			Step:   stepReportFromCurrentCopy,
		}
	}
	return testWriterAssignment{
		State: testsCouldNotRun,
		Reason: "The test writer's working copy is no longer the folder this report was made in, " +
			"so Highbay did not check or record it.",
		Step: stepReportFromCurrentCopy,
	}
}
