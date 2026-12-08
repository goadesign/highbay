// This file carries requests saved in Discover through baseline testing and Architect notification.
package controlplane

import (
	"context"
	"errors"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel"
)

// StartRepositoryBrief saves the original request and its authorization to
// start design together. Once saved, testing and notification belong to the server.
func (c *ControlPlane) StartRepositoryBrief(
	ctx context.Context, p *genhighbay.StartRepositoryBriefPayload,
) (*genhighbay.SubmittedBrief, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	owner, key := c.team.Owner, strings.ToLower(p.SubmissionKey)
	changeID := briefIdentity(owner, "browser", key, 0)
	brief, created, err := c.acceptBrowserBrief(ctx, owner, changeID, key, &genhighbay.SubmitBriefPayload{
		SubmissionKey: p.SubmissionKey, Brief: p.Brief, Attachments: p.Attachments,
		ArchitectChoice: p.ArchitectChoice, SkepticChoice: p.SkepticChoice,
	}, &genhighbay.BriefDelivery{Commit: p.Commit, State: "queued"}, func() error {
		return c.admitRepositoryBrief(ctx, p.Commit)
	})
	if err != nil {
		return nil, err
	}
	if created {
		c.checkOps.Go(func() { c.advanceRepositoryBriefs(context.WithoutCancel(ctx), p.Commit) })
	}
	return submittedBrief(brief), nil
}

// admitRepositoryBrief verifies the unaccepted request against current Discover
// state. The caller holds the workspace and card locks across the save.
func (c *ControlPlane) admitRepositoryBrief(ctx context.Context, commit genhighbay.RepositoryCommit) error {
	if c.serverCtx.Err() != nil {
		return genhighbay.MakeUnavailable(errors.New("the project server is shutting down"))
	}
	if err := c.requirePendingAdoption(); err != nil {
		return err
	}
	insp, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return err
	}
	if err := validateAdoptionCommit(insp, target, commit); err != nil {
		return err
	}
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return err
	}
	switch workspaceAdoption(insp, target, saved, c.activeAdoptionBaseline).Next {
	case "run_baseline":
		if c.checker == nil || c.checkWorkDir == "" {
			return genhighbay.MakeNotImplemented(errors.New("the project server has no configured check runner"))
		}
		if c.activeAdoptionBaseline != "" {
			return genhighbay.MakeConflict(errors.New("another baseline check is still running; wait for it to finish"))
		}
	case "wait_for_baseline", "send_request", "fix_tests":
	default:
		return adoptionNotReady()
	}
	return c.requireCurrentAdoption(ctx, target)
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
	queued := make(map[genhighbay.RepositoryCommit]struct{})
	for _, brief := range briefs.pending {
		if brief.Delivery == nil {
			continue
		}
		switch brief.Delivery.State {
		case "queued":
			queued[brief.Delivery.Commit] = struct{}{}
		case "sending":
			brief.Delivery.State = "retry"
			if err := c.cards.replaceBriefManifest(brief); err != nil {
				otel.Handle(err)
			}
		}
	}
	c.mu.Unlock()
	if len(queued) == 0 {
		return
	}
	c.checkOps.Go(func() {
		ctx, cancel := context.WithTimeout(c.serverCtx, workspaceGitTimeout)
		defer cancel()
		c.workspaceMu.RLock()
		_, target, err := c.inspectAdoption(ctx)
		c.workspaceMu.RUnlock()
		if err != nil {
			otel.Handle(err)
			return
		}
		if _, pending := queued[target.Commit]; pending {
			c.advanceRepositoryBriefs(c.serverCtx, target.Commit)
		}
	})
}

// advanceRepositoryBriefs starts an authorized baseline or delivers queued
// briefs when the exact commit already has a passing result.
func (c *ControlPlane) advanceRepositoryBriefs(ctx context.Context, commit genhighbay.RepositoryCommit) {
	if c.notifyQueuedBriefs(ctx, commit) || c.serverCtx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, workspaceGitTimeout)
	defer cancel()
	_, err := c.runBaselineCheck(ctx, commit)
	if err != nil && !expectedRequestRefusal(err) && ctx.Err() == nil {
		otel.Handle(err)
	}
}

// notifyQueuedBriefs delivers only requests explicitly queued for this exact
// passing commit. It returns whether the current workspace already passed.
func (c *ControlPlane) notifyQueuedBriefs(ctx context.Context, commit genhighbay.RepositoryCommit) bool {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.serverCtx, cancel)
	defer cancel()
	defer stop()
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	if c.serverCtx.Err() != nil {
		return false
	}
	c.mu.RLock()
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, nil, nil)
	c.mu.RUnlock()
	if err != nil {
		otel.Handle(err)
		return false
	}
	var queued []string
	for _, brief := range briefs.pending {
		if brief.Delivery != nil && brief.Delivery.Commit == commit && brief.Delivery.State == "queued" {
			queued = append(queued, brief.ChangeID)
		}
	}
	if len(queued) == 0 {
		return false
	}
	probe, finishProbe := context.WithTimeout(ctx, workspaceGitTimeout)
	insp, target, err := c.inspectAdoption(probe)
	finishProbe()
	if err != nil {
		otel.Handle(err)
		return false
	}
	if target.Commit != commit {
		return false
	}
	c.mu.RLock()
	saved, err := c.cards.loadAdoption()
	adoption := workspaceAdoption(insp, target, saved, c.activeAdoptionBaseline)
	c.mu.RUnlock()
	if err != nil {
		otel.Handle(err)
		return false
	}
	if adoption.Next != "send_request" {
		return false
	}
	for _, changeID := range queued {
		probe, finishProbe := context.WithTimeout(ctx, workspaceGitTimeout)
		err := c.requireCurrentAdoption(probe, target)
		finishProbe()
		if err != nil {
			if !expectedRequestRefusal(err) && ctx.Err() == nil {
				otel.Handle(err)
			}
			break
		}
		if err := c.deliverRepositoryBrief(ctx, changeID, adoption, false); err != nil {
			otel.Handle(err)
		}
	}
	return true
}

// deliverRepositoryBrief persists the exclusive right to post before calling
// the team. A failed or uncertain post becomes eligible for explicit retry.
func (c *ControlPlane) deliverRepositoryBrief(
	ctx context.Context, changeID string, adoption *genhighbay.WorkspaceAdoption, explicit bool,
) error {
	claimed, err := c.claimRepositoryBrief(changeID, explicit)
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
func (c *ControlPlane) claimRepositoryBrief(changeID string, explicit bool) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return false, err
	}
	if !found || brief.Owner != c.team.Owner || brief.Delivery == nil {
		return false, genhighbay.MakeNotFound(errors.New("there is no saved repository brief for this change"))
	}
	if brief.Delivery.State != "queued" && !(explicit && brief.Delivery.State == "retry") {
		return false, nil
	}
	brief.Delivery.State = "sending"
	if err := c.cards.replaceBriefManifest(brief); err != nil {
		return false, err
	}
	return true, nil
}

// sameDeliveryCommit keeps a browser key tied to its original submission intent.
func sameDeliveryCommit(saved, requested *genhighbay.BriefDelivery) bool {
	if saved == nil || requested == nil {
		return saved == requested
	}
	return saved.Commit == requested.Commit
}
