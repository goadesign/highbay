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
	if expected.StudioBuild {
		return c.getStudioBuilderAssignment(ctx, span, principal, expected)
	}

	select {
	case c.builderCopyTurn <- struct{}{}:
	default:
		return builderAssignmentRead{}, recordBuildError(span, genhighbay.MakeWorkingCopyBusy(errors.New(
			"Highbay is starting a build in your working folder; call get_builder_assignment again.",
		)), "acquire builder copy turn")
	}
	defer func() { <-c.builderCopyTurn }()

	c.mu.RLock()
	owned, err := c.workerOwnedBuild(principal, expected.ChangeID)
	c.mu.RUnlock()
	if err != nil {
		return builderAssignmentRead{}, recordBuildError(span, err, "load build")
	}
	if !sameBuilderTarget(owned.file, expected) {
		return builderAssignmentRead{}, recordBuildError(span, builderAssignmentChanged(), "load build")
	}
	if refusal := owned.file.builderCopyReviewRefusal(0); refusal != nil {
		return builderAssignmentRead{}, recordBuildError(span, refusal, "await working copy review")
	}

	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, folder, copyRoot, err := builderCopyFolder(work, c.activeWorkspaceDir)
	if err != nil {
		return builderAssignmentRead{}, recordBuildError(span, err, "read builder folder")
	}
	wc, hasCopy, err := testwriter.OpenCopy(work, c.activeWorkspaceDir, testwriter.BuilderRole)
	if err != nil {
		return builderAssignmentRead{}, recordBuildError(span, err, "open builder copy")
	}
	if !hasCopy && c.buildCopyFactory == nil {
		return builderAssignmentRead{}, recordBuildError(span, genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
			"The builder's folder %s is missing: ask the user to build this change again on the views page.",
			shquote.Quote(folder),
		)), "open builder copy")
	}
	if hasCopy {
		outcome, facts, joinErr := wc.Join(
			work, testwriter.BuilderRole, owned.file.Number, owned.file.Base, owned.file.ChangeID,
		)
		if joinErr != nil {
			return builderAssignmentRead{}, recordBuildError(span, joinErr, "join builder copy")
		}
		switch {
		case outcome == testwriter.ChangedDuringJoin:
			return builderAssignmentRead{}, recordBuildError(span, genhighbay.MakeWorkingCopyBusy(fmt.Errorf(
				"Files in your working folder changed while Highbay moved it to change %s; nothing was lost. Call get_builder_assignment again.",
				owned.file.ChangeID,
			)), "join builder copy")
		case outcome == testwriter.Refused || facts.IndexLock != "":
			joined := copyBranchExists(work, repo, testwriter.BuilderRole.Branch(owned.file.Number))
			refusal := c.refuseBuilderCheckout(work, owned.file, 0, wc, joined, facts, "get_builder_assignment")
			return builderAssignmentRead{}, recordBuildError(span, refusal, "join builder copy")
		}
		if info, statErr := os.Stat(folder); errors.Is(statErr, fs.ErrNotExist) || (statErr == nil && !info.IsDir()) {
			return builderAssignmentRead{}, recordBuildError(span, genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
				"The builder's folder %s is missing: ask the user to build this change again on the views page.",
				shquote.Quote(folder),
			)), "check builder folder")
		}
	}
	if err := validateBuilderFolder(folder, copyRoot); err != nil {
		return builderAssignmentRead{}, recordBuildError(span, err, "read builder folder")
	}

	c.mu.Lock()
	held, state, err := c.loadWorkerBuild(principal, expected.ChangeID)
	if err != nil {
		c.mu.Unlock()
		return builderAssignmentRead{}, recordBuildError(span, err, "load build")
	}
	if !sameBuilderTarget(held.file, owned.file) {
		c.mu.Unlock()
		return builderAssignmentRead{}, recordBuildError(span, builderAssignmentChanged(), "load build")
	}
	agreements, err := c.builderAgreements(held, "")
	if err != nil {
		c.mu.Unlock()
		return builderAssignmentRead{}, recordBuildError(span, err, "read Builder agreements")
	}
	state.Current = &held.file
	changed, err := c.commitAssignmentDelivery(ctx, state, legacyBuilderDelivery{
		build: &held.file, before: owned.file, handle: principal.CallerID,
	})
	if err != nil {
		c.mu.Unlock()
		if ctx.Err() != nil {
			return builderAssignmentRead{}, err
		}
		return builderAssignmentRead{}, recordBuildError(span, err, "save build")
	}
	if changed {
		span.AddEvent("assignment read for the first time")
	}
	c.mu.Unlock()
	c.clearUnconsumedCheck(0)
	assignment := builderAssignmentResult(held, folder)
	assignment.Agreements = agreements
	return builderAssignmentRead{assignment: assignment}, nil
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
	owned, err = c.workerOwnedBuild(principal, changeID)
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
	outcome := cycleFromBuild(owned.file).work(owned.file.workerWaitReason())
	if !outcome.carriesAssignment() {
		if err := c.finishTestWriterRead(ctx, principal, &outcome); err != nil {
			return nil, err
		}
		return &testWriterAssignmentRead{work: outcome}, nil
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
		outcome, facts, joinErr := wc.Join(
			work, testwriter.TestsRole, owned.file.Number, owned.file.testsBaseCommit(), owned.file.ChangeID,
		)
		if joinErr != nil {
			return nil, recordBuildError(span, joinErr, "join test-writer copy")
		}
		switch outcome {
		case testwriter.ChangedDuringJoin:
			return nil, recordBuildError(span, genhighbay.MakeWorkingCopyBusy(fmt.Errorf(
				"Files in your working folder changed while Highbay moved it to change %s; nothing was lost. Call get_test_writer_assignment again.",
				owned.file.ChangeID,
			)), "join test-writer copy")
		case testwriter.Refused:
			joined := copyBranchExists(work, repo, testwriter.TestsRole.Branch(owned.file.Number))
			return nil, recordBuildError(span, copyOffBranchRefusal(
				testwriter.TestsRole, owned.file.ChangeID, testwriter.TestsRole.Branch(owned.file.Number), joined, facts, "get_test_writer_assignment",
			), "join test-writer copy")
		}
		var carryErr error
		carried, carryErr = carryTesterWork(work, wc, repo, owned.file)
		if carryErr != nil {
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
	held, err := c.workerOwnedBuild(principal, changeID)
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
	outcome = cycleFromBuild(held.file).work(held.file.workerWaitReason())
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
		layout, workspace, prepErr := c.buildSuiteLayout(work, held.file.testsBaseCommit())
		var copy buildCopy
		if prepErr == nil {
			if c.buildCopyFactory != nil || !hasCopy {
				copy, prepErr = c.openBuildCopy(work, workspace, layout, held.file.DesignDeps)
			} else {
				copy, prepErr = c.newWriterBuildCopy(wc, layout, held.file.DesignDeps)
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
		var saveErr error
		held, outcome, saveErr = c.saveBuildPreparation(work, held.file, prepErr)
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

	required, err := requiredStoryTests(held.file.Stories, held.file.Answers, held.file.Examples, held.file.StudioBuild)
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
// and wakes the report checker without waiting for it.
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
	held, err := c.workerOwnedBuild(principal, p.ChangeID)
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
	if !saved.TestWriter.Read && saved.ReportNumber == 0 && saved.TestWriter.State == testsAssigned {
		return nil, recordBuildError(span, genhighbay.MakeAssignmentUnread(fmt.Errorf(
			"Change %s's build started after your last read: stop your current work, then call get_test_writer_assignment.",
			saved.ChangeID,
		)), "check assignment read")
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
	if !hasCopy && c.buildCopyFactory == nil {
		return nil, recordBuildError(span, genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
			"The test writer's folder %s is missing: ask the user to build this change again on the views page.",
			shquote.Quote(folder),
		)), "open test-writer copy")
	}
	if hasCopy {
		ownBranch := testwriter.TestsRole.Branch(saved.Number)
		if !copyBranchExists(work, repo, ownBranch) {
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
			return nil, recordBuildError(span, factsErr, "read test-writer copy")
		}
		if facts.Detached || facts.Branch != ownBranch || facts.Operation != "none" || facts.IndexLock != "" {
			return nil, recordBuildError(span, copyOffBranchRefusal(
				testwriter.TestsRole, saved.ChangeID, ownBranch, true, facts, "report_tests_finished",
			), "check test-writer copy")
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	held, err = c.workerOwnedBuild(principal, p.ChangeID)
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
	if !held.file.TestWriter.Read && held.file.ReportNumber == 0 && held.file.TestWriter.State == testsAssigned {
		return nil, recordBuildError(span, genhighbay.MakeAssignmentUnread(fmt.Errorf(
			"Change %s's build started after your last read: stop your current work, then call get_test_writer_assignment.",
			held.file.ChangeID,
		)), "check assignment read")
	}
	candidates, err := coverageCandidates(held.file)
	if err != nil {
		return nil, recordBuildError(span, err, "derive coverage candidates")
	}
	if err := testwriter.ValidateCoverageReferences(p.CoverageStatements, candidates); err != nil {
		return nil, genhighbay.MakeInvalidCoverage(err)
	}
	held.file.ReportNumber++
	held.file.TestWriter = testWriterAssignment{
		State:              testsReported,
		Read:               held.file.TestWriter.Read,
		CoverageStatements: cloneCoverageStatements(p.CoverageStatements),
	}
	if err := c.cards.saveOpenBuild(held.file); err != nil {
		return nil, recordBuildError(span, err, "save build")
	}
	select {
	case c.reportWake <- struct{}{}:
	default: // A wake is already waiting; the checker reads every reported build.
	}
	span.SetAttributes(attribute.String("highbay.tests_state", held.file.TestWriter.State), attribute.Int("highbay.report_number", held.file.ReportNumber))
	snap := testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindReported, cycle: cycleFromBuild(held.file)}
	return snap.outcome(nil), nil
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

// builderCopyReady checks that an open, undropped build exists, that the
// builder has read its assignment since the build started, and that the
// builder's working copy (.highbay-build) exists on its build branch with no
// in-progress Git operation or index lock.
//
// Callers take c.builderCopyTurn before calling builderCopyReady and hold it
// until their work with the copy finishes (a synchronous generation, or an
// asynchronous helper's completion and cleanup), pass the bound workspace (or
// hold workspaceMu.RLock), and hold no c.mu. The returned builderReadyCopy
// carries the open build, which the caller compares with the change it was
// asked about.
func (c *ControlPlane) builderCopyReady(
	ctx context.Context, workspace, operation string,
) (builderReadyCopy, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return builderReadyCopy{}, errors.New("authenticated principal is required")
	}
	if workspace == "" {
		workspace, _, _ = c.currentWorkspaceTarget()
	}

	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil {
		c.mu.RUnlock()
		return builderReadyCopy{}, err
	}
	if !found || !c.usableBuild(saved) {
		c.mu.RUnlock()
		return builderReadyCopy{}, genhighbay.MakeNoBuild(errors.New("No build is open: the user starts builds on the views page."))
	}
	record, cardFound, err := c.cards.load(saved.ChangeID)
	if err != nil {
		c.mu.RUnlock()
		return builderReadyCopy{}, err
	}
	if !cardFound {
		c.mu.RUnlock()
		return builderReadyCopy{}, genhighbay.MakeNoBuild(errors.New("No build is open: the user starts builds on the views page."))
	}
	if record.owner != principal.ID {
		c.mu.RUnlock()
		return builderReadyCopy{}, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of change_id %q", principal.ID, saved.ChangeID))
	}
	switch saved.workerWaitReason() {
	case workerWaitOwner:
		c.mu.RUnlock()
		return builderReadyCopy{}, pausedBuildWork()
	case workerWaitTargetSetup:
		c.mu.RUnlock()
		return builderReadyCopy{}, preparingBuildWork()
	}
	provenance, hasProvenance, err := c.cards.loadMadeFrom()
	if err != nil {
		c.mu.RUnlock()
		return builderReadyCopy{}, err
	}
	if hasProvenance && buildDropped(provenance, saved) {
		c.mu.RUnlock()
		return builderReadyCopy{}, genhighbay.MakeNoBuild(fmt.Errorf(
			"The user dropped change %s: stop work on it; make no more edits or commits for it. The user starts builds on the views page.",
			saved.ChangeID,
		))
	}
	held := heldBuild{file: saved, inForce: buildInForce(saved, record), storedEvaluator: c.storedEvaluator()}
	c.mu.RUnlock()

	if refusal := saved.builderCopyReviewRefusal(0); refusal != nil {
		return builderReadyCopy{}, refusal
	}
	if !saved.Builder.Read {
		return builderReadyCopy{}, genhighbay.MakeAssignmentUnread(fmt.Errorf(
			"Change %s's build started after your last assignment read. Stop your current work and call get_builder_assignment without arguments.",
			saved.ChangeID,
		))
	}

	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, folder, copyRoot, err := builderCopyFolder(work, workspace)
	if err != nil {
		return builderReadyCopy{}, err
	}
	wc, hasCopy, err := testwriter.OpenCopy(work, workspace, testwriter.BuilderRole)
	if err != nil {
		return builderReadyCopy{}, err
	}
	if !hasCopy && c.buildCopyFactory == nil {
		return builderReadyCopy{}, genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
			"The builder's folder %s is missing: ask the user to build this change again on the views page.",
			shquote.Quote(folder),
		))
	}
	if hasCopy {
		ownBranch := testwriter.BuilderRole.Branch(saved.Number)
		if !copyBranchExists(work, repo, ownBranch) {
			return builderReadyCopy{}, genhighbay.MakeAssignmentUnread(fmt.Errorf(
				"Change %s's build started after your last assignment read. Stop your current work and call get_builder_assignment without arguments.",
				saved.ChangeID,
			))
		}
		if info, statErr := os.Stat(folder); errors.Is(statErr, fs.ErrNotExist) || (statErr == nil && !info.IsDir()) {
			return builderReadyCopy{}, genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
				"The builder's folder %s is missing: ask the user to build this change again on the views page.",
				shquote.Quote(folder),
			))
		}
		facts, factsErr := wc.Facts(work)
		if factsErr != nil {
			return builderReadyCopy{}, factsErr
		}
		if facts.Detached || facts.Branch != ownBranch || facts.Operation != "none" || facts.IndexLock != "" {
			return builderReadyCopy{}, c.refuseBuilderCheckout(work, saved, 0, wc, true, facts, operation)
		}
	}
	if err := validateBuilderFolder(folder, copyRoot); err != nil {
		return builderReadyCopy{}, genhighbay.MakeUnprocessable(err)
	}
	return builderReadyCopy{
		build:    held,
		repo:     repo,
		copyRoot: copyRoot,
		folder:   folder,
	}, nil
}

// copyBranchExists reports whether refs/heads/<branch> exists in repo.
func copyBranchExists(ctx context.Context, repo, branch string) bool {
	_, err := runGitRead(ctx, repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	if err == nil {
		return true
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return false
	}
	return false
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
	case !isTester && (facts.Operation != "none" || facts.IndexLock != ""):
		parts = append(parts, fmt.Sprintf("Highbay kept the copy. When Git releases it, call %s again.", operation))
	case !joined && !isTester:
		parts = append(parts, fmt.Sprintf(
			"Highbay kept the copy. Change %s expects branch %s. After preserving any existing changes, call %s again.",
			changeID, ownBranch, operation,
		))
	case !joined:
		parts = append(parts, fmt.Sprintf(
			"Highbay puts it on change %s's new branch %s only when nothing is uncommitted, or when it is on an earlier highbay/tests branch, where Highbay commits what is left. Return your copy to an earlier highbay/tests branch with your files, where Highbay commits them, or remove them; then call %s again.",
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

// hasAgreedTerms reports whether saved carries the agreed answers, examples,
// and preserved behaviors required for Test Writer assignments and frozen
// coverage snapshots. Legacy builds written before agreed terms existed leave
// Examples empty/nil; Studio builds require non-nil slices and allow empty
// Examples when agreed Stories supply the flows and flow-scoped examples.
func hasAgreedTerms(saved buildFile) bool {
	if saved.StudioBuild {
		return saved.Answers != nil && saved.Examples != nil && saved.PreservedBehaviors != nil &&
			(len(saved.Examples) > 0 || len(saved.Stories) > 0)
	}
	return len(saved.Examples) > 0
}

// formatRefusalBranch formats a branch name from CopyFacts for recovery prose.
func formatRefusalBranch(branch string) string {
	if branch == "a name that is not shown" {
		return branch
	}
	return shquote.Quote(branch)
}
