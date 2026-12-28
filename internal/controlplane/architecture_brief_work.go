// This file decides which saved brief actions remain available while a
// feature waits for a separate drawing review or its refreshed design.
package controlplane

import (
	"context"
	"errors"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// architectureBriefState identifies the work permitted by the saved repair
// choice on a feature and its separate repair brief.
type architectureBriefState uint8

const (
	architectureBriefOrdinary architectureBriefState = iota
	architectureBriefClosed
	architectureBriefHeld
	architectureBriefRepair
	architectureBriefRefresh
)

// architectureBriefWork pairs a permitted repair or refresh with its exact
// branch and commit. A closed repair or held feature has no checkout to claim.
type architectureBriefWork struct {
	state         architectureBriefState
	branch        string
	commit        genhighbay.RepositoryCommit
	scopeRevision int64
}

// classifyArchitectureBrief reads the saved choice that owns brief. record
// is the brief's own Change Card when one exists. A separately stored brief
// may exist before its feature saves the choice or after the choice closes.
// The caller holds the card lock.
func (s *cardStore) classifyArchitectureBrief(
	brief briefRecord, record storedChangeCard,
) (architectureBriefWork, error) {
	if brief.ArchitectureRepairFor != "" {
		_, repair, err := s.openArchitectureRepairForBrief(brief)
		if err != nil {
			return architectureBriefWork{}, err
		}
		if repair == nil {
			return architectureBriefWork{state: architectureBriefClosed}, nil
		}
		return architectureBriefWork{
			state: architectureBriefRepair, branch: repair.Branch, commit: repair.StartingCommit,
		}, nil
	}
	if repair := record.activeArchitectureRepair(); repair != nil {
		if repair.Refresh == nil {
			return architectureBriefWork{state: architectureBriefHeld}, nil
		}
		return architectureBriefWork{
			state: architectureBriefRefresh, branch: repair.Refresh.Branch, commit: repair.Refresh.Commit,
			scopeRevision: repair.Refresh.BriefScopeRevision,
		}, nil
	}
	return architectureBriefWork{state: architectureBriefOrdinary}, nil
}

// requireOpen names the proposal to reopen when work the
// owner is trying to start or send has been closed or held.
func (work architectureBriefWork) requireOpen() error {
	switch work.state {
	case architectureBriefClosed:
		return genhighbay.MakeConflict(errors.New("This separate drawing review is closed. Reopen the original feature to see its current step."))
	case architectureBriefHeld:
		return genhighbay.MakeConflict(errors.New("The original request waits for its separate drawing review. Open the feature proposal to see its next step."))
	}
	return nil
}

// checkCheckout verifies the physical folder, named branch and commit for a
// repair or refresh. It leaves ordinary notices to their own admissions.
func (work architectureBriefWork) checkCheckout(ctx context.Context, brief briefRecord) error {
	if work.commit == "" {
		return nil
	}
	if !work.matchesBriefScope(brief) {
		return genhighbay.MakeConflict(errors.New("The feature's resumed scope was not saved with its brief. Open the original feature to continue on the current commit."))
	}
	target := *brief.Delivery.DesignTarget
	root, err := openSavedAdoptionRoot(target)
	if err != nil {
		return architectureRepairCheckoutChanged()
	}
	if err := errors.Join(checkArchitectureRepairRef(ctx, target.Directory, work.branch, work.commit), root.Close()); err != nil {
		return architectureRepairCheckoutChanged()
	}
	return nil
}

// matchesBriefScope refuses work between the two durable writes of Continue,
// even after the owner returns to a commit that was authorized earlier.
func (work architectureBriefWork) matchesBriefScope(brief briefRecord) bool {
	return brief.Delivery != nil && brief.Delivery.DesignTarget != nil &&
		brief.Delivery.Commit == work.commit && brief.Delivery.DesignTarget.Commit == work.commit &&
		(work.state != architectureBriefRefresh || brief.ScopeRevision == work.scopeRevision)
}

// notice is the owner action for a delivery already authorized by the
// repair choice. A continued feature can retry its unconfirmed refresh notice.
func (work architectureBriefWork) notice(brief briefRecord) genhighbay.BriefNoticeAction {
	delivery := brief.Delivery
	if delivery.Resume == "retry" || work.state == architectureBriefRepair && brief.firstNoticeUnconfirmed() {
		return "retry"
	}
	if work.state == architectureBriefRepair && delivery.State == "queued" ||
		(work.state == architectureBriefRepair || work.state == architectureBriefRefresh) && delivery.Resume == "owed" {
		return "continue"
	}
	return "none"
}

// readArchitectureBriefWork reads the proposal and its repair choice together
// for the brief page and Work. It reports whether the brief has its own card.
func (c *ControlPlane) readArchitectureBriefWork(brief briefRecord) (architectureBriefWork, bool, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	record, proposed, err := c.cards.loadWorkflow(brief.ChangeID)
	if err != nil {
		return architectureBriefWork{}, false, err
	}
	work, err := c.cards.classifyArchitectureBrief(brief, record)
	return work, proposed, err
}

// architectureAwareBriefActions applies the current checkout to the saved
// choice in Work and submitted brief reads. A moved checkout still allows
// the owner to see the evidence and the action the repair needs.
func (c *ControlPlane) architectureAwareBriefActions(
	ctx context.Context, brief briefRecord, work architectureBriefWork, proposed bool,
	reading adoptionReading, migration *genhighbay.RepositoryMigration,
) (*genhighbay.BriefActions, error) {
	actions := &genhighbay.BriefActions{Notice: "none"}
	if work.requireOpen() != nil {
		return actions, nil
	}
	if err := work.checkCheckout(ctx, brief); err != nil {
		if expectedRequestRefusal(err) {
			return actions, nil
		}
		return nil, err
	}
	if work.state == architectureBriefRefresh {
		actions.Notice = work.notice(brief)
		return actions, nil
	}
	if proposed {
		actions.Start = c.cardStarts(brief, reading) && c.briefActions(brief, reading, nil).Start
		if work.state == architectureBriefRepair {
			actions.Notice = work.notice(brief)
		}
		return actions, nil
	}
	actions = c.briefActions(brief, reading, migration)
	if work.state == architectureBriefRepair {
		actions.Notice = work.notice(brief)
	}
	return actions, nil
}
