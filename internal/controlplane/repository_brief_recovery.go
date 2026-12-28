// This file resumes the latest saved repository checks and Architect
// notices when a project server restarts.
package controlplane

import (
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel"
)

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
	var released, architectureNotices []briefRecord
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
		record, _, err := c.cards.loadWorkflow(brief.ChangeID)
		if err != nil {
			otel.Handle(err)
			continue
		}
		work, err := c.cards.classifyArchitectureBrief(brief, record)
		if err != nil {
			otel.Handle(err)
			continue
		}
		if work.requireOpen() != nil {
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
		if work.state != architectureBriefOrdinary {
			if brief.Delivery.State == "queued" || brief.Delivery.Resume == "owed" {
				architectureNotices = append(architectureNotices, brief)
			}
			continue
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
	for _, brief := range architectureNotices {
		c.deliverArchitectureBrief(brief)
	}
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
