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
) (briefRecord, func() (*genhighbay.WorkspaceAdoption, error), error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	owner, key := c.team.Owner, strings.ToLower(p.SubmissionKey)
	changeID := briefIdentity(owner, "browser", key, 0)
	delivery := queuedRepositoryDelivery(p.Commit, p.Service)
	delivery.Strategy = p.Strategy
	scope := delivery.briefRepositoryScope
	original := &briefSubmissionScope{Scope: &scope, Progress: p.Progress}
	submission := &genhighbay.SubmitBriefPayload{
		SubmissionKey: p.SubmissionKey, Brief: p.Brief, Attachments: p.Attachments,
		ArchitectChoice: p.ArchitectChoice, SkepticChoice: p.SkepticChoice,
	}
	current := func() (*genhighbay.WorkspaceAdoption, error) { return c.readWorkspaceAdoption(ctx) }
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
			pickup = c.claimRequestedCheck(claimCtx, insp, target, delivery.DesignTarget != nil)
		}
	}
	brief, created, err := c.acceptBrowserBrief(ctx, owner, changeID, key, submission, original, func() (*briefDelivery, error) {
		if inspectErr != nil {
			return nil, inspectErr
		}
		adoption, err := c.admitRepositoryBrief(ctx, insp, target, delivery, p.ImportCheckOpID)
		if err != nil {
			return nil, err
		}
		switch p.Progress {
		case "save":
			// The choices stay in the original submission; nothing is authorized.
			return nil, nil
		case "plan":
			return delivery, admitPlan(briefRecord{OriginalSubmission: original}, adoption, delivery)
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
	return brief, func() (*genhighbay.WorkspaceAdoption, error) { return accepted.adoption, readinessErr }, nil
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

// StartSavedRepositoryBrief authorizes design for the same saved request and
// files, or with progress plan, only the Architect's planning while the tests
// fail (planSavedRepositoryBrief). The owner can choose a different commit
// before the first proposal.
func (c *ControlPlane) StartSavedRepositoryBrief(
	ctx context.Context, p *genhighbay.StartSavedRepositoryBriefPayload,
) (*genhighbay.SubmittedBrief, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	if p.Progress == "plan" {
		brief, err := c.planSavedRepositoryBrief(ctx, p)
		if err != nil {
			return nil, err
		}
		return c.submittedBriefResponse(ctx, brief), nil
	}
	c.workspaceMu.RLock()
	delivery := queuedRepositoryDelivery(p.Commit, p.Service)
	delivery.Strategy = p.Strategy
	brief, changed, err := c.setSavedRepositoryScope(ctx, p.ChangeID, delivery, p.ImportCheckOpID)
	if err == nil && changed {
		if delivery.Migration != nil && !briefNeedsMigration(brief) {
			c.work.start(checkWork, func() { c.resumeMigratedFeature(context.WithoutCancel(ctx), brief) })
		} else {
			c.startAcceptedBrief(ctx, brief, true)
		}
	}
	c.workspaceMu.RUnlock()
	if err != nil {
		return nil, err
	}
	return c.submittedBriefResponse(ctx, brief), nil
}

// planSavedRepositoryBrief carries out the person's Plan change on a saved
// request; see canPlan. A request without a delivery, or planned or started
// on another commit, gets a planning delivery on the current commit. A
// request started on this commit and still waiting for its first notice keeps
// its start and gets that notice now. Either way the notice is claimed under
// the card lock that admits the plan, and the server sends it. A repeated
// plan, after the notice was claimed for the same scope on this commit,
// returns the request as it is.
func (c *ControlPlane) planSavedRepositoryBrief(
	ctx context.Context, p *genhighbay.StartSavedRepositoryBriefPayload,
) (briefRecord, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	brief, claimed, err := c.admitSavedPlan(ctx, p)
	c.mu.Unlock()
	if err != nil {
		return briefRecord{}, err
	}
	if claimed {
		c.deliverPlanningNotice(ctx, brief.ChangeID, brief.Delivery.Commit)
	}
	return brief, nil
}

// admitSavedPlan checks the plan against the saved request and the checkout
// and saves it with its first notice claimed, which claimed reports. The
// caller holds the workspace read lock and the card lock.
func (c *ControlPlane) admitSavedPlan(
	ctx context.Context, p *genhighbay.StartSavedRepositoryBriefPayload,
) (_ briefRecord, claimed bool, _ error) {
	brief, found, err := c.cards.loadBrief(p.ChangeID)
	if err != nil {
		return briefRecord{}, false, err
	}
	if !found || brief.Owner != c.team.Owner {
		return briefRecord{}, false, genhighbay.MakeNotFound(errors.New("there is no saved brief for this change"))
	}
	if _, proposed, err := c.cards.load(p.ChangeID); err != nil {
		return briefRecord{}, false, err
	} else if proposed {
		return briefRecord{}, false, genhighbay.MakeConflict(errors.New("this request already has a Change Card; open it in the workspace"))
	}
	delivery := queuedRepositoryDelivery(p.Commit, p.Service)
	delivery.Strategy = p.Strategy
	prior := brief.Delivery
	if prior != nil && prior.Commit == p.Commit && (prior.State == "sending" || prior.State == "sent") &&
		reflect.DeepEqual(prior.briefRepositoryScope, delivery.briefRepositoryScope) {
		// The Architect was already told about this scope on this commit.
		return brief, false, nil
	}
	adoption, err := c.repositoryBriefAdoption(ctx, delivery, p.ImportCheckOpID)
	if err != nil {
		return briefRecord{}, false, err
	}
	if prior != nil && !prior.Planning && prior.Commit == p.Commit {
		// A start on this commit stays authorized; only its first notice is sent early.
		if !reflect.DeepEqual(prior.briefRepositoryScope, delivery.briefRepositoryScope) {
			return briefRecord{}, false, genhighbay.MakeConflict(errors.New("this brief already started with a different repository scope"))
		}
		if !brief.canPlan(adoption) {
			return briefRecord{}, false, planChanged()
		}
		prior.State, prior.Resume = "sending", "checking"
		return brief, true, c.cards.replaceBriefManifest(brief)
	}
	if err := admitPlan(brief, adoption, delivery); err != nil {
		return briefRecord{}, false, err
	}
	if brief.OriginalSubmission == nil && brief.SubmissionKey != brief.ChangeID {
		brief.OriginalSubmission = &briefSubmissionScope{}
		if prior != nil {
			brief.OriginalSubmission.Scope = &prior.briefRepositoryScope
		}
	}
	brief.Delivery = delivery
	if prior != nil {
		brief.ArchitectReadAt = nil
		brief.noteScopeChanged()
	}
	return brief, true, c.cards.replaceBriefManifest(brief)
}

// admitPlan makes delivery, admitted for the inspected commit adoption
// describes, the request's planning delivery while the person's plan still
// holds there (see canPlan): the notice is claimed, and no design target is
// authorized. A plan that no longer holds is refused so the browser keeps the
// draft and shows the current choices.
func admitPlan(brief briefRecord, adoption *genhighbay.WorkspaceAdoption, delivery *briefDelivery) error {
	if delivery.Strategy != nil && *delivery.Strategy == "migrate_first" {
		return genhighbay.MakeUnprocessable(errors.New("a request that migrates first starts once the tests pass; save it or start it"))
	}
	if !brief.canPlan(adoption) {
		return planChanged()
	}
	delivery.Planning, delivery.State, delivery.DesignTarget = true, "sending", nil
	return nil
}

// planChanged refuses a plan the checkout no longer allows.
func planChanged() error {
	return genhighbay.MakeConflict(errors.New("the checks of this commit changed; review the request and choose again"))
}

// deliverPlanningNotice sends, in server-owned work, the first notice a plan
// claimed; see postFirstNotice.
func (c *ControlPlane) deliverPlanningNotice(ctx context.Context, changeID string, commit genhighbay.RepositoryCommit) {
	ctx = context.WithoutCancel(ctx)
	c.work.start(checkWork, func() { c.postFirstNotice(ctx, changeID, commit) })
}

// setSavedRepositoryScope saves a first or renewed scope without touching the
// original words, attachments, or browser submission identity.
func (c *ControlPlane) setSavedRepositoryScope(
	ctx context.Context, changeID string, delivery *briefDelivery, importCheck *string,
) (briefRecord, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return briefRecord{}, false, err
	}
	if !found || brief.Owner != c.team.Owner {
		return briefRecord{}, false, genhighbay.MakeNotFound(errors.New("there is no saved brief for this change"))
	}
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
	if _, proposed, err := c.cards.load(changeID); err != nil {
		return briefRecord{}, false, err
	} else if proposed {
		return briefRecord{}, false, genhighbay.MakeConflict(errors.New("this request already has a Change Card; open it in the workspace"))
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
		adoption, err := c.repositoryBriefAdoption(ctx, delivery, importCheck)
		if err != nil {
			return briefRecord{}, false, err
		}
		if c.briefNextAction(brief, adoption, nil) != "start" {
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
		if prior != nil && prior.Commit == delivery.Commit {
			sameService := reflect.DeepEqual(prior.Service, delivery.Service)
			if importCheck != nil && (sameScope || adoption.PreviousBaseline != nil) && prior.State != "queued" {
				if delivery.Migration != nil || !sameService {
					return briefRecord{}, false, genhighbay.MakeConflict(errors.New("this request already has an authorized service and delivery"))
				}
				// Fresh evidence renews the decision on the existing scope. It
				// does not move the saved draft to the checkout that ran it.
				delivery.DesignTarget = prior.DesignTarget
				keepDelivery = true
			} else {
				sameTarget := delivery.DesignTarget == nil && prior.DesignTarget == nil ||
					delivery.DesignTarget != nil && c.checksRequestCheckout(brief, *delivery.DesignTarget)
				keepDelivery = delivery.KeptServiceImports != nil && prior.Migration == nil && sameService && sameTarget
			}
		}
		if keepDelivery {
			// Keeping the imports resolves a check on the existing request.
			// Preserve its first notice and any readiness notice still owed.
			delivery.State, delivery.Resume = prior.State, prior.Resume
		} else if prior != nil && prior.Migration == nil && delivery.Migration == nil &&
			(brief.ArchitectReadAt != nil || prior.Resume == "owed") {
			// The Architect holds the saved request. When its new scope is
			// ready, the Architect needs to read it again on that checkout.
			delivery.State, delivery.Resume = "sent", "owed"
		} else if prior != nil && prior.Planning && prior.Commit == delivery.Commit {
			// The Architect was told about the plan; the start only adds design.
			delivery.State, delivery.Resume = prior.State, prior.Resume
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
	target, err := c.dependencyRetryTarget(ctx, brief, saved)
	if err != nil {
		return brief, false, err
	}
	if target == nil {
		if saved.needsDesignCheck() && saved.BaselineTarget.Commit == delivery.Commit {
			if err := c.requirePendingAdoption(); err != nil {
				return brief, false, err
			}
			if err := c.requireCurrentAdoption(ctx, saved.BaselineTarget); err != nil {
				return brief, false, err
			}
			target = &saved.BaselineTarget
		} else {
			if saved.Rerun && saved.ServiceImports != nil && saved.ImportDecision == "" &&
				saved.Baseline != nil && saved.Baseline.Commit == delivery.Commit && saved.Baseline.State == "passed" {
				_, err = c.repositoryBriefAdoption(ctx, delivery, nil)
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

// repositoryBriefAdoption inspects the checkout and admits the scope of a
// saved request. The caller holds the workspace and card locks across the save.
func (c *ControlPlane) repositoryBriefAdoption(
	ctx context.Context, delivery *briefDelivery, importCheck *string,
) (*genhighbay.WorkspaceAdoption, error) {
	insp, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return nil, err
	}
	return c.admitRepositoryBrief(ctx, insp, target, delivery, importCheck)
}

// admitRepositoryBrief checks the inspected checkout, optional service, and
// baseline conditions before accepting scope for a new or saved request. The
// caller holds the workspace lock across the inspection and the card lock
// across the save; the commit recheck refuses a checkout that moved since.
func (c *ControlPlane) admitRepositoryBrief(
	ctx context.Context, insp repoclass.Inspection, target adoptionTarget,
	delivery *briefDelivery, importCheck *string,
) (*genhighbay.WorkspaceAdoption, error) {
	scope := delivery.briefRepositoryScope
	if c.serverCtx.Err() != nil {
		return nil, genhighbay.MakeUnavailable(errors.New("the project server is shutting down"))
	}
	if err := c.requirePendingAdoption(); err != nil {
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
	if target.Class.IsGoa() {
		delivery.DesignTarget = &target
	}
	return adoption, nil
}

// adoptionAllowsBriefStart reports whether repository observations permit
// accepting a new request now. A failed or held baseline still permits saving its
// words and scope, and waiting for another check permits it where the
// checkout's own step does. Starting an existing request also
// requires briefNextAction.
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
		return genhighbay.MakeUnprocessable(errors.New("the repository commit changed; reopen this request in Discover and start design for the new commit"))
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

// requireProposalAdoption keeps the first proposal aligned with the saved request.
func (c *ControlPlane) requireProposalAdoption(ctx context.Context, brief briefRecord) error {
	if brief.Owner != c.team.Owner {
		return nil
	}
	if brief.Delivery != nil && brief.Delivery.Migration != nil && !briefNeedsMigration(brief) {
		c.workspaceMu.RLock()
		defer c.workspaceMu.RUnlock()
		return c.requireMigrationCheckout(ctx, *brief.Delivery.Migration, brief.Delivery.Commit)
	}
	adoption, err := c.readWorkspaceAdoption(ctx)
	if err != nil {
		return err
	}
	return requireBriefAdoption(brief, adoption)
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
	starts, startErr := c.migrationAuthorizationsFor(briefs.pending)
	if startErr == nil {
		var active migrationAuthorization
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
			if target := brief.Delivery.DesignTarget; target == nil || c.matchesStartupAdoption(*target) {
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
	// A queued request for the same Git commit can still belong to another
	// physical checkout. Only its own saved target can authorize a restart.
	queuedCount := len(queued)
	queued = slices.DeleteFunc(queued, func(brief briefRecord) bool {
		return !c.belongsToTarget(brief, target)
	})
	authorizedDesign := slices.ContainsFunc(briefs.pending, func(brief briefRecord) bool {
		return brief.Delivery != nil && brief.Delivery.DesignTarget != nil && c.sameAdoptionTarget(*brief.Delivery.DesignTarget, target)
	})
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
	// commit move forward. Nothing authorizes a new baseline.
	if len(queued) == 0 && !authorizedDesign && !checkedBaseline && !waitingMigration {
		return nil
	}
	adoption := c.adoptionForDesign(insp, target, saved, active)
	switch step := c.nextFirstUseStep(adoption, saved, target, authorizedDesign); step {
	case firstUseWaits:
		return nil
	case firstUseChecksDependencies, firstUseChecksImports:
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
		if err := c.deliverRepositoryBrief(ctx, brief.ChangeID, commit, adoption, false); err != nil {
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

// belongsToTarget reports whether a request's saved design or migration
// target, when it has one, is the inspected checkout. A queued request for
// the same Git commit can still belong to another physical checkout.
func (c *ControlPlane) belongsToTarget(brief briefRecord, target adoptionTarget) bool {
	delivery := brief.Delivery
	return (delivery.DesignTarget == nil || c.sameAdoptionTarget(*delivery.DesignTarget, target)) &&
		(delivery.Migration == nil || c.sameAdoptionTarget(delivery.Migration.Target, target))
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

// result projects the stored scope through the generated response type.
func (scope briefRepositoryScope) result() *genhighbay.RepositoryScope {
	result := &genhighbay.RepositoryScope{Commit: scope.Commit, Strategy: scope.Strategy}
	if scope.Service != nil {
		result.Service = *scope.Service
	}
	return result
}

// result includes the authorized scope with the owner's notification progress.
func (delivery *briefDelivery) result() *genhighbay.BriefDelivery {
	if delivery == nil {
		return nil
	}
	scope := delivery.briefRepositoryScope.result()
	return &genhighbay.BriefDelivery{
		Commit: scope.Commit, Service: scope.Service, Strategy: scope.Strategy, State: delivery.State,
		KeptServiceImports: delivery.KeptServiceImports, Planning: delivery.Planning,
	}
}

// deliveryResult is the request's repository delivery as the browser reads
// it: the delivery Highbay holds, or for a request the person only saved,
// its saved choices in state saved, which the request's page offers again.
func (brief briefRecord) deliveryResult() *genhighbay.BriefDelivery {
	if !brief.savedOnly() {
		return brief.Delivery.result()
	}
	scope := brief.OriginalSubmission.Scope.result()
	return &genhighbay.BriefDelivery{Commit: scope.Commit, Service: scope.Service, Strategy: scope.Strategy, State: "saved"}
}
