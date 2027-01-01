// This file ties the migration's cleanup decision to its verified landing.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/goadesign/highbay/internal/verifyrun"
	"go.opentelemetry.io/otel"
)

// legacyCleanupRecord owns the exact attempt and its authorized settlement.
type legacyCleanupRecord struct {
	// ID names the isolated branch and credential when the owner starts cleanup.
	ID genhighbay.LegacyCleanupID `json:"id,omitempty"`
	// Base is the migration landing the cleanup starts on.
	Base genhighbay.RepositoryCommit `json:"base,omitempty"`
	// State records preparation, checking, application, or the owner's skip.
	State string `json:"state"`
	// Commit is the local branch tip on which the feature can start.
	Commit genhighbay.RepositoryCommit `json:"commit,omitempty"`
	// Candidate is the exact commit most recently submitted for checks.
	Candidate *genhighbay.LegacyCleanupCandidate `json:"candidate,omitempty"`
	// Message explains a failure that needs an owner or worker action.
	// A merge clears it, but a record an earlier build merged can still
	// hold the failure of an attempt that later succeeded.
	Message string `json:"message,omitempty"`
	// ApplyRefusal explains a Git-settings block while applying the checked cleanup.
	ApplyRefusal *repositoryApplyRefusal `json:"apply_refusal,omitempty"`
	// KeptNotice tells the owner which working copy and branch the cleanup
	// after the merge kept, and why. It is empty when that cleanup removed
	// them, and on records an earlier build merged.
	KeptNotice string `json:"kept_notice,omitempty"`
}

// SkipLegacyCleanup leaves the verified migration in place and settles cleanup.
// When a feature was accepted with the migration it can then start explicitly.
func (c *ControlPlane) SkipLegacyCleanup(
	ctx context.Context, p *genhighbay.SkipLegacyCleanupPayload,
) (*genhighbay.RepositoryMigration, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	start, err := c.loadMigrationAuthorization(p.MigrationChangeID)
	if err != nil {
		return nil, err
	}
	migration := start.binding
	if migration.Cleanup == nil || !migration.Cleanup.settled() {
		if migration.Cleanup != nil && migration.Cleanup.State != "discarded" {
			return nil, genhighbay.MakeConflict(errors.New("discard the isolated cleanup before skipping it"))
		}
		merge, _, err := c.migrationLanding(start)
		if err != nil {
			return nil, err
		}
		commit := genhighbay.RepositoryCommit(merge.Landing.HeadCommit)
		if err := c.requireMigrationCheckout(ctx, *migration, commit); err != nil {
			return nil, err
		}
		migration.Cleanup = &legacyCleanupRecord{State: "skipped", Commit: commit}
		if err := start.save(c.cards); err != nil {
			return nil, err
		}
	}
	landed := migration.Cleanup.Base
	if migration.Cleanup.State == "skipped" {
		landed = migration.Cleanup.Commit
	}
	return c.landedMigrationView(ctx, start, landed), nil
}

// migrationLanding locates the owner's recorded merge and its approved
// verification run. The caller holds the card lock, and no latest run can
// substitute for the one named in the merge.
func (c *ControlPlane) migrationLanding(start migrationAuthorization) (
	buildMerge, verifyrun.Request, error,
) {
	merge, agreement, err := c.migrationMerge(start)
	if err != nil {
		return buildMerge{}, verifyrun.Request{}, err
	}
	if merge == nil {
		return buildMerge{}, verifyrun.Request{}, genhighbay.MakeConflict(errors.New("approve and merge the migration into its starting branch before deciding cleanup"))
	}
	request, state, err := verifyrun.Read(c.runsDir, merge.RunID)
	if err != nil {
		return buildMerge{}, verifyrun.Request{}, err
	}
	if request.Owner != c.team.Owner || request.ReplaysRunID != "" || request.StoryContext.State != verifyrun.StoryRecorded ||
		request.StoryContext.TargetID != merge.TargetID || request.Plan.CandidateRepo != start.binding.Repo ||
		!slices.ContainsFunc(request.StoryContext.Agreements, func(checked verifyrun.AgreementEvidence) bool {
			return checked.ChangeID == agreement.ChangeID && checked.RequestRevision == agreement.RequestRevision
		}) ||
		state.Kind != verifyrun.StateCompleted || !state.Report.Passed {
		return buildMerge{}, verifyrun.Request{}, genhighbay.MakeConflict(errors.New("the recorded migration landing has no matching passed Story verification"))
	}
	return *merge, request, nil
}

// migrationMerge reads the exact merge receipt for the separate migration.
// An agreement on another branch has not landed on the owner's starting ref.
func (c *ControlPlane) migrationMerge(start migrationAuthorization) (*buildMerge, buildAgreement, error) {
	builds, err := c.cards.loadProjectBuilds()
	if err != nil {
		return nil, buildAgreement{}, err
	}
	var (
		merge     *buildMerge
		agreement buildAgreement
	)
	for _, build := range builds.Finished {
		target := build.mergedTarget()
		if target == nil {
			continue
		}
		index := slices.IndexFunc(target.Agreements, func(agreement buildAgreement) bool {
			return agreement.ChangeID == start.changeID
		})
		if index < 0 {
			continue
		}
		if merge != nil {
			return nil, buildAgreement{}, genhighbay.MakeConflict(errors.New("more than one landing claims this migration"))
		}
		merge = build.Merge
		agreement = target.Agreements[index]
	}
	branch := strings.TrimPrefix(start.binding.Ref, "refs/heads/")
	if merge == nil || merge.Landing == nil || merge.Landing.Branch != branch {
		return nil, buildAgreement{}, nil
	}
	return merge, agreement, nil
}

// requireMigrationCheckout checks the same physical module, branch, and commit
// at the point an owner settles cleanup or authorizes the feature again.
func (c *ControlPlane) requireMigrationCheckout(
	ctx context.Context, migration repositoryMigration, expected genhighbay.RepositoryCommit,
) error {
	target := migration.Target
	root, err := c.openBoundAdoptionRoot(target)
	if err != nil {
		if errors.Is(err, ErrWorkspaceReplaced) {
			return migrationFolderRequired()
		}
		return migrationStartingPointChanged()
	}
	repo, _, head, err := currentProjectCommit(ctx, target.Directory)
	if err := errors.Join(err, root.Close()); err != nil {
		return err
	}
	ref, err := existingStarterBranch(ctx, repo)
	if err != nil || repo != migration.Repo || ref != migration.Ref || head != string(expected) {
		return genhighbay.MakeConflict(fmt.Errorf("%w. Expected commit %s. Found commit %s.",
			errMigrationCheckoutMoved, expected, head))
	}
	return nil
}

// prepareMigratedFeature checks the owner's new scope after cleanup. The
// original submission keeps its choice while this delivery uses the new tree.
func (c *ControlPlane) prepareMigratedFeature(ctx context.Context, feature briefRecord, delivery *briefDelivery) error {
	migration := feature.Delivery.Migration
	if migration.Cleanup == nil || !migration.Cleanup.settled() {
		return migrationHoldsFeature()
	}
	if delivery.Commit != migration.Cleanup.Commit {
		return genhighbay.MakeConflict(errors.New("reopen the saved feature on the commit where migration and cleanup finished"))
	}
	if err := c.requireMigrationCheckout(ctx, *migration, delivery.Commit); err != nil {
		return err
	}
	insp, err := repoclass.Inspect(ctx, migration.Target.Directory)
	if err != nil {
		return err
	}
	if !insp.ScanComplete || insp.Class != repoclass.ClassGoaGoldenPath || delivery.Strategy != nil {
		return genhighbay.MakeUnprocessable(errors.New("start the saved feature on the verified Golden Path repository"))
	}
	if err := validateRepositoryService(insp, delivery.Service); err != nil {
		return err
	}
	delivery.Migration = migration
	return nil
}

// resumeMigratedFeature delivers an authorized feature after a browser
// disconnect or server restart without rerunning first-use adoption.
func (c *ControlPlane) resumeMigratedFeature(ctx context.Context, brief briefRecord) {
	if err := c.deliverMigratedFeature(ctx, brief, false); err != nil && !expectedRequestRefusal(err) {
		otel.Handle(err)
	}
}

// deliverMigratedFeature checks the exact authorization again before sending
// the retained feature through the existing once-only notification owner.
func (c *ControlPlane) deliverMigratedFeature(ctx context.Context, brief briefRecord, explicit bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(c.serverCtx, cancel)
	defer stop()
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	if err := c.requireMigrationCheckout(ctx, *brief.Delivery.Migration, brief.Delivery.Commit); err != nil {
		return err
	}
	return c.deliverRepositoryBrief(ctx, brief.ChangeID, brief.Delivery.Commit, explicit)
}

// settled reports the two owner decisions that release the held feature.
func (cleanup legacyCleanupRecord) settled() bool {
	return cleanup.State == "skipped" || cleanup.State == "merged"
}
