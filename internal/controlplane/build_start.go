// This file owns build admission through the copy, saved assignments and team.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/shquote"
	"github.com/goadesign/highbay/internal/testwriter"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// The refusals of a new build in first use from a commit whose first-use
// checks have not passed name where the person takes the next step. Discover
// takes the repository checks' own steps. Only a request's Start runs the
// committed design or keeps the imports its check found, so for those steps
// a change agreed on an earlier commit sends the person to its own page.
const (
	firstUseBuildInDiscover = "This commit hasn't passed the project checks. " +
		"Open Discover for the next step, then try the build again."
	firstUseBuildChecksOnTheChange = "This commit hasn't passed the project checks. " +
		"Open the change to finish them, then try the build again."
	firstUseBuildImportsOnTheChange = "This commit hasn't passed the project checks. " +
		"Open the change to review the existing imports, then try the build again."
)

// defaultBuildStartTimeout bounds opening and refreshing one copy and one
// generation while the start holds the copy turn. The team owner's
// window phase has its own 45-second bound after that turn is released.
const defaultBuildStartTimeout = 5 * time.Minute

// startNumberedBuild validates the selected agreements and prepares their first
// target. Server-owned work survives a client disconnect. It releases the copy
// turns before starting worker terminals. In first use, the new build starts
// only from a checkout whose first-use checks passed (admitFirstUseBuild).
func (c *ControlPlane) startNumberedBuild(
	ctx context.Context, team Team, principal Principal, agreements []buildAgreement,
	choices map[string]*genhighbay.RoleAgentModel,
) (*genhighbay.BuildTargetProgress, error) {
	lastAgreement := agreements[len(agreements)-1]
	accepted, finish, err := c.admitBuildStart(ctx)
	if err != nil {
		return nil, err
	}
	finishOwned := true
	defer func() {
		if finishOwned {
			finish()
		}
	}()
	takeFinish := func() func() {
		finishOwned = false
		return finish
	}
	accepted, span := c.tracer("highbay/controlplane").Start(accepted, "highbay.controlplane.add_to_build", trace.WithAttributes(
		attribute.String("highbay.change_id", lastAgreement.ChangeID),
		attribute.String("highbay.request_revision", lastAgreement.RequestRevision),
	))
	defer span.End()
	// Read the first-use checks in lock order, before the copy turns; the
	// save admits the build on this reading.
	firstUse, err := c.readWorkspaceAdoption(accepted)
	var historyErr *buildHistoryReadError
	if errors.As(err, &historyErr) {
		// The unreadable file cannot prove a landing or waive the checks.
		// The fresh build sets it aside under the card lock below.
		firstUse, err = c.readUnlandedAdoption(accepted)
	}
	if err != nil {
		return nil, recordBuildError(span, err, "read the first-use checks")
	}
	releaseBuilderTurns, gotBuilderTurns := c.acquireAllBuilderSlotTurns()
	if !gotBuilderTurns {
		return nil, genhighbay.MakeWorkingCopyBusy(errors.New("Another build is starting or the builder is reading its assignment. Start the build again when that has ended."))
	}
	builderTurnHeld := true
	defer func() {
		if builderTurnHeld {
			releaseBuilderTurns()
		}
	}()
	select {
	case c.workingCopyTurn <- struct{}{}:
	default:
		message := "Another build is starting or a test check is using the working copy. "
		if c.storedEvaluator() {
			message = "Another build is starting. "
		}
		return nil, genhighbay.MakeWorkingCopyBusy(errors.New(message + "Start the build again when that has ended."))
	}
	heldTurn := true
	defer func() {
		if heldTurn {
			<-c.workingCopyTurn
		}
	}()
	work, cancel := c.buildStartDeadline(accepted)
	defer cancel()

	// Check the agreed revision before any working-copy or team effect.
	c.mu.RLock()
	record, err := c.buildableCard(principal, lastAgreement.ChangeID, lastAgreement.RequestRevision)
	if err == nil {
		err = c.checkDraftAfterDrop(record)
	}
	c.mu.RUnlock()
	if err != nil {
		return nil, recordBuildError(span, err, "check change for build")
	}
	if _, _, err := designeval.StoryScenarios(record.stories); err != nil {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf("the agreed Story cannot name its required tests: %w", err))
	}
	// Read and preserve an unreadable history under the same lock so a
	// concurrent save cannot replace the file between those steps.
	c.mu.Lock()
	open, openFound, loadErr := c.cards.loadOpenBuild()
	if loadErr != nil {
		// Starting a build is the person's action: set the unreadable
		// history aside (reads never rename) and start empty rather than
		// leaving the project unable to start any build again.
		span.RecordError(loadErr)
		if asideErr := c.cards.setAsideUnreadableBuildFile(); asideErr != nil {
			c.mu.Unlock()
			return nil, recordBuildError(span, asideErr, "set aside the unreadable build history")
		}
		open, openFound, loadErr = c.cards.loadOpenBuild()
	}
	var openCard storedChangeCard
	if loadErr == nil && openFound {
		openCard, err = c.ownedCard(principal, open.ChangeID)
	}
	c.mu.Unlock()
	if loadErr != nil {
		return nil, recordBuildError(span, loadErr, "read the open build")
	}
	if err != nil {
		return nil, recordBuildError(span, err, "read the open build")
	}
	workspace, repo, prefix, err := c.boundBuildRepository(work)
	if err != nil {
		return nil, recordBuildError(span, buildStartError(work, workspace, err), "read the project repository")
	}
	head, err := runGitRead(work, repo, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			err = testwriter.ErrNoCommit
		}
		return nil, recordBuildError(span, buildStartError(work, workspace, err), "read the build base")
	}
	base := strings.TrimSpace(string(head))
	projectBranch, local, err := checkedOutBranch(work, repo)
	if err != nil {
		return nil, recordBuildError(span, err, "read the target project branch")
	}
	if !local {
		projectBranch = ""
	}
	target := buildTarget{
		ProjectCommit: base, ProjectBranch: projectBranch, Agreements: agreements, Cause: buildTargetAgreement,
	}
	// Determine whether the open build has been merged into the observed commit.
	var openProgress *genhighbay.StartedBuild
	var openMerge *buildMerge
	if openFound {
		openProgress, openMerge, err = c.startedBuildAt(work, principal.ID, heldBuild{
			file: open, inForce: buildInForce(open, openCard), storedEvaluator: c.storedEvaluator(),
		}, base)
		if err != nil {
			if errors.Is(err, errBuildRunsUnreadable) {
				// The open build's newest target has an unknown latest
				// result: starting over it would silently discard
				// evidence that may already have passed.
				span.RecordError(err)
				span.SetStatus(codes.Error, "read the open build's passed runs")
				return nil, genhighbay.MakeConflict(errors.New("The latest verification run couldn't be read; check again before starting a new build over this one."))
			}
			return nil, recordBuildError(span, err, "read the open build's passed runs")
		}
		if isOpenTarget(openProgress) {
			return nil, buildTargetChanged(open.newestAcceptedTarget())
		}
	}
	// Read the finished-flow changes from the same agreements that passed
	// admission. The save still rechecks those agreements after generation.
	c.mu.RLock()
	err = c.checkReadyAgreements(work, principal, agreements, openMerge)
	var repair *savedArchitectureRepair
	if err == nil {
		repair, err = c.cards.architectureRepairForBuild(target)
	}
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	// Check exactly the immutable provenance and base this build will save,
	// before assigning a number or touching either working copy.
	checkedHistory := cloneMadeFromSnapshot(record.madeFrom)
	if err := checkDesignBase(work, workspace, base, checkedHistory); err != nil {
		return nil, recordBuildError(span, err, "check the design base")
	}
	if err := checkBuildProgramHistory(work, repo, record.revisionInForce(), base,
		"Switch the project to a branch that contains that commit, then start the build again."); err != nil {
		return nil, err
	}
	if repair == nil {
		if err := c.cards.checkAgreedBuildGoMod(work, repo, prefix, base, record.designCommit, checkedHistory, record.dependencyReview); err != nil {
			return nil, recordBuildError(span, err, "check the agreed go.mod")
		}
	}
	last := 0
	if openFound {
		last = open.Number
	}
	number, err := testwriter.NextNumber(work, workspace, last)
	if err != nil {
		return nil, recordBuildError(span, err, "number the build")
	}
	source, err := c.buildTestSource(work, repo, prefix, base, record.designCommit, record.card.ChangeID)
	if err != nil {
		return nil, recordBuildError(span, err, "read the agreed test source")
	}
	identity := c.buildIdentityCheck
	if identity == nil {
		identity = testwriter.CheckIdentity
	}
	if err := identity(work, workspace); err != nil {
		return nil, recordBuildError(span, buildStartError(work, workspace, err), "check Git identity")
	}
	if !isStudioBuildCard(record) {
		return nil, genhighbay.MakeUnprocessable(errors.New(
			"The agreed revision has no evaluated system services. Ask your coding agent to refresh the system design and propose a revision, then agree to it before building.",
		))
	}
	finishPreparation := func() {
		if heldTurn {
			<-c.workingCopyTurn
			heldTurn = false
		}
		if builderTurnHeld {
			releaseBuilderTurns()
			builderTurnHeld = false
		}
		cancel()
	}
	return c.startStudioBuild(
		work, accepted, span, team, principal, choices, record, checkedHistory, firstUse,
		open, openFound, openProgress, openMerge, source, workspace, repo, prefix, target, number, finishPreparation, takeFinish,
	)
}

// saveBuildPreparation saves the current outcome after generation. A drop, a
// report made during generation or another attempt takes precedence over a
// preparation failure. A failure the test writer can fix saves needs_changes;
// any other saves could_not_run with its reason and typed repair
// (preparationFailure), and every read derives the step from them
// (testerCheckReading.preparationNext). A server stop whose commands ended
// saves no verdict: the assignment stays unread, so Highbay wakes the Tester
// for it after the restart and that read prepares the tests again, and this
// read returns unavailable. op is the operation startTesterPreparation saved
// for this preparation; the caller removed its active marker unless
// prepareErr says its commands may still run. It is removed here except in
// that case, which leaves it for the owner to confirm. The verdict is saved
// inside the server-owned operation. The calling read records delivery
// separately once the reply is ready. A target published during generation
// refuses with working_copy_busy and saves nothing: the preparation was for
// the earlier target, even when both share a base. So does a next attempt
// given meanwhile (reissuePreparation), as when the owner's confirmation
// lands once the preparation releases its lock: serving it would mark it
// read unprepared, so the serving read derives it again and prepares it
// (serveTestWriterWork).
func (c *ControlPlane) saveBuildPreparation(
	ctx context.Context, saved buildFile, prepareErr error, op *testerCheckOperation,
) (heldBuild, testWriterWorkSnapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return heldBuild{}, testWriterWorkSnapshot{}, err
	}
	current := state.Current
	if current == nil || current.ChangeID != saved.ChangeID || current.RequestRevision != saved.RequestRevision ||
		!current.StartedAt.Equal(saved.StartedAt) {
		return heldBuild{}, testWriterWorkSnapshot{}, errors.New("the saved build was replaced during preparation")
	}
	if current.testerTarget() != saved.testerTarget() {
		return heldBuild{}, testWriterWorkSnapshot{}, genhighbay.MakeWorkingCopyBusy(errors.New(
			"The build moved to a new target while Highbay was preparing your tests; call get_test_writer_assignment again.",
		))
	}
	if current.TestWriter.Attempt != saved.TestWriter.Attempt {
		return heldBuild{}, testWriterWorkSnapshot{}, genhighbay.MakeWorkingCopyBusy(errors.New(
			"Highbay gave you your assignment again while it was preparing your tests; " +
				"call get_test_writer_assignment again.",
		))
	}
	provenance, hasProvenance, err := c.cards.loadMadeFrom()
	if err != nil {
		return heldBuild{}, testWriterWorkSnapshot{}, err
	}
	record, ok, err := c.cards.load(saved.ChangeID)
	if err != nil {
		return heldBuild{}, testWriterWorkSnapshot{}, err
	}
	if !ok {
		return heldBuild{}, testWriterWorkSnapshot{}, fmt.Errorf("unknown change_id %q", saved.ChangeID)
	}
	unconfirmed := goCommandsMayRun(prepareErr)
	changed := false
	if !unconfirmed && state.TesterCheck != nil && state.TesterCheck.ID == op.ID {
		state.TesterCheck = nil
		changed = true
	}
	serverStopped := false
	if prepareErr != nil && !buildDropped(provenance, *current) && current.ReportNumber == saved.ReportNumber &&
		current.TestWriter.State == testsAssigned {
		tw := &current.TestWriter
		var author *testwriter.AuthorError
		switch {
		case !unconfirmed && errors.Is(ctx.Err(), context.Canceled):
			// The server stopped and its commands ended: nothing failed,
			// so the read after the restart prepares the same assignment.
			tw.Read, serverStopped = false, true
		case errors.As(prepareErr, &author):
			tw.CheckedAt = time.Now().UTC()
			tw.State = testsNeedChanges
			msg := author.Finding.Message
			if author.Finding.Kind != testwriter.FindingWorkingCopy {
				msg += "\nCorrect the problem in the test module, then report_tests_finished."
			}
			tw.Findings = []string{msg}
		default:
			tw.CheckedAt = time.Now().UTC()
			tw.State = testsCouldNotRun
			reason, repair := preparationFailure(ctx, prepareErr)
			tw.Reason, tw.Repair = boundedBuildReason(reason), repair
		}
		changed = true
	}
	if changed {
		if err := c.cards.saveProjectBuilds(state); err != nil {
			return heldBuild{}, testWriterWorkSnapshot{}, err
		}
	}
	if serverStopped {
		return heldBuild{}, testWriterWorkSnapshot{}, genhighbay.MakeUnavailable(errors.New(
			"The project server stopped before your tests were prepared. Call get_test_writer_assignment again after it restarts.",
		))
	}
	held := heldBuild{file: *current, inForce: buildInForce(*current, record), storedEvaluator: c.storedEvaluator()}
	return held, c.testWriterWork(ctx, state, provenance, hasProvenance), nil
}

// confirmedAnswers pairs each question of the confirmed card with the answer
// the user confirmed for it, in question order. confirm_intent confirmed the
// card only with one declared option for every question and no other answer.
func confirmedAnswers(card *genhighbay.ChangeCard) []*genhighbay.ConfirmedAnswer {
	answers := make([]*genhighbay.ConfirmedAnswer, len(card.Ambiguities))
	for i, q := range card.Ambiguities {
		answers[i] = &genhighbay.ConfirmedAnswer{ID: q.ID, Question: q.Question, Answer: card.Answers[q.ID]}
	}
	return answers
}

// preparationFailure returns the reason and the typed repair (one of the
// preparationRepair values) saved when a build's required tests could not be
// prepared for a cause the test writer cannot fix. ctx is the assignment
// read's limit and err what preparation returned. An unconfirmed Go stop
// takes precedence over the limit; its operation stays saved for the owner
// to confirm. Other reasons include a download of the test module's
// dependencies that fails for a cause outside the test writer's changes
// (testwriter.ErrDependencies, whose repair names the settings to check on
// the machine running Highbay), the generator (worded by
// designeval.GenerationDiagnostic, which names its phase), or writing the
// generated folder, whose cause is quoted without absolute paths. Any other
// failure has no text safe to show: its reason points at the server trace of
// the test writer's assignment read, which records the cause. A server stop
// is no failure and never reaches it (saveBuildPreparation).
func preparationFailure(ctx context.Context, err error) (reason, repair string) {
	switch {
	case goCommandsMayRun(err):
		return "Highbay could not confirm that the Go commands preparing the required tests stopped, " +
			"so it kept their files.", preparationRepairNone
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "The time limit for reading the test writer's assignment ended before the required tests could be prepared.",
			preparationRepairNone
	case errors.Is(err, testwriter.ErrDependencies):
		return "Highbay could not prepare the required tests: " + testwriter.WithoutAbsolutePaths(err.Error()),
			preparationRepairDependencies
	case errors.Is(err, testwriter.ErrGeneration):
		return designeval.GenerationDiagnostic(err), preparationRepairNone
	case errors.Is(err, testwriter.ErrWriteGenerated):
		return "Highbay generated the required tests but could not write them into the test writer's working copy: " +
			testwriter.WithoutAbsolutePaths(err.Error()), preparationRepairWorkingCopy
	default:
		return "Highbay could not prepare the required tests, for a cause outside the test module. " +
			"The server trace of the test writer's assignment read has the details.", preparationRepairNone
	}
}

// buildStartError preserves named library steps and maps only pre-save refusals.
func buildStartError(ctx context.Context, workspace string, err error) error {
	if goCommandsMayRun(err) {
		return err
	}
	if ctx.Err() != nil {
		return genhighbay.MakeUnavailable(errors.New("The server stopped or the build-start limit ended before saving. Call again on a running server."))
	}
	switch {
	case errors.Is(err, testwriter.ErrNotRepository), errors.Is(err, errNoRepository):
		return genhighbay.MakeNotRepository(fmt.Errorf("Project folder %s: %w", shquote.Quote(workspace), testwriter.ErrNotRepository))
	case errors.Is(err, testwriter.ErrNoCommit):
		return genhighbay.MakeNoCommit(fmt.Errorf("Project folder %s: %w", shquote.Quote(workspace), err))
	case errors.Is(err, testwriter.ErrIdentityMissing):
		return genhighbay.MakeGitIdentityMissing(err)
	case errors.Is(err, testwriter.ErrFolderInUse):
		return genhighbay.MakeCopyFolderInUse(err)
	case errors.Is(err, testwriter.ErrBranchInUse):
		return genhighbay.MakeTestsBranchInUse(err)
	default:
		return err
	}
}

// boundedBuildReason fits a safe owner diagnostic to the declared reason bound.
func boundedBuildReason(reason string) string {
	runes := []rune(reason)
	return string(runes[:min(len(runes), maxCheckReason)])
}

// admitBuildStart uses the workspace admission barrier so Close cannot miss
// accepted work. The caller's values and tracing survive, while cancellation
// belongs to the server and this start's limit. The returned finish must be
// called once after every effect, including post-save team admission, ends.
func (c *ControlPlane) admitBuildStart(ctx context.Context) (context.Context, func(), error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	if c.serverCtx.Err() != nil {
		return nil, nil, genhighbay.MakeUnavailable(errors.New("the server is shutting down; call again on a running server"))
	}
	c.work.begin(buildStartWork)
	accepted, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(c.serverCtx, cancel)
	if c.serverCtx.Err() != nil {
		cancel()
	}
	return accepted, func() {
		cancel()
		stop()
		c.work.finish(buildStartWork)
	}, nil
}

// admitFirstUseBuild admits a new build of changeID in first use only from the
// checkout whose first-use checks passed. reading, taken before the copy
// turns, must describe base, the commit the build saves; the module folder it
// inspected must still be the one at its path, by device and inode; and the
// checks derived again from the saved state must still be ready, so a new
// run, a failure or an import decision since the reading refuses the build.
// Every writer of those checks holds the card lock, which the caller holds
// through the build's save, so this is the build's admission instant. A
// reading with no first-use checks, because first use ended or the workspace
// is established, admits the build.
func (c *ControlPlane) admitFirstUseBuild(reading adoptionReading, base, changeID string) error {
	if reading.adoption == nil {
		return nil
	}
	checkout := reading.checkout
	if string(checkout.Commit) != base {
		return genhighbay.MakeConflict(errors.New("The project checkout changed. Review its current branch and commit before trying again."))
	}
	_, root, err := openModuleRootWithIdentity(checkout.Directory, checkout.Device, checkout.Inode)
	if err != nil {
		return err
	}
	if err := root.Close(); err != nil {
		return err
	}
	current, err := c.currentInspectedAdoption(reading.inspection, checkout)
	if err != nil || adoptionReady(current.adoption) {
		return err
	}
	switch step := checkoutSetupStep(current.adoption); step {
	case "check_design_dependencies", "retry_design_dependencies",
		"prepare_service_imports", "retry_service_imports", "review_service_imports":
		brief, found, err := c.cards.loadBrief(changeID)
		if err != nil {
			return err
		}
		if !found || !c.cardOffersStart(brief, current) {
			break
		}
		if step == "review_service_imports" {
			return genhighbay.MakeUnprocessable(errors.New(firstUseBuildImportsOnTheChange))
		}
		return genhighbay.MakeUnprocessable(errors.New(firstUseBuildChecksOnTheChange))
	}
	return genhighbay.MakeUnprocessable(errors.New(firstUseBuildInDiscover))
}

// buildStartDeadline bounds only the work under the copy turn. Team start uses
// the server-owned admission context after this phase, with its own limit.
func (c *ControlPlane) buildStartDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	withTimeout := c.buildStartWithTimeout
	if withTimeout == nil {
		withTimeout = context.WithTimeout
	}
	return withTimeout(ctx, defaultBuildStartTimeout)
}

// checkDraftAfterDrop refuses only revisions older than an actual drop.
// The caller holds c.mu, which serializes Drop's provenance publication.
func (c *ControlPlane) checkDraftAfterDrop(record storedChangeCard) error {
	provenance, _, err := c.cards.loadMadeFrom()
	if err != nil {
		return err
	}
	if draftedBeforeDrop(record, provenance) {
		return genhighbay.MakeDraftedBeforeDrop(errors.New("A build was dropped after this revision was drafted. Ask your coding agent to call refresh_story and revise_change, adopt the revision, then build."))
	}
	return nil
}

// draftedBeforeDrop reports only the agreed design's freshness against an
// actual drop. Missing agreement or design has its own build admission error.
// Callers capture record and provenance under c.mu; no generation leaves the owner.
func draftedBeforeDrop(record storedChangeCard, provenance madeFromRecord) bool {
	return record.agreedRevision() != "" && record.madeFrom != nil &&
		provenance.Start.Dropped != nil && record.madeFrom.Start.Write < provenance.Start.Write
}
