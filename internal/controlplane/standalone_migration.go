// This file accepts or withdraws a migration the owner chose without a feature.
package controlplane

import (
	"context"
	"errors"
	"reflect"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// StartRepositoryMigration accepts an exact checkout once and schedules the
// shared first-use checks. A browser retry reads the original authorization.
func (c *ControlPlane) StartRepositoryMigration(
	ctx context.Context, p *genhighbay.StartRepositoryMigrationPayload,
) (*genhighbay.RepositoryMigration, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	changeID := briefIdentity(c.team.Owner, "standalone-migration", strings.ToLower(p.SubmissionKey), 0)
	start, created, err := c.acceptStandaloneMigration(ctx, changeID, p)
	if err != nil {
		return nil, err
	}
	if created {
		commit := start.Migration.Target.Commit
		c.work.start(checkWork, func() { c.advanceRepositoryBriefs(c.serverCtx, commit, "") })
	}
	return c.readRepositoryMigrationProgress(ctx, start.ChangeID)
}

// StopRepositoryMigration revokes the saved authorization before framing. The
// lock serializes it with framing and notice claims. An independent check can
// finish and retain its evidence, but it cannot advance a stopped migration.
func (c *ControlPlane) StopRepositoryMigration(
	ctx context.Context, p *genhighbay.StopRepositoryMigrationPayload,
) (*genhighbay.RepositoryMigration, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	start, err := c.cards.loadStandaloneMigration(p.ChangeID)
	if err != nil {
		return nil, err
	}
	if start == nil || start.Owner != c.team.Owner {
		return nil, genhighbay.MakeNotFound(errors.New("the project has no standalone migration with this identity"))
	}
	if !start.Stopped {
		_, framed, err := c.cards.loadBrief(start.ChangeID)
		if err != nil {
			return nil, err
		}
		if !standaloneMigrationAuthorization(start).canStop(framed) {
			return nil, genhighbay.MakeConflict(errors.New("the Architect is being notified or has framed this migration; reopen it in Discover"))
		}
		start.Stopped = true
		if err := c.cards.saveStandaloneMigration(*start, false); err != nil {
			return nil, err
		}
	}
	return repositoryMigrationView(standaloneMigrationAuthorization(start), "stopped"), nil
}

// ResumeRepositoryMigration continues the saved migration on its original
// checkout, reusing the first-use check owner or the existing notice claim.
func (c *ControlPlane) ResumeRepositoryMigration(ctx context.Context, p *genhighbay.ResumeRepositoryMigrationPayload) error {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return err
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	commit, err := c.resumeStandaloneChecks(ctx, p.ChangeID)
	if err != nil {
		return err
	}
	if commit != "" {
		c.work.start(checkWork, func() { c.advanceRepositoryBriefs(c.serverCtx, commit, "") })
		return nil
	}
	return c.deliverMigrationNotice(ctx, p.ChangeID, true)
}

// resumeStandaloneChecks clears the current design-check refusal of a queued
// standalone migration. Other starts use the existing notice retry path.
func (c *ControlPlane) resumeStandaloneChecks(ctx context.Context, changeID string) (genhighbay.RepositoryCommit, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	start, err := c.loadMigrationAuthorization(changeID)
	if err != nil || start.standalone == nil || start.binding.Notice != "queued" {
		return "", err
	}
	if start.standalone.Stopped {
		return "", genhighbay.MakeConflict(errors.New("the owner stopped this migration"))
	}
	if _, framed, err := c.cards.loadBrief(changeID); err != nil || framed {
		return "", err
	}
	if err := c.requireMigrationCheckout(ctx, *start.binding, start.binding.Target.Commit); err != nil {
		return "", err
	}
	if err := c.clearDesignCheckFailure(start.binding.Target); err != nil {
		return "", err
	}
	return start.binding.Target.Commit, nil
}

// acceptStandaloneMigration resolves replay before inspecting the checkout. A
// new authorization rechecks the inspected commit under the card write lock.
func (c *ControlPlane) acceptStandaloneMigration(
	ctx context.Context, changeID string, p *genhighbay.StartRepositoryMigrationPayload,
) (*standaloneMigration, bool, error) {
	delivery := queuedRepositoryDelivery(p.Commit, p.Service)
	delivery.Strategy = new(genhighbay.RepositoryStrategy("migrate_first"))
	var importCheck string
	if p.ImportCheckOpID != nil {
		importCheck = *p.ImportCheckOpID
	}
	checkReplay := func(saved *standaloneMigration) (*standaloneMigration, bool, error) {
		if saved.Owner != c.team.Owner || saved.Migration.Target.Commit != p.Commit ||
			saved.Migration.Ref != "refs/heads/"+p.Branch ||
			!reflect.DeepEqual(saved.Service, delivery.Service) || saved.ImportCheck != importCheck {
			return nil, false, genhighbay.MakeConflict(errors.New("this submission already saved a different migration"))
		}
		return saved, false, nil
	}
	c.mu.RLock()
	saved, err := c.cards.loadStandaloneMigration(changeID)
	c.mu.RUnlock()
	if err != nil {
		return nil, false, err
	}
	if saved != nil {
		return checkReplay(saved)
	}

	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	inspection, target, inspectErr := c.inspectAdoption(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, err = c.cards.loadStandaloneMigration(changeID)
	if err != nil {
		return nil, false, err
	}
	if saved != nil {
		return checkReplay(saved)
	}
	if inspectErr != nil {
		return nil, false, inspectErr
	}
	if _, err := c.admitRepositoryBrief(ctx, inspection, target, changeID, delivery, p.ImportCheckOpID); err != nil {
		return nil, false, err
	}
	if delivery.Migration == nil {
		return nil, false, genhighbay.MakeUnprocessable(errors.New("this checkout has no migration to plan; reopen Discover for its current choices"))
	}
	if delivery.Migration.Ref != "refs/heads/"+p.Branch {
		return nil, false, migrationStartingPointChanged()
	}
	start := &standaloneMigration{
		ChangeID: changeID, Owner: c.team.Owner, Service: delivery.Service,
		ImportCheck: importCheck, Migration: *delivery.Migration,
	}
	if err := c.cards.saveStandaloneMigration(*start, true); err != nil {
		return nil, false, err
	}
	return start, true, nil
}
