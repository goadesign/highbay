// This file binds a queued feature to the repository migration its owner chose.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
)

type (
	// migrationReadinessRefusal identifies a refusal from the checked repository
	// and saved evidence. Continue reports it as an outdated page. Retry and
	// BeginMigrationChange give their callers the specific recovery in the cause.
	migrationReadinessRefusal struct{ error }

	// unownedFilesError refuses a migration while the current review finds
	// count Go files in service folders that no designed service owns.
	// Discover reads it as the held migration's state.
	unownedFilesError struct{ count int }
)

// repositoryMigration anchors the owner's migration decision to the existing
// module and local branch. The feature's brief manifest owns the workflow.
type repositoryMigration struct {
	// Repo holds the physical Git repository for the selected module.
	Repo string `json:"repo"`
	// Prefix locates the selected Go module inside the Git tree.
	Prefix string `json:"prefix,omitempty"`
	// Ref names the checked-out local branch the owner chose.
	Ref string `json:"ref"`
	// Target identifies the original module directory and existing commit.
	Target adoptionTarget `json:"target"`
	// Notice records delivery of the request to frame the separate migration.
	Notice string `json:"notice"`
	// Cleanup is the owner-approved settlement that makes the feature eligible again.
	Cleanup *legacyCleanupRecord `json:"cleanup,omitempty"`
}

// migrationOriginalFolderRequired holds the saved feature until the owner
// restores the folder whose identity authorized the migration.
const migrationOriginalFolderRequired = "original_folder_required"

// migrationImportReviewRequired asks the owner to choose against a passing
// rerun before the held migration can continue.
const migrationImportReviewRequired = "review_service_imports"

// errMigrationCheckoutMoved refuses a migration whose checkout left its
// original branch or reviewed commit.
var errMigrationCheckoutMoved = errors.New("check out the migration's original branch and its reviewed commit in the selected Go module")

// BeginMigrationChange opens the separate migration card selected by the owner.
// A deterministic identity makes replay independent of the Architect's session.
func (c *ControlPlane) BeginMigrationChange(
	ctx context.Context, p *genhighbay.BeginMigrationChangePayload,
) (*genhighbay.BegunChange, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerGuide || principal.ID != c.team.Owner || principal.CallerID == "" {
		return nil, genhighbay.MakeForbidden(errors.New("an authenticated Architect session is required"))
	}
	brief, err := c.saveMigrationBrief(ctx, principal, p)
	if err != nil {
		return nil, err
	}
	return c.openSavedBrief(ctx, brief), nil
}

// saveMigrationBrief checks the owner's authorization on every call. It holds
// the checkout and card stable through the save, never through the following read.
func (c *ControlPlane) saveMigrationBrief(
	ctx context.Context, principal Principal, p *genhighbay.BeginMigrationChangePayload,
) (briefRecord, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	start, err := c.loadMigrationAuthorization(p.ChangeID)
	if err != nil {
		return briefRecord{}, err
	}
	if start.standalone != nil && start.standalone.Stopped {
		return briefRecord{}, genhighbay.MakeConflict(errors.New("the owner stopped this migration; read list_changes for current work"))
	}
	if start.binding.Target.Commit != p.StartingCommit {
		return briefRecord{}, genhighbay.MakeConflict(errors.New("the migration's starting commit changed; read list_changes for the current assignment"))
	}
	changeID := p.ChangeID
	if existing, found, err := c.cards.loadBrief(changeID); err != nil || found {
		return existing, err
	}
	insp, observed, err := c.inspectAdoption(ctx)
	if err != nil {
		return briefRecord{}, err
	}
	if err := c.migrationStartingPoint(ctx, start, insp, observed); err != nil {
		return briefRecord{}, err
	}
	scope := briefRepositoryScope{Commit: start.binding.Target.Commit}
	if start.feature != nil {
		scope.Service = start.feature.Delivery.Service
	} else {
		scope.Service = start.standalone.Service
	}
	brief := briefRecord{
		ChangeID: changeID, Owner: principal.ID, SubmissionKey: changeID,
		Brief: p.Brief, Attachments: []briefAttachment{}, SubmittedAt: time.Now().UTC(),
		Delivery: &briefDelivery{
			briefRepositoryScope: scope,
			State:                "sent",
		},
	}
	return brief, c.cards.saveBrief(brief, nil)
}

// planTakesNoImportReview refuses a plan that carries a choice about the
// service imports under review: only a Start records one.
const planTakesNoImportReview = "a plan records no choice about the service imports under review; " +
	"omit strategy and import_check_op_id, or start the request"

// admitRepositoryStrategy validates the browser's choice against the observed
// commit, then binds migrate-first to one pending feature on the original ref.
// A plan (delivery.Planning) during the review of service imports takes no
// strategy or review: it records no choice about them.
// The caller holds the card lock through the feature's manifest write.
func (c *ControlPlane) admitRepositoryStrategy(
	ctx context.Context, insp repoclass.Inspection, target adoptionTarget,
	adoption *genhighbay.WorkspaceAdoption, delivery *briefDelivery, importCheck *string, rerun bool,
) error {
	legacy := insp.Class == repoclass.ClassGo || insp.Class == repoclass.ClassGoaOffPath
	if importCheck != nil && (adoption.NextAction != "review_service_imports" || adoption.Baseline.OpID != *importCheck) {
		return genhighbay.MakeConflict(errors.New(serviceImportReviewChanged))
	}
	switch {
	case adoption.NextAction == "review_service_imports" && delivery.Planning:
		// A plan authorizes no design, so the owner's review of the imports
		// waits for the Start that does.
		if delivery.Strategy != nil || importCheck != nil {
			return genhighbay.MakeUnprocessable(errors.New(planTakesNoImportReview))
		}
	case adoption.NextAction == "review_service_imports":
		if err := recordImportReview(adoption, delivery, importCheck, rerun); err != nil {
			return err
		}
	case adoption.NextAction == "send_request" && adoption.ServiceImports != nil:
		if delivery.Strategy != nil {
			return genhighbay.MakeConflict(errors.New("the service imports for this commit were already reviewed; reopen the request in Discover"))
		}
	case delivery.Strategy != nil && *delivery.Strategy == "leave_as_is":
		return genhighbay.MakeUnprocessable(errors.New("only a tested commit with service imports awaiting review can be left as is"))
	case legacy != (delivery.Strategy != nil):
		return genhighbay.MakeUnprocessable(errors.New("choose an adoption strategy for a Go module outside Golden Path; omit it for Golden Path"))
	}
	if delivery.Strategy == nil || *delivery.Strategy != "migrate_first" {
		return nil
	}
	if active, err := c.loadActiveMigration(); err != nil {
		return err
	} else if active.binding != nil {
		return genhighbay.MakeConflict(errors.New("this project already has a saved migration; open it in Discover"))
	}
	ref, err := existingStarterBranch(ctx, insp.GitRoot)
	if err != nil {
		return err
	}
	delivery.Migration = &repositoryMigration{
		Repo: insp.GitRoot, Prefix: insp.ModulePrefix, Ref: ref, Target: target, Notice: "queued",
	}
	return nil
}

// recordImportReview binds a choice to the passing result the owner reviewed.
// Old clients can still choose against an ordinary first baseline.
func recordImportReview(
	adoption *genhighbay.WorkspaceAdoption, delivery *briefDelivery, importCheck *string, rerun bool,
) error {
	if (importCheck == nil && rerun) ||
		(importCheck != nil && *importCheck != adoption.Baseline.OpID) {
		return genhighbay.MakeConflict(errors.New(serviceImportReviewChanged))
	}
	if delivery.Strategy == nil || (*delivery.Strategy != "leave_as_is" && *delivery.Strategy != "migrate_first") {
		return genhighbay.MakeUnprocessable(errors.New("review the existing service imports in Discover and choose whether to migrate first or leave them in place"))
	}
	if *delivery.Strategy == "migrate_first" {
		if err := migrationBlocker(adoption.ServiceImports); err != nil {
			return err
		}
		if rerun {
			delivery.ImportCheck = adoption.Baseline.OpID
		}
		return nil
	}
	delivery.ImportCheck = adoption.Baseline.OpID
	delivery.KeptServiceImports = new(adoption.ServiceImports.Total)
	return nil
}

// migrationStartingPoint checks readiness of the inspected checkout (insp,
// target) only for the saved module and branch. A manually switched branch
// cannot inherit the migration decision. The caller holds the workspace and
// card locks.
func (c *ControlPlane) migrationStartingPoint(
	ctx context.Context, start migrationAuthorization, insp repoclass.Inspection, target adoptionTarget,
) error {
	saved, err := c.reviewedAdoption()
	if err != nil {
		return err
	}
	err = c.migrationReady(ctx, start, insp, target, saved)
	if errors.Is(err, errMigrationCheckoutMoved) &&
		target.Directory != "" && !c.sameAdoptionWorkspace(start.binding.Target, target) {
		return migrationFolderRequired()
	}
	if err != nil {
		return migrationReadinessRefusal{err}
	}
	return nil
}

// migrationReady decides whether the held migration can start on the observed
// checkout: its original repository, branch and commit, with a passing
// baseline whose service import review, if any, lets a migration assign every
// finding. Notices, BeginMigrationChange and the Architect's next task use it.
// The caller holds the card lock.
func (c *ControlPlane) migrationReady(
	ctx context.Context, start migrationAuthorization, insp repoclass.Inspection, target adoptionTarget,
	saved savedAdoption,
) error {
	migration := start.binding
	if !c.sameAdoptionTarget(migration.Target, target) || insp.GitRoot != migration.Repo {
		return migrationStartingPointChanged()
	}
	ref, err := existingStarterBranch(ctx, migration.Repo)
	if err != nil || ref != migration.Ref {
		return migrationStartingPointChanged()
	}
	adoption := c.adoptionForDesign(insp, target, saved, c.activeAdoptionBaseline)
	switch c.rerunMigrationStep(migration, start.importCheck(), saved) {
	case migrationImportReviewRequired:
		return genhighbay.MakeUnprocessable(errors.New("review the service imports from the rerun before starting migration in Discover"))
	case "ready":
		return genhighbay.MakeUnprocessable(errors.New("this passing Golden Path commit is ready for the saved feature"))
	}
	if adoption.NextAction == "send_request" {
		return nil
	}
	if adoption.NextAction == "review_service_imports" {
		if err := migrationBlocker(adoption.ServiceImports); err != nil {
			return err
		}
	}
	return genhighbay.MakeUnprocessable(errors.New("the migration needs a passing baseline on its starting commit"))
}

// rerunMigrationStep derives the owner action after a fresh passing run for
// the migration's original module. The failed operation never approved imports.
func (c *ControlPlane) rerunMigrationStep(migration *repositoryMigration, importCheck string, saved savedAdoption) string {
	original, target := migration.Target, saved.BaselineTarget
	if !saved.Rerun || saved.Baseline == nil || saved.Baseline.State != "passed" ||
		saved.ImportScan != importsChecked || original.Module != target.Module || !c.sameAdoptionWorkspace(original, target) {
		return ""
	}
	if saved.ServiceImports == nil {
		if saved.BaselineTarget.Class == repoclass.ClassGoaGoldenPath {
			return "ready"
		}
		return ""
	}
	if importCheck != saved.Baseline.OpID {
		return migrationImportReviewRequired
	}
	return ""
}

// reviewRerunMigration accepts a fresh import choice, or starts the saved
// feature if its current Golden Path commit has no findings. It owns only an
// unstarted migration in its original module and branch. A nil record leaves the existing
// migration start or restart path in charge. The caller holds both locks.
func (c *ControlPlane) reviewRerunMigration(
	ctx context.Context, feature briefRecord, delivery *briefDelivery, importCheck *string,
) (*briefRecord, bool, error) {
	prior := feature.Delivery
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return nil, false, err
	}
	step := c.rerunMigrationStep(prior.Migration, prior.ImportCheck, saved)
	replay := step == "" && prior.Commit == delivery.Commit && saved.Rerun &&
		importCheck != nil && saved.Baseline != nil && *importCheck == prior.ImportCheck &&
		*importCheck == saved.Baseline.OpID && delivery.Strategy != nil && *delivery.Strategy == "migrate_first"
	if step == "" && !replay {
		return nil, false, nil
	}
	target := saved.BaselineTarget
	if delivery.Commit != target.Commit {
		return nil, false, genhighbay.MakeConflict(errors.New("the service import review changed. Review the current baseline in Discover"))
	}
	sameCommit := prior.Commit == target.Commit
	if sameCommit && delivery.Service != nil && !reflect.DeepEqual(delivery.Service, prior.Service) {
		return nil, false, genhighbay.MakeConflict(errors.New("this migration already has a saved service for this commit; reopen its service import review in Discover"))
	}
	if replay {
		return &feature, false, nil
	}
	if _, started, err := c.cards.loadBrief(migrationChangeID(feature)); err != nil {
		return nil, false, err
	} else if started || prior.Migration.Cleanup != nil || prior.Migration.Notice == "sending" {
		return nil, false, genhighbay.MakeConflict(errors.New("the separate migration already started; reopen the saved request"))
	}
	insp, observed, err := c.inspectAdoption(ctx)
	if err != nil {
		return nil, false, err
	}
	if err := c.migrationBaselineCheckout(ctx, *prior.Migration, saved, insp, observed); err != nil {
		return nil, false, err
	}
	adoption := c.adoptionForDesign(insp, target, saved, c.activeAdoptionBaseline)
	requiredAction := genhighbay.WorkspaceNextAction("review_service_imports")
	if step == "ready" {
		requiredAction = "send_request"
	}
	if adoption.NextAction != requiredAction {
		if delivery.Strategy == nil && importCheck == nil {
			return nil, false, nil
		}
		return nil, false, migrationHoldsFeature()
	}
	if sameCommit {
		delivery.Service = prior.Service
	} else if err := validateRepositoryService(insp, delivery.Service); err != nil {
		return nil, false, err
	}
	if step == "ready" {
		if delivery.Strategy != nil || importCheck != nil {
			return nil, false, migrationHoldsFeature()
		}
	} else {
		if err := recordImportReview(adoption, delivery, importCheck, true); err != nil {
			return nil, false, err
		}
		if *delivery.Strategy == "migrate_first" {
			if sameCommit {
				delivery.Migration = prior.Migration
			} else {
				delivery.Migration = prior.Migration.restartedAt(target)
			}
		}
	}
	if sameCommit {
		delivery.State, delivery.Resume, delivery.DesignTarget = prior.State, prior.Resume, prior.DesignTarget
	} else {
		feature.ArchitectReadAt = nil
		feature.noteScopeChanged()
	}
	if delivery.Migration == nil && !c.startedOn(delivery, target) {
		// A feature that now starts without a migration, on a Golden Path
		// commit or left as it is, is authorized on this checkout, as any
		// Start is.
		delivery.DesignTarget = &target
	}
	if feature.OriginalSubmission == nil && feature.SubmissionKey != feature.ChangeID {
		feature.OriginalSubmission = &briefSubmissionScope{Scope: &prior.briefRepositoryScope}
	}
	feature.Delivery = delivery
	return &feature, true, c.saveAcceptedRepositoryScope(feature)
}

// prepareMigrationRestart records a new passing baseline for the same saved
// migration, before an Architect has opened its separate Change Card. A
// Golden Path commit with no service import findings releases the hold
// instead, so the feature starts on that commit as an ordinary request. If
// the commit still needs a boundary check, return its separate authorization
// without changing the held request's commit or starting the migration.
func (c *ControlPlane) prepareMigrationRestart(
	ctx context.Context, feature briefRecord, delivery *briefDelivery,
) (*adoptionTarget, error) {
	migration := feature.Delivery.Migration
	if _, found, err := c.cards.loadBrief(migrationChangeID(feature)); err != nil {
		return nil, err
	} else if found || migration.Cleanup != nil {
		return nil, genhighbay.MakeConflict(errors.New("the separate migration has already started on its saved commit"))
	}
	saved, err := c.reviewedAdoption()
	if err != nil {
		return nil, err
	}
	if delivery.Commit != saved.BaselineTarget.Commit {
		return nil, genhighbay.MakeConflict(errors.New("use the current commit that passed its baseline"))
	}
	if delivery.Commit == migration.Target.Commit {
		return nil, migrationHoldsFeature()
	}
	insp, observed, err := c.inspectAdoption(ctx)
	if err != nil {
		return nil, err
	}
	result := c.adoptionDependencyResult(saved, saved.BaselineTarget)
	if saved.needsDesignCheck() || (saved.BaselineTarget.Class.IsGoa() && (result == nil || result.State != "passed")) {
		if err := c.migrationBaselineCheckout(ctx, *migration, saved, insp, observed); err != nil {
			return nil, err
		}
		adoption := c.adoptionForDesign(insp, saved.BaselineTarget, saved, c.activeAdoptionBaseline)
		switch adoption.NextAction {
		case "check_design_dependencies", "checking_design_dependencies", "retry_design_dependencies":
			return &saved.BaselineTarget, nil
		case "prepare_service_imports", "checking_service_imports", "retry_service_imports":
			return &saved.BaselineTarget, nil
		case "review_service_imports":
			// The passing baseline's scan already found the imports to review.
			// This Start restarts the migration there, and the restarted
			// migration checks its dependencies before Highbay sends it.
		default:
			return nil, migrationHoldsFeature()
		}
	}
	resolved, err := c.migrationRestartPoint(ctx, *migration, saved, insp, observed)
	if err != nil {
		return nil, err
	}
	if err := validateRepositoryService(insp, delivery.Service); err != nil {
		return nil, err
	}
	if resolved {
		// Nothing is left to migrate: the same request starts on this commit,
		// and its original submission keeps the migrate-first choice. The
		// person's Start authorizes its design on the checkout the restart
		// point just matched with this passing baseline.
		delivery.Strategy, delivery.Migration = nil, nil
		delivery.DesignTarget = &saved.BaselineTarget
		return nil, nil
	}
	delivery.Migration = migration.restartedAt(saved.BaselineTarget)
	return nil, nil
}

// restartedAt assigns a new commit its own migration notice without changing
// the original repository or branch.
func (migration repositoryMigration) restartedAt(target adoptionTarget) *repositoryMigration {
	migration.Target, migration.Notice = target, "queued"
	return &migration
}

// leaveHeldMigration lets the owner keep existing exceptions instead of a
// migration that the current review blocks, on the commit that review checked.
// The feature keeps its words, files and identity and becomes an ordinary
// leave-as-is request. It refuses once the separate migration has started or
// while its notice is being sent. The caller holds the workspace and card locks.
func (c *ControlPlane) leaveHeldMigration(
	ctx context.Context, feature briefRecord, delivery *briefDelivery, importCheck *string,
) error {
	migration := feature.Delivery.Migration
	if _, found, err := c.cards.loadBrief(migrationChangeID(feature)); err != nil {
		return err
	} else if found || migration.Cleanup != nil {
		return genhighbay.MakeConflict(errors.New("the separate migration has already started on its saved commit"))
	}
	if migration.Notice == "sending" {
		return genhighbay.MakeConflict(errors.New("Highbay is notifying the Architect of this migration; reopen the request in Discover"))
	}
	reading, err := c.repositoryBriefAdoption(ctx, feature.ChangeID, delivery, importCheck)
	if err != nil {
		return err
	}
	if migrationBlocker(reading.adoption.ServiceImports) == nil {
		return genhighbay.MakeConflict(errors.New("this commit's review allows the migration; reopen the request in Discover"))
	}
	return nil
}

// migrationRestartPoint admits the exact passing baseline of a newer commit in
// the original module and branch. It reports resolved when that commit is a
// Golden Path project whose completed import scan found no service import
// findings: nothing is left to migrate, so the held feature can start there as
// it is. insp and observed are the caller's inspection of the checkout. The
// caller holds the workspace and card locks.
func (c *ControlPlane) migrationRestartPoint(
	ctx context.Context, migration repositoryMigration, saved savedAdoption,
	insp repoclass.Inspection, observed adoptionTarget,
) (resolved bool, _ error) {
	target := saved.BaselineTarget
	if target.Commit == migration.Target.Commit {
		return false, migrationHoldsFeature()
	}
	if err := c.migrationBaselineCheckout(ctx, migration, saved, insp, observed); err != nil {
		return false, err
	}
	goldenPath := target.Class == repoclass.ClassGoaGoldenPath
	if goldenPath && saved.ImportScan != importsChecked {
		return false, migrationHoldsFeature()
	}
	adoption := c.adoptionForDesign(insp, target, saved, c.activeAdoptionBaseline)
	if adoption.NextAction != "send_request" && adoption.NextAction != "review_service_imports" {
		return false, migrationHoldsFeature()
	}
	if err := migrationBlocker(adoption.ServiceImports); err != nil {
		return false, err
	}
	return goldenPath && saved.ServiceImports == nil, nil
}

// migrationBaselineCheckout binds the passing check and owner action to the
// original migration module and branch, on the caller's inspection (insp,
// observed) of the checkout. After first use it admits only the recovery of
// the pending migration (requireFirstUseCheck).
func (c *ControlPlane) migrationBaselineCheckout(
	ctx context.Context, migration repositoryMigration, saved savedAdoption,
	insp repoclass.Inspection, observed adoptionTarget,
) error {
	target := saved.BaselineTarget
	if saved.Baseline == nil || saved.Baseline.State != "passed" ||
		migration.Notice == "sending" || c.serverCtx.Err() != nil {
		return migrationHoldsFeature()
	}
	if err := c.requireFirstUseCheck(ctx, insp, observed); err != nil {
		return err
	}
	if !c.sameAdoptionTarget(target, observed) || insp.GitRoot != migration.Repo || insp.ModulePrefix != migration.Prefix ||
		target.Module != migration.Target.Module || !target.Class.IsGo() {
		if observed.Directory != "" && !c.sameAdoptionWorkspace(migration.Target, observed) {
			return migrationFolderRequired()
		}
		return migrationHoldsFeature()
	}
	return c.requireMigrationCheckout(ctx, migration, target.Commit)
}

// deliverMigrationNotice sends the Architect a separate request after the
// original baseline passes. The caller holds the workspace lock.
func (c *ControlPlane) deliverMigrationNotice(ctx context.Context, changeID string, explicit bool) error {
	notice, err := c.claimMigrationNotice(ctx, changeID, explicit)
	if err != nil || notice.Task.Kind == "" {
		return err
	}
	return c.sendMigrationNotice(ctx, changeID, notice)
}

// continueMigration sends the ordinary notice of a migration the owner saw
// ready to plan on commit: its checks passed, for example while another
// commit was checked out, and no notice has been sent. The caller holds the
// workspace lock. A page that is no longer current is refused, so a stale
// click never retries an unconfirmed notice, starts a check or clears a
// failure.
func (c *ControlPlane) continueMigration(
	ctx context.Context, changeID string, commit genhighbay.RepositoryCommit,
) error {
	notice, err := c.claimContinuedMigration(ctx, changeID, commit)
	if err != nil {
		return err
	}
	return c.sendMigrationNotice(ctx, changeID, notice)
}

// claimContinuedMigration compares the observed commit, checks readiness and
// claims the queued notice in one card-lock hold. A migration that restarted
// on a newer commit keeps its identity, so the commit comparison belongs here.
func (c *ControlPlane) claimContinuedMigration(
	ctx context.Context, changeID string, commit genhighbay.RepositoryCommit,
) (ArchitectNotice, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	start, err := c.loadMigrationAuthorization(changeID)
	if err != nil {
		return ArchitectNotice{}, err
	}
	if start.binding.Target.Commit != commit {
		return ArchitectNotice{}, staleContinueNotice()
	}
	notice, err := c.claimMigrationNoticeLocked(ctx, start, false)
	var readiness migrationReadinessRefusal
	if errors.As(err, &readiness) {
		return ArchitectNotice{}, staleContinueNotice()
	}
	if err != nil {
		return ArchitectNotice{}, err
	}
	if notice.Task.Kind == "" {
		return ArchitectNotice{}, staleContinueNotice()
	}
	return notice, nil
}

// sendMigrationNotice makes the team call for a claimed notice after the card
// lock is released, then saves whether the Architect received it.
func (c *ControlPlane) sendMigrationNotice(
	ctx context.Context, changeID string, notice ArchitectNotice,
) error {
	noticeErr := c.notifyArchitect(ctx, notice)
	c.mu.Lock()
	defer c.mu.Unlock()
	start, err := c.loadMigrationAuthorization(changeID)
	if err != nil {
		return errors.Join(noticeErr, err)
	}
	if start.binding.Notice != "sending" {
		return errors.Join(noticeErr, errors.New("the migration notice lost its saved identity"))
	}
	start.binding.Notice = "sent"
	if noticeErr != nil {
		start.binding.Notice = "retry"
	}
	return errors.Join(noticeErr, start.save(c.cards))
}

// claimMigrationNotice records one sender's right to notify the Architect.
// A failed delivery is eligible for the owner's explicit retry.
func (c *ControlPlane) claimMigrationNotice(
	ctx context.Context, changeID string, explicit bool,
) (ArchitectNotice, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	start, err := c.loadMigrationAuthorization(changeID)
	if err != nil {
		return ArchitectNotice{}, err
	}
	return c.claimMigrationNoticeLocked(ctx, start, explicit)
}

// claimMigrationNoticeLocked checks the loaded migration's readiness on the
// current checkout and saves the sending claim. A readiness caller claims
// only a queued notice; the owner's explicit retry also claims an unconfirmed
// one. The caller holds the card lock.
func (c *ControlPlane) claimMigrationNoticeLocked(
	ctx context.Context, start migrationAuthorization, explicit bool,
) (ArchitectNotice, error) {
	changeID := start.changeID
	if start.standalone != nil && start.standalone.Stopped {
		return ArchitectNotice{}, genhighbay.MakeConflict(errors.New("the owner stopped this migration"))
	}
	if start.feature != nil && !briefNeedsMigration(*start.feature) {
		return ArchitectNotice{}, nil
	}
	migration := start.binding
	if migration.Notice != "queued" && !(explicit && migration.Notice == "retry") {
		return ArchitectNotice{}, nil
	}
	if _, framed, err := c.cards.loadBrief(changeID); err != nil || framed {
		return ArchitectNotice{}, err
	}
	insp, observed, err := c.inspectAdoption(ctx)
	if err != nil {
		return ArchitectNotice{}, err
	}
	if err := c.migrationStartingPoint(ctx, start, insp, observed); err != nil {
		return ArchitectNotice{}, err
	}
	notice := ArchitectNotice{
		Task: ArchitectTask{
			Kind: ArchitectMigration, ChangeID: changeID, StartingCommit: migration.Target.Commit,
		},
		FreshDelivery: migration.Notice == "retry",
	}
	migration.Notice = "sending"
	if err := start.save(c.cards); err != nil {
		return ArchitectNotice{}, err
	}
	return notice, nil
}

// readRepositoryMigrationProgress renders the exact saved migration, including
// a stopped submission the browser is recovering after losing the reply.
func (c *ControlPlane) readRepositoryMigrationProgress(
	ctx context.Context, changeID string,
) (*genhighbay.RepositoryMigration, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.RLock()
	defer c.mu.RUnlock()
	start, err := c.loadMigrationAuthorization(changeID)
	if err != nil {
		return nil, err
	}
	return c.renderRepositoryMigration(ctx, start)
}

// renderRepositoryMigration reports the one current step from the accepted
// starting point, saved check evidence and the framed migration's landing.
// Its caller holds the workspace and card locks.
func (c *ControlPlane) renderRepositoryMigration(
	ctx context.Context, start migrationAuthorization,
) (*genhighbay.RepositoryMigration, error) {
	if start.standalone != nil && start.standalone.Stopped {
		return repositoryMigrationView(start, "stopped"), nil
	}
	migration := start.binding
	result := repositoryMigrationView(start, "waiting_for_baseline")
	_, found, err := c.cards.loadBrief(start.changeID)
	if err != nil {
		return nil, err
	}
	result.CanStop = start.canStop(found)
	if found {
		result.State = "designing"
		merge, _, err := c.migrationMerge(start)
		if err != nil {
			return nil, err
		}
		if merge != nil {
			return c.landedMigrationView(ctx, start, genhighbay.RepositoryCommit(merge.Landing.HeadCommit)), nil
		}
		return result, nil
	}
	saved, err := c.reviewedAdoption()
	if err != nil {
		return nil, err
	}
	// After the first merge, a migration held for a feature reads the checks
	// its feature waits for on the current checkout (addMigrationRecovery).
	recovering := false
	if start.holdsFeature() {
		if recovering, err = c.firstUseEnded(ctx); err != nil {
			return nil, err
		}
	}
	checked := saved.Baseline != nil && saved.Baseline.State == "passed" && !saved.needsImportScan()
	// The card's step and its recovery read the checkout once.
	insp, observed, err := c.inspectAdoption(ctx)
	if errors.Is(err, ErrWorkspaceReplaced) {
		result.State = migrationOriginalFolderRequired
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	if c.recoversOn(*migration, insp, observed) == otherModule {
		// No check satisfies the approved module on a checkout without it.
		result.State = migrationModuleChanged
		return result, nil
	}
	if !checked && !recovering {
		if !c.matchesBoundAdoption(migration.Target) {
			result.State = migrationOriginalFolderRequired
		}
		return result, nil
	}
	if err := c.unframedMigrationStep(ctx, start, result, saved, checked, insp, observed); err != nil {
		return nil, err
	}
	if recovering {
		c.addMigrationRecovery(start, result, insp, observed, saved)
	}
	return result, nil
}

// unframedMigrationStep sets result's state for a migration whose card has
// not begun, from the saved checks (saved, with checked reporting a passing
// baseline whose import scan finished) and the caller's inspection (insp,
// observed) of the checkout. The caller holds the workspace and card locks.
func (c *ControlPlane) unframedMigrationStep(
	ctx context.Context, start migrationAuthorization, result *genhighbay.RepositoryMigration,
	saved savedAdoption, checked bool, insp repoclass.Inspection, observed adoptionTarget,
) error {
	migration := start.binding
	if !checked {
		if !c.matchesBoundAdoption(migration.Target) {
			result.State = migrationOriginalFolderRequired
		}
		return nil
	}
	var unowned unownedFilesError
	step := c.rerunMigrationStep(migration, start.importCheck(), saved)
	if !c.sameAdoptionTarget(saved.BaselineTarget, migration.Target) {
		if start.standalone != nil {
			result.State = "checkout_changed"
			return nil
		}
		if resolved, err := c.migrationRestartPoint(ctx, *migration, saved, insp, observed); err == nil && resolved {
			result.State, result.FeatureCommit = "ready", &saved.BaselineTarget.Commit
		} else if step == migrationImportReviewRequired && (err == nil || errors.As(err, &unowned)) {
			result.State = step
		} else if err == nil {
			result.State = "restart"
		} else if errors.As(err, &unowned) {
			result.State = "unowned_files"
		} else if errors.Is(err, ErrWorkspaceReplaced) {
			result.State = migrationOriginalFolderRequired
			return nil
		} else if errors.Is(err, errMigrationCheckoutMoved) {
			result.State = "checkout_changed"
		} else if !expectedRequestRefusal(err) {
			return err
		} else {
			return nil
		}
		result.CheckoutCommit = saved.BaselineTarget.Commit
		return nil
	}
	// The last baseline checked the migration's own commit. A checkout that
	// left that branch needs it back; a newer commit on it needs a baseline.
	if step != "" {
		if err := c.migrationBaselineCheckout(ctx, *migration, saved, insp, observed); err == nil {
			adoption := c.adoptionForDesign(insp, saved.BaselineTarget, saved, c.activeAdoptionBaseline)
			if step == "ready" && adoption.NextAction == "send_request" && start.feature != nil {
				result.State, result.FeatureCommit = step, &saved.BaselineTarget.Commit
			} else if step == migrationImportReviewRequired && adoption.NextAction == "review_service_imports" {
				result.State, result.CheckoutCommit = step, saved.BaselineTarget.Commit
			}
			return nil
		}
	}
	pendingDesign := saved.needsDesignCheck()
	var startErr error
	if pendingDesign {
		startErr = c.requireMigrationCheckout(ctx, *migration, saved.BaselineTarget.Commit)
	} else {
		startErr = c.migrationStartingPoint(ctx, start, insp, observed)
	}
	switch {
	case errors.As(startErr, &unowned):
		result.State = "unowned_files"
		return nil
	case errors.Is(startErr, ErrWorkspaceReplaced):
		result.State = migrationOriginalFolderRequired
		return nil
	case errors.Is(startErr, errMigrationCheckoutMoved):
		// The inspection read the branch: empty at a detached HEAD.
		if "refs/heads/"+insp.Git.Branch != migration.Ref {
			result.State = "checkout_changed"
		}
		return nil
	case startErr != nil && !expectedRequestRefusal(startErr):
		return startErr
	case startErr != nil || pendingDesign:
		return nil
	}
	result.State = "waiting_for_architect"
	switch {
	case migration.Notice == "queued":
		// The checks passed and no notice was claimed, for example because
		// they finished while another commit was checked out. The owner
		// continues it, and claimContinuedMigration rechecks this readiness
		// under the card lock before it claims the notice.
		result.State = "ready_to_plan"
	case migration.Notice == "retry" && c.requireMigrationCheckout(ctx, *migration, migration.Target.Commit) == nil:
		result.State = "retry_architect"
	}
	return nil
}

// landedMigrationView keeps the required checkout and any evidence visible
// when the project folder or branch changes before or after settling cleanup.
func (c *ControlPlane) landedMigrationView(
	ctx context.Context, start migrationAuthorization, landed genhighbay.RepositoryCommit,
) *genhighbay.RepositoryMigration {
	migration := start.binding
	result := repositoryMigrationView(start, "cleanup")
	result.MigrationCommit = &landed
	expected := landed
	if cleanup := migration.Cleanup; cleanup != nil {
		if cleanup.settled() {
			expected = cleanup.Commit
			if start.feature != nil {
				result.FeatureCommit = &cleanup.Commit
			}
			result.State = "ready"
		}
		if cleanup.ID != "" {
			result.Cleanup = c.legacyCleanupResult(ctx, start)
		}
	}
	result.CheckoutCommit = expected
	if err := c.requireMigrationCheckout(ctx, *migration, expected); errors.Is(err, ErrWorkspaceReplaced) {
		result.State = migrationOriginalFolderRequired
	} else if err != nil {
		result.State = "checkout_changed"
	}
	return result
}

// repositoryMigrationView identifies the held feature and the repository its
// owner selected without returning the server's private checkout paths.
func repositoryMigrationView(start migrationAuthorization, state string) *genhighbay.RepositoryMigration {
	migration := start.binding
	result := &genhighbay.RepositoryMigration{
		MigrationChangeID: start.changeID, StartingCommit: migration.Target.Commit,
		TargetBranch: strings.TrimPrefix(migration.Ref, "refs/heads/"), CheckoutCommit: migration.Target.Commit,
		ModulePath: migration.Target.Module, State: state,
	}
	if start.feature != nil {
		result.FeatureChangeID = &start.feature.ChangeID
	}
	return result
}

// validateSavedRepositoryMigration checks that any saved decision owns the
// original checkout reference and has a recoverable notice state.
func validateSavedRepositoryMigration(brief briefRecord) error {
	migration := brief.Delivery.Migration
	if migration == nil {
		if briefNeedsMigration(brief) {
			return errors.New("saved migrate-first choice has no starting repository")
		}
		return nil
	}
	return validateRepositoryMigration(migration)
}

// validateRepositoryMigration checks the original checkout and the states
// that may be recovered from its owner's saved authorization.
func validateRepositoryMigration(migration *repositoryMigration) error {
	if !filepath.IsAbs(migration.Repo) || !filepath.IsAbs(migration.Target.Directory) ||
		(migration.Prefix != "" && !fs.ValidPath(migration.Prefix)) ||
		filepath.Join(migration.Repo, filepath.FromSlash(migration.Prefix)) != migration.Target.Directory ||
		!migration.Target.Class.IsGo() ||
		!commitIDPattern.MatchString(string(migration.Target.Commit)) ||
		!strings.HasPrefix(migration.Ref, "refs/heads/") || migration.Ref == "refs/heads/" ||
		!slices.Contains([]string{"queued", "sending", "sent", "retry"}, migration.Notice) {
		return errors.New("saved repository migration has an invalid checkout or notice")
	}
	if cleanup := migration.Cleanup; cleanup != nil {
		if cleanup.settled() && !commitIDPattern.MatchString(string(cleanup.Commit)) {
			return errors.New("saved cleanup settlement has no commit")
		}
		if cleanup.State != "skipped" {
			if !opIDPattern.MatchString(string(cleanup.ID)) || !commitIDPattern.MatchString(string(cleanup.Base)) {
				return errors.New("saved cleanup attempt is missing its identity")
			}
			if err := genhighbay.ValidateLegacyCleanupStateValue(genhighbay.LegacyCleanupState(cleanup.State)); err != nil {
				return err
			}
			switch cleanup.State {
			case "checking", "verifying_story", "merging", "merged":
				if cleanup.Candidate == nil {
					return errors.New("saved cleanup is missing its checked candidate")
				}
			}
			if cleanup.Candidate != nil {
				if err := genhighbay.ValidateLegacyCleanupCandidateValue(cleanup.Candidate); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// briefNeedsMigration holds the original request until its owner authorizes
// design again from the migrated repository.
func briefNeedsMigration(brief briefRecord) bool {
	return brief.Delivery != nil && brief.Delivery.Strategy != nil && *brief.Delivery.Strategy == "migrate_first"
}

// migrationChangeID derives the one separate migration card from the queued
// feature. A retry after writing the draft never creates a second card.
func migrationChangeID(feature briefRecord) string {
	return briefIdentity(feature.Owner, "repository-migration", feature.ChangeID, 0)
}

// migrationHoldsFeature tells either caller which owner decision comes next.
func migrationHoldsFeature() error {
	return genhighbay.MakeUnprocessable(errors.New("the saved feature is waiting for its repository migration and cleanup decision"))
}

// migrationStartingPointChanged identifies a decision bound to another
// local ref or commit, or a checkout whose Git state could not be verified.
func migrationStartingPointChanged() error {
	return genhighbay.MakeConflict(errMigrationCheckoutMoved)
}

// migrationFolderRequired refuses migration actions when the server can
// identify that the saved project folder was replaced.
func migrationFolderRequired() error {
	refusal := genhighbay.MakeConflict(ErrWorkspaceReplaced)
	refusal.Message = "Restore the original project folder and reopen Highbay to continue this migration."
	return refusal
}

// migrationBlocker returns why a migration cannot assign every finding of
// review, or nil when it can. Choosing, restarting, notifying, advertising and
// opening a migration all ask it, so none can disagree. A review saved before
// it recorded migration refuses until the server has checked it again.
func migrationBlocker(review *genhighbay.ServiceImportReview) error {
	if review == nil {
		return nil
	}
	if _, available := review.Migration.AsAvailable(); available {
		return nil
	}
	if unowned, blocked := review.Migration.AsUnownedFiles(); blocked {
		return genhighbay.MakeUnprocessable(unownedFilesError{count: unowned.Count})
	}
	return genhighbay.MakeUnprocessable(errors.New("Highbay is checking the service imports of this commit again; try again when it finishes"))
}

// Unwrap preserves the reason and error response for migration callers that
// need to explain what recovery is available.
func (e migrationReadinessRefusal) Unwrap() error { return e.error }

// Error explains why migrate_first is unavailable and how the owner can make
// it available, without changing which files Highbay checks.
func (e unownedFilesError) Error() string {
	files := "Go file belongs"
	if e.count != 1 {
		files = "Go files belong"
	}
	return fmt.Sprintf(
		"%d %s to no service in the design, so a migration cannot assign them. "+
			"Move each into a service the design declares or delete it, commit, and run the baseline check again, or leave existing as is",
		e.count, files)
}
