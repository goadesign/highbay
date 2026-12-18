// This file selects the saved work a newly started Architect receives first.
package controlplane

import (
	"context"
	"fmt"
	"sync"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

type (
	// ArchitectTask identifies one committed task that can be resumed after an
	// agent stops. A task's kind determines its identity and the tool that opens it.
	ArchitectTask struct {
		Kind           ArchitectTaskKind
		ChangeID       string
		UpdateID       string
		StartingCommit genhighbay.RepositoryCommit
	}
	// ArchitectTaskKind names the owner operation the Architect can start.
	ArchitectTaskKind string
)

const (
	// ArchitectBrief is a saved request with no recorded Architect read.
	ArchitectBrief ArchitectTaskKind = "brief"
	// ArchitectDesignUpdate is the next eligible update on a saved change.
	ArchitectDesignUpdate ArchitectTaskKind = "design-update"
	// ArchitectMigration opens the separate migration for an authorized feature.
	ArchitectMigration ArchitectTaskKind = "migration"
)

// NextArchitectTask chooses the oldest unopened brief, then the oldest
// eligible Design update, then an unstarted repository migration that can
// start on the current checkout. Its zero
// result means there is no task. The card lock is the only lock taken here
// because the project calls this while serializing terminal startup.
func (c *ControlPlane) NextArchitectTask(ctx context.Context) (ArchitectTask, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return ArchitectTask{}, err
	}
	cards, unreadable, err := c.cards.scan()
	if err != nil {
		return ArchitectTask{}, err
	}
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, cards, unreadable)
	if err != nil {
		return ArchitectTask{}, err
	}
	var oldest briefRecord
	var migration briefRecord
	readAdoption := sync.OnceValues(func() (*genhighbay.WorkspaceAdoption, error) {
		return c.architectTaskAdoption(ctx, cards)
	})
	for _, brief := range briefs.pending {
		if briefNeedsMigration(brief) {
			saved := brief.Delivery.Migration
			if migration.ChangeID == "" && saved != nil && saved.Notice != "queued" {
				migration = brief
			}
			continue
		}
		if brief.ArchitectReadAt != nil || brief.Outcomes != nil {
			continue
		}
		if brief.Delivery != nil {
			// The initial wake reads this while delivery is claimed, before it can be marked sent.
			switch brief.Delivery.State {
			case "sending", "sent", "retry":
			default:
				continue
			}
		}
		adoption, err := readAdoption()
		if err != nil {
			return ArchitectTask{}, err
		}
		if requireBriefAdoption(brief, adoption) != nil {
			continue
		}
		if oldest.ChangeID == "" || brief.SubmittedAt.Before(oldest.SubmittedAt) {
			oldest = brief
		}
	}
	if oldest.ChangeID != "" {
		return ArchitectTask{Kind: ArchitectBrief, ChangeID: oldest.ChangeID}, nil
	}
	var task ArchitectTask
	var oldestUpdate time.Time
	for _, card := range cards {
		if card.owner != c.team.Owner {
			continue
		}
		update := card.pendingDesignUpdate()
		if update == nil {
			continue
		}
		accepted, err := time.Parse(time.RFC3339Nano, update.Item.AcceptedAt)
		if err != nil {
			return ArchitectTask{}, fmt.Errorf("read design update acceptance time: %w", err)
		}
		if task.Kind == "" || accepted.Before(oldestUpdate) ||
			(accepted.Equal(oldestUpdate) && card.card.ChangeID < task.ChangeID) {
			task = ArchitectTask{Kind: ArchitectDesignUpdate, ChangeID: card.card.ChangeID, UpdateID: update.Item.UpdateID}
			oldestUpdate = accepted
		}
	}
	if task.Kind != "" {
		return task, nil
	}
	if migration.ChangeID == "" {
		return ArchitectTask{}, nil
	}
	adoption, err := readAdoption()
	if err != nil || !adoptionReady(adoption) {
		return ArchitectTask{}, err
	}
	_, started, err := c.cards.loadBrief(migrationChangeID(migration))
	if err != nil || started {
		return ArchitectTask{}, err
	}
	// A saved notice does not outlive its evidence: offer the migration only
	// while BeginMigrationChange would open it on the first-use directory.
	inspection, target, err := c.inspectAdoptionDirectory(
		ctx, c.initialWorkspaceRoot, c.initialWorkspaceDev, c.initialWorkspaceIno,
	)
	if err != nil {
		return ArchitectTask{}, err
	}
	saved, err := c.reviewedAdoption()
	if err != nil {
		return ArchitectTask{}, err
	}
	if _, err := c.migrationReady(ctx, *migration.Delivery.Migration, inspection, target, saved); err != nil {
		if expectedRequestRefusal(err) {
			return ArchitectTask{}, nil
		}
		return ArchitectTask{}, err
	}
	return ArchitectTask{
		Kind: ArchitectMigration, ChangeID: migration.ChangeID,
		StartingCommit: migration.Delivery.Migration.Target.Commit,
	}, nil
}

// architectTaskAdoption reads the repository requirements for opening a brief.
// Before an established design the bound directory is the initial directory.
// Its immutable identity lets this read use the card lock without acquiring
// the workspace lock that may already surround an initial delivery.
func (c *ControlPlane) architectTaskAdoption(
	ctx context.Context, cards []storedChangeCard,
) (*genhighbay.WorkspaceAdoption, error) {
	_, initialized, err := c.readWorkspaceRecord()
	if err != nil || initialized || hasSavedWorkspaceDesign(cards) {
		return nil, err
	}
	inspection, target, err := c.inspectAdoptionDirectory(
		ctx, c.initialWorkspaceRoot, c.initialWorkspaceDev, c.initialWorkspaceIno,
	)
	if err != nil || inspection.Class == "" {
		return nil, err
	}
	saved, err := c.reviewedAdoption()
	if err != nil {
		return nil, err
	}
	return c.adoptionForDesign(inspection, target, saved, c.activeAdoptionBaseline), nil
}
