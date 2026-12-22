// This file carries requests saved in Discover through baseline testing and Architect notification.
package controlplane

import (
	"context"
	"errors"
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
}

// firstUseStep names what Highbay does next for the requests saved on an
// inspected checkout.
type firstUseStep int

const (
	// firstUseWaits leaves the requests to the owner or to a running check:
	// blocking findings, a stopped check, or a check of service imports.
	firstUseWaits firstUseStep = iota
	// firstUseChecksDependencies starts the Goa design's dependency check.
	firstUseChecksDependencies
	// firstUseChecksImports starts the check of the committed design's services.
	firstUseChecksImports
	// firstUseAdmitsBaseline starts the baseline, reuses its saved result, or
	// completes a passing result an earlier server saved.
	firstUseAdmitsBaseline
	// firstUseDelivers notifies the Architect.
	firstUseDelivers
)

// checkHandoff is the first-use check slot a finished check kept for the step
// after it, so Discover offers no step while that step reads the checkout. The
// step takes it once: it passes the slot to the check it claims within the
// same card-lock hold, or releases it before delivering or on any other exit.
// An empty opID hands nothing on.
type checkHandoff struct {
	// opID is the finished check's operation ID until the step takes the slot.
	opID string
}

// StartRepositoryBrief saves the original request and its authorization to
// start design together. Once saved, testing and notification belong to the server.
func (c *ControlPlane) StartRepositoryBrief(
	ctx context.Context, p *genhighbay.StartRepositoryBriefPayload,
) (*genhighbay.SubmittedBrief, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	brief, err := c.acceptRepositoryBrief(ctx, p)
	if err != nil {
		return nil, err
	}
	return c.submittedBriefResponse(ctx, brief), nil
}

// acceptRepositoryBrief returns the saved request for a repeated submission
// without reading the checkout, so a slow or unreadable checkout cannot delay
// it. A new request reads the checkout before taking the card lock, so other
// card reads continue meanwhile; admission under the lock then refuses a
// checkout whose commit moved since that reading.
func (c *ControlPlane) acceptRepositoryBrief(
	ctx context.Context, p *genhighbay.StartRepositoryBriefPayload,
) (briefRecord, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	owner, key := c.team.Owner, strings.ToLower(p.SubmissionKey)
	changeID := briefIdentity(owner, "browser", key, 0)
	delivery := queuedRepositoryDelivery(p.Commit, p.Service)
	delivery.Strategy = p.Strategy
	submission := &genhighbay.SubmitBriefPayload{
		SubmissionKey: p.SubmissionKey, Brief: p.Brief, Attachments: p.Attachments,
		ArchitectChoice: p.ArchitectChoice, SkepticChoice: p.SkepticChoice,
	}
	c.mu.RLock()
	saved, found, err := c.cards.loadBrief(changeID)
	c.mu.RUnlock()
	if err != nil {
		return briefRecord{}, err
	}
	if found {
		attachments := briefAttachmentInfo(submission.Attachments)
		if err := matchBrowserSubmission(saved, owner, key, submission.Brief, attachments, delivery); err != nil {
			return briefRecord{}, err
		}
		return saved, nil
	}
	insp, target, inspectErr := c.inspectAdoption(ctx)
	pickup := false
	brief, created, err := c.acceptBrowserBrief(ctx, owner, changeID, key, submission, delivery, func() error {
		if inspectErr != nil {
			return inspectErr
		}
		_, err := c.admitRepositoryBrief(ctx, insp, target, delivery, p.ImportCheckOpID)
		return err
	}, func() {
		pickup = c.claimRequestedCheck(ctx, insp, target, delivery.DesignTarget != nil)
	})
	if err == nil && created && pickup {
		c.startAcceptedBrief(ctx, brief.Delivery)
	}
	return brief, err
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
// files. The owner can choose a newer commit before the first proposal.
func (c *ControlPlane) StartSavedRepositoryBrief(
	ctx context.Context, p *genhighbay.StartSavedRepositoryBriefPayload,
) (*genhighbay.SubmittedBrief, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	c.workspaceMu.RLock()
	delivery := queuedRepositoryDelivery(p.Commit, p.Service)
	delivery.Strategy = p.Strategy
	brief, changed, err := c.setSavedRepositoryScope(ctx, p.ChangeID, delivery, p.ImportCheckOpID)
	if err == nil && changed {
		if delivery.Migration != nil && !briefNeedsMigration(brief) {
			c.work.start(checkWork, func() { c.resumeMigratedFeature(context.WithoutCancel(ctx), brief) })
		} else {
			c.startAcceptedBrief(ctx, brief.Delivery)
		}
	}
	c.workspaceMu.RUnlock()
	if err != nil {
		return nil, err
	}
	return c.submittedBriefResponse(ctx, brief), nil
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
	sameScope := brief.Delivery != nil && reflect.DeepEqual(brief.Delivery.briefRepositoryScope, delivery.briefRepositoryScope)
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
		return brief, false, c.requireCurrentAdoption(ctx, saved.BaselineTarget)
	}
	// A new check can require its own decision even when the owner keeps
	// the same scope. Validate it along with the other explicit choices.
	if _, proposed, err := c.cards.load(changeID); err != nil {
		return briefRecord{}, false, err
	} else if proposed {
		return briefRecord{}, false, genhighbay.MakeConflict(errors.New("this request already has a Change Card; open it in the workspace"))
	}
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
		if c.briefNextAction(brief.Delivery.result(), brief.ArchitectReadAt != nil, adoption, nil) != "start" {
			if adoption.NextAction == "fix_tests" {
				return briefRecord{}, false, genhighbay.MakeUnprocessable(errors.New("fix the baseline tests before starting this saved request"))
			}
			return briefRecord{}, false, genhighbay.MakeConflict(errors.New("this brief already started with a different repository scope"))
		}
		if importCheck != nil && (sameScope || adoption.PreviousBaseline != nil) && brief.Delivery != nil &&
			brief.Delivery.Commit == delivery.Commit && brief.Delivery.State != "queued" {
			if delivery.Migration != nil || !reflect.DeepEqual(brief.Delivery.Service, delivery.Service) {
				return briefRecord{}, false, genhighbay.MakeConflict(errors.New("this request already has an authorized service and delivery"))
			}
			// A review may allow later design work, but cannot send a
			// previously delivered or explicitly retryable request again.
			delivery.State, delivery.DesignTarget = brief.Delivery.State, brief.Delivery.DesignTarget
			brief.Delivery = delivery
			return brief, true, c.saveAcceptedRepositoryScope(brief)
		}
	}
	if brief.OriginalSubmission == nil && brief.SubmissionKey != brief.ChangeID {
		brief.OriginalSubmission = &briefSubmissionScope{}
		if brief.Delivery != nil {
			brief.OriginalSubmission.Scope = &brief.Delivery.briefRepositoryScope
		}
	}
	brief.Delivery = delivery
	brief.ArchitectReadAt = nil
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
	adoption := c.adoptionForDesign(insp, target, saved, c.activeAdoptionBaseline)
	requiresFreshReview := saved.Rerun && c.sameAdoptionTarget(saved.BaselineTarget, target)
	if err := c.admitRepositoryStrategy(ctx, insp, target, adoption, delivery, importCheck, requiresFreshReview); err != nil {
		return nil, err
	}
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
// accepting a new request now. A failed baseline still permits saving its
// words and scope. Starting an existing request also requires briefNextAction.
func (c *ControlPlane) adoptionAllowsBriefStart(adoption *genhighbay.WorkspaceAdoption) bool {
	switch adoption.NextAction {
	case "run_baseline":
		return adoption.Baseline == nil || adoption.Baseline.State != "running"
	case "wait_for_baseline", "send_request", "fix_tests", "review_service_imports",
		"check_design_dependencies", "checking_design_dependencies", "retry_design_dependencies",
		"prepare_service_imports", "checking_service_imports", "retry_service_imports":
		return true
	default:
		return false
	}
}

// briefNextAction derives the owner's next button from the same conditions
// used when starting or retrying a saved request.
func (c *ControlPlane) briefNextAction(
	delivery *genhighbay.BriefDelivery, read bool, adoption *genhighbay.WorkspaceAdoption,
	migration *genhighbay.RepositoryMigration,
) genhighbay.BriefAction {
	if migration != nil && migration.State == migrationOriginalFolderRequired {
		return "none"
	}
	if adoption != nil && adoption.NextAction == "wait_for_baseline" && adoption.PreviousBaseline != nil {
		return "none"
	}
	if adoption != nil && (adoption.NextAction == "check_design_dependencies" ||
		adoption.NextAction == "retry_design_dependencies") &&
		(delivery == nil || delivery.State != "sending") {
		return "start"
	}
	if adoption != nil && (adoption.NextAction == "prepare_service_imports" || adoption.NextAction == "retry_service_imports") &&
		(migration == nil || migration.State == "waiting_for_baseline") &&
		(delivery == nil || delivery.State != "sending") {
		return "start"
	}
	if delivery != nil && delivery.Strategy != nil && *delivery.Strategy == "migrate_first" {
		if migration != nil {
			switch migration.State {
			case "retry_architect":
				return "retry"
			case "ready", "restart", migrationImportReviewRequired, "unowned_files":
				return "start"
			}
		}
		return "none"
	}
	if adoption == nil || adoption.NextAction == "write_request" {
		if !read && (delivery == nil || delivery.State == "retry") {
			return "retry"
		}
		return "none"
	}
	if adoption.NextAction == "fix_tests" || !c.adoptionAllowsBriefStart(adoption) {
		return "none"
	}
	if delivery == nil || (adoption.NextAction == "review_service_imports" && delivery.State != "sending") {
		return "start"
	}
	if adoption.Repository.Commit != nil && delivery.Commit != *adoption.Repository.Commit {
		if delivery.State != "sending" {
			return "start"
		}
		return "none"
	}
	if !read && delivery.State == "retry" && adoption.NextAction == "send_request" {
		return "retry"
	}
	return "none"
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
	adoption, err := c.readWorkspaceAdoption(ctx, false)
	if err != nil {
		return err
	}
	return requireBriefAdoption(brief, adoption)
}

// resumeRepositoryBriefs starts recovery after the card store has been locked
// and the team configured. An interrupted post may already have succeeded, so
// only a person's explicit retry can send that brief again.
func (c *ControlPlane) resumeRepositoryBriefs() {
	c.mu.Lock()
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, nil, nil)
	if err != nil {
		c.mu.Unlock()
		otel.Handle(err)
		return
	}
	saved, err := c.cards.loadAdoption()
	if err != nil {
		otel.Handle(err)
	}
	resumeDesignCheck := saved.needsDesignCheck() && saved.ImportCheckFailure == nil
	queued := make(map[genhighbay.RepositoryCommit]struct{})
	var released []briefRecord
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
		switch brief.Delivery.State {
		case "queued":
			if brief.Delivery.Migration != nil {
				released = append(released, brief)
			} else if target := brief.Delivery.DesignTarget; target == nil || c.matchesStartupAdoption(*target) {
				queued[brief.Delivery.Commit] = struct{}{}
			}
		case "sending":
			brief.Delivery.State = "retry"
			if err := c.cards.replaceBriefManifest(brief); err != nil {
				otel.Handle(err)
			}
		}
	}
	c.mu.Unlock()
	for _, brief := range released {
		c.work.start(checkWork, func() { c.resumeMigratedFeature(c.serverCtx, brief) })
	}
	if len(queued) == 0 {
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
	err := c.takeFirstUseStep(ctx, firstUseAdmitsBaseline, next.insp, next.target, nil, held)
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

// takeFirstUseStep claims step's check under the card lock; see
// claimFirstUseStep.
func (c *ControlPlane) takeFirstUseStep(
	ctx context.Context, step firstUseStep, insp repoclass.Inspection, target adoptionTarget,
	baseline *genhighbay.BaselineCheck, held *checkHandoff,
) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.claimFirstUseStep(ctx, step, insp, target, baseline, held)
}

// claimFirstUseStep claims the check step names for the inspected checkout,
// taking the slot held hands on in the same hold, so no reader sees the slot
// free between the finished check and the next one. baseline is the saved
// baseline whose operation the design imports check. A refused claim leaves
// the saved request for the owner's step. The caller holds the workspace read
// lock and the card lock.
func (c *ControlPlane) claimFirstUseStep(
	ctx context.Context, step firstUseStep, insp repoclass.Inspection, target adoptionTarget,
	baseline *genhighbay.BaselineCheck, held *checkHandoff,
) error {
	c.handOn(held)
	switch step {
	case firstUseChecksDependencies:
		return c.claimAdoptionDependencyCheck(ctx, insp, target)
	case firstUseChecksImports:
		return c.claimDesignImports(ctx, insp, target, baseline.OpID)
	case firstUseAdmitsBaseline:
		if err := c.requireBaselineRunner(); err != nil {
			return err
		}
		_, err := c.admitBaselineCheck(ctx, insp, target, target.Commit, false)
		return err
	}
	return nil
}

// releaseHandoff frees the slot held still keeps, on any exit of the step that
// did not pass it to a check.
func (c *ControlPlane) releaseHandoff(held *checkHandoff) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handOn(held)
}

// handOn takes the slot from held: it frees the slot when the finished check
// still holds it, and leaves held empty so nothing releases it again. The
// caller holds the card lock.
func (c *ControlPlane) handOn(held *checkHandoff) {
	if held.opID != "" && c.activeAdoptionBaseline == held.opID {
		c.activeAdoptionBaseline = ""
	}
	held.opID = ""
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
		delivery := brief.Delivery
		return (delivery.DesignTarget != nil && !c.sameAdoptionTarget(*delivery.DesignTarget, target)) ||
			(delivery.Migration != nil && !c.sameAdoptionTarget(delivery.Migration.Target, target))
	})
	authorizedDesign := slices.ContainsFunc(briefs.pending, func(brief briefRecord) bool {
		return brief.Delivery != nil && brief.Delivery.DesignTarget != nil && c.sameAdoptionTarget(*brief.Delivery.DesignTarget, target)
	})
	c.mu.RLock()
	saved, err := c.reviewedAdoption()
	active := c.activeAdoptionBaseline
	c.mu.RUnlock()
	if err != nil {
		otel.Handle(err)
		return nil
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
	if len(queued) == 0 && !authorizedDesign && !checkedBaseline {
		return nil
	}
	adoption := c.adoptionForDesign(insp, target, saved, active)
	switch step := c.nextFirstUseStep(adoption, saved, target, authorizedDesign); step {
	case firstUseWaits:
		return nil
	case firstUseChecksDependencies, firstUseChecksImports:
		if err := c.takeFirstUseStep(ctx, step, insp, target, saved.Baseline, held); err != nil &&
			!expectedRequestRefusal(err) {
			otel.Handle(err)
		}
		return nil
	case firstUseAdmitsBaseline:
		// Admission starts a baseline for a request, or finishes the import
		// scan of a saved pass; it reuses this inspection for either.
		return &queuedBaseline{insp: insp, target: target}
	}
	// Delivery is no check: the saved sending claim keeps it to one notice.
	c.releaseHandoff(held)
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
			if err := c.deliverMigrationNotice(ctx, brief.ChangeID, false); err != nil && !expectedRequestRefusal(err) {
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

// nextFirstUseStep owns the order of the checks a request authorizing this
// exact checkout waits for: dependencies for a Goa design, the baseline, the
// design's service imports, then delivery. adoption is the readiness of the
// inspected checkout with the saved results; authorizedDesign reports a saved
// request whose design target is this checkout.
func (c *ControlPlane) nextFirstUseStep(
	adoption *genhighbay.WorkspaceAdoption, saved savedAdoption, target adoptionTarget, authorizedDesign bool,
) firstUseStep {
	if adoption.NextAction == "resolve_findings" {
		return firstUseWaits
	}
	if target.Class.IsGoa() {
		switch result := c.adoptionDependencyResult(saved, target); {
		case result == nil || result.State == "checking":
			return firstUseChecksDependencies
		case result.State != "passed":
			return firstUseWaits
		}
	}
	switch {
	case authorizedDesign && adoption.NextAction == "prepare_service_imports":
		return firstUseChecksImports
	case adoption.NextAction == "send_request":
		return firstUseDelivers
	case adoption.NextAction == "checking_service_imports", adoption.NextAction == "retry_service_imports":
		return firstUseWaits
	}
	return firstUseAdmitsBaseline
}

// repositoryBriefQueuedFor identifies an accepted request that still needs
// work on this commit and has not claimed an Architect notification.
func repositoryBriefQueuedFor(brief briefRecord, commit genhighbay.RepositoryCommit) bool {
	return brief.Delivery != nil && brief.Delivery.Commit == commit && brief.Delivery.State == "queued"
}

// deliverRepositoryBrief persists the exclusive right to post before calling
// the team. A failed or uncertain post becomes eligible for explicit retry.
func (c *ControlPlane) deliverRepositoryBrief(
	ctx context.Context, changeID string, commit genhighbay.RepositoryCommit,
	adoption *genhighbay.WorkspaceAdoption, explicit bool,
) error {
	claimed, err := c.claimRepositoryBrief(changeID, commit, explicit)
	if err != nil || !claimed {
		return err
	}
	wakeErr := c.notifyArchitect(ctx, changeID, adoption)
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return errors.Join(wakeErr, err)
	}
	if !found {
		return errors.Join(wakeErr, errors.New("saved brief disappeared during Architect notification"))
	}
	brief.Delivery.State = "sent"
	if wakeErr != nil {
		brief.Delivery.State = "retry"
	}
	if err := c.cards.replaceBriefManifest(brief); err != nil {
		return errors.Join(wakeErr, err)
	}
	return wakeErr
}

// claimRepositoryBrief admits one sender for a queued request or explicit retry.
func (c *ControlPlane) claimRepositoryBrief(
	changeID string, commit genhighbay.RepositoryCommit, explicit bool,
) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return false, err
	}
	if !found || brief.Owner != c.team.Owner || brief.Delivery == nil {
		return false, genhighbay.MakeNotFound(errors.New("there is no saved repository brief for this change"))
	}
	if briefNeedsMigration(brief) {
		return false, migrationHoldsFeature()
	}
	if brief.Delivery.Commit != commit ||
		(brief.Delivery.State != "queued" && !(explicit && brief.Delivery.State == "retry")) {
		return false, nil
	}
	brief.Delivery.State = "sending"
	if err := c.cards.replaceBriefManifest(brief); err != nil {
		return false, err
	}
	return true, nil
}

// queuedRepositoryDelivery preserves omission for repositories with an entry point.
func queuedRepositoryDelivery(commit genhighbay.RepositoryCommit, service genhighbay.AdoptionService) *briefDelivery {
	delivery := &briefDelivery{briefRepositoryScope: briefRepositoryScope{Commit: commit}, State: "queued"}
	if service.Kind() != "" {
		delivery.Service = &service
	}
	return delivery
}

// sameSubmissionScope compares a browser replay with its original acceptance.
func sameSubmissionScope(brief briefRecord, request *briefDelivery) bool {
	if brief.OriginalSubmission != nil {
		original := brief.OriginalSubmission.Scope
		if original == nil || request == nil {
			return original == nil && request == nil
		}
		return reflect.DeepEqual(*original, request.briefRepositoryScope)
	}
	if brief.Delivery == nil || request == nil {
		return brief.Delivery == request
	}
	return reflect.DeepEqual(brief.Delivery.briefRepositoryScope, request.briefRepositoryScope)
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
		KeptServiceImports: delivery.KeptServiceImports,
	}
}
