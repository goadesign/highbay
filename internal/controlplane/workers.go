// This file owns worker copy turns, joins at assignment reads, and worker
// working-copy refusals across builder and test-writer operations.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/shquote"
	"github.com/goadesign/highbay/internal/testwriter"
)

// builderReadyCopy holds the open build and resolved paths for a builder
// operation whose working copy (.highbay-build) passed builderCopyReady.
type builderReadyCopy struct {
	// build is the open, undropped build for the caller's change.
	build heldBuild
	// repo is the project's git repository root.
	repo string
	// copyRoot is the builder copy root (<workspace>/.highbay-build), which
	// check_project and update_dependencies use as their source-root grant.
	copyRoot string
	// folder is the builder's module folder inside copyRoot
	// (<workspace>/.highbay-build/<prefix>).
	folder string
	// slot is the Studio Builder copy slot (0 for .highbay-build, 1..4 for .highbay-build-1..4).
	slot int
	// sliceServiceKey is the active service_key on a Studio slice build, or empty on pre-Studio builds.
	sliceServiceKey string
}

// testWriterAssignmentRead pairs a saved cycle's outcome with its material.
type testWriterAssignmentRead struct {
	// work reflects the persisted cycle after the copy is joined and any preparation is saved.
	work testWriterWorkSnapshot
	// assignment carries the working copy and agreed design for assigned work and findings.
	assignment *genhighbay.TestWriterAssignment
}

// readBuilderAssignment joins the current work's branch and records delivery
// only if the authenticated Builder is still assigned to the captured target.
func (c *ControlPlane) readBuilderAssignment(
	ctx context.Context, expected buildFile,
) (builderAssignmentRead, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return builderAssignmentRead{}, errors.New("authenticated principal is required")
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_builder_assignment", trace.WithAttributes(
		attribute.String("highbay.change_id", expected.ChangeID),
	))
	defer span.End()

	span.SetAttributes(attribute.String("highbay.request_revision", expected.RequestRevision))
	return c.getStudioBuilderAssignment(ctx, span, principal, expected)
}

// readTestWriterAssignment joins the captured cycle's working copy and
// prepares required tests for its first read. It records delivery of the
// ready outcome before releasing the server's admission and copy turn.
func (c *ControlPlane) readTestWriterAssignment(
	ctx context.Context, expected testerCycleSnapshot,
) (*testWriterAssignmentRead, error) {
	changeID := expected.changeID
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	c.mu.RLock()
	owned, err := c.workerOwnedBuild(principal, changeID)
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	if owned.file.Roles != buildRolesBuilderAndTestWriter && owned.file.Roles != buildRolesTestWriterOnly {
		return nil, genhighbay.MakeNotFound(errors.New("this build does not assign a test writer"))
	}
	if !hasAgreedTerms(owned.file) {
		return nil, fmt.Errorf("the build of change %q holds none of the agreed answers, examples and preserved behaviors; "+
			"the user builds this change again on the views page", owned.file.ChangeID)
	}

	accepted, finish, err := c.admitBuildStart(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()

	accepted, span := c.tracer("highbay/controlplane").Start(accepted, getTestWriterAssignmentSpan, trace.WithAttributes(
		attribute.String("highbay.change_id", changeID),
	))
	defer span.End()

	select {
	case c.workingCopyTurn <- struct{}{}:
	default:
		return nil, recordBuildError(span, genhighbay.MakeWorkingCopyBusy(errors.New(
			"Highbay is checking the tests in your working folder; call get_test_writer_assignment again when the check has ended.",
		)), "acquire working copy turn")
	}
	defer func() { <-c.workingCopyTurn }()

	work, cancel := c.buildStartDeadline(accepted)
	defer cancel()

	c.mu.RLock()
	var ownedState projectBuilds
	owned, ownedState, err = c.loadWorkerBuild(principal, changeID)
	c.mu.RUnlock()
	if err != nil {
		return nil, recordBuildError(span, err, "load build")
	}
	if !owned.file.StartedAt.Equal(expected.startedAt) || owned.file.RequestRevision != expected.revision {
		return nil, recordBuildError(span, genhighbay.MakeWorkingCopyBusy(errors.New(
			"Highbay changed your test work; call get_test_writer_assignment again.",
		)), "load build")
	}
	if owned.file.Roles != buildRolesBuilderAndTestWriter && owned.file.Roles != buildRolesTestWriterOnly {
		return nil, recordBuildError(span, genhighbay.MakeNotFound(errors.New(
			"this build does not assign a test writer",
		)), "read assignment")
	}
	if !hasAgreedTerms(owned.file) {
		return nil, recordBuildError(span, fmt.Errorf(
			"the build of change %q holds none of the agreed answers, examples and preserved behaviors; "+
				"the user builds this change again on the views page", owned.file.ChangeID,
		), "read assignment")
	}
	span.SetAttributes(attribute.String("highbay.request_revision", owned.file.RequestRevision))
	tester := c.readTesterStep(accepted, owned.file, ownedState.TesterCheck)
	outcome := cycleFromBuild(owned.file, tester).work(owned.file.workerWaitReason())
	if !outcome.carriesAssignment() {
		if err := c.finishTestWriterRead(ctx, principal, &outcome); err != nil {
			return nil, err
		}
		return &testWriterAssignmentRead{work: outcome}, nil
	}
	if reason := c.readTesterCheck(accepted, ownedState.TesterCheck).copyWaitReason(); reason != "" {
		return nil, recordBuildError(span, genhighbay.MakeWorkingCopyBusy(errors.New(reason)), "check tester copy ownership")
	}
	if err := c.requireWorkingCopyAvailable(testerCopySlot); err != nil {
		return nil, recordBuildError(span, err, "check Tester copy update")
	}

	// Read the immutable design for the copy this cycle is about to join.
	authored, err := c.cards.readAuthoredDesign(work, owned.file.DesignCommit)
	if err != nil {
		return nil, recordBuildError(span, err, "read agreed design")
	}
	source, err := encodeDesignSource(authored)
	if err != nil {
		return nil, recordBuildError(span, err, "encode agreed design")
	}

	workspace, _, _ := c.currentWorkspaceTarget()
	readCtx, readCancel := context.WithTimeout(work, layoutReadTimeout)
	repo, prefix, err := resolveStarterRepo(readCtx, workspace)
	readCancel()
	if err != nil {
		return nil, recordBuildError(span, err, "read project repository")
	}
	folder := filepath.Join(workspace, testwriter.Folder, filepath.FromSlash(prefix))

	wc, hasCopy, err := testwriter.OpenCopy(work, workspace, testwriter.TestsRole)
	if err != nil {
		return nil, recordBuildError(span, err, "open test-writer copy")
	}
	if !hasCopy && c.buildCopyFactory == nil {
		return nil, recordBuildError(span, genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
			"The test writer's folder %s is missing: ask the user to build this change again on the views page.",
			shquote.Quote(folder),
		)), "open test-writer copy")
	}
	carried := false
	if hasCopy {
		if owned.file.testerCopyReviewBlocks() {
			return nil, recordBuildError(span, genhighbay.MakeWorkingCopyBusy(errors.New(
				testerCopyReviewWait,
			)), "await Tester working copy review")
		}
		outcome, facts, joinErr := wc.Join(
			work, testwriter.TestsRole, owned.file.Number, owned.file.testsBaseCommit(), owned.file.ChangeID,
		)
		if joinErr != nil {
			return nil, recordBuildError(span, joinErr, "join test-writer copy")
		}
		switch outcome {
		case testwriter.ChangedDuringJoin:
			return nil, recordBuildError(span, genhighbay.MakeWorkingCopyBusy(fmt.Errorf(
				"Your working folder or branch changed while Highbay was switching to change %s. Call get_test_writer_assignment again.",
				owned.file.ChangeID,
			)), "join test-writer copy")
		case testwriter.Refused:
			joined, lookupErr := copyBranchExists(work, repo, testwriter.TestsRole.Branch(owned.file.Number))
			if lookupErr != nil {
				return nil, recordBuildError(span, lookupErr, "join test-writer copy")
			}
			return nil, recordBuildError(span, copyOffBranchRefusal(
				testwriter.TestsRole, owned.file.ChangeID, testwriter.TestsRole.Branch(owned.file.Number), joined, facts, "get_test_writer_assignment",
			), "join test-writer copy")
		}
		var carryErr error
		carried, carryErr = carryTesterWork(work, wc, repo, owned.file, c.copyJournal(owned.file, testerCopySlot))
		if carryErr != nil {
			if errors.Is(carryErr, testwriter.ErrCopyAdvanceInterrupted) {
				return nil, recordBuildError(span, genhighbay.MakeWorkingCopyBusy(testwriter.ErrCopyAdvanceInterrupted),
					"carry tests to the build target")
			}
			if errors.Is(carryErr, testwriter.ErrCopyAdvanceObsolete) {
				return nil, genhighbay.MakeWorkingCopyBusy(errors.New(
					"Your test assignment changed. Call get_test_writer_assignment again.",
				))
			}
			var collision *testwriter.IgnoredAdvanceCollision
			if errors.As(carryErr, &collision) {
				recorded, err := c.startTesterAdvanceReview(work, owned.file, collision)
				if err != nil {
					return nil, recordBuildError(span, err, "save Tester working copy review")
				}
				if !recorded {
					return nil, genhighbay.MakeWorkingCopyBusy(errors.New("Your test work changed. Read your assignment again."))
				}
				carryErr = genhighbay.MakeWorkingCopyBusy(collision)
			}
			return nil, recordBuildError(span, carryErr, "carry tests to the build target")
		}
		if info, statErr := os.Stat(folder); errors.Is(statErr, fs.ErrNotExist) || (statErr == nil && !info.IsDir()) {
			return nil, recordBuildError(span, genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
				"The test writer's folder %s is missing: ask the user to build this change again on the views page.",
				shquote.Quote(folder),
			)), "check test-writer folder")
		}
	}

	c.mu.Lock()
	held, heldState, err := c.loadWorkerBuild(principal, changeID)
	if err != nil {
		c.mu.Unlock()
		return nil, recordBuildError(span, err, "load build")
	}
	if !held.file.StartedAt.Equal(owned.file.StartedAt) {
		c.mu.Unlock()
		return nil, recordBuildError(span, genhighbay.MakeWorkingCopyBusy(errors.New(
			"A new build started while Highbay was moving your working copy; call get_test_writer_assignment again.",
		)), "load build")
	}
	// The copy was joined and carried for owned's target. A target published
	// since then, even on the same base, is a new assignment this read did
	// not prepare, so it is never recorded as read here.
	if held.file.testerTarget() != owned.file.testerTarget() {
		c.mu.Unlock()
		return nil, recordBuildError(span, genhighbay.MakeWorkingCopyBusy(errors.New(
			"The build moved to a new target while Highbay was moving your working copy; call get_test_writer_assignment again.",
		)), "load build")
	}
	if held.file.Roles != buildRolesBuilderAndTestWriter && held.file.Roles != buildRolesTestWriterOnly {
		c.mu.Unlock()
		return nil, recordBuildError(span, genhighbay.MakeNotFound(errors.New(
			"this build does not assign a test writer",
		)), "read assignment")
	}
	if !hasAgreedTerms(held.file) {
		c.mu.Unlock()
		return nil, recordBuildError(span, fmt.Errorf(
			"the build of change %q holds none of the agreed answers, examples and preserved behaviors; "+
				"the user builds this change again on the views page", held.file.ChangeID,
		), "read assignment")
	}
	outcome = cycleFromBuild(held.file, c.readTesterStep(accepted, held.file, heldState.TesterCheck)).
		work(held.file.workerWaitReason())
	c.mu.Unlock()
	if !outcome.carriesAssignment() {
		if err := c.finishTestWriterRead(ctx, principal, &outcome); err != nil {
			return nil, err
		}
		return &testWriterAssignmentRead{work: outcome}, nil
	}

	shouldPrepare := (!held.file.TestWriter.Read || carried) && held.file.TestWriter.State == testsAssigned
	if shouldPrepare {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// The saved operation owns the Tester copy from before the first
		// command, so a crash or an unconfirmed stop leaves it for the
		// owner to confirm, and its confirmation prepares again. Its lock
		// is released before the outcome is saved, so the outcome says the
		// preparation ended; a confirmation in between gives the next
		// attempt, which saveBuildPreparation refuses to save over or serve.
		op, lock, err := c.startTesterPreparation(work, held.file)
		if err != nil {
			return nil, recordBuildError(span, err, "save test preparation")
		}
		if op == nil {
			return nil, recordBuildError(span, genhighbay.MakeWorkingCopyBusy(errors.New(
				"Highbay changed your test work; call get_test_writer_assignment again.",
			)), "save test preparation")
		}
		span.SetAttributes(attribute.String("highbay.check.op_id", op.ID))
		command, workspace, prepErr := c.buildSuiteCommand(work, held.file.testsBaseCommit())
		var copy buildCopy
		if prepErr == nil {
			if c.buildCopyFactory != nil || !hasCopy {
				copy, prepErr = c.openBuildCopy(work, workspace, command, held.file.DesignDeps)
			} else {
				copy, prepErr = c.newWriterBuildCopy(wc, command, held.file.DesignDeps)
			}
		}
		if prepErr == nil {
			prepErr = work.Err()
		}
		if prepErr == nil {
			prepErr = copy.Prepare(work, testwriter.TestsRole.Branch(held.file.Number), held.file.testsBaseCommit(), held.file.Stories)
		}
		if author := (*testwriter.AuthorError)(nil); prepErr != nil && !errors.As(prepErr, &author) {
			span.RecordError(prepErr)
			span.SetStatus(codes.Error, "prepare required tests")
		}
		var cleanupErr error
		if !goCommandsMayRun(prepErr) {
			cleanupErr = c.cards.clearTesterCheckEvidence(lock)
		}
		if err := releaseCheckLock(lock); err != nil {
			span.RecordError(err)
		}
		if cleanupErr != nil {
			return nil, recordBuildError(span, cleanupErr, "clear test preparation evidence")
		}
		var saveErr error
		held, outcome, saveErr = c.saveBuildPreparation(work, held.file, prepErr, op)
		if refused := (*goa.ServiceError)(nil); errors.As(saveErr, &refused) && !refused.Fault {
			return nil, saveErr
		}
		if saveErr != nil {
			span.RecordError(errors.New("saved build preparation could not be recorded"))
			span.SetStatus(codes.Error, "record build preparation")
			return nil, saveErr
		}
	}

	if !outcome.carriesAssignment() {
		if err := c.finishTestWriterRead(ctx, principal, &outcome); err != nil {
			return nil, err
		}
		return &testWriterAssignmentRead{work: outcome}, nil
	}

	required, err := requiredStoryTests(held.file.Stories, held.file.Answers)
	if err != nil {
		return nil, fmt.Errorf("name the required tests of change %q: %w", held.file.ChangeID, err)
	}
	progress := testWriterProgress(held)
	findings := []string{}
	if progress.Tests.Kind() == genhighbay.WrittenTestProgressKindNeedsChanges {
		findings = slices.Clone(held.file.TestWriter.Findings)
	}
	assignment := &genhighbay.TestWriterAssignment{
		ChangeID:           held.file.ChangeID,
		RequestRevision:    held.file.RequestRevision,
		InForce:            held.inForce,
		Progress:           progress,
		Findings:           findings,
		WorkingFolder:      folder,
		DesignSource:       source,
		Stories:            storySummaryItems(held.file.Stories),
		RequiredTests:      required,
		Answers:            held.file.Answers,
		Examples:           held.file.Examples,
		PreservedBehaviors: held.file.PreservedBehaviors,
		CoverageStatements: cloneCoverageStatements(held.file.TestWriter.CoverageStatements),
	}
	firstRead := !outcome.cycle.read
	if err := c.finishTestWriterRead(ctx, principal, &outcome); err != nil {
		return nil, err
	}
	progress.Read = outcome.cycle.read
	if firstRead {
		span.AddEvent("assignment read for the first time")
	}
	return &testWriterAssignmentRead{work: outcome, assignment: assignment}, nil
}

// ReportTestsFinished records that the test writer finished its tests for the
// caller's change at the build's revision: the build's report number rises by
// one, the test writer's state becomes reported and any earlier verdict is
// cleared. It returns the reported work outcome (never assignment material)
// and wakes the report checker without waiting for it. After a stopped check,
// only a report for the current, already-read reissue can replace its verdict.
func (c *ControlPlane) ReportTestsFinished(
	ctx context.Context,
	p *genhighbay.ReportTestsFinishedPayload,
) (*genhighbay.TestWriterAssignmentOutcome, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.report_tests_finished", trace.WithAttributes(
		attribute.String("highbay.change_id", p.ChangeID),
		attribute.String("highbay.request_revision", p.RequestRevision),
	))
	defer span.End()

	// reportMu first: a report waits while the report checker confirms,
	// records and saves a verdict, so it never falls between them.
	c.reportMu.Lock()
	defer c.reportMu.Unlock()

	c.mu.RLock()
	held, state, err := c.loadWorkerBuild(principal, p.ChangeID)
	c.mu.RUnlock()
	if err != nil {
		return nil, recordBuildError(span, err, "load build")
	}
	saved := held.file
	if saved.Roles != buildRolesBuilderAndTestWriter && saved.Roles != buildRolesTestWriterOnly {
		return nil, genhighbay.MakeNotFound(errors.New("this build does not assign a test writer"))
	}
	if held.storedEvaluator {
		return nil, genhighbay.MakeConflict(errors.New("no test writer is used: this project has stored verification settings"))
	}
	if saved.RequestRevision != p.RequestRevision {
		return nil, genhighbay.MakeConflict(fmt.Errorf(
			"the test assignment for %q is for request_revision %q, not %q",
			p.ChangeID, saved.RequestRevision, p.RequestRevision,
		))
	}
	if err := checkTesterReportAdmission(saved, saved, state.TesterCheck); err != nil {
		return nil, err
	}
	if err := state.requireCopyAvailable(testerCopySlot); err != nil {
		return nil, err
	}

	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, prefix, err := resolveStarterRepo(work, c.activeWorkspaceDir)
	if err != nil {
		return nil, recordBuildError(span, err, "read project repository")
	}
	folder := filepath.Join(c.activeWorkspaceDir, testwriter.Folder, filepath.FromSlash(prefix))
	wc, hasCopy, err := testwriter.OpenCopy(work, c.activeWorkspaceDir, testwriter.TestsRole)
	if err != nil {
		return nil, recordBuildError(span, err, "open test-writer copy")
	}
	if !hasCopy {
		return nil, recordBuildError(span, genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
			"The test writer's folder %s is missing: ask the user to build this change again on the views page.",
			shquote.Quote(folder),
		)), "open test-writer copy")
	}
	// The report's copy starts at its pin: Pin holds the copy's folder and its
	// Git registration folder open, every later read goes through the pinned
	// copy, and a published report hands the pin to the report checker.
	var pin *testwriter.CopyPin
	defer func() { c.reports.closeReportCopy(pin) }()
	pin, err = wc.Pin()
	if err != nil {
		return nil, recordBuildError(span, reportCopyRefusal(folder, err), "pin test-writer copy")
	}
	wc = pin.Copy()
	ownBranch := testwriter.TestsRole.Branch(saved.Number)
	exists, err := copyBranchExists(work, repo, ownBranch)
	if err != nil {
		return nil, recordBuildError(span, err, "check assignment read")
	}
	if !exists {
		return nil, recordBuildError(span, genhighbay.MakeAssignmentUnread(fmt.Errorf(
			"Change %s's build started after your last read: stop your current work, then call get_test_writer_assignment.",
			saved.ChangeID,
		)), "check assignment read")
	}
	if info, statErr := os.Stat(folder); errors.Is(statErr, fs.ErrNotExist) || (statErr == nil && !info.IsDir()) {
		return nil, recordBuildError(span, genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
			"The test writer's folder %s is missing: ask the user to build this change again on the views page.",
			shquote.Quote(folder),
		)), "check test-writer folder")
	}
	facts, factsErr := wc.Facts(work)
	if factsErr != nil {
		return nil, recordBuildError(span, reportCopyRefusal(folder, factsErr), "read test-writer copy")
	}
	if facts.Detached || facts.Branch != ownBranch || facts.Operation != "none" || facts.IndexLock != "" {
		return nil, recordBuildError(span, copyOffBranchRefusal(
			testwriter.TestsRole, saved.ChangeID, ownBranch, true, facts, "report_tests_finished",
		), "check test-writer copy")
	}
	// A report is checked only on a branch that holds the build's current
	// base, and its check confirms that again before any Go command runs.
	// When the Tester's next read returns the assignment, a report from a
	// branch without that base is refused here, so that read moves the copy
	// at once. Otherwise, as after a check that could not run, the read
	// returns no assignment: the report is admitted, and its check states the
	// same finding, whose read returns the assignment. The locked admission
	// below refuses the report if this target or state no longer holds.
	// Only whether the outcome carries an assignment is read, never a step.
	if cycleFromBuild(saved, testerCheckReading{}).work("").carriesAssignment() {
		testsBase := saved.testsBaseCommit()
		included, err := buildCommitInHistory(work, repo, testsBase, "refs/heads/"+ownBranch)
		if err != nil {
			return nil, recordBuildError(span, err, "check tests branch base")
		}
		if !included {
			return nil, recordBuildError(span, genhighbay.MakeAssignmentUnread(fmt.Errorf(
				"Change %s's tests branch %s does not include this build's current base %s. "+
					"Call get_test_writer_assignment, then report again on the assignment it returns.",
				saved.ChangeID, ownBranch, testsBase,
			)), "check tests branch base")
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	held, state, err = c.loadWorkerBuild(principal, p.ChangeID)
	if err != nil {
		return nil, recordBuildError(span, err, "load build")
	}
	if !held.file.StartedAt.Equal(saved.StartedAt) {
		return nil, recordBuildError(span, genhighbay.MakeAssignmentUnread(fmt.Errorf(
			"Change %s's build started after your last read: stop your current work, then call get_test_writer_assignment.",
			held.file.ChangeID,
		)), "check assignment read")
	}
	if held.file.Roles != buildRolesBuilderAndTestWriter && held.file.Roles != buildRolesTestWriterOnly {
		return nil, genhighbay.MakeNotFound(errors.New("this build does not assign a test writer"))
	}
	if held.storedEvaluator {
		return nil, genhighbay.MakeConflict(errors.New("no test writer is used: this project has stored verification settings"))
	}
	if held.file.RequestRevision != p.RequestRevision {
		return nil, genhighbay.MakeConflict(fmt.Errorf(
			"the test assignment for %q is for request_revision %q, not %q",
			p.ChangeID, held.file.RequestRevision, p.RequestRevision,
		))
	}
	if err := checkTesterReportAdmission(saved, held.file, state.TesterCheck); err != nil {
		return nil, err
	}
	if err := state.requireCopyAvailable(testerCopySlot); err != nil {
		return nil, err
	}
	candidates, err := coverageCandidates(held.file)
	if err != nil {
		return nil, recordBuildError(span, err, "derive coverage candidates")
	}
	if err := testwriter.ValidateCoverageReferences(p.CoverageStatements, candidates); err != nil {
		return nil, genhighbay.MakeInvalidCoverage(err)
	}
	if err := pin.Check(); err != nil {
		return nil, recordBuildError(span, reportCopyRefusal(folder, err), "check test-writer copy")
	}
	if status, err := c.testerCheckState(state.TesterCheck); status == checkOperationUnconfirmed {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "read tester check admission")
		}
		return nil, genhighbay.MakeConflict(errTesterCheckHeld)
	}
	held.file.ReportNumber++
	held.file.TestWriter = testWriterAssignment{
		State:              testsReported,
		Read:               held.file.TestWriter.Read,
		CoverageStatements: cloneCoverageStatements(p.CoverageStatements),
	}
	state.Current = &held.file
	err = c.cards.saveProjectBuilds(state)
	if !savePublished(err) {
		return nil, recordBuildError(span, err, "save build")
	}
	c.reports.holdReportCopy(reportIdentityOf(held.file), pin)
	pin = nil
	select {
	case c.reportWake <- struct{}{}:
	default: // A wake is already waiting; the checker reads every reported build.
	}
	span.SetAttributes(attribute.String("highbay.tests_state", held.file.TestWriter.State), attribute.Int("highbay.report_number", held.file.ReportNumber))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "make reported tests durable")
		return nil, goa.Fault("Highbay accepted report %d. A disk error means the report may be lost after a restart. Read the current Tester work before reporting again.", held.file.ReportNumber)
	}
	// A reported outcome carries no step, so it reads no operation.
	snap := testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindReported, cycle: cycleFromBuild(held.file, testerCheckReading{})}
	return snap.outcome(nil), nil
}

// checkTesterReportAdmission keeps cleanup with the owner and requires a read
// of the original or reissued assignment where applicable. A report that
// began before the current reissue, or on another published target, cannot
// use a later read to replace it.
func checkTesterReportAdmission(admitted, current buildFile, op *testerCheckOperation) error {
	if op != nil && op.Confirmed {
		return genhighbay.MakeConflict(errors.New(
			"Highbay could not finish test check cleanup. Ask the project owner to check storage and confirm the earlier check again.",
		))
	}
	// A new target may reuse an existing suite, so the read can return no
	// work instead of an assignment.
	if admitted.testerTarget() != current.testerTarget() {
		return genhighbay.MakeAssignmentUnread(fmt.Errorf(
			"Change %s's build moved to a new target while Highbay was checking your report, so Highbay did not record it. "+
				"Call get_test_writer_assignment for your work on the new target.",
			current.ChangeID,
		))
	}
	if current.TestWriter.State == testsReadyToResubmit &&
		(admitted.TestWriter.State != testsReadyToResubmit ||
			admitted.ReportNumber != current.ReportNumber || !current.TestWriter.Read) {
		return genhighbay.MakeAssignmentUnread(fmt.Errorf(
			"Change %s's test assignment was reissued. Call get_test_writer_assignment, then report again.",
			current.ChangeID,
		))
	}
	if !current.TestWriter.Read && current.ReportNumber == 0 && current.TestWriter.State == testsAssigned {
		return genhighbay.MakeAssignmentUnread(fmt.Errorf(
			"Change %s's build started after your last read: stop your current work, then call get_test_writer_assignment.",
			current.ChangeID,
		))
	}
	return nil
}

// workerOwnedBuild loads the build of the caller's change changeID for worker
// operations, failing with not_found when the change or its build does not
// exist and no_build when the open build was dropped. Callers hold c.mu.
func (c *ControlPlane) workerOwnedBuild(principal Principal, changeID string) (heldBuild, error) {
	held, _, err := c.loadWorkerBuild(principal, changeID)
	return held, err
}

// loadWorkerBuild reads the authorized build and the project record holding
// it, so a delivery can save the validated record without reading it again.
// Callers hold c.mu.
func (c *ControlPlane) loadWorkerBuild(
	principal Principal, changeID string,
) (heldBuild, projectBuilds, error) {
	record, err := c.ownedCard(principal, changeID)
	if err != nil {
		return heldBuild{}, projectBuilds{}, err
	}
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return heldBuild{}, projectBuilds{}, err
	}
	if state.Current == nil || state.Current.ChangeID != changeID || !c.usableBuild(*state.Current) {
		return heldBuild{}, projectBuilds{}, genhighbay.MakeNotFound(fmt.Errorf("change_id %q has no usable build; start a new build on the views page", changeID))
	}
	saved := *state.Current
	switch saved.workerWaitReason() {
	case workerWaitOwner:
		return heldBuild{}, projectBuilds{}, pausedBuildWork()
	case workerWaitTargetSetup:
		return heldBuild{}, projectBuilds{}, preparingBuildWork()
	}
	provenance, hasProvenance, err := c.cards.loadMadeFrom()
	if err != nil {
		return heldBuild{}, projectBuilds{}, err
	}
	if hasProvenance && buildDropped(provenance, saved) {
		return heldBuild{}, projectBuilds{}, genhighbay.MakeNoBuild(fmt.Errorf(
			"The user dropped change %s: stop work on it; make no more edits or commits for it. The user starts builds on the views page.",
			saved.ChangeID,
		))
	}
	return heldBuild{
		file: saved, record: record, inForce: buildInForce(saved, record), storedEvaluator: c.storedEvaluator(),
	}, state, nil
}

// copyBranchExists reports whether refs/heads/<branch> resolves to an object
// in repo. Only Git's confirmation that the ref is absent reports false with
// no error. An unreadable ref, missing object, or canceled lookup returns an
// error before callers decide whether to refuse a worker or create a branch.
func copyBranchExists(ctx context.Context, repo, branch string) (bool, error) {
	ref := "refs/heads/" + branch
	_, err := runGitRead(ctx, repo, "show-ref", "--verify", "--quiet", ref)
	if err == nil {
		return true, nil
	}
	// Verification exits 1 for both missing refs and some broken refs.
	// The existence check reserves exit 2 for an absent ref. If the ref
	// exists, the original verification failure still applies.
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		_, lookupErr := runGitRead(ctx, repo, "show-ref", "--exists", ref)
		if errors.As(lookupErr, &exit) && exit.ExitCode() == 2 {
			return false, nil
		}
		if lookupErr != nil {
			err = lookupErr
		}
	}
	return false, fmt.Errorf("look up branch %s: %w", branch, err)
}

// copyOffBranchRefusal builds the structured CopyOffBranch error and its
// role-specific recovery prose for a worker copy that cannot join or is off its
// build branch, in the middle of a Git operation, or holding an index lock.
func copyOffBranchRefusal(
	role testwriter.Role,
	changeID, ownBranch string,
	joined bool,
	facts testwriter.CopyFacts,
	operation string,
) *genhighbay.CopyOffBranch {
	isTester := role == testwriter.TestsRole
	var branchPtr *string
	if !facts.Detached && facts.Branch != "" {
		b := facts.Branch
		branchPtr = &b
	}
	var buildBranchPtr *string
	if joined {
		b := ownBranch
		buildBranchPtr = &b
	}
	uncommitted := slices.Clone(facts.Uncommitted)
	if uncommitted == nil {
		uncommitted = []string{}
	}

	var parts []string
	switch {
	case !joined && facts.Detached:
		parts = append(parts, "Your working copy has a detached HEAD (not on any branch).")
	case !joined:
		parts = append(parts, fmt.Sprintf("Your working copy is on branch %s.", formatRefusalBranch(facts.Branch)))
	case facts.Detached:
		parts = append(parts, fmt.Sprintf("Your working copy has a detached HEAD (not on any branch); change %s is built on %s.", changeID, ownBranch))
	case facts.Branch != ownBranch:
		parts = append(parts, fmt.Sprintf("Your working copy is on branch %s; change %s is built on %s.", formatRefusalBranch(facts.Branch), changeID, ownBranch))
	default:
		parts = append(parts, fmt.Sprintf("Your working copy is on %s for change %s.", ownBranch, changeID))
	}

	if facts.Operation != "none" {
		opLabel := strings.ReplaceAll(facts.Operation, "_", "-")
		if !isTester {
			parts = append(parts, fmt.Sprintf("A %s is in progress in your working copy. Wait for it to finish or ask the person to review it.", opLabel))
		} else {
			parts = append(parts, fmt.Sprintf("A %s is in progress in your working copy: abort it.", opLabel))
		}
	}
	if facts.IndexLock != "" {
		lockPath := shquote.Quote(facts.IndexLock)
		if isTester {
			parts = append(parts, fmt.Sprintf(
				"Git's index lock (%s) exists in your working copy: wait for the running git command to finish, or remove %s if no git process is running.",
				lockPath, lockPath,
			))
		} else {
			parts = append(parts, fmt.Sprintf("Git holds the index lock %s. Wait for the Git command to finish. If it remains locked, ask the person to review the copy.", lockPath))
		}
	}

	switch {
	case facts.UncommittedCount == 0:
		parts = append(parts, "Uncommitted: none.")
	case facts.UncommittedCount <= len(uncommitted):
		parts = append(parts, fmt.Sprintf("Uncommitted (%d): %s.", facts.UncommittedCount, strings.Join(uncommitted, ", ")))
	default:
		parts = append(parts, fmt.Sprintf("Uncommitted (%d, first %d): %s.", facts.UncommittedCount, len(uncommitted), strings.Join(uncommitted, ", ")))
	}

	switch {
	case len(facts.StagedOnly) > 0:
		parts = append(parts, fmt.Sprintf(
			"Switching to %s would discard staged work for %s. Highbay kept the copy on %s. Inspect the staged versions and save any you need, reconcile them with your files, then call %s again.",
			ownBranch, testwriter.ShownStagedPaths(facts.StagedOnly), formatRefusalBranch(facts.Branch), operation,
		))
	case facts.IncompleteSwitch:
		parts = append(parts, fmt.Sprintf(
			"Highbay kept the working files and index. Save the affected working files and any staged versions in a local backup or stash, then return the copy to a clean checkout without forcing a switch. Move any ignored files blocking the switch out of the copy. Then call %s again.",
			operation,
		))
	case !isTester && (facts.Operation != "none" || facts.IndexLock != ""):
		parts = append(parts, fmt.Sprintf("Highbay kept the copy. When Git releases it, call %s again.", operation))
	case !isTester && len(facts.ConflictPaths) > 0:
		parts = append(parts, fmt.Sprintf(
			"Highbay kept your copy. Ignored files blocking the switch (%d). Ask the person to review the working copy before you call %s again.",
			len(facts.ConflictPaths), operation,
		))
	case isTester && len(facts.ConflictPaths) > 0:
		parts = append(parts, fmt.Sprintf(
			"Highbay kept your copy. Check %s before switching to %s. Resolve any Git conflict, save staged edits before unstaging them, and move any ignored file that the new branch would overwrite. Then call %s again.",
			testwriter.ShownName(facts.ConflictPaths[0]), ownBranch, operation,
		))
	case joined && facts.Branch == ownBranch && facts.IndexLock == "" && facts.Step != "":
		parts = append(parts, facts.Step)
	case !joined && !isTester:
		parts = append(parts, fmt.Sprintf(
			"Highbay kept the copy. Change %s expects branch %s. After preserving any existing changes, call %s again.",
			changeID, ownBranch, operation,
		))
	case !joined:
		parts = append(parts, fmt.Sprintf(
			"Highbay puts it on change %s's new branch %s only when nothing is uncommitted, or when it is on an earlier numbered highbay/tests branch, where Highbay commits what is left. Return your copy to an earlier highbay/tests branch with your files, where Highbay commits them, or remove them; then call %s again.",
			changeID, ownBranch, operation,
		))
	case !isTester:
		parts = append(parts, fmt.Sprintf("Highbay kept the copy. Review any changes whose owner is unclear with the person. When the copy can serve %s, call %s again.", ownBranch, operation))
	default:
		parts = append(parts, fmt.Sprintf("Put your test files on %s, uncommitted (Highbay commits what it accepts), and call %s again.", ownBranch, operation))
	}

	return &genhighbay.CopyOffBranch{
		Name:             "copy_off_branch",
		Message:          strings.Join(parts, " "),
		Branch:           branchPtr,
		BuildBranch:      buildBranchPtr,
		Operation:        facts.Operation,
		Uncommitted:      uncommitted,
		UncommittedCount: facts.UncommittedCount,
	}
}

// hasAgreedTerms reports whether a build carries agreed terms and at least
// one example or Story for the Tester to cover.
func hasAgreedTerms(saved buildFile) bool {
	return saved.Answers != nil && saved.Examples != nil && saved.PreservedBehaviors != nil &&
		(len(saved.Examples) > 0 || len(saved.Stories) > 0)
}

// formatRefusalBranch formats a branch name from CopyFacts for recovery prose.
func formatRefusalBranch(branch string) string {
	if branch == "a name that is not shown" {
		return branch
	}
	return shquote.Quote(branch)
}
