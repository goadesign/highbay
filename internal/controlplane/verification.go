package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/modelsettings"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// VerificationConfig is the operator's Checkpoint 4 configuration: what is
// built, which evaluator suite runs, and where runs and reports live. A caller
// of verify_change names only the Change Card revision and the candidate
// commit; everything here comes from the operator, so a builder cannot choose
// how its own work is graded.
type VerificationConfig struct {
	// RunsDir holds one directory per verification run (see verifyrun). It
	// must be private to the evaluator.
	RunsDir string
	// Plan is the operator's part of every run's verify.Plan: CandidateRepo,
	// CandidateModule, Binaries, SuiteRepo, SuiteCommit, SuiteModule,
	// SuiteCommand and ReportDir. CandidateCommit, RequestRevision and
	// WorkDir are set per run and must be empty here. RunsDir grows by one
	// directory per run, kept as evidence; the operator prunes it.
	Plan verify.Plan
	// Command is the argument list that runs this highbay executable; runs
	// start `<Command> verify-run supervise <dir> <build-cache-dir>`.
	Command []string
	// Timeout is how long a run may take before it is stopped and recorded
	// as interrupted.
	Timeout time.Duration
}

// writtenTestsNotice is the fixed sentence every result of a run with written
// tests carries.
const writtenTestsNotice = "These tests were written by a separate agent on this machine and are not isolated from the builder."

// errVerificationUnavailable is returned by the CP4 verification methods of a
// control plane without a VerificationConfig.
var errVerificationUnavailable = errors.New("verification is not configured on this control plane")

// VerifyChange starts Checkpoint 4 verification of a candidate commit for the
// caller's confirmed Change Card revision and returns at once with the run in
// the running state. The caller must own the card, the card must be
// confirmed, and request_revision must be its current revision. Both test
// sources require the current open build, its read builder assignment and a
// candidate belonging to that build; verificationPlan then chooses the tests
// and checks the committed test layout. The run is accepted into its own
// directory under the runs folder and carried out by processes that outlive
// this call and this server (see verifyrun).
func (c *ControlPlane) VerifyChange(ctx context.Context, p *genhighbay.VerifyChangePayload) (*genhighbay.VerificationRun, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if _, none := c.verifier.(noVerification); none {
		return nil, genhighbay.MakeNotImplemented(errVerificationUnavailable)
	}
	if err := c.verifiableCard(principal, p.ChangeID, p.RequestRevision); err != nil {
		return nil, err
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.start_verification",
		trace.WithAttributes(attribute.String("highbay.change_id", p.ChangeID)))
	defer span.End()
	// The caller owns the copy turn through readiness, candidate preflight and
	// acceptance. Verification never joins a copy or marks an assignment read.
	_, releaseTurn, turnErr := c.acquireBuilderCallerTurn(
		principal,
		"Highbay is using the builder's working copy; call verify_change again when that operation has ended.",
	)
	if turnErr != nil {
		var busy *goa.ServiceError
		if errors.As(turnErr, &busy) && busy.Name == "working_copy_busy" {
			return nil, genhighbay.MakeConflict(errors.New("Highbay is using the builder's working copy; call verify_change again when that operation has ended."))
		}
		return nil, verificationStartInputError(span, p.ChangeID, turnErr)
	}
	defer releaseTurn()
	c.mu.RLock()
	held, err := c.verificationBuild(principal, p.ChangeID, p.RequestRevision)
	c.mu.RUnlock()
	if err != nil {
		return nil, verificationStartInputError(span, p.ChangeID, err)
	}
	c.workspaceMu.RLock()
	if !held.file.TestWriterOnly && (!allSlicesCheckedAt(held.file) || held.file.AssembledCommit == "") {
		err = genhighbay.MakeConflict(errors.New(
			"Highbay starts Studio verification once every service slice has passed check_project and the tests are ready.",
		))
	} else if p.CandidateCommit != held.file.AssembledCommit {
		err = genhighbay.MakeConflict(fmt.Errorf(
			"candidate_commit %s does not match this Studio build's assembled candidate commit %s: see the assembled commit in the build view",
			p.CandidateCommit, held.file.AssembledCommit,
		))
	}
	c.workspaceMu.RUnlock()
	if err != nil {
		return nil, verificationStartInputError(span, p.ChangeID, err)
	}
	run, err := c.acceptVerificationRun(ctx, principal, held.file, p.CandidateCommit, span)
	if errors.Is(err, errStartupReviewNeeded) {
		return nil, genhighbay.MakeConflict(err)
	}
	return run, err
}

// acceptVerificationRun verifies the candidate and records the same immutable
// target and tests for Builder starts and owner requests to check again.
func (c *ControlPlane) acceptVerificationRun(
	ctx context.Context, principal Principal, held buildFile, candidate string, span trace.Span,
) (*genhighbay.VerificationRun, error) {
	run, _, err := c.acceptVerificationRunWithDedupe(ctx, principal, held, candidate, span, false)
	return run, err
}

// acceptVerificationRunWithDedupe starts verification for candidate and, when
// dedupeCurrent is true, atomically skips starting if any run for the exact
// current build inputs already exists under c.studioRunMu. A successful start
// clears any saved AutoVerifyFailure on the open build.
func (c *ControlPlane) acceptVerificationRunWithDedupe(
	ctx context.Context, principal Principal, held buildFile, candidate string, span trace.Span, dedupeCurrent bool,
) (*genhighbay.VerificationRun, bool, error) {
	target := held.newestAcceptedTarget()
	if target == nil || !held.targetSetupAcceptsWork() {
		return nil, false, genhighbay.MakeConflict(errors.New("Finish preparing this build target before verifying it."))
	}
	workspace := c.currentWorkspaceDir()
	ready, err := c.runReadiness(ctx, workspace, held, candidate)
	if err != nil {
		if errors.Is(err, errStartupReviewNeeded) {
			return nil, false, err
		}
		return nil, false, verificationStartInputError(span, held.ChangeID, err)
	}
	if err := c.checkVerificationCandidate(ctx, workspace, held, candidate); err != nil {
		return nil, false, verificationStartInputError(span, held.ChangeID, err)
	}
	verCfg, coverage, err := c.verificationPlan(ctx, principal, held.ChangeID, held.RequestRevision, candidate)
	if err != nil {
		return nil, false, err
	}
	// The Studio contract checks compile the design, so they run only once
	// the plan has tests that can run: a caller whose tests cannot run is
	// refused without waiting for a compile, in the order start_live_target
	// uses. When the accepted project commit is itself the candidate, the
	// plan checks its build layout and binds the newly accepted test commit.
	if !held.checksCurrentProject(candidate) {
		if err := c.checkStudioCandidateContracts(ctx, workspace, held, candidate); err != nil {
			return nil, false, verificationStartInputError(span, held.ChangeID, err)
		}
	}
	locations, err := verifiedServiceLocations(ctx, workspace, held)
	if err != nil {
		return nil, false, verificationStartInputError(span, held.ChangeID, err)
	}
	runID := verifyrun.NewRunID()
	plan := verCfg.Plan
	ready.bind(&plan)
	// The work directory lives inside the run's own directory, which only
	// the evaluator can read; it is kept as the run's evidence.
	plan.WorkDir = filepath.Join(verCfg.RunsDir, runID, "work")
	// Provider settings are supplied only to the operator's evaluator.
	var settings []modelsettings.Settings
	if plan.Tests == verify.TestsEvaluator {
		settings = c.evaluatorSettings()
	}
	// Hold the target comparison through request publication. A pending target
	// or repair cannot take effect between the comparison and acceptance.
	c.studioRunMu.Lock()
	defer c.studioRunMu.Unlock()
	c.mu.RLock()
	rLocked := true
	defer func() {
		if rLocked {
			c.mu.RUnlock()
		}
	}()
	current, err := c.buildForVerificationStart(ctx, principal, workspace, held, target.ID)
	if err != nil {
		return nil, false, verificationStartInputError(span, held.ChangeID, err)
	}
	if current.Number != held.Number || !current.StartedAt.Equal(held.StartedAt) ||
		current.BaseGeneration != held.BaseGeneration ||
		current.AssembledCommit != candidate ||
		(!current.TestWriterOnly && !allSlicesCheckedAt(current)) {
		return nil, false, genhighbay.MakeConflict(errors.New("The candidate changed while preparing verification. Review the current build and verify again."))
	}
	if err := c.checkStartupApproval(plan.Startup); err != nil {
		return nil, false, verificationStartInputError(span, held.ChangeID, err)
	}
	if dedupeCurrent {
		exists, _, existsErr := c.currentVerificationRunsLocked(principal, current)
		if existsErr != nil {
			return nil, false, existsErr
		}
		if exists {
			return nil, true, nil
		}
	}
	story, err := c.acceptedVerificationStory(current, target, coverage)
	if err != nil {
		return nil, false, verificationStartInputError(span, held.ChangeID, err)
	}
	story.ServiceLocations = locations
	req := verifyrun.Request{
		RunID: runID, Owner: principal.ID, ChangeID: current.ChangeID,
		AcceptedAt: time.Now().UTC(), Timeout: verCfg.Timeout, Plan: plan, StoryContext: story,
	}
	inputsCurrent, err := c.currentVerificationInputs(principal, current.ChangeID, req)
	if err != nil {
		return nil, false, verificationStartInputError(span, held.ChangeID, err)
	}
	if !inputsCurrent {
		return nil, false, genhighbay.MakeConflict(errors.New("The agreed inputs or selected tests changed before the run was accepted. Review the current build and verify again."))
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	supervisor, err := verifyrun.Start(
		verCfg.RunsDir, req, verCfg.Command, settings, c.buildCacheDir, c.verificationEnv...,
	)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "start verification run")
		return nil, false, fmt.Errorf("start verification: %w", err)
	}
	hasFailure := current.AutoVerifyFailure != nil
	rLocked = false
	c.mu.RUnlock()
	if hasFailure {
		c.mu.Lock()
		if latest, found, loadErr := c.cards.loadOpenBuild(); loadErr == nil && found &&
			latest.ChangeID == current.ChangeID && latest.StartedAt.Equal(current.StartedAt) &&
			sameAcceptedTarget(latest, current) && latest.AssembledCommit == candidate &&
			latest.AutoVerifyFailure != nil {
			latest.AutoVerifyFailure = nil
			if saveErr := c.cards.saveOpenBuild(latest); saveErr != nil {
				span.RecordError(saveErr)
			}
		}
		c.mu.Unlock()
	}
	notifyAssignmentsChanged(c.cards.assignmentsChanged)
	go c.notifyVerificationExit(supervisor.Exited, current.existingSuiteCommit() != "")
	return statusResult(req, supervisor.Accepted, inputsCurrent, nil), false, nil
}

// notifyVerificationExit reconciles the completed run with the open build
// and prompts the team to reread. A detached run can finish after shutdown.
func (c *ControlPlane) notifyVerificationExit(exited <-chan struct{}, reusedSuite bool) {
	select {
	case <-c.serverCtx.Done():
	case <-exited:
		notifyAssignmentsChanged(c.cards.assignmentsChanged)
		if reusedSuite {
			c.scheduleAutoVerification()
		}
	}
}

// currentVerificationRunsLocked reports whether verification exists for the
// exact current inputs. It also names the latest passing run that proves the
// reused suite omitted required tests, when no competing run is active.
// Callers hold c.mu.
func (c *ControlPlane) currentVerificationRunsLocked(
	principal Principal, current buildFile,
) (bool, string, error) {
	if c.runsDir == "" {
		return false, "", nil
	}
	runs, damaged, err := verifyrun.List(c.runsDir, principal.ID, current.ChangeID)
	if err != nil {
		return false, "", fmt.Errorf("read verification runs before automatic verification: %w", err)
	}
	exists, missingTestsRunID, err := c.currentVerificationDecision(principal, current, runs)
	if missingTestsRunID != "" && targetLatestUnknown(runs, damaged, current) {
		return exists, "", nil
	}
	return exists, missingTestsRunID, err
}

// currentVerificationDecision uses runs in newest-first order. Approval
// requires the latest run for the target, so an older pass cannot hide an
// omission in the latest result. A running attempt can still finish, and a
// failed report leaves the suite in place so Builders can repair the failure.
func (c *ControlPlane) currentVerificationDecision(
	principal Principal, current buildFile, runs []verifyrun.Run,
) (bool, string, error) {
	record, found, err := c.cards.load(current.ChangeID)
	if err != nil || !found || record.owner != principal.ID {
		return false, "", err
	}
	var latest *verifyrun.Run
	reusing := current.existingSuiteCommit() != ""
	for i := range runs {
		existing := &runs[i]
		if existing.Request.ChangeID != current.ChangeID ||
			existing.Request.Plan.RequestRevision != current.RequestRevision ||
			existing.Request.AcceptedAt.Before(current.StartedAt) || existing.Request.ReplaysRunID != "" {
			continue
		}
		if !c.verificationInputsCurrent(record, current, true, existing.Request) {
			continue
		}
		if !reusing || existing.State.Kind == verifyrun.StateRunning {
			return true, "", nil
		}
		if latest == nil {
			latest = existing
		}
	}
	if latest == nil {
		return false, "", nil
	}
	if latest.State.Kind != verifyrun.StateCompleted || !latest.State.Report.Passed {
		return true, "", nil
	}
	missing, err := latest.MissingStoryTests()
	if err != nil || len(missing) == 0 {
		return true, "", err
	}
	return true, latest.Request.RunID, nil
}

// checkVerificationCandidate applies the same Git checks that the candidate is
// the build's own commit to every way of starting verification, before the
// plan reads the candidate's layout.
func (c *ControlPlane) checkVerificationCandidate(
	ctx context.Context, workspace string, build buildFile, candidate string,
) error {
	check, err := c.checkCandidateBuildCommit(ctx, workspace, build, candidate)
	if err != nil {
		return err
	}
	return candidateBuildRefusal(candidate, build, check)
}

// buildForVerificationStart is the owning operation's final admission read.
// Callers hold c.mu through acceptance.
func (c *ControlPlane) buildForVerificationStart(
	ctx context.Context, principal Principal, workspace string, held buildFile, targetID string,
) (buildFile, error) {
	if principal.Kind == CallerUser {
		return c.buildTargetForVerification(ctx, workspace, targetID)
	}
	current, err := c.verificationBuild(principal, held.ChangeID, held.RequestRevision)
	if err != nil {
		return buildFile{}, err
	}
	target := current.file.newestAcceptedTarget()
	if target == nil || target.ID != targetID || !current.file.targetSetupAcceptsWork() {
		return buildFile{}, genhighbay.MakeConflict(errors.New("The open build changed while preparing verification. Read your current assignment and verify again."))
	}
	return current.file, nil
}

// verificationStartInputError preserves declared refusals and keeps raw input
// read failures on the operation span, outside the builder's public response.
func verificationStartInputError(span trace.Span, changeID string, err error) error {
	var layout *layoutRefusal
	if errors.As(err, &layout) {
		return refuseNoTestLayout(layout)
	}
	var refusal goa.GoaErrorNamer
	if errors.As(err, &refusal) {
		return err
	}
	span.RecordError(err)
	span.SetStatus(codes.Error, "read verification inputs")
	return fmt.Errorf("start verification for %q: saved verification inputs could not be read", changeID)
}

// verifiableCard checks, under the read lock, that principal owns the card
// changeID, that it is confirmed and that revision is its current revision.
func (c *ControlPlane) verifiableCard(principal Principal, changeID, revision string) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	record, err := c.confirmedCard(principal, changeID)
	if err != nil {
		return err
	}
	if record.card.RequestRevision != revision {
		return genhighbay.MakeConflict(fmt.Errorf("request_revision mismatch for %q: got %q, want %q", changeID, revision, record.card.RequestRevision))
	}
	return nil
}

// confirmedCard checks ownership and confirmation under the caller's c.mu.
// Both verification and live starts use this boundary; live starts derive the
// revision from this same read rather than guessing a caller-supplied revision.
func (c *ControlPlane) confirmedCard(principal Principal, changeID string) (storedChangeCard, error) {
	record, err := c.ownedCard(principal, changeID)
	if err != nil {
		var serviceErr *goa.ServiceError
		if errors.As(err, &serviceErr) && serviceErr.Name == "not_found" {
			return storedChangeCard{}, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q: take the change_id from get_builder_assignment", changeID))
		}
		return storedChangeCard{}, err
	}
	if record.card.Status != StatusConfirmed {
		return storedChangeCard{}, genhighbay.MakeConflict(errors.New(
			"The current version of this request is not agreed yet, so its results can't be verified or started. The user agrees to it in Design."))
	}
	return record, nil
}

// GetVerification returns the state of a verification run to the principal
// that started it. The run is read from its directory, not from the Change
// Card, so it keeps the revision it was started for and stays readable after
// the card changes or this server restarts. A completed run returns only the
// builder view of its report. A test writer reads only the runs of a change it
// holds an assignment for (testWriterHolds); any other is forbidden.
func (c *ControlPlane) GetVerification(ctx context.Context, p *genhighbay.GetVerificationPayload) (*genhighbay.VerificationRun, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_verification",
		trace.WithAttributes(attribute.String("highbay.run_id", p.RunID)))
	defer span.End()
	req, state, inputsCurrent, err := c.readVerificationRun(principal, p.RunID, span)
	if err != nil {
		return nil, err
	}
	showBinaries := false
	if state.Kind == verifyrun.StateCompleted {
		showBinaries, err = c.verificationBinariesVisible(ctx, principal)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "resolve promotion target")
			return nil, fmt.Errorf("read verification %q: promotion settings could not be read", p.RunID)
		}
	}
	binariesDir, err := verificationBinariesDirectory(req, state, showBinaries)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read verification binaries location")
		return nil, fmt.Errorf("read verification %q: saved binaries location could not be read", p.RunID)
	}
	return statusResult(req, state, inputsCurrent, binariesDir), nil
}

// readVerificationRun reads and authorizes one run once, preserving its full
// report privately for owner checks while each caller chooses its safe result.
func (c *ControlPlane) readVerificationRun(
	principal Principal, runID string, span trace.Span,
) (verifyrun.Request, verifyrun.State, bool, error) {
	req, state, err := c.readOwnedVerificationRun(principal, runID, span)
	if err != nil {
		return verifyrun.Request{}, verifyrun.State{}, false, err
	}
	if req.ReplaysRunID != "" {
		return req, state, false, nil
	}
	c.mu.RLock()
	if principal.Kind == CallerTestWriter {
		holds, err := c.testWriterHolds(principal, req.ChangeID)
		if err != nil {
			c.mu.RUnlock()
			var refusal *goa.ServiceError
			if errors.As(err, &refusal) {
				return verifyrun.Request{}, verifyrun.State{}, false, err
			}
			span.RecordError(err)
			span.SetStatus(codes.Error, "read verification assignment")
			return verifyrun.Request{}, verifyrun.State{}, false, fmt.Errorf("read verification %q: saved verification inputs could not be read", runID)
		}
		if !holds {
			c.mu.RUnlock()
			return verifyrun.Request{}, verifyrun.State{}, false, genhighbay.MakeForbidden(fmt.Errorf(
				"the test writer reads only the runs of a change it has an assignment for, and change %q has none", req.ChangeID))
		}
	}
	inputsCurrent, err := c.currentVerificationInputs(principal, req.ChangeID, req)
	c.mu.RUnlock()
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read verification inputs")
		return verifyrun.Request{}, verifyrun.State{}, false, fmt.Errorf("read verification %q: saved verification inputs could not be read", runID)
	}
	return req, state, inputsCurrent, nil
}

// readOwnedVerificationRun verifies the saved run's project owner.
// Callers still enforce any additional restrictions for their role.
func (c *ControlPlane) readOwnedVerificationRun(
	principal Principal, runID string, span trace.Span,
) (verifyrun.Request, verifyrun.State, error) {
	runsDir := c.runsDir
	if runsDir == "" {
		return verifyrun.Request{}, verifyrun.State{}, genhighbay.MakeNotImplemented(errVerificationUnavailable)
	}

	c.mu.RLock()
	req, state, err := verifyrun.Read(runsDir, runID)
	c.mu.RUnlock()
	switch {
	case req.Owner == "" && errors.Is(err, fs.ErrNotExist):
		return verifyrun.Request{}, verifyrun.State{}, genhighbay.MakeNotFound(fmt.Errorf("unknown run_id %q", runID))
	case req.Owner != principal.ID && req.Owner != "":
		// Checked before any later read error, whose text may name
		// evaluator paths.
		return verifyrun.Request{}, verifyrun.State{}, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of run_id %q", principal.ID, runID))
	case req.ReplaysRunID != "" && principal.Kind != CallerUser:
		return verifyrun.Request{}, verifyrun.State{}, genhighbay.MakeForbidden(errors.New("only the project owner can read this replay"))
	case err != nil:
		span.RecordError(err)
		span.SetStatus(codes.Error, "read verification run")
		return verifyrun.Request{}, verifyrun.State{}, fmt.Errorf("read verification %q: saved verification record could not be read", runID)
	}
	return req, state, nil
}

// ListVerifications returns all Checkpoint 4 verification runs started by the
// caller for the named Change Card, ordered newest first by accepted_at
// (tie-broken by run_id). The caller must own the card; listing works whether
// the card is currently confirmed or in needs_confirmation after a later
// revision. Each completed run returns only the builder view of its report. A
// test writer lists only the runs of a change it holds an assignment for
// (testWriterHolds); any other is forbidden.
func (c *ControlPlane) ListVerifications(ctx context.Context, p *genhighbay.ListVerificationsPayload) (*genhighbay.VerificationListResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	runsDir := c.runsDir
	if runsDir == "" {
		return nil, genhighbay.MakeNotImplemented(errVerificationUnavailable)
	}
	_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.list_verifications",
		trace.WithAttributes(attribute.String("highbay.change_id", p.ChangeID)))
	defer span.End()

	c.mu.RLock()
	record, exists, err := c.cards.load(p.ChangeID)
	if err == nil && exists && record.owner == principal.ID {
		if principal.Kind == CallerTestWriter {
			holds, holdErr := c.testWriterHolds(principal, p.ChangeID)
			if holdErr != nil || !holds {
				c.mu.RUnlock()
				if holdErr != nil {
					var refusal *goa.ServiceError
					if errors.As(holdErr, &refusal) {
						return nil, holdErr
					}
					span.RecordError(holdErr)
					span.SetStatus(codes.Error, "read verification assignment")
					return nil, fmt.Errorf("list verifications for %q: saved verification inputs could not be read", p.ChangeID)
				}
				return nil, genhighbay.MakeForbidden(fmt.Errorf(
					"the test writer reads only the runs of a change it has an assignment for, and change %q has none", p.ChangeID))
			}
		}
		build, buildFound, buildErr := c.cards.loadOpenBuild()
		if buildErr == nil {
			buildFound, buildErr = c.activeBuildFound(build, buildFound)
		}
		if buildErr != nil {
			c.mu.RUnlock()
			span.RecordError(buildErr)
			span.SetStatus(codes.Error, "read verification inputs")
			return nil, fmt.Errorf("list verifications for %q: saved verification inputs could not be read", p.ChangeID)
		}
		runs, damaged, listErr := verifyrun.List(runsDir, principal.ID, p.ChangeID)
		c.mu.RUnlock()
		if listErr != nil {
			span.RecordError(listErr)
			span.SetStatus(codes.Error, "list verification runs")
			return nil, fmt.Errorf("list verifications for %q: saved verification records could not be read", p.ChangeID)
		}
		if len(damaged) > 0 {
			// Readable runs are listed and the damaged IDs are named in
			// unreadable_run_ids: running verification again replaces the
			// unreadable record. Refusing would brick this change's list
			// forever. The damage also stays on this span, and reading
			// that one run by ID still fails.
			span.RecordError(damaged[0].Err)
			span.SetStatus(codes.Error, "list verification runs")
		}
		showBinaries := false
		for _, run := range runs {
			if run.State.Kind == verifyrun.StateCompleted {
				showBinaries, err = c.verificationBinariesVisible(ctx, principal)
				break
			}
		}
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "resolve promotion target")
			return nil, fmt.Errorf("list verifications for %q: promotion settings could not be read", p.ChangeID)
		}
		out := make([]*genhighbay.VerificationRun, 0, len(runs))
		for _, r := range runs {
			binariesDir, err := verificationBinariesDirectory(r.Request, r.State, showBinaries)
			if err != nil {
				span.RecordError(err)
				span.SetStatus(codes.Error, "read verification binaries location")
				return nil, fmt.Errorf("list verifications for %q: saved binaries location could not be read", p.ChangeID)
			}
			out = append(out, statusResult(r.Request, r.State,
				c.verificationInputsCurrent(record, build, buildFound, r.Request), binariesDir))
		}
		return &genhighbay.VerificationListResult{
			ChangeID:         p.ChangeID,
			Runs:             out,
			UnreadableRunIds: damagedRunIDs(damaged),
		}, nil
	}
	c.mu.RUnlock()
	switch {
	case err != nil:
		span.RecordError(err)
		span.SetStatus(codes.Error, "load change card")
		return nil, fmt.Errorf("list verifications for %q: saved change card could not be read", p.ChangeID)
	case !exists:
		return nil, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", p.ChangeID))
	default:
		return nil, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of change_id %q", principal.ID, p.ChangeID))
	}
}

// verificationBinariesVisible resolves publication guidance only for the user.
// Agents sharing the owner's identity neither receive a private run path nor
// depend on the user's promotion target. Callers have authorized the run and
// hold no control-plane lock while the embedding host resolves its target.
func (c *ControlPlane) verificationBinariesVisible(
	ctx context.Context,
	principal Principal,
) (bool, error) {
	if principal.Kind != CallerUser {
		return false, nil
	}
	target, err := c.resolvePromotion(ctx)
	return target != nil, err
}

// verificationBinariesDirectory projects only a completed run's recorded
// output location. It never reconstructs the work directory from a run ID or
// searches reports, and rejects an unusable saved location without exposing it.
func verificationBinariesDirectory(
	req verifyrun.Request,
	state verifyrun.State,
	visible bool,
) (*string, error) {
	if !visible || state.Kind != verifyrun.StateCompleted {
		return nil, nil
	}
	if !filepath.IsAbs(req.Plan.WorkDir) {
		return nil, errors.New("saved verification work directory is not absolute")
	}
	dir := verify.CandidateBinariesDir(req.Plan.WorkDir)
	return &dir, nil
}

// currentVerificationInputs observes the current owned card and its canonical
// build once. Historical runs remain readable without an owned card; malformed
// current records remain errors. Callers hold c.mu after authorizing access.
func (c *ControlPlane) currentVerificationInputs(
	principal Principal,
	changeID string,
	req verifyrun.Request,
) (bool, error) {
	record, exists, err := c.cards.load(changeID)
	if err != nil {
		return false, err
	}
	if !exists || record.owner != principal.ID {
		return false, nil
	}
	build, found, err := c.cards.loadOpenBuild()
	if err != nil {
		return false, err
	}
	found, err = c.activeBuildFound(build, found)
	if err != nil {
		return false, err
	}
	return c.verificationInputsCurrent(record, build, found, req), nil
}

// runTestSource renders where a run's tests came from, from its stored plan,
// which verifyrun read strictly: the operator's evaluator, or the tests a
// separate agent on this machine wrote, at the plan's suite commit, with the
// fixed notice.
func runTestSource(plan verify.Plan) genhighbay.VerificationTestSource {
	if plan.Tests == verify.TestsEvaluator {
		return genhighbay.NewVerificationTestSourceEvaluator(&genhighbay.OperatorEvaluatorTests{})
	}
	return genhighbay.NewVerificationTestSourceWrittenTests(&genhighbay.AgentWrittenTests{Commit: plan.SuiteCommit, Notice: writtenTestsNotice})
}

// testWriterHolds reports whether the test writer principal holds an
// assignment for changeID: the project verifies without a stored evaluator,
// which leaves no test writer, and ownedBuild finds a build of the change,
// which without stored settings is one started with a test writer. Callers
// hold c.mu.
func (c *ControlPlane) testWriterHolds(principal Principal, changeID string) (bool, error) {
	if c.storedEvaluator() {
		return false, nil
	}
	_, err := c.ownedBuild(principal, changeID)
	var missing *goa.ServiceError
	if errors.As(err, &missing) && missing.Name == "not_found" {
		return false, nil
	}
	return err == nil, err
}

// statusResult returns the wire form of a run: its request and its state,
// with a completed run's report reduced to the builder view and the caller's
// separately observed current-input match.
func statusResult(
	req verifyrun.Request,
	state verifyrun.State,
	inputsCurrent bool,
	binariesDir *string,
) *genhighbay.VerificationRun {
	acceptedAt := req.AcceptedAt.UTC().Format(time.RFC3339Nano)
	res := &genhighbay.VerificationRun{
		RunID:                req.RunID,
		ChangeID:             req.ChangeID,
		TargetID:             genhighbay.BuildTargetID(req.StoryContext.TargetID),
		Agreements:           runAgreementSummaries(req.StoryContext.Agreements),
		RequestRevision:      req.Plan.RequestRevision,
		CandidateCommit:      req.Plan.CandidateCommit,
		SuiteCommit:          req.Plan.SuiteCommit,
		AcceptedAt:           acceptedAt,
		InputsCurrent:        inputsCurrent,
		CandidateBinariesDir: binariesDir,
		TestSource:           runTestSource(req.Plan),
	}
	switch state.Kind {
	case verifyrun.StateRunning:
		res.State = genhighbay.NewVerificationRunStateRunning(&genhighbay.VerificationRunning{
			StartedAt: acceptedAt,
			Progress:  verificationProgress(state),
		})
	case verifyrun.StateCompleted:
		res.State = genhighbay.NewVerificationRunStateCompleted(&genhighbay.VerificationCompleted{
			SuiteID:              state.Report.Binding.SuiteID,
			Environment:          state.Report.Binding.Environment,
			Report:               builderReport(state.Report.ForBuilders()),
			MissingRequiredTests: missingStoryTestResults(verifyrun.Run{Request: req, State: state}),
		})
	case verifyrun.StateNotCompleted:
		stopped := &genhighbay.VerificationNotCompleted{
			Kind:           string(state.Result.Failure),
			Stage:          genhighbay.VerificationStage(state.Result.Stage),
			Summary:        state.Result.Summary,
			StartupFailure: verificationStartupFailureResult(state),
		}
		res.State = genhighbay.NewVerificationRunStateNotCompleted(stopped)
	}
	return res
}

// verificationStartupFailureResult projects the same safe startup outcome
// into the Build row and the opened verification run.
func verificationStartupFailureResult(state verifyrun.State) *genhighbay.VerificationStartupFailure {
	if state.Kind != verifyrun.StateNotCompleted || state.Result.Startup == nil {
		return nil
	}
	failure := state.Result.Startup
	return &genhighbay.VerificationStartupFailure{
		Resource: failure.Resource, ResourceKind: string(failure.Kind), Cause: string(failure.Cause),
		ScenarioTotal: *state.Progress.ScenarioTotal,
	}
}

// verificationProgress exposes the same safe stage in every running read.
// A settled run has no live progress.
func verificationProgress(state verifyrun.State) genhighbay.VerificationProgress {
	if state.Kind != verifyrun.StateRunning {
		return genhighbay.VerificationProgress{}
	}
	progress := state.Progress
	stage := genhighbay.VerificationStage(progress.Stage)
	if progress.ScenarioTotal == nil {
		return genhighbay.NewVerificationProgressPreparing(&genhighbay.VerificationPreparation{Stage: stage})
	}
	return genhighbay.NewVerificationProgressRunningScenarios(&genhighbay.VerificationScenarios{
		Stage: stage, ScenarioTotal: *progress.ScenarioTotal,
	})
}

// builderReport converts the builder view of a report to its wire form.
func builderReport(b verify.BuilderReport) *genhighbay.BuilderVerificationReport {
	out := &genhighbay.BuilderVerificationReport{
		ReportDigest: b.ReportDigest,
		Counts: &genhighbay.VerificationCounts{
			Required: b.Counts.Required, Passed: b.Counts.Passed, Failed: b.Counts.Failed,
			NotRun: b.Counts.NotRun, HarnessError: b.Counts.HarnessError,
		},
		Passed:      b.Passed,
		SuiteFailed: b.SuiteFailed,
		Scenarios:   make([]*genhighbay.VerificationScenario, 0, len(b.Scenarios)),
	}
	for _, s := range b.Scenarios {
		scenario := &genhighbay.VerificationScenario{ID: s.ID, Outcome: string(s.Outcome)}
		if s.Error != "" {
			scenario.Error = &s.Error
		}
		for _, check := range s.Checks {
			wire := &genhighbay.VerificationCheck{Name: check.Name, Passed: check.Passed}
			if check.Diagnostic != "" {
				wire.Diagnostic = &check.Diagnostic
			}
			scenario.Checks = append(scenario.Checks, wire)
		}
		out.Scenarios = append(out.Scenarios, scenario)
	}
	return out
}
