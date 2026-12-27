// This file implements Checkpoint 5 (CP5) promotion approval recording
// (`approve_merge`) and read-time verification of saved approvals against the
// bound PromotionTarget (`currentCard`).

package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

type (
	// approvalInputs is the owned build/test selection before unlocked report work.
	approvalInputs struct {
		// target is the optional configured promotion owner.
		target PromotionTarget
		// build and base pin the target's candidate preflight.
		build buildFile
		base  string
		// run is the exact completed verification the owner selected.
		run verifyrun.Run
		// testsCommit and source are the selected tests, not caller choices.
		testsCommit string
		source      verify.TestsSource
	}

	// approvalChoice pins the exact agreed card and target after the owner's
	// current build and verification requirements have been checked.
	approvalChoice struct {
		record storedChangeCard
		card   *genhighbay.ChangeCard
		build  buildFile
		target publishedBuildTarget
	}

	// approvalChecks is the report/artifact observation to validate under the lock.
	approvalChecks struct {
		// artifacts are the staged artifacts saved on approval, empty without a target.
		artifacts map[string]string
		// candidateErr is deferred until the current build is rechecked.
		candidateErr error
	}

	// studioRunReadError wraps an internal runsDir read error during Studio
	// approval provenance checks so callers record the raw error on a span and
	// never expose evaluator filesystem paths to HTTP or MCP clients.
	studioRunReadError struct {
		err error
		// changeID names the affected change without exposing the run store.
		changeID string
	}
)

// ApproveMerge checks the exact passed run selected by the owner and saves
// its approval. It rechecks the target and selected inputs after reading
// the report and staged binaries. It never merges or deploys the result.
func (c *ControlPlane) ApproveMerge(
	ctx context.Context,
	p *genhighbay.ApproveMergePayload,
) (*genhighbay.ChangeCard, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	inputs, err := c.readApprovalInputs(ctx, principal, p)
	if err != nil {
		return nil, err
	}
	// Report and artifact reads may be slow, so they run without holding c.mu.
	// A card is never removed and never changes owner; its request_revision,
	// confirmed status and chosen tests' commit are checked again under c.mu
	// before the approval is written.
	report, err := c.loadApprovalReport(ctx, inputs.target, p.ReportDigest)
	if err != nil {
		return nil, err
	}
	checked, err := c.checkApprovalReport(ctx, p, inputs, report)
	if err != nil {
		var runErr *studioRunReadError
		if errors.As(err, &runErr) {
			_, span := c.tracer("github.com/goadesign/highbay/internal/controlplane").Start(
				ctx,
				"controlplane.approve_merge",
				trace.WithAttributes(attribute.String("highbay.change_id", p.ChangeID)),
			)
			span.RecordError(runErr.err)
			span.SetStatus(codes.Error, "read Studio verification runs")
			span.End()
			return nil, runErr
		}
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	selection, err := c.recheckApproval(principal, p, inputs, checked)
	if err != nil {
		return nil, err
	}

	approved := *selection.card
	approved.Approval = &genhighbay.PromotionApproval{
		ApprovedBy:      principal.ID,
		TargetID:        p.TargetID,
		RunID:           p.RunID,
		Agreements:      runAgreementSummaries(inputs.run.Request.StoryContext.Agreements),
		ReportDigest:    report.Digest,
		CandidateCommit: p.CandidateCommit,
		SuiteID:         report.Binding.SuiteID,
		SuiteCommit:     inputs.testsCommit,
		Environment:     report.Binding.Environment,
		Artifacts:       checked.artifacts,
		ScenarioCount:   report.Counts.Required,
		TestSource:      approvalTestSource(inputs.source, inputs.testsCommit),
	}
	record := selection.record
	if record.card.RequestRevision != approved.RequestRevision {
		history := record.designHistory[approved.RequestRevision]
		revision := *history.Revision
		revision.Card = savedCardOf(&approved)
		history.Revision = &revision
		record.designHistory[approved.RequestRevision] = history
		return &approved, c.cards.save(record)
	}
	record.card = &approved
	if err := c.cards.save(record); err != nil {
		return nil, err
	}
	result := approved
	if err := c.reportLatest(ctx, record, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// Error returns a path-free failure for callers; the cause belongs on spans.
func (e *studioRunReadError) Error() string {
	return fmt.Sprintf("Change %q cannot be approved yet. %s", e.changeID, unreadableVerificationRecovery)
}

// Unwrap exposes the underlying runsDir read error for errors.Is/As.
func (e *studioRunReadError) Unwrap() error {
	return e.err
}

// approvalTestSource builds a PromotionApproval's TestSource union from the
// tests' source and commit.
func approvalTestSource(source verify.TestsSource, commit string) genhighbay.VerificationTestSource {
	if source == verify.TestsEvaluator {
		return genhighbay.NewVerificationTestSourceEvaluator(&genhighbay.OperatorEvaluatorTests{})
	}
	return genhighbay.NewVerificationTestSourceWrittenTests(&genhighbay.AgentWrittenTests{Commit: commit, Notice: writtenTestsNotice})
}

// readApprovalInputs identifies the exact saved run before any promotion
// checks. The application's report digest cannot choose a different run.
func (c *ControlPlane) readApprovalInputs(
	ctx context.Context, principal Principal, p *genhighbay.ApproveMergePayload,
) (approvalInputs, error) {
	if c.runsDir == "" {
		return approvalInputs{}, genhighbay.MakeNotImplemented(errVerificationUnavailable)
	}
	c.mu.RLock()
	err := c.approvalEntry(principal, p)
	c.mu.RUnlock()
	if err != nil {
		return approvalInputs{}, err
	}
	req, observed, err := verifyrun.Read(c.runsDir, p.RunID)
	if req.Owner != "" && req.Owner != principal.ID {
		return approvalInputs{}, genhighbay.MakeForbidden(errors.New("This verification run belongs to another owner."))
	}
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return approvalInputs{}, genhighbay.MakeUnprocessable(errors.New("The selected verification run does not exist."))
		}
		return approvalInputs{}, &studioRunReadError{err: err, changeID: p.ChangeID}
	}
	return c.approvalInputsForRun(ctx, principal, p, verifyrun.Run{Request: req, State: observed})
}

// approvalEntry reports the owner's change and build prerequisites before
// looking up a verification run. The caller holds the card lock.
func (c *ControlPlane) approvalEntry(principal Principal, p *genhighbay.ApproveMergePayload) error {
	record, err := c.ownedCard(principal, p.ChangeID)
	if err != nil {
		return err
	}
	if record.card.Status != StatusConfirmed {
		return genhighbay.MakeConflict(fmt.Errorf("change_id %q must be confirmed before approval (status %q)", p.ChangeID, record.card.Status))
	}
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	var build buildFile
	found := state.Current != nil
	if found {
		build = *state.Current
	} else if landed := state.mergedAgreements()[p.ChangeID]; landed.proof != nil &&
		landed.revision == p.RequestRevision && landed.proof.TargetID == string(p.TargetID) &&
		landed.proof.RunID == p.RunID {
		return genhighbay.MakeConflict(errors.New("This run's build is closed. Its evidence remains available."))
	}
	if _, err := approvalCardAt(record, p.RequestRevision); err != nil {
		return err
	}
	if !found {
		_, err := c.verificationBuild(principal, p.ChangeID, p.RequestRevision)
		return err
	}
	if _, written := c.verifier.(writtenTestVerification); written && build.newestAcceptedTarget() != nil &&
		build.newestAcceptedTarget().ID == string(p.TargetID) && build.writtenSuiteCommit() == "" {
		return refuseApprovalTestsNotAccepted(build.TestWriter)
	}
	return nil
}

// approvalInputsForRun reads the owner settings and binds a completed run to
// the exact eligible target. Review already owns a read of the requested run.
func (c *ControlPlane) approvalInputsForRun(
	ctx context.Context, principal Principal, p *genhighbay.ApproveMergePayload, run verifyrun.Run,
) (approvalInputs, error) {
	target, err := c.resolvePromotion(ctx)
	if err != nil {
		return approvalInputs{}, err
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	selection, err := c.approvalBuild(principal, p, run)
	if err != nil {
		return approvalInputs{}, err
	}
	return approvalInputs{
		target: target, build: selection.build, base: selection.target.BaseCommit, run: run,
		testsCommit: run.Request.Plan.SuiteCommit, source: run.Request.Plan.Tests,
	}, nil
}

// approvalCardAt finds the agreed revision in force or, in a Studio build,
// the earlier agreement that still has a saved target. Approval admission
// checks that the selected target still contains this agreement.
func approvalCardAt(record storedChangeCard, revision string) (*genhighbay.ChangeCard, error) {
	if record.agreedRevision() == revision {
		return record.card, nil
	}
	if _, archived := record.designHistory[revision]; archived {
		selected, _, err := record.revisionAt(revision)
		if err != nil {
			return nil, err
		}
		if selected.card.Status == StatusConfirmed {
			return selected.card, nil
		}
	}
	return nil, genhighbay.MakeConflict(fmt.Errorf(
		"request_revision mismatch for %q: got %q, want %q", record.card.ChangeID, revision, record.agreedRevision(),
	))
}

// approvalBuild enforces run identity, target membership and agreement under
// the caller's card lock.
func (c *ControlPlane) approvalBuild(
	principal Principal, p *genhighbay.ApproveMergePayload, run verifyrun.Run,
) (approvalChoice, error) {
	record, err := c.ownedCard(principal, p.ChangeID)
	if err != nil {
		return approvalChoice{}, err
	}
	req := run.Request
	if req.Plan.CandidateCommit != p.CandidateCommit {
		return approvalChoice{}, genhighbay.MakeUnprocessable(fmt.Errorf(
			"%w: the selected run checked candidate commit %s", verify.ErrStaleReport, req.Plan.CandidateCommit,
		))
	}
	if req.Owner != principal.ID || req.RunID != p.RunID || req.ChangeID != p.ChangeID ||
		req.StoryContext.TargetID != string(p.TargetID) ||
		req.Plan.RequestRevision != p.RequestRevision ||
		run.State.Kind != verifyrun.StateCompleted || run.State.Report.Digest != p.ReportDigest {
		return approvalChoice{}, genhighbay.MakeUnprocessable(errors.New("The run does not match the selected target, revision, candidate and report."))
	}
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return approvalChoice{}, err
	}
	var build buildFile
	if state.Current != nil {
		build = *state.Current
	}
	card, err := approvalCardAt(record, p.RequestRevision)
	if err != nil {
		return approvalChoice{}, err
	}
	target, err := c.approvalTarget(principal.ID, state, run)
	if err != nil {
		return approvalChoice{}, err
	}
	return approvalChoice{record: record, card: card, build: build, target: target}, nil
}

// loadApprovalReport reads through the promotion owner's current report store.
// Both the review offer and approval write use this lookup; a run's own saved
// report remains historical evidence and cannot substitute for this owner read.
func (c *ControlPlane) loadApprovalReport(
	ctx context.Context, target PromotionTarget, digest string,
) (verify.Report, error) {
	var report verify.Report
	var err error
	if target != nil {
		report, err = target.LoadReport(ctx, digest)
	} else {
		runs := verifierRuns(c.verifier)
		if runs == nil {
			return verify.Report{}, genhighbay.MakeNotImplemented(errVerificationUnavailable)
		}
		report, err = verifyrun.LoadReport(runs.Plan.ReportDir, digest)
	}
	if err != nil {
		return verify.Report{}, fmt.Errorf("load verification report %s: %w", digest, err)
	}
	return report, nil
}

// checkApprovalReport is the shared promotion and candidate preflight used by
// review_verification and approve_merge before their locked rechecks. The
// selected run and its target are already bound when this preflight starts.
func (c *ControlPlane) checkApprovalReport(
	ctx context.Context,
	p *genhighbay.ApproveMergePayload,
	inputs approvalInputs,
	report verify.Report,
) (approvalChecks, error) {
	target, build, testsCommit, source := inputs.target, inputs.build, inputs.testsCommit, inputs.source

	if report.Digest != p.ReportDigest {
		return approvalChecks{}, fmt.Errorf("promotion target returned report %s for digest %s", report.Digest, p.ReportDigest)
	}
	if report.Binding.SuiteCommit != testsCommit {
		return approvalChecks{}, refuseStaleApprovalSuite(
			source, report.Binding.SuiteCommit, testsCommit, p.RequestRevision,
		)
	}
	expectedArtifacts := report.Binding.Artifacts
	recordedArtifacts := map[string]string{}
	if target != nil {
		artifacts, err := target.CurrentArtifacts(ctx, p.CandidateCommit)
		if err != nil {
			return approvalChecks{}, genhighbay.MakeUnprocessable(err)
		}
		expectedArtifacts = artifacts
		if cloned := maps.Clone(artifacts); cloned != nil {
			recordedArtifacts = cloned
		}
	}
	current := verify.Binding{
		CandidateCommit: p.CandidateCommit,
		RequestRevision: p.RequestRevision,
		SuiteID:         report.Binding.SuiteID,
		SuiteCommit:     testsCommit,
		Artifacts:       expectedArtifacts,
		Environment:     report.Binding.Environment,
	}
	if err := verify.Approve(current, report); err != nil {
		if errors.Is(err, verify.ErrStaleReport) {
			if target != nil && !maps.Equal(expectedArtifacts, report.Binding.Artifacts) {
				return approvalChecks{}, genhighbay.MakeUnprocessable(fmt.Errorf(
					"%w: find the built binaries in the verification result. Publish them in the release folder named by the promotion settings, in a folder named after the commit, or remove the promotion settings",
					err,
				))
			}
			return approvalChecks{}, genhighbay.MakeUnprocessable(err)
		}
		return approvalChecks{}, err
	}
	// A passed report names an immutable candidate, which must still belong
	// to this open build after all unlocked report and artifact reads.
	workspace := c.currentWorkspaceDir()
	if newest := build.newestAcceptedTarget(); newest.ID != string(p.TargetID) {
		repo, _, err := resolveStarterRepo(ctx, workspace)
		if err != nil {
			return approvalChecks{}, err
		}
		inHistory, err := buildCommitInHistory(ctx, repo, inputs.base, p.CandidateCommit)
		if err != nil || !inHistory {
			return approvalChecks{}, genhighbay.MakeBuildBranchMismatch(errors.New("The earlier target's approved candidate is no longer available from its saved base. Verify the current build."))
		}
		return approvalChecks{artifacts: recordedArtifacts}, nil
	}
	check, err := c.checkCandidateBuildCommit(ctx, workspace, build, report.Binding.CandidateCommit)
	if err != nil {
		return approvalChecks{}, err
	}
	candidateErr := approvalBuildRefusal(report.Binding.CandidateCommit, build, check)
	return approvalChecks{artifacts: recordedArtifacts, candidateErr: candidateErr}, nil
}

// recheckApproval binds the same immutable run after promotion reads. The
// caller keeps c.mu locked through saving an approval.
func (c *ControlPlane) recheckApproval(
	principal Principal, p *genhighbay.ApproveMergePayload, inputs approvalInputs, checked approvalChecks,
) (approvalChoice, error) {
	selection, err := c.approvalBuild(principal, p, inputs.run)
	if err != nil {
		var refusal goa.GoaErrorNamer
		if errors.As(err, &refusal) && (refusal.GoaErrorName() == "unprocessable" || refusal.GoaErrorName() == "tests_not_accepted") {
			return approvalChoice{}, genhighbay.MakeConflict(errors.New("the accepted tests changed while approving: approve again"))
		}
		return approvalChoice{}, err
	}
	if selection.build.Number != inputs.build.Number || selection.target.BaseCommit != inputs.base {
		return approvalChoice{}, genhighbay.MakeConflict(errors.New("The approved inputs changed. Review the run again."))
	}
	if checked.candidateErr != nil {
		return approvalChoice{}, checked.candidateErr
	}
	return selection, nil
}

// currentCard returns the saved card with its promotion approval observation.
// Only the saved run and staged binary check can establish a live approval.
func (c *ControlPlane) currentCard(
	ctx context.Context,
	record storedChangeCard,
) (*genhighbay.ChangeCard, error) {
	if approval := record.card.Approval; approval != nil {
		owner := Principal{ID: record.owner, CallerID: record.owner, Kind: CallerUser}
		c.mu.RLock()
		selected, err := c.testsChoice(owner, record.card.ChangeID, record.card.RequestRevision)
		c.mu.RUnlock()
		if err != nil || selected.commit != approval.SuiteCommit {
			_, span := c.tracer("github.com/goadesign/highbay/internal/controlplane").Start(ctx, "controlplane.check_approval")
			span.AddEvent("approval.hidden_tests_changed", trace.WithAttributes(
				attribute.String("highbay.change_id", record.card.ChangeID), attribute.String("highbay.suite_commit", approval.SuiteCommit),
			))
			span.End()
			card := *record.card
			card.Approval = nil
			return &card, nil
		}
	}
	card, run := c.observeSavedApproval(ctx, record.owner, record.card, c.resolvePromotion)
	if run.RunID == "" {
		return card, nil
	}
	c.mu.RLock()
	build, found, err := c.cards.loadOpenBuild()
	if err == nil && (found || isStudioBuildCard(record)) {
		active, activeErr := c.activeBuildFound(build, found)
		err = activeErr
		if err == nil && !c.verificationInputsCurrent(record, build, active, run) {
			stale := *record.card
			stale.Approval = nil
			card = &stale
		}
	}
	c.mu.RUnlock()
	return card, err
}

// currentCardAt checks the same saved approval using the workspace its caller
// already holds. It does not reacquire workspaceMu while a writer may wait.
func (c *ControlPlane) currentCardAt(
	ctx context.Context, owner string, card *genhighbay.ChangeCard, workspace string,
) *genhighbay.ChangeCard {
	observed, _ := c.observeSavedApproval(ctx, owner, card, func(ctx context.Context) (PromotionTarget, error) {
		return c.resolvePromotionAt(ctx, workspace)
	})
	return observed
}

// observeSavedApproval returns the original run if it still proves the saved
// approval. The caller decides whether the current build still uses those inputs.
func (c *ControlPlane) observeSavedApproval(
	ctx context.Context, owner string, card *genhighbay.ChangeCard,
	resolve func(context.Context) (PromotionTarget, error),
) (*genhighbay.ChangeCard, verifyrun.Request) {
	saved := card.Approval
	if saved == nil {
		return card, verifyrun.Request{}
	}
	ctx, span := c.tracer("github.com/goadesign/highbay/internal/controlplane").Start(
		ctx,
		"controlplane.check_approval",
		trace.WithAttributes(
			attribute.String("highbay.change_id", card.ChangeID),
			attribute.String("highbay.candidate_commit", saved.CandidateCommit),
		),
	)
	defer span.End()

	req, state, err := verifyrun.Read(c.runsDir, saved.RunID)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read the saved approval's run")
		reason := "The run saved with this approval could not be read. Verify the current candidate before approving again."
		return unverifiedSavedApproval(card, reason), verifyrun.Request{}
	}
	if !approvalEvidenceMatches(owner, card, req, state) {
		reason := "The saved run no longer proves the inputs named by this approval. Review the target and verify again."
		return unverifiedSavedApproval(card, reason), verifyrun.Request{}
	}
	run := verifyrun.Run{Request: req, State: state}
	if !run.Passed() {
		c.mu.RLock()
		builds, err := c.cards.loadProjectBuilds()
		c.mu.RUnlock()
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "read saved landing")
		}
		landed := err == nil && slices.ContainsFunc(builds.Finished, func(build finishedBuild) bool {
			return build.Merge != nil && build.Merge.Landing != nil &&
				build.Merge.RunID == req.RunID && build.Merge.TargetID == req.StoryContext.TargetID
		})
		if !landed {
			return unverifiedSavedApproval(card, requiredStoryVerification), verifyrun.Request{}
		}
	}
	a := *saved
	a.TestSource = approvalTestSource(req.Plan.Tests, saved.SuiteCommit)
	target, err := resolve(ctx)
	if err == nil && target == nil {
		withSource := *card
		withSource.Approval = &a
		return &withSource, req
	}
	var artifacts map[string]string
	if err == nil {
		artifacts, err = target.CurrentArtifacts(ctx, a.CandidateCommit)
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		withSource := *card
		withSource.Approval = &a
		reason := fmt.Sprintf(
			"Saved approval for candidate commit %s could not be verified because the release binaries could not be read. Publish the binaries the run built into the release folder that the promotion settings name, in a folder named after the commit, and read the approval again. Open Evidence & runs to find that run, or choose Check again in Evidence & runs to build it again.",
			a.CandidateCommit,
		)
		return unverifiedSavedApproval(&withSource, reason), req
	}
	if maps.Equal(artifacts, a.Artifacts) {
		withSource := *card
		withSource.Approval = &a
		return &withSource, req
	}
	stale := *card
	stale.Approval = nil
	return &stale, req
}

// approvalEvidenceMatches checks that a readable passing run still proves the
// target, design, candidate, and tests named by the card's recorded approval.
func approvalEvidenceMatches(owner string, card *genhighbay.ChangeCard, req verifyrun.Request, state verifyrun.State) bool {
	saved := card.Approval
	return req.Owner == owner && req.ChangeID == card.ChangeID && req.RunID == saved.RunID &&
		req.StoryContext.TargetID == string(saved.TargetID) && req.Plan.RequestRevision == card.RequestRevision &&
		req.Plan.CandidateCommit == saved.CandidateCommit && req.Plan.SuiteCommit == saved.SuiteCommit &&
		state.Kind == verifyrun.StateCompleted && state.Report.Passed && state.Report.Digest == saved.ReportDigest
}

// unverifiedSavedApproval keeps the original approval on record without
// presenting it as currently valid for a merge.
func unverifiedSavedApproval(card *genhighbay.ChangeCard, reason string) *genhighbay.ChangeCard {
	result := *card
	result.Approval = nil
	result.UnverifiedApproval = &genhighbay.UnverifiedApproval{Approval: card.Approval, Reason: reason}
	return &result
}

// resolvePromotion resolves a PromotionTarget dynamically from the currently
// bound workspace directory when ResolvePromotionTarget is set, or returns the
// static PromotionTarget.
func (c *ControlPlane) resolvePromotion(ctx context.Context) (PromotionTarget, error) {
	if c.resolvePromotionTarget != nil {
		return c.resolvePromotionAt(ctx, c.currentWorkspaceDir())
	}
	return c.promotionTarget, nil
}

// resolvePromotionAt resolves the configured target for a named workspace.
func (c *ControlPlane) resolvePromotionAt(ctx context.Context, workspace string) (PromotionTarget, error) {
	if c.resolvePromotionTarget != nil {
		return c.resolvePromotionTarget(ctx, workspace)
	}
	return c.promotionTarget, nil
}
