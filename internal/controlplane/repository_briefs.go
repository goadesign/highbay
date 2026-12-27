// This file carries requests saved in Discover through baseline testing and Architect notification.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
	"go.opentelemetry.io/otel"
)

// queuedBaseline is the inspection a saved request's baseline starts from. It
// is valid only while the workspace lock that covered the inspection is held.
type queuedBaseline struct {
	// insp is the inspection of the checkout that found the request.
	insp repoclass.Inspection
	// target is the checkout, module and commit that inspection observed.
	target adoptionTarget
	// migrationID identifies the sole standalone authorization, when this
	// step is waiting only for that migration.
	migrationID string
}

// StartRepositoryBrief saves the original request and its authorization to
// start design together. Once saved, testing and notification belong to the server.
func (c *ControlPlane) StartRepositoryBrief(
	ctx context.Context, p *genhighbay.StartRepositoryBriefPayload,
) (*genhighbay.SubmittedBrief, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	brief, readiness, err := c.acceptRepositoryBrief(ctx, p)
	if err != nil {
		return nil, err
	}
	return c.briefResponse(ctx, brief, readiness), nil
}

// acceptRepositoryBrief saves a new request, or returns the saved one for a
// repeated submission, with the readiness its reply reflects. A repeated
// submission is accepted without reading the checkout, so a slow or
// unreadable checkout cannot refuse it; its reply reads current readiness,
// because it can come long after the request was accepted. That includes a
// submission that finds the request saved by a concurrent one after its first
// lookup missed. A new request reads the checkout before taking the card
// lock, so other card reads continue meanwhile; admission under the lock then
// refuses a checkout whose commit moved since that reading, and the reply
// reflects that same reading with the check the admission started. Once the
// request is saved, its first check belongs to the server: the claim outlives
// the browser's request and stops with the server or the checkout timeout.
func (c *ControlPlane) acceptRepositoryBrief(
	ctx context.Context, p *genhighbay.StartRepositoryBriefPayload,
) (briefRecord, func() (adoptionReading, error), error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	owner, key := c.team.Owner, strings.ToLower(p.SubmissionKey)
	changeID := briefIdentity(owner, "browser", key, 0)
	delivery := queuedRepositoryDelivery(p.Commit, p.Service)
	delivery.Strategy, delivery.Planning = p.Strategy, p.Progress == "plan"
	scope := delivery.briefRepositoryScope
	original := &briefSubmissionScope{Scope: &scope, Progress: p.Progress}
	submission := &genhighbay.SubmitBriefPayload{
		SubmissionKey: p.SubmissionKey, Brief: p.Brief, Attachments: p.Attachments,
		ArchitectChoice: p.ArchitectChoice, SkepticChoice: p.SkepticChoice,
	}
	current := func() (adoptionReading, error) { return c.readWorkspaceAdoption(ctx) }
	c.mu.RLock()
	saved, found, err := c.cards.loadBrief(changeID)
	c.mu.RUnlock()
	if err != nil {
		return briefRecord{}, nil, err
	}
	if found {
		attachments := briefAttachmentInfo(submission.Attachments)
		if err := matchBrowserSubmission(saved, owner, key, submission.Brief, attachments, original); err != nil {
			return briefRecord{}, nil, err
		}
		return saved, current, nil
	}
	insp, target, inspectErr := c.inspectAdoption(ctx)
	pickup := false
	var claim func()
	if p.Progress == "start" {
		claim = func() {
			claimCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), workspaceGitTimeout)
			stop := context.AfterFunc(c.serverCtx, cancel)
			defer cancel()
			defer stop()
			pickup = c.claimRequestedCheck(claimCtx, insp, target,
				delivery.DesignTarget != nil && delivery.DesignTarget.Class.IsGoa())
		}
	}
	brief, created, err := c.acceptBrowserBrief(ctx, owner, changeID, key, submission, original, func() (*briefDelivery, error) {
		if inspectErr != nil {
			return nil, inspectErr
		}
		adoption, err := c.admitRepositoryBrief(ctx, insp, target, changeID, delivery, p.ImportCheckOpID)
		if err != nil {
			return nil, err
		}
		switch p.Progress {
		case "save":
			// The choices stay in the original submission; nothing is authorized.
			return nil, nil
		case "plan":
			// A new request has no notice or migration of its own to hold it.
			active, err := c.loadActiveMigration()
			if err != nil {
				return nil, err
			}
			return delivery, admitPlan(c.canPlan(briefRecord{OriginalSubmission: original}, adoption, active), delivery)
		}
		return delivery, nil
	}, claim)
	if err != nil {
		return brief, nil, err
	}
	if !created {
		return brief, current, nil
	}
	switch p.Progress {
	case "start":
		c.startAcceptedBrief(ctx, brief, pickup)
	case "plan":
		c.deliverPlanningNotice(ctx, brief.ChangeID, brief.Delivery.Commit)
	}
	accepted, readinessErr := c.inspectedWorkspaceAdoption(insp, target)
	return brief, func() (adoptionReading, error) { return accepted, readinessErr }, nil
}

// claimRequestedCheck starts the first check a request just saved for this
// exact checkout waits for, from the inspection that admitted it, so the
// response and every later read show the check running. The check's own
// completion takes the next step. It reports whether the request still needs
// the pickup step instead: delivery, or a slot another check holds. A refused
// or failed claim leaves the saved request and its response
// unchanged; Discover then offers the step to the owner. authorizedDesign
// reports that the request names this checkout as its design target. The
// caller holds the workspace read lock and the card lock.
func (c *ControlPlane) claimRequestedCheck(
	ctx context.Context, insp repoclass.Inspection, target adoptionTarget, authorizedDesign bool,
) (pickup bool) {
	if c.activeAdoptionBaseline != "" {
		return true
	}
	saved, err := c.reviewedAdoption()
	if err != nil {
		otel.Handle(err)
		return true
	}
	adoption := c.adoptionForDesign(insp, target, saved, "")
	step := c.nextFirstUseStep(adoption, saved, target, authorizedDesign)
	if step == firstUseDelivers {
		return true
	}
	err = c.claimFirstUseStep(ctx, step, insp, target, saved.Baseline, &checkHandoff{})
	if err != nil && !expectedRequestRefusal(err) {
		otel.Handle(err)
	}
	return false
}

// setFirstUseScope saves the person's Start of brief while the project is in
// first use, or restarts the one pending migration (reviewRerunMigration),
// and reports whether it saved anything. The caller holds the workspace read
// lock and the card lock.
func (c *ControlPlane) setFirstUseScope(
	ctx context.Context, brief briefRecord, delivery *briefDelivery, importCheck *string,
) (briefRecord, bool, error) {
	changeID := brief.ChangeID
	migrationPending := briefNeedsMigration(brief)
	restart := migrationPending && (brief.Delivery.Migration.Cleanup == nil || !brief.Delivery.Migration.Cleanup.settled())
	leaving := restart && delivery.Strategy != nil && *delivery.Strategy == "leave_as_is"
	if restart {
		renewed, changed, err := c.reviewRerunMigration(ctx, brief, delivery, importCheck)
		if renewed != nil || err != nil {
			if err != nil {
				return brief, false, err
			}
			return *renewed, changed, nil
		}
	}
	if restart && !leaving {
		if delivery.Strategy != nil {
			return briefRecord{}, false, genhighbay.MakeUnprocessable(errors.New("this request already has a migration strategy; omit strategy when restarting it"))
		}
		delivery.Strategy = brief.Delivery.Strategy
	}
	// A start after a plan authorizes the scope for the first time, so it is never a retry.
	sameScope := brief.Delivery != nil && !brief.Delivery.Planning &&
		reflect.DeepEqual(brief.Delivery.briefRepositoryScope, delivery.briefRepositoryScope)
	if sameScope && brief.Delivery.Migration == nil {
		_, checkout, err := c.inspectAdoption(ctx)
		if err != nil {
			return briefRecord{}, false, err
		}
		active, err := c.loadActiveMigration()
		if err != nil {
			return briefRecord{}, false, err
		}
		// A Start saved before Highbay recorded the folder of every Go request,
		// or on a folder since replaced at the same path, authorized no design
		// on this checkout, so the person's Start here is a fresh start.
		sameScope = checkout.Commit != delivery.Commit || c.authorizedOn(brief, active, checkout)
	}
	if sameScope && importCheck == nil {
		saved, err := c.reviewedAdoption()
		if err != nil {
			return brief, false, err
		}
		return c.retrySavedRepositoryCheck(ctx, brief, delivery, saved, restart)
	}
	if sameScope && importCheck != nil && *importCheck == brief.Delivery.ImportCheck {
		saved, err := c.cards.loadAdoption()
		if err != nil {
			return brief, false, err
		}
		if saved.Baseline == nil || saved.Baseline.OpID != *importCheck || saved.Baseline.State != "passed" {
			return brief, false, genhighbay.MakeConflict(errors.New(serviceImportReviewChanged))
		}
		if err := c.requireCurrentAdoption(ctx, saved.BaselineTarget); err != nil {
			return brief, false, err
		}
		// A reply can be lost after the choice was saved and before the worker
		// started. A repeat can schedule the outstanding work; the notice claim
		// still admits only one sender.
		if brief.Delivery.KeptServiceImports == nil || !repositoryBriefQueuedFor(brief, delivery.Commit) {
			return brief, false, nil
		}
		_, proposed, err := c.cards.load(changeID)
		return brief, !proposed && err == nil, err
	}
	// A new check can require its own decision even when the owner keeps
	// the same scope. Validate it along with the other explicit choices.
	_, carded, err := c.cards.load(changeID)
	if err != nil {
		return briefRecord{}, false, err
	}
	if carded {
		if err := c.admitCardStart(ctx, brief); err != nil {
			return briefRecord{}, false, err
		}
	}
	keepDelivery := false
	switch {
	case leaving:
		if err := c.leaveHeldMigration(ctx, brief, delivery, importCheck); err != nil {
			return briefRecord{}, false, err
		}
	case restart:
		designTarget, err := c.prepareMigrationRestart(ctx, brief, delivery)
		if err != nil {
			return briefRecord{}, false, err
		}
		if designTarget != nil {
			if c.activeAdoptionBaseline != "" {
				return brief, false, nil
			}
			brief.Delivery.DesignTarget = designTarget
			return brief, true, c.saveAcceptedRepositoryScope(brief)
		}
	case migrationPending:
		if err := c.prepareMigratedFeature(ctx, brief, delivery); err != nil {
			return briefRecord{}, false, err
		}
	default:
		reading, err := c.repositoryBriefAdoption(ctx, changeID, delivery, importCheck)
		if err != nil {
			return briefRecord{}, false, err
		}
		if carded && delivery.Migration != nil {
			// The migration may change the code the proposal or agreement
			// was made on. Discover starts the same migration without a
			// request once its blockers, refused above, are clear.
			return briefRecord{}, false, genhighbay.MakeConflict(errors.New(cardKeepsImports))
		}
		adoption := reading.adoption
		if !c.briefActions(brief, reading, nil).Start {
			if checkoutSetupStep(adoption) == "fix_tests" {
				return briefRecord{}, false, genhighbay.MakeUnprocessable(errors.New("fix the baseline tests before starting this saved request"))
			}
			if check := stoppedCheckSubject(adoption); check != "" {
				// A page read before the owner's stop still offers Start.
				return briefRecord{}, false, genhighbay.MakeConflict(fmt.Errorf("Restart %s before starting this request.", check))
			}
			return briefRecord{}, false, genhighbay.MakeConflict(errors.New("this brief already started with a different repository scope"))
		}
		prior := brief.Delivery
		// Keeping the imports renews an earlier start. A plan authorized
		// nothing, so its start takes the plan's notice rules below and
		// the checkout it was just admitted on.
		if prior != nil && !prior.Planning && prior.Commit == delivery.Commit {
			sameService := reflect.DeepEqual(prior.Service, delivery.Service)
			if importCheck != nil && (sameScope || adoption.PreviousBaseline != nil) && prior.State != "queued" {
				if delivery.Migration != nil || !sameService {
					return briefRecord{}, false, genhighbay.MakeConflict(errors.New("this request already has an authorized service and delivery"))
				}
				// Fresh evidence renews the decision on the existing scope. It
				// does not move the saved draft to the checkout that ran it,
				// unless the earlier Start authorized no design on this one.
				if c.startedOn(prior, *delivery.DesignTarget) {
					delivery.DesignTarget = prior.DesignTarget
				}
				keepDelivery = true
			} else {
				keepDelivery = delivery.KeptServiceImports != nil && prior.Migration == nil && sameService &&
					c.startedOn(prior, *delivery.DesignTarget)
			}
		}
		if keepDelivery {
			// Keeping the imports resolves a check on the existing request.
			// Preserve its first notice and any readiness notice still owed.
			delivery.State, delivery.Resume = prior.State, prior.Resume
		} else if carded {
			// The Architect holds the proposal or agreement: this Start lets
			// the checks and design work use the checkout and asks for no
			// redraft. A wait the Architect was told stays owed. Otherwise
			// the checks owe a result, and when they pass the Architect is
			// told only if the card then has work for it (claimRepositoryBrief).
			delivery.State, delivery.Resume = "sent", "checking"
			if prior != nil && (prior.Resume == "owed" || prior.Resume == "retry") {
				delivery.Resume = "owed"
			}
		} else if prior != nil && prior.Migration == nil && delivery.Migration == nil &&
			(brief.ArchitectReadAt != nil || prior.Resume == "owed") {
			// The Architect holds the saved request. When its new scope is
			// ready, the Architect needs to read it again on that checkout.
			delivery.State, delivery.Resume = "sent", "owed"
		} else if prior != nil && prior.Planning && prior.Commit == delivery.Commit &&
			delivery.Migration == nil {
			// The Architect was told about the plan and reads this start when it
			// opens the request, so the start owes it no notice. The start's
			// checks still owe a result ("checking"), which lets the step for
			// queued requests run them: a plain Go module has no design check
			// that would. A start that migrates first keeps its queued notice,
			// as without a plan: the plan's notice named this request, not its
			// migration.
			delivery.State, delivery.Resume = "sent", "checking"
		}
		if prior != nil && prior.Planning && prior.Commit == delivery.Commit && brief.firstNoticeUnconfirmed() {
			// Nothing else tells the Architect about a plan whose notice Highbay
			// could not confirm, so the person's start sends it.
			delivery.State, delivery.Resume = "queued", ""
		}
		// Starting what the Architect planned keeps its read and revision.
		keepDelivery = keepDelivery || prior != nil && prior.Planning &&
			reflect.DeepEqual(prior.briefRepositoryScope, delivery.briefRepositoryScope)
	}
	if brief.OriginalSubmission == nil && brief.SubmissionKey != brief.ChangeID {
		brief.OriginalSubmission = &briefSubmissionScope{}
		if brief.Delivery != nil {
			brief.OriginalSubmission.Scope = &brief.Delivery.briefRepositoryScope
		}
	}
	brief.Delivery = delivery
	if !keepDelivery {
		// The Architect reads the new scope again, and any write it prepared
		// on the earlier scope no longer names the current revision.
		brief.ArchitectReadAt = nil
		brief.noteScopeChanged()
	}
	return brief, true, c.saveAcceptedRepositoryScope(brief)
}

// retrySavedRepositoryCheck resumes an interrupted check for the existing
// scope. Renewing a service import review requires the owner's current check ID.
// The caller holds the workspace and card locks.
func (c *ControlPlane) retrySavedRepositoryCheck(
	ctx context.Context, brief briefRecord, delivery *briefDelivery, saved savedAdoption, restart bool,
) (briefRecord, bool, error) {
	if c.activeAdoptionBaseline != "" || brief.Delivery.State == "sending" {
		return brief, false, nil
	}
	insp, observed, err := c.inspectAdoption(ctx)
	if err != nil {
		return brief, false, err
	}
	target, err := c.dependencyRetryTarget(ctx, insp, observed, brief, saved)
	if err != nil {
		return brief, false, err
	}
	if target == nil {
		if saved.needsDesignCheck() && saved.BaselineTarget.Commit == delivery.Commit {
			if err := c.requireFirstUseRequest(ctx, insp, observed, brief.ChangeID); err != nil {
				return brief, false, err
			}
			if err := c.requireCurrentAdoption(ctx, saved.BaselineTarget); err != nil {
				return brief, false, err
			}
			target = &saved.BaselineTarget
		} else {
			if saved.Rerun && saved.ServiceImports != nil && saved.ImportDecision == "" &&
				saved.Baseline != nil && saved.Baseline.Commit == delivery.Commit && saved.Baseline.State == "passed" {
				_, err = c.repositoryBriefAdoption(ctx, brief.ChangeID, delivery, nil)
			}
			return brief, false, err
		}
	}
	if restart {
		if err := c.requireMigrationCheckout(ctx, *brief.Delivery.Migration, delivery.Commit); err != nil {
			return brief, false, err
		}
	}
	brief.Delivery.DesignTarget = target
	return brief, true, c.saveAcceptedRepositoryScope(brief)
}

// saveAcceptedRepositoryScope makes the new scope and any retry durable before
// the owner sees success. The caller holds the card lock.
func (c *ControlPlane) saveAcceptedRepositoryScope(brief briefRecord) error {
	if err := c.cards.replaceBriefManifest(brief); err != nil {
		return err
	}
	return c.acceptDesignCheckRetry(brief.Delivery)
}

// repositoryBriefAdoption inspects the checkout and admits the scope of
// changeID, a saved request. The caller holds the workspace and card locks
// across the save.
func (c *ControlPlane) repositoryBriefAdoption(
	ctx context.Context, changeID string, delivery *briefDelivery, importCheck *string,
) (adoptionReading, error) {
	insp, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return adoptionReading{}, err
	}
	adoption, err := c.admitRepositoryBrief(ctx, insp, target, changeID, delivery, importCheck)
	if err != nil {
		return adoptionReading{}, err
	}
	migration, err := c.loadActiveMigration()
	return adoptionReading{adoption: adoption, checkout: target, migration: migration}, err
}

// admitRepositoryBrief checks the inspected checkout, optional service, and
// baseline conditions before accepting scope for changeID, a new or saved
// request or a standalone migration (requireFirstUseRequest). The caller
// holds the workspace lock across the inspection and the card lock across
// the save; the commit recheck refuses a checkout that moved since.
func (c *ControlPlane) admitRepositoryBrief(
	ctx context.Context, insp repoclass.Inspection, target adoptionTarget, changeID string,
	delivery *briefDelivery, importCheck *string,
) (*genhighbay.WorkspaceAdoption, error) {
	scope := delivery.briefRepositoryScope
	if c.serverCtx.Err() != nil {
		return nil, genhighbay.MakeUnavailable(errors.New("the project server is shutting down"))
	}
	if err := c.requireFirstUseRequest(ctx, insp, target, changeID); err != nil {
		return nil, err
	}
	if err := validateAdoptionCommit(insp, target, scope.Commit); err != nil {
		return nil, err
	}
	if err := validateRepositoryService(insp, scope.Service); err != nil {
		return nil, err
	}
	saved, err := c.reviewedAdoption()
	if err != nil {
		return nil, err
	}
	// The strategy answers the checkout's own readiness, which a check
	// waiting for the owner's confirmation only covers.
	adoption, _ := c.designReadiness(insp, target, saved, c.activeAdoptionBaseline)
	requiresFreshReview := saved.Rerun && c.sameAdoptionTarget(saved.BaselineTarget, target)
	if err := c.admitRepositoryStrategy(ctx, insp, target, adoption, delivery, importCheck, requiresFreshReview); err != nil {
		return nil, err
	}
	c.presentRepositoryCheck(adoption, target, saved, c.activeAdoptionBaseline)
	if !c.adoptionAllowsBriefStart(adoption) {
		return nil, adoptionNotReady()
	}
	if err := c.requireCurrentAdoption(ctx, target); err != nil {
		return nil, err
	}
	// The Start authorizes checks and design on this folder, module and
	// commit only. Goa-only steps read the target's class.
	delivery.DesignTarget = &target
	return adoption, nil
}

// adoptionAllowsBriefStart reports whether repository observations permit
// accepting a new request now. A failed or held baseline still permits saving its
// words and scope, and waiting for another check permits it where the
// checkout's own step does. Starting an existing request also
// requires the Start its actions offer (briefActions).
func (c *ControlPlane) adoptionAllowsBriefStart(adoption *genhighbay.WorkspaceAdoption) bool {
	switch adoption.NextAction {
	case "run_baseline":
		return adoption.Baseline == nil || adoption.Baseline.State != "running"
	case "confirm_check_stopped":
		return adoption.UnconfirmedCheck.AcceptsRequests
	case "wait_for_repository_check":
		return adoption.RepositoryCheckWait.AcceptsRequests
	case "wait_for_baseline", "send_request", "fix_tests", "retry_check_cleanup", "rerun_baseline",
		"review_service_imports", "restart_check",
		"check_design_dependencies", "checking_design_dependencies", "retry_design_dependencies",
		"prepare_service_imports", "checking_service_imports", "retry_service_imports":
		return true
	default:
		return false
	}
}

// validateRepositoryService verifies the requested service against inspection
// of the commit the owner is authorizing.
func validateRepositoryService(insp repoclass.Inspection, service *genhighbay.AdoptionService) error {
	if !insp.HasFinding(repoclass.FindingNoServingEntrypoint) {
		if service != nil {
			return genhighbay.MakeUnprocessable(errors.New("this repository already has a serving entry point; omit the service choice"))
		}
		return nil
	}
	if service == nil {
		return repositoryServiceRequired()
	}
	if existing, ok := service.AsExisting(); ok && !slices.Contains(adoptionPackages(insp), existing.PackageDir) {
		return genhighbay.MakeUnprocessable(errors.New("select a main package from the current repository inspection"))
	}
	return nil
}

// requireBriefAdoption checks the readiness of a specific request through
// the same derivation that reports its next action, so a refusal always names
// the step the brief result already showed. A passing workspace baseline does
// not authorize an unselected service or a changed commit.
func requireBriefAdoption(brief briefRecord, adoption *genhighbay.WorkspaceAdoption) error {
	if briefNeedsMigration(brief) {
		return migrationHoldsFeature()
	}
	if brief.savedOnly() {
		return savedRequestWaits()
	}
	var scope *genhighbay.RepositoryScope
	if brief.Delivery != nil {
		scope = brief.Delivery.briefRepositoryScope.result()
	}
	outcome := briefSetupAction(adoption, scope)
	if outcome == nil {
		return nil
	}
	switch outcome.Action.Kind() {
	case genhighbay.BriefNextActionKindRestartForCurrentCommit:
		return genhighbay.MakeUnprocessable(errors.New("The repository commit changed. The project owner can reopen this request in Discover and choose how to continue on the new commit."))
	case genhighbay.BriefNextActionKindChooseService:
		return repositoryServiceRequired()
	case genhighbay.BriefNextActionKindWorkspace:
		workspace, _ := outcome.Action.AsWorkspace()
		if workspace.Action == "write_request" || workspace.Action == "send_request" {
			return nil
		}
		return adoptionNotReady()
	default:
		return nil
	}
}

// savedRequestWaits refuses Architect work on a request the person only saved.
func savedRequestWaits() error {
	return genhighbay.MakeConflict(errors.New("the person saved this request without starting it; wait until they plan or start it"))
}

// repositoryServiceRequired sends the owner to the saved request's service choice.
func repositoryServiceRequired() error {
	return genhighbay.MakeUnprocessable(errors.New("open this request in Discover and choose the service to design"))
}

// requireProposalAdoption keeps the first proposal aligned with the saved
// request. A request the person only let the Architect plan has no design to
// propose until they start it, even once its tests pass.
func (c *ControlPlane) requireProposalAdoption(ctx context.Context, brief briefRecord) error {
	if brief.Owner != c.team.Owner {
		return nil
	}
	if brief.Delivery != nil && brief.Delivery.Planning {
		return planWaitsForStart()
	}
	if brief.Delivery != nil && brief.Delivery.Migration != nil && !briefNeedsMigration(brief) {
		c.workspaceMu.RLock()
		defer c.workspaceMu.RUnlock()
		return c.requireMigrationCheckout(ctx, *brief.Delivery.Migration, brief.Delivery.Commit)
	}
	reading, err := c.readWorkspaceAdoption(ctx)
	if err != nil {
		return err
	}
	if err := requireBriefAdoption(brief, reading.adoption); err != nil {
		return err
	}
	return c.requireOwnStart(brief, reading)
}

// resumeRepositoryBriefs starts recovery after the card store has been locked
// and the team configured. An interrupted post may already have succeeded, so
// only a person's explicit retry can send that brief again. When the saved
// adoption cannot be read, no request takes a turn here: the pass that first
// reads it gives the current checkout's requests their turn (see
// settleSavedDependencyCheck).
func (c *ControlPlane) resumeRepositoryBriefs() {
	c.mu.Lock()
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, nil, nil)
	if err != nil {
		c.mu.Unlock()
		otel.Handle(err)
		return
	}
	saved, err := c.cards.loadAdoption()
	unread := err != nil
	if unread {
		otel.Handle(err)
	}
	resumeDesignCheck := saved.needsDesignCheck() && saved.ImportCheckFailure == nil
	queued := make(map[genhighbay.RepositoryCommit]struct{})
	var released []briefRecord
	var active migrationAuthorization
	starts, startErr := c.migrationAuthorizationsFor(briefs.pending)
	if startErr == nil {
		active, startErr = activeMigration(starts)
		if startErr == nil && active.standalone != nil {
			migration := active.binding
			switch migration.Notice {
			case "queued":
				if c.matchesStartupAdoption(migration.Target) {
					queued[migration.Target.Commit] = struct{}{}
				}
			case "sending":
				migration.Notice = "retry"
				startErr = active.save(c.cards)
			}
		}
	}
	if startErr != nil {
		otel.Handle(startErr)
	}
	for _, brief := range briefs.pending {
		if brief.Delivery == nil {
			continue
		}
		// An authorized check can outlive any state of the separate notice.
		if target := brief.Delivery.DesignTarget; resumeDesignCheck && target != nil &&
			c.matchesStartupAdoption(*target) && c.sameAdoptionTarget(saved.BaselineTarget, *target) {
			queued[target.Commit] = struct{}{}
		}
		if target := brief.Delivery.DesignTarget; target != nil && target.Class.IsGoa() &&
			c.matchesStartupAdoption(*target) {
			result := c.adoptionDependencyResult(saved, *target)
			if result == nil || result.State == "checking" {
				queued[target.Commit] = struct{}{}
			}
		}
		if briefNeedsMigration(brief) {
			migration := brief.Delivery.Migration
			switch migration.Notice {
			case "queued":
				if c.matchesStartupAdoption(migration.Target) {
					queued[brief.Delivery.Commit] = struct{}{}
				}
			case "sending":
				migration.Notice = "retry"
				if err := c.cards.replaceBriefManifest(brief); err != nil {
					otel.Handle(err)
				}
			}
			continue
		}
		// An interrupted notice may already have reached the Architect, so
		// only the owner's retry sends it again.
		interrupted := false
		if brief.Delivery.State == "sending" {
			brief.Delivery.State, interrupted = "retry", true
		}
		if brief.Delivery.Resume == "sending" {
			brief.Delivery.Resume, interrupted = "retry", true
		}
		if interrupted {
			if err := c.cards.replaceBriefManifest(brief); err != nil {
				otel.Handle(err)
			}
		}
		switch {
		case brief.Delivery.State == "queued" && brief.Delivery.Migration != nil:
			released = append(released, brief)
		case repositoryBriefQueuedFor(brief, brief.Delivery.Commit):
			// A Start saved without a folder authorized no checks; Discover
			// offers the owner Start again instead.
			if target := brief.authorizedTarget(active); target != nil && c.matchesStartupAdoption(*target) {
				queued[brief.Delivery.Commit] = struct{}{}
			}
		}
	}
	c.mu.Unlock()
	for _, brief := range released {
		c.work.start(checkWork, func() { c.resumeMigratedFeature(c.serverCtx, brief) })
	}
	if len(queued) == 0 || unread {
		return
	}
	// One HEAD read picks the checked-out commit; requests saved on other
	// commits wait until the checkout returns to them.
	c.work.start(checkWork, func() {
		c.workspaceMu.RLock()
		_, _, head, err := currentProjectCommit(c.serverCtx, c.activeWorkspaceDir)
		c.workspaceMu.RUnlock()
		if err != nil {
			if c.serverCtx.Err() == nil {
				otel.Handle(err)
			}
			return
		}
		if _, pending := queued[genhighbay.RepositoryCommit(head)]; pending {
			c.advanceRepositoryBriefs(c.serverCtx, genhighbay.RepositoryCommit(head), "")
		}
	})
}

// advanceBriefsAfterCheckoutChange gives a saved request on the current
// checkout a turn when a check on a different commit releases the slot.
// A check's own completion still controls what happens on its accepted commit.
func (c *ControlPlane) advanceBriefsAfterCheckoutChange(completed genhighbay.RepositoryCommit) {
	if c.serverCtx.Err() != nil {
		return
	}
	c.workspaceMu.RLock()
	_, _, head, err := currentProjectCommit(c.serverCtx, c.activeWorkspaceDir)
	if err != nil {
		c.workspaceMu.RUnlock()
		if c.serverCtx.Err() == nil {
			otel.Handle(err)
		}
		return
	}
	current := genhighbay.RepositoryCommit(head)
	if current == "" || current == completed {
		c.workspaceMu.RUnlock()
		return
	}
	c.mu.RLock()
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, nil, nil)
	c.mu.RUnlock()
	c.workspaceMu.RUnlock()
	if err != nil {
		otel.Handle(err)
		return
	}
	if slices.ContainsFunc(briefs.pending, func(brief briefRecord) bool {
		return repositoryBriefQueuedFor(brief, current)
	}) {
		c.advanceRepositoryBriefs(c.serverCtx, current, "")
	}
}

// advanceRepositoryBriefs takes the next step for requests saved on the
// current commit: it starts the dependency or design check they wait for,
// notifies the Architect once the commit passes, or admits the baseline. A
// baseline starts only from the inspection that found a request authorizing
// this exact checkout, module and commit, within the same workspace lock hold.
// handoff names a finished check that kept the slot for this step, or is
// empty; the step passes that slot to the check it claims or releases it.
func (c *ControlPlane) advanceRepositoryBriefs(
	ctx context.Context, commit genhighbay.RepositoryCommit, handoff string,
) {
	held := &checkHandoff{opID: handoff}
	defer c.releaseHandoff(held)
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	next := c.stepQueuedBriefs(ctx, commit, held)
	if next == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, workspaceGitTimeout)
	defer cancel()
	err := c.takeFirstUseStep(ctx, firstUseAdmitsBaseline, *next, nil, held)
	if err != nil && !expectedRequestRefusal(err) && ctx.Err() == nil {
		otel.Handle(err)
	}
}

// notifyQueuedBriefs takes the same step after a check finishes, without
// admitting a baseline: each caller's check already settled the commit's.
func (c *ControlPlane) notifyQueuedBriefs(ctx context.Context, commit genhighbay.RepositoryCommit) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.stepQueuedBriefs(ctx, commit, &checkHandoff{})
}

// stepQueuedBriefs starts authorized design checks and delivers requests
// queued for the current commit once it passes its checks. It returns the
// inspection a baseline would start from when that is the next step, and nil
// when nothing authorizes one. The slot held keeps counts as free, and the
// step takes it before claiming a check or delivering. The caller holds the
// workspace lock.
func (c *ControlPlane) stepQueuedBriefs(
	ctx context.Context, commit genhighbay.RepositoryCommit, held *checkHandoff,
) *queuedBaseline {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.serverCtx, cancel)
	defer cancel()
	defer stop()
	if c.serverCtx.Err() != nil {
		return nil
	}
	// A finished check for an older commit can update its saved result,
	// but there is no work to advance for it in the current checkout.
	_, _, head, err := currentProjectCommit(ctx, c.activeWorkspaceDir)
	if err != nil {
		if ctx.Err() == nil {
			otel.Handle(err)
		}
		return nil
	}
	if genhighbay.RepositoryCommit(head) != commit {
		return nil
	}
	c.mu.RLock()
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, nil, nil)
	c.mu.RUnlock()
	if err != nil {
		otel.Handle(err)
		return nil
	}
	var queued []briefRecord
	for _, brief := range briefs.pending {
		if repositoryBriefQueuedFor(brief, commit) {
			queued = append(queued, brief)
		}
	}
	probe, finishProbe := context.WithTimeout(ctx, workspaceGitTimeout)
	insp, target, err := c.inspectAdoption(probe)
	finishProbe()
	if err != nil {
		otel.Handle(err)
		return nil
	}
	if target.Commit != commit {
		return nil
	}
	c.mu.RLock()
	saved, err := c.reviewedAdoption()
	active := c.activeAdoptionBaseline
	starts, migrationErr := c.migrationAuthorizationsFor(briefs.pending)
	c.mu.RUnlock()
	if err != nil {
		otel.Handle(err)
		return nil
	}
	if migrationErr != nil {
		otel.Handle(migrationErr)
		return nil
	}
	migration, err := activeMigration(starts)
	if err != nil {
		otel.Handle(err)
		return nil
	}
	// A queued request for the same Git commit can still belong to another
	// physical checkout. Only its own saved target can authorize a restart.
	queuedCount := len(queued)
	queued = slices.DeleteFunc(queued, func(brief briefRecord) bool {
		return !c.belongsToTarget(brief, migration, target)
	})
	// Only a Goa design has a design check to run without a queued request.
	authorizedDesign := target.Class.IsGoa() && slices.ContainsFunc(briefs.pending, func(brief briefRecord) bool {
		return c.startedOn(brief.Delivery, target)
	})
	waitingMigration := migration.standalone != nil && migration.binding.Notice == "queued" &&
		c.sameAdoptionTarget(migration.binding.Target, target)
	next := queuedBaseline{insp: insp, target: target}
	if waitingMigration && len(queued) == 0 && !authorizedDesign {
		next.migrationID = migration.changeID
		authorizedDesign = target.Class.IsGoa()
	}
	if active == held.opID {
		active = ""
	}
	checkedBaseline := c.sameAdoptionTarget(saved.BaselineTarget, target) && saved.Baseline != nil &&
		(saved.Baseline.State == "passed" || saved.Baseline.State == "tests_failed")
	if len(queued) == 0 && queuedCount != 0 && !authorizedDesign {
		return nil
	}
	// Without a request for this checkout, only a saved test result lets the
	// commit move forward: it can finish its import scan or a delivery. The
	// person's Test this commit, Check commit or Rerun tests authorized only
	// those tests, so nothing starts a baseline, dependency or design check.
	requested := len(queued) != 0 || authorizedDesign || waitingMigration
	if !requested && !checkedBaseline {
		return nil
	}
	adoption := c.adoptionForDesign(insp, target, saved, active)
	switch step := c.nextFirstUseStep(adoption, saved, target, authorizedDesign); step {
	case firstUseWaits:
		return nil
	case firstUseChecksDependencies, firstUseChecksImports:
		if !requested {
			return nil
		}
		if err := c.takeFirstUseStep(ctx, step, next, saved.Baseline, held); err != nil &&
			!expectedRequestRefusal(err) {
			otel.Handle(err)
		}
		return nil
	case firstUseAdmitsBaseline:
		// Admission starts a baseline for a request, or finishes the import
		// scan of a saved pass; it reuses this inspection for either.
		return &next
	}
	// Delivery is no check: the saved sending claim keeps it to one notice.
	// The requests are listed again in the hold that frees the slot: one saved
	// while this step held it deferred to this step, and one saved after the
	// release finds the slot free and schedules its own delivery.
	queued, standaloneToNotify, err := c.releaseForNotices(held, commit, target)
	if err != nil {
		otel.Handle(err)
		return nil
	}
	if standaloneToNotify != "" {
		if err := c.deliverMigrationNotice(ctx, standaloneToNotify, false); err != nil && !expectedRequestRefusal(err) {
			otel.Handle(err)
		}
	}
	for _, brief := range queued {
		probe, finishProbe := context.WithTimeout(ctx, workspaceGitTimeout)
		err := c.requireCurrentAdoption(probe, target)
		finishProbe()
		if err != nil {
			if !expectedRequestRefusal(err) && ctx.Err() == nil {
				otel.Handle(err)
			}
			break
		}
		if briefNeedsMigration(brief) {
			if err := c.deliverMigrationNotice(ctx, migrationChangeID(brief), false); err != nil && !expectedRequestRefusal(err) {
				otel.Handle(err)
			}
			continue
		}
		if err := c.deliverRepositoryBrief(ctx, brief.ChangeID, commit, false); err != nil {
			otel.Handle(err)
		}
	}
	return nil
}

// repositoryBriefQueuedFor identifies an accepted request that still needs
// work on this commit: its first notice is unclaimed, or the Architect
// received it while checks ran and those checks still owe a result or a
// notice. Either one authorizes the request's checks to continue.
func repositoryBriefQueuedFor(brief briefRecord, commit genhighbay.RepositoryCommit) bool {
	delivery := brief.Delivery
	return delivery != nil && delivery.Commit == commit && !delivery.Planning &&
		(delivery.State == "queued" || delivery.Resume == "checking" || delivery.Resume == "owed")
}

// belongsToTarget reports whether a started request's checks and notices
// belong to the inspected checkout: for a feature a migration holds or
// released, its migration's saved checkout and any design target it holds;
// for any other request, the checkout its Start covers (authorizedOn with
// the active migration). A queued request for the same Git commit can still
// belong to another physical checkout.
func (c *ControlPlane) belongsToTarget(
	brief briefRecord, active migrationAuthorization, target adoptionTarget,
) bool {
	delivery := brief.Delivery
	if delivery.Migration != nil {
		return c.sameAdoptionTarget(delivery.Migration.Target, target) &&
			(delivery.DesignTarget == nil || c.sameAdoptionTarget(*delivery.DesignTarget, target))
	}
	return c.authorizedOn(brief, active, target)
}

// queuedRepositoryDelivery preserves omission for repositories with an entry point.
func queuedRepositoryDelivery(commit genhighbay.RepositoryCommit, service genhighbay.AdoptionService) *briefDelivery {
	delivery := &briefDelivery{briefRepositoryScope: briefRepositoryScope{Commit: commit}, State: "queued"}
	if service.Kind() != "" {
		delivery.Service = &service
	}
	return delivery
}

// sameSubmission compares a browser replay's scope and progress (nil for a
// submission without a repository) with its original acceptance. A request
// accepted without a repository and never started has no original record.
func sameSubmission(brief briefRecord, request *briefSubmissionScope) bool {
	saved := brief.OriginalSubmission
	if saved == nil {
		return brief.Delivery == nil && request == nil
	}
	if request == nil {
		request = &briefSubmissionScope{}
	}
	return saved.Progress == request.Progress && reflect.DeepEqual(saved.Scope, request.Scope)
}
