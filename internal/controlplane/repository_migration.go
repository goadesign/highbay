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
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	feature, found, err := c.savedRepositoryMigration()
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, genhighbay.MakeNotFound(errors.New("the project has no saved migrate-first decision"))
	}
	changeID := migrationChangeID(feature)
	if _, found, err := c.cards.loadBrief(changeID); err != nil {
		return nil, err
	} else if found {
		return &genhighbay.BegunChange{ChangeID: changeID}, nil
	}
	adoption, err := c.migrationStartingPoint(ctx, *feature.Delivery)
	if err != nil {
		return nil, err
	}
	brief := briefRecord{
		ChangeID: changeID, Owner: principal.ID, SubmissionKey: changeID,
		Brief: p.Brief, Attachments: []briefAttachment{}, SubmittedAt: time.Now().UTC(),
		Delivery: &briefDelivery{
			briefRepositoryScope: briefRepositoryScope{Commit: feature.Delivery.Commit, Service: feature.Delivery.Service},
			State:                "sent",
		},
	}
	if err := c.cards.saveBrief(brief, nil); err != nil {
		return nil, err
	}
	return &genhighbay.BegunChange{ChangeID: changeID, Adoption: adoption}, nil
}

// admitRepositoryStrategy validates the browser's choice against the observed
// commit, then binds migrate-first to one pending feature on the original ref.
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
	if _, exists, err := c.savedRepositoryMigration(); err != nil {
		return err
	} else if exists {
		return genhighbay.MakeConflict(errors.New("this project already has a saved migration; open its feature in Discover"))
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

// savedRepositoryMigration finds this project's one first-use migration.
// Its identity survives the feature's release so the Architect can replay.
// The caller holds the card lock.
func (c *ControlPlane) savedRepositoryMigration() (briefRecord, bool, error) {
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, nil, nil)
	if err != nil {
		return briefRecord{}, false, err
	}
	var saved briefRecord
	for _, brief := range briefs.pending {
		if brief.Delivery == nil || brief.Delivery.Migration == nil {
			continue
		}
		if saved.ChangeID != "" {
			return briefRecord{}, false, genhighbay.MakeConflict(errors.New("the project records more than one saved migration"))
		}
		saved = brief
	}
	return saved, saved.ChangeID != "", nil
}

// migrationStartingPoint returns readiness only for the saved module and
// branch. A manually switched branch cannot inherit the migration decision.
// The caller holds the workspace and card locks.
func (c *ControlPlane) migrationStartingPoint(
	ctx context.Context, delivery briefDelivery,
) (*genhighbay.WorkspaceAdoption, error) {
	insp, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return nil, err
	}
	saved, err := c.reviewedAdoption()
	if err != nil {
		return nil, err
	}
	adoption, err := c.migrationReady(ctx, delivery, insp, target, saved)
	if errors.Is(err, errMigrationCheckoutMoved) &&
		target.Directory != "" && !c.sameAdoptionWorkspace(delivery.Migration.Target, target) {
		return nil, migrationFolderRequired()
	}
	return adoption, err
}

// migrationReady decides whether the held migration can start on the observed
// checkout: its original repository, branch and commit, with a passing
// baseline whose service import review, if any, lets a migration assign every
// finding. Notices, BeginMigrationChange and the Architect's next task use it.
// The caller holds the card lock.
func (c *ControlPlane) migrationReady(
	ctx context.Context, delivery briefDelivery, insp repoclass.Inspection, target adoptionTarget,
	saved savedAdoption,
) (*genhighbay.WorkspaceAdoption, error) {
	migration := *delivery.Migration
	if !c.sameAdoptionTarget(migration.Target, target) || insp.GitRoot != migration.Repo {
		return nil, migrationStartingPointChanged()
	}
	ref, err := existingStarterBranch(ctx, migration.Repo)
	if err != nil || ref != migration.Ref {
		return nil, migrationStartingPointChanged()
	}
	adoption := c.adoptionForDesign(insp, target, saved, c.activeAdoptionBaseline)
	switch c.rerunMigrationStep(delivery, saved) {
	case migrationImportReviewRequired:
		return nil, genhighbay.MakeUnprocessable(errors.New("review the service imports from the rerun before starting migration in Discover"))
	case "ready":
		return nil, genhighbay.MakeUnprocessable(errors.New("this passing Golden Path commit is ready for the saved feature"))
	}
	if adoption.NextAction == "send_request" {
		return adoption, nil
	}
	if adoption.NextAction == "review_service_imports" {
		if err := migrationBlocker(adoption.ServiceImports); err != nil {
			return nil, err
		}
	}
	return nil, genhighbay.MakeUnprocessable(errors.New("the migration needs a passing baseline on its starting commit"))
}

// rerunMigrationStep derives the owner action after a fresh passing run for
// the migration's original module. The failed operation never approved imports.
func (c *ControlPlane) rerunMigrationStep(delivery briefDelivery, saved savedAdoption) string {
	original, target := delivery.Migration.Target, saved.BaselineTarget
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
	if delivery.ImportCheck != saved.Baseline.OpID {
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
	step := c.rerunMigrationStep(*prior, saved)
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
	insp, err := c.migrationBaselineCheckout(ctx, *prior.Migration, saved)
	if err != nil {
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
	result := c.adoptionDependencyResult(saved, saved.BaselineTarget)
	if saved.needsDesignCheck() || (saved.BaselineTarget.Class.IsGoa() && (result == nil || result.State != "passed")) {
		insp, err := c.migrationBaselineCheckout(ctx, *migration, saved)
		if err != nil {
			return nil, err
		}
		adoption := c.adoptionForDesign(insp, saved.BaselineTarget, saved, c.activeAdoptionBaseline)
		switch adoption.NextAction {
		case "check_design_dependencies", "checking_design_dependencies", "retry_design_dependencies":
			return &saved.BaselineTarget, nil
		case "prepare_service_imports", "checking_service_imports", "retry_service_imports":
			return &saved.BaselineTarget, nil
		default:
			return nil, migrationHoldsFeature()
		}
	}
	insp, resolved, err := c.migrationRestartPoint(ctx, *migration, saved)
	if err != nil {
		return nil, err
	}
	if err := validateRepositoryService(insp, delivery.Service); err != nil {
		return nil, err
	}
	if resolved {
		// Nothing is left to migrate: the same request starts on this commit,
		// and its original submission keeps the migrate-first choice.
		delivery.Strategy, delivery.Migration = nil, nil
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
	adoption, err := c.repositoryBriefAdoption(ctx, delivery, importCheck)
	if err != nil {
		return err
	}
	if migrationBlocker(adoption.ServiceImports) == nil {
		return genhighbay.MakeConflict(errors.New("this commit's review allows the migration; reopen the request in Discover"))
	}
	return nil
}

// migrationRestartPoint admits the exact passing baseline of a newer commit in
// the original module and branch. It reports resolved when that commit is a
// Golden Path project whose completed import scan found no service import
// findings: nothing is left to migrate, so the held feature can start there as
// it is. The caller holds the workspace and card locks.
func (c *ControlPlane) migrationRestartPoint(
	ctx context.Context, migration repositoryMigration, saved savedAdoption,
) (_ repoclass.Inspection, resolved bool, _ error) {
	target := saved.BaselineTarget
	if target.Commit == migration.Target.Commit {
		return repoclass.Inspection{}, false, migrationHoldsFeature()
	}
	insp, err := c.migrationBaselineCheckout(ctx, migration, saved)
	if err != nil {
		return repoclass.Inspection{}, false, err
	}
	goldenPath := target.Class == repoclass.ClassGoaGoldenPath
	if goldenPath && saved.ImportScan != importsChecked {
		return repoclass.Inspection{}, false, migrationHoldsFeature()
	}
	adoption := c.adoptionForDesign(insp, target, saved, c.activeAdoptionBaseline)
	if adoption.NextAction != "send_request" && adoption.NextAction != "review_service_imports" {
		return repoclass.Inspection{}, false, migrationHoldsFeature()
	}
	if err := migrationBlocker(adoption.ServiceImports); err != nil {
		return repoclass.Inspection{}, false, err
	}
	return insp, goldenPath && saved.ServiceImports == nil, nil
}

// migrationBaselineCheckout binds the passing check and owner action to the
// original migration module and branch.
func (c *ControlPlane) migrationBaselineCheckout(
	ctx context.Context, migration repositoryMigration, saved savedAdoption,
) (repoclass.Inspection, error) {
	target := saved.BaselineTarget
	if saved.Baseline == nil || saved.Baseline.State != "passed" ||
		migration.Notice == "sending" || c.serverCtx.Err() != nil {
		return repoclass.Inspection{}, migrationHoldsFeature()
	}
	if err := c.requirePendingAdoption(); err != nil {
		return repoclass.Inspection{}, err
	}
	insp, observed, err := c.inspectAdoption(ctx)
	if err != nil {
		return repoclass.Inspection{}, err
	}
	if !c.sameAdoptionTarget(target, observed) || insp.GitRoot != migration.Repo || insp.ModulePrefix != migration.Prefix ||
		target.Module != migration.Target.Module || !target.Class.IsGo() {
		if observed.Directory != "" && !c.sameAdoptionWorkspace(migration.Target, observed) {
			return repoclass.Inspection{}, migrationFolderRequired()
		}
		return repoclass.Inspection{}, migrationHoldsFeature()
	}
	if err := c.requireMigrationCheckout(ctx, migration, target.Commit); err != nil {
		return repoclass.Inspection{}, err
	}
	return insp, nil
}

// deliverMigrationNotice sends the Architect a separate request after the
// original baseline passes. The caller holds the workspace lock.
func (c *ControlPlane) deliverMigrationNotice(ctx context.Context, featureID string, explicit bool) error {
	notice, err := c.claimMigrationNotice(ctx, featureID, explicit)
	if err != nil || notice.Task.Kind == "" {
		return err
	}
	noticeErr := c.team.Service.WakeArchitect(ctx, notice, nil)
	c.mu.Lock()
	defer c.mu.Unlock()
	feature, found, err := c.cards.loadBrief(featureID)
	if err != nil {
		return errors.Join(noticeErr, err)
	}
	if !found || !briefNeedsMigration(feature) || feature.Delivery.Migration.Notice != "sending" {
		return errors.Join(noticeErr, errors.New("the migration notice lost its saved identity"))
	}
	feature.Delivery.Migration.Notice = "sent"
	if noticeErr != nil {
		feature.Delivery.Migration.Notice = "retry"
	}
	return errors.Join(noticeErr, c.cards.replaceBriefManifest(feature))
}

// claimMigrationNotice records one sender's right to notify the Architect.
// A failed delivery is eligible for the owner's explicit retry.
func (c *ControlPlane) claimMigrationNotice(
	ctx context.Context, featureID string, explicit bool,
) (ArchitectNotice, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	feature, found, err := c.cards.loadBrief(featureID)
	if err != nil {
		return ArchitectNotice{}, err
	}
	if !found || feature.Owner != c.team.Owner || !briefNeedsMigration(feature) {
		return ArchitectNotice{}, genhighbay.MakeNotFound(errors.New("there is no repository migration for that saved feature"))
	}
	migration := feature.Delivery.Migration
	if migration.Notice != "queued" && !(explicit && migration.Notice == "retry") {
		return ArchitectNotice{}, nil
	}
	if _, err := c.migrationStartingPoint(ctx, *feature.Delivery); err != nil {
		return ArchitectNotice{}, err
	}
	notice := ArchitectNotice{
		Task: ArchitectTask{
			Kind: ArchitectMigration, ChangeID: featureID, StartingCommit: migration.Target.Commit,
		},
		FreshDelivery: migration.Notice == "retry",
	}
	migration.Notice = "sending"
	if err := c.cards.replaceBriefManifest(feature); err != nil {
		return ArchitectNotice{}, err
	}
	return notice, nil
}

// repositoryMigrationProgress projects the saved feature and its separate
// card independently of first-use adoption, which can end before migration.
func (c *ControlPlane) repositoryMigrationProgress(
	ctx context.Context, pending []briefRecord,
) (*genhighbay.RepositoryMigration, error) {
	at := slices.IndexFunc(pending, briefNeedsMigration)
	if at < 0 {
		return nil, nil
	}
	return c.readRepositoryMigrationProgress(ctx, pending[at])
}

// readRepositoryMigrationProgress observes the same held feature for Discover
// and for its saved brief.
func (c *ControlPlane) readRepositoryMigrationProgress(
	ctx context.Context, feature briefRecord,
) (*genhighbay.RepositoryMigration, error) {
	migration := feature.Delivery.Migration
	result := repositoryMigrationView(feature, "waiting_for_baseline")
	changeID := migrationChangeID(feature)
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return nil, err
	}
	if found {
		result.MigrationChangeID = &changeID
		result.State = "designing"
		merge, _, err := c.migrationMerge(feature)
		if err != nil {
			return nil, err
		}
		if merge != nil {
			return c.landedMigrationView(ctx, feature, genhighbay.RepositoryCommit(merge.Landing.HeadCommit)), nil
		}
		return result, nil
	}
	saved, err := c.reviewedAdoption()
	if err != nil {
		return nil, err
	}
	if saved.Baseline == nil || saved.Baseline.State != "passed" || saved.needsImportScan() {
		if !c.matchesBoundAdoption(migration.Target) {
			result.State = migrationOriginalFolderRequired
		}
		return result, nil
	}
	var unowned unownedFilesError
	step := c.rerunMigrationStep(*feature.Delivery, saved)
	if !c.sameAdoptionTarget(saved.BaselineTarget, migration.Target) {
		if _, resolved, err := c.migrationRestartPoint(ctx, *migration, saved); err == nil && resolved {
			result.State, result.FeatureCommit = "ready", &saved.BaselineTarget.Commit
		} else if step == migrationImportReviewRequired && (err == nil || errors.As(err, &unowned)) {
			result.State = step
		} else if err == nil {
			result.State = "restart"
		} else if errors.As(err, &unowned) {
			result.State = "unowned_files"
		} else if errors.Is(err, ErrWorkspaceReplaced) {
			result.State = migrationOriginalFolderRequired
			return result, nil
		} else if errors.Is(err, errMigrationCheckoutMoved) {
			result.State = "checkout_changed"
		} else if !expectedRequestRefusal(err) {
			return nil, err
		} else {
			return result, nil
		}
		result.CheckoutCommit = saved.BaselineTarget.Commit
		return result, nil
	}
	// The last baseline checked the migration's own commit. A checkout that
	// left that branch needs it back; a newer commit on it needs a baseline.
	if step != "" {
		if insp, err := c.migrationBaselineCheckout(ctx, *migration, saved); err == nil {
			adoption := c.adoptionForDesign(insp, saved.BaselineTarget, saved, c.activeAdoptionBaseline)
			if step == "ready" && adoption.NextAction == "send_request" {
				result.State, result.FeatureCommit = step, &saved.BaselineTarget.Commit
			} else if step != "ready" && adoption.NextAction == "review_service_imports" {
				result.State, result.CheckoutCommit = step, saved.BaselineTarget.Commit
			}
			return result, nil
		}
	}
	pendingDesign := saved.needsDesignCheck()
	var startErr error
	if pendingDesign {
		startErr = c.requireMigrationCheckout(ctx, *migration, saved.BaselineTarget.Commit)
	} else {
		_, startErr = c.migrationStartingPoint(ctx, *feature.Delivery)
	}
	switch {
	case errors.As(startErr, &unowned):
		result.State = "unowned_files"
		return result, nil
	case errors.Is(startErr, ErrWorkspaceReplaced):
		result.State = migrationOriginalFolderRequired
		return result, nil
	case errors.Is(startErr, errMigrationCheckoutMoved):
		if ref, refErr := existingStarterBranch(ctx, migration.Repo); refErr != nil || ref != migration.Ref {
			result.State = "checkout_changed"
		}
		return result, nil
	case startErr != nil && !expectedRequestRefusal(startErr):
		return nil, startErr
	case pendingDesign:
		return result, nil
	}
	result.State = "waiting_for_architect"
	if migration.Notice == "retry" && c.requireMigrationCheckout(ctx, *migration, migration.Target.Commit) == nil {
		result.State = "retry_architect"
	}
	return result, nil
}

// landedMigrationView keeps the required checkout and any evidence visible
// when the project folder or branch changes before or after settling cleanup.
func (c *ControlPlane) landedMigrationView(
	ctx context.Context, feature briefRecord, landed genhighbay.RepositoryCommit,
) *genhighbay.RepositoryMigration {
	migration := feature.Delivery.Migration
	result := repositoryMigrationView(feature, "cleanup")
	result.MigrationChangeID = new(migrationChangeID(feature))
	result.MigrationCommit = &landed
	expected := landed
	if cleanup := migration.Cleanup; cleanup != nil {
		if cleanup.settled() {
			expected = cleanup.Commit
			result.FeatureCommit = &cleanup.Commit
			result.State = "ready"
		}
		if cleanup.ID != "" {
			result.Cleanup = c.legacyCleanupResult(ctx, feature)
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
func repositoryMigrationView(feature briefRecord, state string) *genhighbay.RepositoryMigration {
	migration := feature.Delivery.Migration
	return &genhighbay.RepositoryMigration{
		FeatureChangeID: feature.ChangeID, StartingCommit: migration.Target.Commit,
		TargetBranch: strings.TrimPrefix(migration.Ref, "refs/heads/"), CheckoutCommit: migration.Target.Commit,
		State: state,
	}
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
