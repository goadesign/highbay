// This file owns build admission through the copy, saved assignments and team.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/shquote"
	"github.com/goadesign/highbay/internal/testwriter"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// defaultBuildStartTimeout bounds opening and refreshing one copy and one
// generation while the start holds the copy turn. The team owner's
// window phase has its own 45-second bound after that turn is released.
const defaultBuildStartTimeout = 5 * time.Minute

// StartBuild saves the agreed revision and its snapshots before registering
// roles or generating tests. The copy turn is nonblocking and covers both test
// sources; team window work starts only after it is released. Accepted work
// survives a client disconnect and drains before Close releases its owners.
func (c *ControlPlane) StartBuild(
	ctx context.Context, p *genhighbay.StartBuildPayload,
) (*genhighbay.StartBuildResult, error) {
	return c.startBuild(ctx, p, nil)
}

// startBuild is StartBuild for the user or, when turn is not nil, for the
// build queue's turn: the queued entry it is starting. A queue start saves
// only while turn is still the first entry the queue may start and the queue
// is not paused, checked under the same lock as the save, so pausing,
// removing or reordering after the queue chose turn always wins; it then
// returns errQueueTurnChanged and saves nothing. A queue start also returns
// errQueueHeld, saving nothing, when its own read finds an open build that
// is neither merged nor dropped.
func (c *ControlPlane) startBuild(
	ctx context.Context, p *genhighbay.StartBuildPayload, turn *queuedBuild,
) (*genhighbay.StartBuildResult, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	principal, _ := PrincipalFromContext(ctx) // ownedTeam established the principal and owner.
	accepted, finish, err := c.admitBuildStart(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	accepted, span := c.tracer("highbay/controlplane").Start(accepted, "highbay.controlplane.start_build", trace.WithAttributes(
		attribute.String("highbay.change_id", p.ChangeID),
		attribute.String("highbay.request_revision", p.RequestRevision),
	))
	defer span.End()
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
	record, err := c.buildableCard(principal, p.ChangeID, p.RequestRevision)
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
	// The user decides against the exact open start before any copy effect.
	c.mu.RLock()
	open, openFound, err := c.cards.loadOpenBuild()
	var openCard storedChangeCard
	if err == nil && openFound {
		openCard, err = c.ownedCard(principal, open.ChangeID)
	}
	c.mu.RUnlock()
	if err != nil {
		return nil, recordBuildError(span, err, "read the open build")
	}
	if !openFound && p.Replaces != nil {
		return nil, genhighbay.MakeConflict(errors.New("This build is no longer open. Review the current build and try again."))
	}
	source, layout, workspace, err := c.projectTestLayout(work)
	if err != nil {
		return nil, recordBuildError(span, buildStartError(work, "", err), "read test source")
	}
	repo, prefix, err := resolveStarterRepo(work, workspace)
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
	// preflightTip is the project commit every Git read below judged the open
	// build against, such as whether its result is merged.
	preflightTip := base
	var openProgress *genhighbay.StartedBuild
	if openFound {
		openProgress, err = c.startedBuildAt(work, principal.ID, heldBuild{
			file: open, inForce: buildInForce(open, openCard), storedEvaluator: c.storedEvaluator(),
		}, base)
		if err != nil {
			return nil, recordBuildError(span, err, "read the open build's passed runs")
		}
		// The queue never replaces an open build, not even one of the same
		// change, whose passed result the user may still merge.
		if kind := openProgress.Taking.Kind(); turn != nil &&
			kind != genhighbay.BuildTakingKindMerged && kind != genhighbay.BuildTakingKindDropped {
			span.AddEvent("queue_held_by_open_build")
			return nil, errQueueHeld
		}
		if err := checkBuildReplacement(p, open, openProgress); err != nil {
			if refusal, ok := err.(*genhighbay.OpenBuildRefusal); ok && refusal.Name == "previous_change_open" {
				if passed, ok := openProgress.Taking.AsPassed(); ok {
					safe, readErr := dropSafeGuidance(work, repo, open.Base, base, passed.CandidateCommit)
					if readErr != nil {
						return nil, readErr
					}
					if safe {
						refusal.Message += fmt.Sprintf(" If your branch already holds what you want from %s, Drop is safe: the next change starts from your branch as it is.", open.ChangeID)
					}
				} else {
					refusal.Message += fmt.Sprintf(" No verification of %s has passed, so there is nothing to merge yet: let the builder finish, or drop it.", open.ChangeID)
				}
			}
			return nil, err
		}
	}
	reuseBase := openFound && openProgress.Taking.Kind() != genhighbay.BuildTakingKindMerged && openProgress.Taking.Kind() != genhighbay.BuildTakingKindDropped
	if reuseBase {
		base = open.Base
	}
	// Check exactly the immutable provenance and base this build will save,
	// before assigning a number or touching either working copy.
	checkedHistory := cloneMadeFromSnapshot(record.madeFrom)
	if err := checkDesignBase(work, workspace, base, checkedHistory); err != nil {
		return nil, recordBuildError(span, err, "check the design base")
	}
	number := 0
	studioNumbering := isStudioBuildCard(record) || (openFound && open.StudioBuild)
	if reuseBase && !studioNumbering {
		number, base = open.Number, open.Base
	} else {
		last := 0
		if openFound {
			last = open.Number
		}
		number, err = testwriter.NextNumber(work, workspace, last)
		if err != nil {
			return nil, recordBuildError(span, err, "number the build")
		}
	}
	if source != testSourceStoredEvaluator && source != testSourceStarterLayout {
		return nil, genhighbay.MakeNoTestLayout(errors.New("This project has neither stored verification settings nor Highbay's test layout. Store verification settings, then build again."))
	}
	identity := c.buildIdentityCheck
	if identity == nil {
		identity = testwriter.CheckIdentity
	}
	if err := identity(work, workspace); err != nil {
		return nil, recordBuildError(span, buildStartError(work, workspace, err), "check Git identity")
	}
	if isStudioBuildCard(record) {
		releaseAll := func() {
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
			work, accepted, span, team, principal, p, turn, record, checkedHistory,
			open, openFound, openProgress, source, workspace, repo, prefix, preflightTip,
			base, number, releaseAll,
		)
	}
	var (
		copy           buildCopy
		builderExisted bool
		testsExisted   bool
	)
	if c.buildCopyFactory != nil {
		if source != testSourceStoredEvaluator {
			copy, err = c.openBuildCopy(work, workspace, layout, false, nil)
			if err != nil {
				return nil, recordBuildError(span, buildStartError(work, workspace, err), "open test-writer copy")
			}
		}
	} else {
		_, builderExisted, err = testwriter.InspectCopy(
			work, workspace, testwriter.BuilderRole, testwriter.BuilderRole.Branch(number),
		)
		if err != nil {
			return nil, recordBuildError(span, buildStartError(work, workspace, err), "inspect builder copy")
		}
		if source != testSourceStoredEvaluator {
			_, testsExisted, err = testwriter.InspectCopy(
				work, workspace, testwriter.TestsRole, testwriter.TestsRole.Branch(number),
			)
			if err != nil {
				return nil, recordBuildError(span, buildStartError(work, workspace, err), "inspect test-writer copy")
			}
		}
	}

	// Save only after the second agreed-revision check. Clone this snapshot,
	// never the proposal or the earlier read used by the preflight.
	c.mu.Lock()
	if turn != nil {
		// A queue start saves only on the project commit its preflight read:
		// after a branch switch, the open build it judged merged may hold the
		// queue again, so the queue takes a fresh turn instead.
		err := c.checkQueueTurn(*turn)
		if err == nil {
			err = checkProjectTip(work, repo, preflightTip)
		}
		if err != nil {
			c.mu.Unlock()
			span.AddEvent("queue_turn_changed")
			return nil, err
		}
	}
	record, err = c.buildableCard(principal, p.ChangeID, p.RequestRevision)
	if err == nil {
		err = work.Err()
	}
	if err == nil && !reflect.DeepEqual(record.madeFrom, checkedHistory) {
		err = genhighbay.MakeConflict(errors.New("The agreed revision's saved design provenance changed while this build was being prepared. Read the change and build again."))
	}
	if err != nil {
		c.mu.Unlock()
		return nil, recordBuildError(span, buildStartError(work, workspace, err), "check change before save")
	}
	current, currentFound, err := c.cards.loadOpenBuild()
	if err != nil {
		c.mu.Unlock()
		return nil, recordBuildError(span, err, "check the open build before save")
	}
	if currentFound != openFound || currentFound && (current.ChangeID != open.ChangeID || !current.StartedAt.Equal(open.StartedAt)) {
		c.mu.Unlock()
		return nil, genhighbay.MakeConflict(errors.New("The open build changed while this start was being prepared. Read get_build and decide again."))
	}
	provenance, hasProvenance, err := c.cards.loadMadeFrom()
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if draftedBeforeDrop(record, provenance) {
		c.mu.Unlock()
		return nil, genhighbay.MakeDraftedBeforeDrop(errors.New("A build was dropped after this revision was drafted. Ask your coding agent to call refresh_story and revise_change, adopt the revision, then build."))
	}
	if currentFound && hasProvenance && buildDropped(provenance, current) != (openProgress.Taking.Kind() == genhighbay.BuildTakingKindDropped) {
		c.mu.Unlock()
		return nil, genhighbay.MakeConflict(errors.New("The open build changed while this start was being prepared. Read get_build and decide again."))
	}
	if currentFound {
		currentProgress, err := startedBuild(heldBuild{file: current, inForce: buildInForce(current, record), storedEvaluator: c.storedEvaluator()}, openProgress.Taking)
		if err != nil {
			c.mu.Unlock()
			return nil, err
		}
		if err := checkBuildReplacement(p, current, currentProgress); err != nil {
			c.mu.Unlock()
			return nil, err
		}
	}
	roles := buildRolesBuilderOnly
	if source != testSourceStoredEvaluator {
		roles = buildRolesBuilderAndTestWriter
	}
	saved := buildFile{
		ChangeID: p.ChangeID, RequestRevision: p.RequestRevision, StartedAt: time.Now().UTC(),
		Number: number, Base: base, GoMod: record.goMod, MadeFrom: *record.madeFrom,
		Roles: roles, Stories: cloneStorySummaries(record.stories),
		DesignSource: record.designSource, TestWriter: testWriterAssignment{State: testsAssigned},
		Answers: confirmedAnswers(record.card), Examples: record.card.Examples,
		PreservedBehaviors: append([]string{}, record.card.PreservedBehaviors...),
	}
	progress, err := startedBuild(heldBuild{
		file: saved, inForce: true, storedEvaluator: c.storedEvaluator(),
	}, genhighbay.NewBuildTakingBuilding(&genhighbay.BuildBuilding{}))
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	err = c.cards.saveOpenBuild(saved)
	if err == nil {
		// The build is saved; a failed queue update only leaves an entry the
		// runner removes because the open build already started it.
		if queueErr := c.dequeueStarted(p.ChangeID); queueErr != nil {
			span.RecordError(queueErr)
		}
	}
	c.mu.Unlock()
	if err != nil {
		return nil, recordBuildError(span, err, "save build")
	}
	result := &genhighbay.StartBuildResult{
		Build: progress,
	}
	builderFolder := filepath.Join(workspace, testwriter.BuilderRole.Folder, filepath.FromSlash(prefix))
	testsFolder := filepath.Join(workspace, testwriter.TestsRole.Folder, filepath.FromSlash(prefix))
	var makeErr error
	if c.buildCopyFactory != nil {
		builderExisted = true
		if copy != nil {
			testsExisted = true
			testsFolder = copy.Project()
		}
	} else {
		builderBranch := testwriter.BuilderRole.Branch(saved.Number)
		if !builderExisted {
			bWC, bErr := testwriter.MakeCopy(work, workspace, testwriter.BuilderRole, builderBranch, saved.Base)
			if bErr != nil {
				makeErr = bErr
			} else {
				builderExisted = true
				builderFolder = bWC.Project()
			}
		}
		if source != testSourceStoredEvaluator && !testsExisted {
			testsBranch := testwriter.TestsRole.Branch(saved.Number)
			tWC, tErr := testwriter.MakeCopy(work, workspace, testwriter.TestsRole, testsBranch, saved.Base)
			if tErr != nil {
				if makeErr == nil {
					makeErr = tErr
				}
			} else {
				testsExisted = true
				testsFolder = tWC.Project()
			}
		}
	}
	if builderExisted {
		var folders BuildFolders = BuilderOnly{BuilderFolder: builderFolder}
		if source != testSourceStoredEvaluator && testsExisted {
			folders = BuilderAndTestWriter{BuilderFolder: builderFolder, TestWriterFolder: testsFolder}
		}
		// Registration is durable local work and is never starved by a generation
		// or window deadline. The project owner completes it even after cancellation.
		if err := team.RegisterBuildRoles(accepted, folders); err != nil {
			span.RecordError(errors.New("saved build roles could not be registered"))
			span.SetStatus(codes.Error, "register saved build roles")
			result.Team = buildAgainTeamOutcome()
			return result, nil
		}
	}
	if makeErr != nil {
		span.RecordError(makeErr)
		span.SetStatus(codes.Error, "make working copy")
		result.Team = buildAgainTeamOutcome()
		return result, nil
	}
	<-c.workingCopyTurn
	heldTurn = false
	releaseBuilderTurns()
	builderTurnHeld = false
	cancel()
	if accepted.Err() != nil {
		result.Team = buildAgainTeamOutcome()
		return result, nil
	}
	prepared, err := team.StartAgents(accepted, p.Choices)
	result.Team = buildTeamOutcome(prepared, err)
	return result, nil
}

// saveBuildPreparation preserves a report made while generation ran. A verdict
// changes only this start's still-assigned report generation, under the lock;
// the saved file, including any assignment read, is always the update's base.
func (c *ControlPlane) saveBuildPreparation(
	ctx context.Context, saved buildFile, prepareErr error,
) (heldBuild, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	current, found, err := c.cards.loadOpenBuild()
	if err != nil {
		return heldBuild{}, err
	}
	if !found || current.ChangeID != saved.ChangeID {
		return heldBuild{}, errors.New("the saved build was replaced during preparation")
	}
	if prepareErr != nil && current.RequestRevision == saved.RequestRevision &&
		current.StartedAt.Equal(saved.StartedAt) && current.ReportNumber == saved.ReportNumber &&
		current.TestWriter.State == testsAssigned {
		tw := &current.TestWriter
		tw.CheckedAt = time.Now().UTC()
		var author *testwriter.AuthorError
		if errors.As(prepareErr, &author) {
			tw.State = testsNeedChanges
			msg := author.Finding.Message
			if author.Finding.Kind != testwriter.FindingWorkingCopy {
				msg += "\nCorrect the problem in the test module, then report_tests_finished."
			}
			tw.Findings = []string{msg}
		} else {
			tw.State = testsCouldNotRun
			reason, step := preparationFailure(ctx, prepareErr)
			tw.Reason, tw.Step = boundedBuildReason(reason), step
		}
		if err := c.cards.saveOpenBuild(current); err != nil {
			return heldBuild{}, err
		}
	}
	record, ok, err := c.cards.load(saved.ChangeID)
	if err != nil {
		return heldBuild{}, err
	}
	if !ok {
		return heldBuild{}, fmt.Errorf("unknown change_id %q", saved.ChangeID)
	}
	return heldBuild{file: current, inForce: buildInForce(current, record), storedEvaluator: c.storedEvaluator()}, nil
}

// confirmedAnswers pairs each question of the confirmed card with the answer
// the user confirmed for it, in question order. confirm_intent confirmed the
// card only with one declared option for every question and no other answer.
func confirmedAnswers(card *genhighbay.ChangeCardResult) []*genhighbay.ConfirmedAnswer {
	answers := make([]*genhighbay.ConfirmedAnswer, len(card.Ambiguities))
	for i, q := range card.Ambiguities {
		answers[i] = &genhighbay.ConfirmedAnswer{ID: q.ID, Question: q.Question, Answer: card.Answers[q.ID]}
	}
	return answers
}

// preparationFailure returns the reason and the user's step saved when a
// build's required tests could not be prepared for a cause the test writer
// cannot fix. ctx is the assignment read's limit and err what preparation returned.
// The reason says which step failed: the limit or a server stop, a download
// of the test module's dependencies that fails for a cause outside the test
// writer's changes (testwriter.ErrDependencies, whose step has the user run
// the download where its output can be read), the generator (worded by
// designeval.GenerationDiagnostic, which names its phase), or writing the
// generated folder, whose cause is quoted without absolute paths and whose
// step names what to repair before building again.
// Any other failure has no text safe to show: its reason points at the server
// trace of the test writer's assignment read, which records the cause.
func preparationFailure(ctx context.Context, err error) (reason, step string) {
	const buildAgain = "Build this change again on the views page."
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "The time limit for reading the test writer's assignment ended before the required tests could be prepared.", buildAgain
	case errors.Is(ctx.Err(), context.Canceled):
		return "The server stopped before the required tests could be prepared.", buildAgain
	case errors.Is(err, testwriter.ErrDependencies):
		return "Highbay could not prepare the required tests: " + testwriter.WithoutAbsolutePaths(err.Error()),
			stepDependencies + ", then build this change again on the views page."
	case errors.Is(err, testwriter.ErrGeneration):
		return designeval.GenerationDiagnostic(err), buildAgain
	case errors.Is(err, testwriter.ErrWriteGenerated):
		return "Highbay generated the required tests but could not write them into the test writer's working copy: " +
			testwriter.WithoutAbsolutePaths(err.Error()), stepWriteCopy + ", then build this change again on the views page."
	default:
		return "Highbay could not prepare the required tests, for a cause outside the test module. " +
			"The server trace of the test writer's assignment read has the details.", buildAgain
	}
}

// buildStartError preserves named library steps and maps only pre-save refusals.
func buildStartError(ctx context.Context, workspace string, err error) error {
	if ctx.Err() != nil {
		return genhighbay.MakeUnavailable(errors.New("The server stopped or the build-start limit ended before saving. Call again on a running server."))
	}
	switch {
	case errors.Is(err, testwriter.ErrNotRepository), errors.Is(err, errNoRepository):
		return genhighbay.MakeNotRepository(fmt.Errorf("Project folder %s: %w", shquote.Quote(workspace), err))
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

// buildAgainTeamOutcome is the recovery for a saved start interrupted before its team phase.
func buildAgainTeamOutcome() genhighbay.Team {
	return genhighbay.NewTeamUnavailable(&genhighbay.BuildTeamUnavailable{Step: "Build this change again on the views page."})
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
	c.buildStartOps.Add(1)
	accepted, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(c.serverCtx, cancel)
	if c.serverCtx.Err() != nil {
		cancel()
	}
	return accepted, func() {
		cancel()
		stop()
		c.buildStartOps.Done()
	}, nil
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

// buildTeamOutcome preserves a saved build when its team cannot become ready.
// Outside error messages never become user steps: the team returns typed
// conditions, and this boundary owns the action shown by start_build. A team
// failure keeps its typed cause, which selects the cause's own step.
func buildTeamOutcome(team *genhighbay.ProjectTeam, err error) genhighbay.Team {
	if err == nil {
		return genhighbay.NewTeamReady(team)
	}
	var policy *TeamPolicyRefusal
	if errors.As(err, &policy) {
		return genhighbay.NewTeamUnavailable(&genhighbay.BuildTeamUnavailable{
			Step: genhighbay.BuildStartStep(policy.Step(
				"then use Team → Start workers on the views page to start the team agents for this saved build.",
			)),
		})
	}
	cause := ""
	var failure *genproject.TeamUnavailable
	if errors.As(err, &failure) {
		cause = failure.Cause
	}
	return genhighbay.NewTeamUnavailable(&genhighbay.BuildTeamUnavailable{
		Step: genhighbay.BuildStartStep(buildTeamStep(cause)),
	})
}

// buildTeamStep is a saved build's step for one team failure cause: what
// could not be used, its repair, and then Team → Start workers on the views
// page, which starts the team for the saved build without building again. An unknown cause, including
// none, asks for that retry alone. Each step fits BuildStartStep.
func buildTeamStep(cause string) string {
	const retry = "then use Team → Start workers on the views page to start the team agents for this saved build."
	switch cause {
	case "stopping":
		return "The project server is stopping. Run highbay in the project folder, or ask your coding agent to open Highbay views; " +
			"either starts the server again and opens a fresh page, " + retry
	case "chorus":
		return "Chorus is not running or its settings are invalid. Run chorus status to see the error (highbay up installs and starts it), " + retry
	case "hc":
		return "herdr-core (hc), which runs each agent's terminal, did not complete a terminal command. " +
			"Run hc server status to see the error (highbay up installs and starts it), " + retry
	case "project_state":
		return "This project's private state could not be read or written. Make sure this account can read and write " +
			"this project's Highbay state (under highbay/operator in your user configuration folder) and restore anything " +
			"missing or damaged there from a backup; once Build can read this build again, start the team agents for this saved build."
	case "role_folder":
		return "A team role's working folder could not be read. Make sure this account can open " +
			"the project folder and its build working folders, " + retry
	}
	return "The project team could not be prepared. Use Team → Start workers on the views page to start the team agents for this saved build."
}

// checkProjectTip returns errQueueTurnChanged when the project's HEAD is no
// longer tip, the commit a queue start's preflight read.
func checkProjectTip(ctx context.Context, repo, tip string) error {
	out, err := runGitRead(ctx, repo, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(out)) != tip {
		return errQueueTurnChanged
	}
	return nil
}

// checkBuildReplacement refuses another change while the open build remains,
// refuses an unfinished restart without consent naming the observed start, and
// refuses any supplied replaces that no longer matches the open build.
func checkBuildReplacement(p *genhighbay.StartBuildPayload, saved buildFile, progress *genhighbay.StartedBuild) error {
	replacesMatches := p.Replaces != nil &&
		p.Replaces.ChangeID == saved.ChangeID &&
		p.Replaces.StartedAt == saved.StartedAt.UTC().Format(time.RFC3339Nano)
	if progress.Taking.Kind() != genhighbay.BuildTakingKindMerged &&
		progress.Taking.Kind() != genhighbay.BuildTakingKindDropped {
		if saved.ChangeID != p.ChangeID {
			message := fmt.Sprintf("Change %s still has an open build. Merge a passed run or drop that build before building %s.", saved.ChangeID, p.ChangeID)
			return &genhighbay.OpenBuildRefusal{Name: "previous_change_open", Message: message, ChangeID: saved.ChangeID, Build: progress}
		}
		if progress.Taking.Kind() == genhighbay.BuildTakingKindBuilding && !replacesMatches {
			message := fmt.Sprintf("No verification of change %s's open build has passed. Decide whether to build it again, then send replaces naming the build shown.", saved.ChangeID)
			return &genhighbay.OpenBuildRefusal{Name: "unfinished_build_open", Message: message, ChangeID: saved.ChangeID, Build: progress}
		}
	}
	if p.Replaces != nil && !replacesMatches {
		return genhighbay.MakeConflict(errors.New("This build changed since you chose to build again. Review the current build and try again."))
	}
	return nil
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
