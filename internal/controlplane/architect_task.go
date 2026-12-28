// This file selects the saved work a newly started Architect receives first.
package controlplane

import (
	"context"
	"fmt"
	"slices"
	"strings"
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
		// CorrectionID names the saved correction an ArchitectBriefCorrection
		// task addresses; a newer correction is a new task.
		CorrectionID string
		// ReturnID names the latest return of an ArchitectDesignUpdate task's
		// update to the Architect's queue, so a returned update is a new task.
		// It is empty until the update first returns.
		ReturnID string
	}
	// ArchitectTaskKind names the owner operation the Architect can start.
	ArchitectTaskKind string

	// ArchitectNotice asks the team to deliver a saved task.
	ArchitectNotice struct {
		// Task identifies the saved work the Architect should open.
		Task ArchitectTask
		// FreshDelivery requires a new delivery of this notice. An
		// equivalent delivery may otherwise satisfy the request.
		FreshDelivery bool
	}

	// pendingDrawingRefresh holds the task its checkout can serve, the
	// ordering of the drawing review, and any owner action to send its notice.
	pendingDrawingRefresh struct {
		task       ArchitectTask
		acceptedAt time.Time
		notice     genhighbay.BriefNoticeAction
	}
)

const (
	// ArchitectBrief is a saved request with no recorded Architect read.
	ArchitectBrief ArchitectTaskKind = "brief"
	// ArchitectBriefCorrection is the person's saved correction to a brief's
	// scope or outcomes that the Architect can address now.
	ArchitectBriefCorrection ArchitectTaskKind = "brief-correction"
	// ArchitectBriefReady tells an Architect that was told to wait that the
	// request's checks passed and design can continue.
	ArchitectBriefReady ArchitectTaskKind = "brief-ready"
	// ArchitectDrawingRefresh tells the Architect the owner approved a new
	// basis for the original proposal after its separate drawing review.
	ArchitectDrawingRefresh ArchitectTaskKind = "drawing-refresh"
	// ArchitectDesignUpdate is the next eligible update on a saved change.
	ArchitectDesignUpdate ArchitectTaskKind = "design-update"
	// ArchitectMigration frames an owner-authorized repository migration.
	ArchitectMigration ArchitectTaskKind = "migration"
)

// NextArchitectTask chooses saved brief work, pending feature refreshes,
// eligible Design updates, and authorized repository migrations in that order.
// Its zero result means there is no task. The project calls it under the team
// lock while starting a terminal, so this read takes only the card lock.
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
	readAdoption := sync.OnceValues(func() (*genhighbay.WorkspaceAdoption, error) {
		return c.architectTaskAdoption(ctx)
	})
	nextAction := func(brief briefRecord) (*genhighbay.BriefNextActionOutcome, error) {
		if brief.ArchitectureRepairFor != "" {
			work, err := c.cards.classifyArchitectureBrief(brief, storedChangeCard{})
			if err != nil {
				return nil, err
			}
			if err := work.checkCheckout(ctx, brief); err != nil {
				if expectedRequestRefusal(err) {
					return personStartsRequest(), nil
				}
				return nil, err
			}
		}
		adoption, err := readAdoption()
		if err != nil {
			return nil, err
		}
		return brief.architectNextAction(adoption, c.briefCommitChecks(ctx, adoption, brief.Delivery), false), nil
	}
	if task, err := architectBriefTask(briefs.pending, nextAction); err != nil || task.Kind != "" {
		return task, err
	}
	refreshes, err := c.pendingDrawingRefreshes(ctx, cards)
	if err != nil {
		return ArchitectTask{}, err
	}
	if len(refreshes) != 0 {
		return refreshes[0].task, nil
	}
	var task ArchitectTask
	var oldestUpdate time.Time
	for _, card := range cards {
		if card.owner != c.team.Owner {
			continue
		}
		if card.openArchitectureRepair() != nil {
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
			task = designUpdateTask(card.card.ChangeID, update)
			oldestUpdate = accepted
		}
	}
	if task.Kind != "" {
		return task, nil
	}
	starts, err := c.migrationAuthorizationsFor(briefs.pending)
	if err != nil {
		return ArchitectTask{}, err
	}
	migration, err := activeMigration(starts)
	if err != nil || migration.binding == nil {
		return ArchitectTask{}, err
	}
	if migration.binding.Notice == "queued" || migration.feature != nil && !briefNeedsMigration(*migration.feature) {
		return ArchitectTask{}, nil
	}
	adoption, err := readAdoption()
	if err != nil || !adoptionReady(adoption) {
		return ArchitectTask{}, err
	}
	_, started, err := c.cards.loadBrief(migration.changeID)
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
	if _, err := c.migrationReady(ctx, migration, inspection, target, saved); err != nil {
		if expectedRequestRefusal(err) {
			return ArchitectTask{}, nil
		}
		return ArchitectTask{}, err
	}
	return ArchitectTask{
		Kind: ArchitectMigration, ChangeID: migration.changeID, StartingCommit: migration.binding.Target.Commit,
	}, nil
}

// pendingDrawingRefreshes reads the refreshes an Architect can resume, in
// acceptance order. Opening a brief does not complete a refresh. Saving its
// revised proposal removes the task. The caller holds the card lock.
func (c *ControlPlane) pendingDrawingRefreshes(
	ctx context.Context, cards []storedChangeCard,
) ([]pendingDrawingRefresh, error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	var pending []pendingDrawingRefresh
	var checkout adoptionTarget
	var branch string
	for _, card := range cards {
		repair := card.activeArchitectureRepair()
		if card.owner != c.team.Owner || repair == nil || repair.Refresh == nil {
			continue
		}
		brief, err := c.cards.originalBrief(card)
		if err != nil {
			return nil, err
		}
		work, err := c.cards.classifyArchitectureBrief(brief, card)
		if err != nil {
			return nil, err
		}
		if !work.matchesBriefScope(brief) {
			continue
		}
		target := *brief.Delivery.DesignTarget
		if checkout.Commit == "" {
			_, _, branch, checkout, err = readDrawingReviewCheckout(ctx, target)
			if err != nil {
				if expectedRequestRefusal(err) {
					continue
				}
				return nil, err
			}
			if checkout.Commit == "" {
				return nil, nil
			}
		}
		if work.branch == branch && c.sameAdoptionTarget(target, checkout) {
			pending = append(pending, pendingDrawingRefresh{
				task:       ArchitectTask{Kind: ArchitectDrawingRefresh, ChangeID: brief.ChangeID, StartingCommit: work.commit},
				acceptedAt: repair.AcceptedAt,
				notice:     work.notice(brief),
			})
		}
	}
	slices.SortFunc(pending, func(a, b pendingDrawingRefresh) int {
		if ordered := a.acceptedAt.Compare(b.acceptedAt); ordered != 0 {
			return ordered
		}
		return strings.Compare(a.task.ChangeID, b.task.ChangeID)
	})
	return pending, nil
}

// architectBriefTask chooses the Architect's next saved brief work, oldest
// request first within each kind: a correction it can address, then the
// follow-up owed to a request whose checks passed, then a delivered request
// it does not hold yet and can act on. Each kind is a separate task, so a
// terminal started for one cannot absorb another. nextAction derives a
// pending brief's step for the Architect. The caller holds the card lock.
func architectBriefTask(
	pending []briefRecord, nextAction func(briefRecord) (*genhighbay.BriefNextActionOutcome, error),
) (ArchitectTask, error) {
	var correction, ready, first ArchitectTask
	var correctionAt, readyAt, firstAt time.Time
	older := func(task ArchitectTask, at time.Time, brief briefRecord) bool {
		return task.Kind == "" || brief.SubmittedAt.Before(at)
	}
	for _, brief := range pending {
		if briefNeedsMigration(brief) {
			continue
		}
		if pending := brief.actionableCorrection(); pending != nil {
			if older(correction, correctionAt, brief) {
				correction = ArchitectTask{Kind: ArchitectBriefCorrection, ChangeID: brief.ChangeID, CorrectionID: pending.ID}
				correctionAt = brief.SubmittedAt
			}
			continue
		}
		owed := brief.Delivery != nil && brief.Delivery.Resume == "owed"
		if !owed && brief.ArchitectReadAt != nil {
			continue
		}
		if !owed && brief.Delivery != nil && !slices.Contains([]string{"sending", "sent", "retry"}, brief.Delivery.State) {
			// The initial wake reads this while delivery is claimed, before it can be marked sent.
			continue
		}
		next, err := nextAction(brief)
		if err != nil {
			return ArchitectTask{}, err
		}
		switch {
		case owed:
			// No setup step (an established project) also lets design continue,
			// and so does a recheck of the direction on the request's commit.
			if (next == nil || next.Action.Kind() == genhighbay.BriefNextActionKindContinueDesign ||
				next.Action.Kind() == genhighbay.BriefNextActionKindRecheckOutcomes) &&
				older(ready, readyAt, brief) {
				ready, readyAt = ArchitectTask{Kind: ArchitectBriefReady, ChangeID: brief.ChangeID}, brief.SubmittedAt
			}
		case next == nil || next.Actor == "architect":
			if older(first, firstAt, brief) {
				first, firstAt = ArchitectTask{Kind: ArchitectBrief, ChangeID: brief.ChangeID}, brief.SubmittedAt
			}
		}
	}
	for _, task := range []ArchitectTask{correction, ready, first} {
		if task.Kind != "" {
			return task, nil
		}
	}
	return ArchitectTask{}, nil
}

// designUpdateTask is the one Architect task for update on changeID. The
// Architect's first instruction and its wake notice both use it, so a launch
// carries exactly the update and return that a later notice names.
func designUpdateTask(changeID string, update *savedDesignUpdate) ArchitectTask {
	return ArchitectTask{
		Kind: ArchitectDesignUpdate, ChangeID: changeID, UpdateID: update.Item.UpdateID, ReturnID: update.ReturnID,
	}
}

// architectTaskAdoption reads the repository requirements for opening a brief.
// Until first use ends the bound directory is the initial directory.
// Its immutable identity lets this read use the card lock without acquiring
// the workspace lock that may already surround an initial delivery.
func (c *ControlPlane) architectTaskAdoption(ctx context.Context) (*genhighbay.WorkspaceAdoption, error) {
	established, err := c.firstUseEnded(ctx)
	if err != nil || established {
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
