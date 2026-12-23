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

// testerCheckOperation binds one report to the operation that owns the
// project's Tester copy. A newer report or build never replaces the operation
// while its process cleanup is unconfirmed.
type testerCheckOperation struct {
	// ID names the private directory holding the operation lock and marker.
	ID string `json:"id"`
	// BuildNumber is the numbered build the owner sees in the recovery notice.
	BuildNumber int `json:"build_number"`
	// Report identifies the verdict this judgment could publish.
	Report reportIdentity `json:"report"`
	// StartedAt is when the server admitted the operation, before any commands.
	StartedAt time.Time `json:"started_at"`
	// Confirmed records the owner's decision before any marker is removed.
	// The operation remains discoverable until cleanup is durable.
	Confirmed bool `json:"confirmed,omitempty"`
}

// errTesterCheckHeld tells a caller recovery owns the Tester copy.
var errTesterCheckHeld = errors.New("the project owner must confirm the earlier test check stopped")

// validate checks the operation before a project build record can supply work.
func (op *testerCheckOperation) validate() error {
	if op == nil {
		return nil
	}
	if !opIDPattern.MatchString(op.ID) || op.BuildNumber < 1 || op.StartedAt.IsZero() ||
		op.Report.ChangeID == "" || op.Report.Revision == "" || op.Report.StartedAt.IsZero() || op.Report.Report < 1 {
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

// startTesterCheck saves admission and the active marker before a command
// starts. A saved admission with no active evidence may be tried again. An
// owner confirmation requires a new report even after cleanup. The caller
// holds workingCopyTurn and keeps the returned lock through the judgment.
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
	op := state.TesterCheck
	if op != nil && op.Confirmed {
		return nil, nil, errTesterCheckHeld
	}
	// A known-stopped retry of this exact report can reuse its saved admission
	// even while the build record's verdict write is still failing.
	if op == nil || op.Report != id {
		switch status, err := c.testerCheckState(op); status {
		case checkOperationHeld:
			return nil, nil, errors.Join(errors.New("the earlier test check's files are in use"), err)
		case checkOperationUnconfirmed:
			return nil, nil, errors.Join(errTesterCheckHeld, err)
		}
		op = &testerCheckOperation{ID: newOperationID(), BuildNumber: buildNumber, Report: id, StartedAt: time.Now().UTC()}
		state.TesterCheck = op
		if err := c.cards.commitProjectBuilds(ctx, state); err != nil {
			return nil, nil, err
		}
	}
	dir := c.testerCheckDir(op.ID)
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, nil, err
	}
	lock, held, err := lockCheckOperation(dir)
	if held {
		return nil, nil, errors.Join(errors.New("the test check's evidence is in use"), err)
	}
	if err != nil {
		return nil, nil, errors.Join(errTesterCheckHeld, err)
	}
	if lock == nil {
		lock, err = lockNewOperationDir(dir)
		if err != nil {
			return nil, nil, err
		}
	}
	if active, err := activeCheckEvidence(lock); active || err != nil {
		return nil, nil, errors.Join(errTesterCheckHeld, err, releaseCheckLock(lock))
	}
	root, err := openCheckEvidence(lock)
	if err == nil {
		err = errors.Join(root.WriteFile(activeCheckFile, nil, 0o600), root.Close())
	}
	if err == nil {
		err = errors.Join(c.cards.syncBuildDir(lock), syncDir(parent), c.cards.syncBuildRecord())
	}
	if err != nil {
		return nil, nil, errors.Join(err, c.cards.clearTesterCheckEvidence(lock), releaseCheckLock(lock))
	}
	return op, lock, nil
}

// testerCheckRecovery reports the operation awaiting confirmation or durable
// cleanup. A failed verdict write cannot hide the recovery action.
func (c *ControlPlane) testerCheckRecovery(
	ctx context.Context, op *testerCheckOperation,
) *genhighbay.TesterCheckRecovery {
	if op == nil {
		return nil
	}
	status, err := c.testerCheckState(op)
	if err != nil {
		trace.SpanFromContext(ctx).RecordError(err)
	}
	if status != checkOperationUnconfirmed && !op.Confirmed {
		return nil
	}
	return &genhighbay.TesterCheckRecovery{
		OpID: op.ID, BuildNumber: op.BuildNumber, ReportNumber: op.Report.Report,
		StartedAt: op.StartedAt.Format(time.RFC3339Nano),
	}
}

// requireTesterCopyAvailable is checked under workingCopyTurn before touching
// the Tester copy. Its gate is the project slot, even if someone renamed the
// earlier copy or created another directory at the usual path.
func (c *ControlPlane) requireTesterCopyAvailable() error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.requireTesterCopyAvailableLocked()
}

// requireTesterCopyAvailableLocked is the same gate for a caller already
// holding the card lock while it prepares or replaces the Tester copy.
func (c *ControlPlane) requireTesterCopyAvailableLocked() error {
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	if state.TesterCheck != nil && state.TesterCheck.Confirmed {
		return errTesterCheckHeld
	}
	status, err := c.testerCheckState(state.TesterCheck)
	if status != checkOperationIdle {
		return errors.Join(errTesterCheckHeld, err)
	}
	return err
}

// makeTesterCopy prepares the numbered copy after checking operation ownership.
// The caller holds the Tester's working-copy turn through preparation.
func (c *ControlPlane) makeTesterCopy(
	ctx context.Context, workspace string, number int, commit string,
) (testwriter.WorkingCopy, error) {
	if err := c.requireTesterCopyAvailable(); err != nil {
		return testwriter.WorkingCopy{}, err
	}
	return testwriter.MakeCopy(ctx, workspace, testwriter.TestsRole, testwriter.TestsRole.Branch(number), commit)
}

// clearTesterCheckEvidence removes the marker after a proven stop. The
// runner leaves any diagnostics outside this operation directory to their
// owner; a path replacement cannot redirect this cleanup.
func (s *cardStore) clearTesterCheckEvidence(lock *os.File) error {
	return errors.Join(removeOperationScratch(lock), s.syncBuildDir(lock))
}

// confirmTesterCheckStopped handles the existing confirmation action for a
// Tester operation. The owner decision is durable before active evidence can
// disappear. An older queued report never acquires permission from cleanup.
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
	lock, held, err := lockCheckOperation(c.testerCheckDir(id))
	if held {
		return true, genhighbay.MakeConflict(errors.New("Highbay still holds the test check's files. Confirm after the check ends."))
	}
	if err != nil {
		return true, testerConfirmationError(ctx, err)
	}
	if lock == nil {
		if op.Confirmed {
			return true, c.retireTesterConfirmation(ctx, state)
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
		if current := state.Current; current != nil {
			switch {
			case current.TestWriter.State == testsReported:
				current.TestWriter.State = testsCouldNotRun
				current.TestWriter.CheckedAt = time.Now().UTC()
				current.TestWriter.Reason = "Highbay had no saved verdict for this report when the owner confirmed the earlier commands ended."
				current.TestWriter.Step = stepTesterReportAgain
			case current.TestWriter.State == testsCouldNotRun && reportIdentityOf(*current) == op.Report:
				current.TestWriter.Step = stepTesterReportAgain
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
	return true, c.retireTesterConfirmation(ctx, state)
}

// retireTesterConfirmation releases the project slot after its evidence is
// durably cleared. The confirmed decision and settled queued report are
// already saved, so a crash can only restore an operation safe to retire.
func (c *ControlPlane) retireTesterConfirmation(ctx context.Context, state projectBuilds) error {
	state.TesterCheck = nil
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

// finishConfirmedTesterAdmission checks that cleanup can survive a restart
// before a fresh report removes the confirmed operation from the build record.
func (c *ControlPlane) finishConfirmedTesterAdmission(op *testerCheckOperation) error {
	lock, held, err := lockCheckOperation(c.testerCheckDir(op.ID))
	if held || err != nil {
		return errors.Join(errTesterCheckHeld, err)
	}
	if lock == nil {
		return nil
	}
	active, err := activeCheckEvidence(lock)
	if active || err != nil {
		return errors.Join(errTesterCheckHeld, err, releaseCheckLock(lock))
	}
	return errors.Join(c.cards.syncBuildDir(lock), releaseCheckLock(lock))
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
