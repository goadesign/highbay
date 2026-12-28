// This file owns the Architect's notices for a saved repository request: the
// first notice, sent while a check of the request's own checkout runs or once
// its checks pass, and one follow-up only when the Architect was told to
// wait. It also decides the Architect's next step while those checks run.
package controlplane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// architectBaselineFailures is how many named failures of a failed baseline
// the Architect's next step lists, the design's FailedBaseline.failures limit.
const architectBaselineFailures = 10

type (
	// briefNotice names the Architect notices one claim took for a request:
	// the first notice that a new request is waiting, the follow-up that its
	// checks passed, or both in one message.
	briefNotice struct {
		first    bool
		followup bool
		// refreshRevision identifies the authorized feature scope a drawing
		// review notice refers to, including when its branch returns to a commit.
		refreshRevision int64
	}
)

// confirmFirstNotice settles the first notice in the hold that saves any
// Architect read or outcome report of the request, whatever step it returns:
// the Architect has the request, and a wait it was told leaves its follow-up
// owed (see noteArchitectStep). A notice not yet sent, still sending or failed
// is then no longer owed, so neither the step after the checks nor the
// owner's retry sends another, and a retry left on the request always means
// the follow-up. A request the Architect reached before Highbay sent it keeps
// its checks authorized as "checking". A migration keeps its own notice
// order. It reports whether the record changed.
func (brief *briefRecord) confirmFirstNotice() bool {
	delivery := brief.Delivery
	if delivery == nil || delivery.Migration != nil ||
		!slices.Contains([]string{"queued", "sending", "retry"}, delivery.State) {
		return false
	}
	if delivery.State == "queued" && delivery.Resume == "" {
		delivery.Resume = "checking"
	}
	delivery.State = "sent"
	return true
}

// firstNoticeUnconfirmed reports whether the owner's retry would send the
// first notice: Highbay could not confirm it, and the Architect has not opened
// the request at this scope. Older records can hold a retry the Architect
// read before reads settled it.
func (brief briefRecord) firstNoticeUnconfirmed() bool {
	return brief.Delivery.State == "retry" && brief.ArchitectReadAt == nil
}

// briefCheckState names where the first-use checks of a started request's
// own commit stand while drafting waits for them: "running" while one of
// Highbay's checks runs there, "tests_failed" when the latest baseline of that
// commit failed its tests and the owner must fix them, and "" otherwise: no
// check is due, the workspace is on another commit, or a failure belongs to
// another commit than the request's.
func briefCheckState(adoption *genhighbay.WorkspaceAdoption, delivery *briefDelivery) string {
	if adoption == nil || delivery == nil || adoption.Repository.Commit == nil ||
		*adoption.Repository.Commit != delivery.Commit {
		return ""
	}
	switch {
	case slices.Contains([]genhighbay.WorkspaceNextAction{
		"wait_for_baseline", "checking_design_dependencies", "checking_service_imports",
	}, adoption.NextAction):
		return "running"
	case testsFailedOn(adoption, delivery.Commit):
		return "tests_failed"
	}
	return ""
}

// testsFailedOn reports whether the checkout is on commit and the latest
// baseline of that commit, on this checkout, failed its tests. A failure
// recorded for another commit never counts.
func testsFailedOn(adoption *genhighbay.WorkspaceAdoption, commit genhighbay.RepositoryCommit) bool {
	baseline := adoption.Baseline
	return adoption.Repository.Commit != nil && *adoption.Repository.Commit == commit &&
		adoption.NextAction == "fix_tests" && baseline != nil && baseline.State == "tests_failed" && baseline.Commit == commit
}

// briefCommitChecks reports the checks of the request's own commit that
// drafting waits for, with the failed baseline's first named failures when
// its tests failed. Nil when briefCheckState names none.
func (c *ControlPlane) briefCommitChecks(
	ctx context.Context, adoption *genhighbay.WorkspaceAdoption, delivery *briefDelivery,
) *genhighbay.BriefCommitChecks {
	switch briefCheckState(adoption, delivery) {
	case "running":
		return &genhighbay.BriefCommitChecks{
			Commit: delivery.Commit, State: genhighbay.NewBriefCommitCheckStateRunning(&genhighbay.RunningChecks{}),
		}
	case "tests_failed":
		return &genhighbay.BriefCommitChecks{
			Commit: delivery.Commit,
			State:  genhighbay.NewBriefCommitCheckStateTestsFailed(c.failedBaseline(ctx, adoption.Baseline.OpID)),
		}
	}
	return nil
}

// failedBaseline reads the named failures a failed baseline saved, up to the
// first architectBaselineFailures of them. A missing record is reported as
// unavailable; an unreadable one is too, with its error on the caller's span,
// because the failure itself is already known from the check's state.
func (c *ControlPlane) failedBaseline(ctx context.Context, opID string) *genhighbay.FailedBaseline {
	result := &genhighbay.FailedBaseline{
		OpID: opID, Failures: []*genhighbay.BaselineTestFailure{}, Capture: "unavailable",
	}
	dir := filepath.Join(c.checkWorkDir, opID)
	record, err := readBaselineTestFailures(dir)
	var logEnd int64
	if err == nil {
		var files *savedCheckOutput
		if files, err = c.openSavedCheckOutput(ctx, dir); files != nil {
			logEnd = files.logEnd
			files.close()
		}
	}
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			span := trace.SpanFromContext(ctx)
			span.RecordError(err)
			span.SetStatus(codes.Error, "read the failed baseline's test evidence")
		}
		return result
	}
	result.Capture = "partial"
	if record.Complete {
		result.Capture = "complete"
	}
	result.FailureCount = len(record.Failures)
	for _, failure := range record.Failures[:min(len(record.Failures), architectBaselineFailures)] {
		row := &genhighbay.BaselineTestFailure{Package: failure.Package, Test: failure.Test}
		if failure.Offset != nil && *failure.Offset >= 0 && *failure.Offset < logEnd {
			row.OutputCursor = new(encodeCursor(opID, *failure.Offset))
		}
		result.Failures = append(result.Failures, row)
	}
	return result
}

// savedOnly reports whether the person saved this repository request without
// planning or starting it. Highbay holds its words, files and choices in the
// original submission, runs nothing for it and tells no agent about it; only
// the person's plan or start gives it a delivery.
func (brief briefRecord) savedOnly() bool {
	return brief.Delivery == nil && brief.OriginalSubmission != nil && brief.OriginalSubmission.Progress == "save"
}

// startsEstablished reports a request the person only saved, or only let the
// Architect plan, which can exist only from a project's first use. Once a
// change lands, the person's Start sends it as an established request
// (startEstablishedRequest): its page offers Start (briefActions) and
// shows which earlier setup choices still apply (savedScopeRecheck).
func (brief briefRecord) startsEstablished() bool {
	return !briefNeedsMigration(brief) && (brief.savedOnly() || brief.Delivery != nil && brief.Delivery.Planning)
}

// canPlan is the one rule for Plan, shared by the actions of a saved request
// (briefActions) and by the admission of a new request's Plan
// (acceptRepositoryBrief). Plan lets the Architect plan brief on the commit of
// adoption, the current checkout in first use; it runs no check and
// authorizes no design. So it holds whether the tests of that commit are
// still to run, running, failed or passed, and while the dependency or
// service import check runs, is due or is reviewed. It does not hold while
// the owner must first retry a failed check, settle a stopped one, run a
// fresh one or wait for another check, and while a migration holds the
// project (holds) it keeps only its earlier case: the tests of that commit
// failed. The request does not migrate first, and the Architect has not been
// told about it on that commit. A request already started there can plan too
// while those tests fail: its first notice is sent early and its start kept.
// A delivery whose notice is being sent plans nothing until that send
// settles.
func (c *ControlPlane) canPlan(
	brief briefRecord, adoption *genhighbay.WorkspaceAdoption, migration migrationAuthorization,
) bool {
	if adoption == nil || adoption.Repository.Commit == nil || briefNeedsMigration(brief) ||
		brief.ArchitectureRepairFor != "" ||
		!c.adoptionAllowsBriefStart(adoption) || stoppedCheckSubject(adoption) != "" {
		return false
	}
	commit := *adoption.Repository.Commit
	switch adoption.NextAction {
	case "fix_tests":
		if !testsFailedOn(adoption, commit) {
			return false
		}
	case "wait_for_baseline":
		if adoption.PreviousBaseline != nil || migration.holds() {
			return false
		}
	case "run_baseline", "check_design_dependencies", "checking_design_dependencies",
		"prepare_service_imports", "checking_service_imports", "review_service_imports", "send_request":
		if migration.holds() {
			return false
		}
	default:
		return false
	}
	scope := brief.choices()
	if scope != nil && scope.Strategy != nil && *scope.Strategy == "migrate_first" {
		return false
	}
	delivery := brief.Delivery
	switch {
	case delivery == nil:
		return true
	case delivery.Migration != nil, delivery.State == "sending":
		// A notice in flight still names the delivery's scope, as for a Start.
		return false
	case delivery.Commit != commit:
		return true
	}
	// A started request is told once its checks pass; only failing tests
	// would keep its notice back.
	return !delivery.Planning && delivery.State == "queued" && adoption.NextAction == "fix_tests"
}

// choices is the scope the person last chose for the request: its delivery's,
// or for a request only saved, the saved one. Nil for a request saved without
// a repository scope.
func (brief briefRecord) choices() *briefRepositoryScope {
	if brief.Delivery != nil {
		return &brief.Delivery.briefRepositoryScope
	}
	if brief.OriginalSubmission != nil {
		return brief.OriginalSubmission.Scope
	}
	return nil
}

// architectNextAction is the one derivation of the step get_brief,
// record_brief_outcomes and begin_change give the Architect, and of the
// request a newly launched Architect is given (architectBriefTask). A
// correction comes first, so the Architect is never told to stop before it
// opens one. A request the person only saved, or one the Architect began and
// nobody started yet, waits for the person's start. While drafting waits for
// the checks of the request's commit (checks, from briefCommitChecks), the
// Architect records the scope and outcomes on that commit, then waits for
// Highbay. A plan runs nothing, so outside those checks a planned request
// without a direction for its commit gets plan_request whatever the checkout
// does, and once recorded waits for the person's start. Once the setup lets
// design continue, a direction saved for another commit must be recorded
// again first (needsRecheck; proposed says whether the change has a
// proposal). Otherwise the step follows the request's setup. Nil means an
// established project with no setup step.
func (brief briefRecord) architectNextAction(
	adoption *genhighbay.WorkspaceAdoption, checks *genhighbay.BriefCommitChecks, proposed bool,
) *genhighbay.BriefNextActionOutcome {
	if next := brief.correctionNextAction(); next != nil {
		return next
	}
	if brief.savedOnly() {
		return personStartsRequest()
	}
	recheck := brief.needsRecheck(proposed)
	if checks != nil {
		if brief.Outcomes == nil || recheck {
			return &genhighbay.BriefNextActionOutcome{
				Actor: "architect", Action: genhighbay.NewBriefNextActionRecordOutcomes(checks),
			}
		}
		return &genhighbay.BriefNextActionOutcome{
			Actor: "highbay", Action: genhighbay.NewBriefNextActionWaitForChecks(checks),
		}
	}
	if brief.Delivery != nil && brief.Delivery.Planning && (brief.Outcomes == nil || recheck) {
		return &genhighbay.BriefNextActionOutcome{
			Actor: "architect", Action: genhighbay.NewBriefNextActionPlanRequest(
				&genhighbay.RequestPlan{Commit: brief.Delivery.Commit}),
		}
	}
	var scope *genhighbay.RepositoryScope
	if brief.Delivery != nil {
		scope = brief.Delivery.briefRepositoryScope.result()
	}
	setup := briefSetupAction(adoption, scope)
	if brief.Delivery != nil && brief.Delivery.Planning && (setup == nil || setup.Actor == "architect") {
		// Planning allowed nothing past the scope and outcomes.
		return personStartsRequest()
	}
	if brief.Delivery == nil && setup != nil && setup.Action.Kind() == genhighbay.BriefNextActionKindContinueDesign {
		// A request the Architect began has no Start: at first use design
		// waits for the person's (startCoversCheckout), as their page shows.
		return personStartsRequest()
	}
	if recheck && (setup == nil || setup.Action.Kind() == genhighbay.BriefNextActionKindContinueDesign ||
		setup.Action.Kind() == genhighbay.BriefNextActionKindReadyToDraft) {
		return &genhighbay.BriefNextActionOutcome{
			Actor: "architect", Action: genhighbay.NewBriefNextActionRecheckOutcomes(
				&genhighbay.OutcomesRecheck{Commit: brief.Delivery.Commit}),
		}
	}
	return setup
}

// noteArchitectStep keeps the saved follow-up in step with the step the
// Architect was just given, in the same card-lock hold that returns it.
// Continuing design settles the follow-up. A wait for Highbay's checks or for
// the owner leaves one notice owed for when the checks next pass, so "owed"
// means exactly that the Architect was told to wait. Recording outcomes,
// corrections and project initialization are the Architect's own steps and
// leave it unchanged. It reports whether the record changed.
func (brief *briefRecord) noteArchitectStep(next *genhighbay.BriefNextActionOutcome) bool {
	delivery := brief.Delivery
	if delivery == nil || next == nil {
		return false
	}
	resume := delivery.Resume
	switch kind := next.Action.Kind(); {
	case kind == genhighbay.BriefNextActionKindContinueDesign || kind == genhighbay.BriefNextActionKindReadyToDraft:
		resume = ""
	case architectToldToWait(next):
		resume = "owed"
	}
	if resume == delivery.Resume {
		return false
	}
	delivery.Resume = resume
	return true
}

// architectToldToWait reports whether next tells the Architect to wait for
// Highbay's checks or for the person before it continues the request. A nil
// next gives no step. noteArchitectStep saves such a step as an owed
// follow-up, and the Architect's operation activity ends with it.
func architectToldToWait(next *genhighbay.BriefNextActionOutcome) bool {
	if next == nil {
		return false
	}
	switch next.Action.Kind() {
	case genhighbay.BriefNextActionKindWaitForChecks, genhighbay.BriefNextActionKindWorkspace,
		genhighbay.BriefNextActionKindStartRequest, genhighbay.BriefNextActionKindChooseService,
		genhighbay.BriefNextActionKindRestartForCurrentCommit:
		return true
	default:
		return false
	}
}

// claimBriefNotice takes the notices one Architect message carries, under the
// card lock. At readiness (explicit false) a queued request gets its first
// notice, and an owed follow-up its notice. A request delivered while its
// checks ran, whose Architect was never told to wait, needs no follow-up: its
// first read reports the passed checks. An explicit retry sends only a notice
// that could not be confirmed. The caller sends the message for the claimed
// notices and then calls finishBriefNotice.
func (brief *briefRecord) claimBriefNotice(explicit bool) (briefNotice, bool) {
	delivery := brief.Delivery
	var claim briefNotice
	if explicit {
		claim.first = brief.firstNoticeUnconfirmed()
		claim.followup = delivery.Resume == "retry"
	} else {
		claim.first = delivery.State == "queued"
		claim.followup = delivery.Resume == "owed"
	}
	changed := false
	if !explicit && delivery.Resume == "checking" {
		delivery.Resume = ""
		changed = true
	}
	if claim.first {
		delivery.State = "sending"
		changed = true
	}
	if claim.followup {
		delivery.Resume = "sending"
		changed = true
	}
	return claim, changed
}

// releaseForNotices frees the slot the step kept and lists, in the same
// card-lock hold, the requests on commit for the inspected checkout that wait
// for an Architect notice: a first notice, or a follow-up owed once checks
// pass. A request saved or told to wait before this hold is listed even when
// its own pickup ran while the slot was held. An Architect step recorded after
// this hold sees the current readiness under the card lock. The caller makes
// each team call after the hold.
func (c *ControlPlane) releaseForNotices(
	held *checkHandoff, commit genhighbay.RepositoryCommit, target adoptionTarget,
) (briefsToNotify []briefRecord, migrationToNotify string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handOn(held)
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, nil, nil)
	if err != nil {
		return nil, "", err
	}
	starts, err := c.migrationAuthorizationsFor(briefs.pending)
	if err != nil {
		return nil, "", err
	}
	migration, err := activeMigration(starts)
	if err != nil {
		return nil, "", err
	}
	for _, brief := range briefs.pending {
		if repositoryBriefQueuedFor(brief, commit) && c.belongsToTarget(brief, migration, target) {
			briefsToNotify = append(briefsToNotify, brief)
		}
	}
	if migration.standalone != nil && migration.binding.Notice == "queued" &&
		c.sameAdoptionTarget(migration.binding.Target, target) {
		migrationToNotify = migration.changeID
	}
	return briefsToNotify, migrationToNotify, nil
}

// deliverRepositoryBrief persists the exclusive right to post before calling
// the team; see postBriefNotice.
func (c *ControlPlane) deliverRepositoryBrief(
	ctx context.Context, changeID string, commit genhighbay.RepositoryCommit, explicit bool,
) error {
	claim, err := c.claimRepositoryBrief(ctx, changeID, commit, explicit)
	if err != nil || claim == (briefNotice{}) {
		return err
	}
	return c.postBriefNotice(ctx, changeID, commit, claim, explicit)
}

// postBriefNotice sends the notices one claim took, after the claim's card
// lock is released, and settles them; see finishBriefNotice. A failed or
// uncertain post becomes eligible for explicit retry. One message carries
// every notice the claim took; a follow-up alone uses its own task, so an
// Architect launched for the first notice cannot absorb it. The step after a
// request's checks and the owner's Continue both post through it.
func (c *ControlPlane) postBriefNotice(
	ctx context.Context, changeID string, commit genhighbay.RepositoryCommit, claim briefNotice, explicit bool,
) error {
	task := ArchitectTask{Kind: ArchitectBrief, ChangeID: changeID}
	if !claim.first {
		task.Kind = ArchitectBriefReady
	}
	if claim.refreshRevision != 0 {
		task.Kind, task.StartingCommit = ArchitectDrawingRefresh, commit
	}
	// A running first-brief prompt cannot also deliver a newly owed follow-up.
	wakeErr := c.notifyArchitect(ctx, ArchitectNotice{
		Task: task, FreshDelivery: explicit || claim.first && claim.followup,
	})
	return errors.Join(wakeErr, c.finishBriefNotice(changeID, commit, claim, wakeErr))
}

// claimRepositoryBrief admits one sender for the notices a request is owed on
// this commit, or for an explicit retry; see claimBriefNotice.
func (c *ControlPlane) claimRepositoryBrief(
	ctx context.Context, changeID string, commit genhighbay.RepositoryCommit, explicit bool,
) (briefNotice, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return briefNotice{}, err
	}
	if !found || brief.Owner != c.team.Owner || brief.Delivery == nil {
		return briefNotice{}, genhighbay.MakeNotFound(errors.New("there is no saved repository brief for this change"))
	}
	if briefNeedsMigration(brief) {
		return briefNotice{}, migrationHoldsFeature()
	}
	record, _, err := c.cards.loadWorkflow(changeID)
	if err != nil {
		return briefNotice{}, err
	}
	work, err := c.cards.classifyArchitectureBrief(brief, record)
	if err != nil {
		return briefNotice{}, err
	}
	if err := work.requireOpen(); err != nil {
		if explicit {
			return briefNotice{}, err
		}
		return briefNotice{}, nil
	}
	if brief.Delivery.Commit != commit {
		return briefNotice{}, nil
	}
	if err := work.checkCheckout(ctx, brief); err != nil {
		return briefNotice{}, err
	}
	claimRetry := explicit
	if explicit && work.state != architectureBriefOrdinary {
		notice := work.notice(brief)
		if notice != "retry" && !(notice == "continue" && work.state == architectureBriefRefresh) {
			return briefNotice{}, nil
		}
		claimRetry = notice == "retry"
	}
	if !explicit && work.state != architectureBriefRefresh && brief.Delivery.Resume == "checking" {
		// A Start of a proposal or agreement owes the Architect a notice
		// when its checks pass only for the work its card has then: a
		// Design update or Skeptic follow-up those checks held back.
		record, carded, err := c.cards.load(changeID)
		if err != nil {
			return briefNotice{}, err
		}
		if carded && architectOwesCardWork([]storedChangeCard{record}) {
			brief.Delivery.Resume = "owed"
		}
	}
	claim, changed := brief.claimBriefNotice(claimRetry)
	if !changed {
		return claim, nil
	}
	if err := c.cards.replaceBriefManifest(brief); err != nil {
		return briefNotice{}, err
	}
	if work.state == architectureBriefRefresh {
		claim.refreshRevision = brief.ScopeRevision
	}
	return claim, nil
}

// personStartsRequest is the Architect's step while no Start of the person's
// covers the request: the person starts this same saved request in Highbay.
func personStartsRequest() *genhighbay.BriefNextActionOutcome {
	return &genhighbay.BriefNextActionOutcome{
		Actor: "person", Action: genhighbay.NewBriefNextActionStartRequest(&genhighbay.StartRequest{}),
	}
}

// deliverEarly tells the Architect about a request the owner just started
// while a first-use check of the request's own checkout holds the check slot,
// so the Architect can record the scope and outcomes meanwhile. The check can
// be the one the start began, one already running when the owner started it
// (such as a test the owner ran first), or the next check that one handed the
// slot to. Only an explicit start calls it: recovery and requests saved
// earlier are delivered when their checks pass, as before. The request then
// owes a follow-up only if the Architect is told to wait. It reads no
// readiness, and the first-notice wording is the same for every running check.
func (c *ControlPlane) deliverEarly(ctx context.Context, changeID string) {
	commit, claimed, err := c.claimEarlyNotice(ctx, changeID)
	if err != nil && !expectedRequestRefusal(err) {
		otel.Handle(err)
		return
	}
	if !claimed {
		return
	}
	c.postFirstNotice(ctx, changeID, commit)
}

// postFirstNotice sends the first notice of a request whose claim is already
// saved as sending, then settles it as sent or, when the post fails, as a
// retry the owner can send again. It reads no readiness: the first-notice
// wording is the same for every request the Architect can plan early.
func (c *ControlPlane) postFirstNotice(ctx context.Context, changeID string, commit genhighbay.RepositoryCommit) {
	wakeErr := c.notifyArchitect(ctx, ArchitectNotice{
		Task: ArchitectTask{Kind: ArchitectBrief, ChangeID: changeID},
	})
	if err := c.finishBriefNotice(changeID, commit, briefNotice{first: true}, wakeErr); err != nil {
		otel.Handle(err)
	}
}

// claimEarlyNotice claims the first notice of a queued request while the
// operation holding the check slot is a saved check of the request's commit
// and checkout; see checkSlotTarget and startedOn. A free slot,
// another checkout or module on the same commit, a migration or any other
// state leaves the request to the step that follows its checks.
func (c *ControlPlane) claimEarlyNotice(ctx context.Context, changeID string) (genhighbay.RepositoryCommit, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil || !found || brief.Owner != c.team.Owner {
		return "", false, err
	}
	delivery := brief.Delivery
	if delivery == nil || delivery.State != "queued" || delivery.Migration != nil || briefNeedsMigration(brief) ||
		(delivery.Strategy != nil && *delivery.Strategy == "migrate_first") {
		return "", false, nil
	}
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return "", false, err
	}
	saved.ImportGeneration, _, err = c.readServiceImportGeneration(saved)
	if err != nil {
		return "", false, err
	}
	target, running := checkSlotTarget(saved, c.activeAdoptionBaseline)
	if !running || delivery.Commit != target.Commit || !c.startedOn(delivery, target) {
		return "", false, nil
	}
	record, proposed, err := c.cards.loadWorkflow(changeID)
	if err != nil || proposed {
		return "", false, err
	}
	work, err := c.cards.classifyArchitectureBrief(brief, record)
	if err != nil || work.requireOpen() != nil {
		return "", false, err
	}
	if err := work.checkCheckout(ctx, brief); err != nil {
		return "", false, err
	}
	delivery.State = "sending"
	delivery.Resume = "checking"
	return delivery.Commit, true, c.cards.replaceBriefManifest(brief)
}

// finishBriefNotice saves the result of the message a claim sent. It writes
// only a notice still sending for the same commit, so a late result never
// overrides a newer scope, a retry, or a step the Architect already received.
func (c *ControlPlane) finishBriefNotice(
	changeID string, commit genhighbay.RepositoryCommit, claim briefNotice, wakeErr error,
) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("saved brief disappeared during Architect notification")
	}
	delivery := brief.Delivery
	if delivery == nil || delivery.Commit != commit || (claim.refreshRevision != 0 && brief.ScopeRevision != claim.refreshRevision) {
		return nil
	}
	changed := false
	if claim.first && delivery.State == "sending" {
		delivery.State = "sent"
		if wakeErr != nil {
			delivery.State = "retry"
		}
		changed = true
	}
	if claim.followup && delivery.Resume == "sending" {
		delivery.Resume = ""
		if wakeErr != nil {
			delivery.Resume = "retry"
		}
		changed = true
	}
	if !changed {
		return nil
	}
	return c.cards.replaceBriefManifest(brief)
}
