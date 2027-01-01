// This file records the agreements the owner keeps outside the build.
package controlplane

import (
	"context"
	"errors"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// SetAsideChange removes the exact agreed revision from the waiting design
// order or the build that includes it. Set aside keeps a request's current
// agreement, so the owner can resume it. An older agreement only leaves the
// build: the newer one already has its own place. It returns what that save
// did to the build and reads nothing afterward. A declared refusal
// (not_found, target_changed, conflict, unavailable) saved nothing. Any other
// error can follow a save that published the new record: when savePublished
// accepts it, that save's follow-up work still runs before the error returns,
// and the error leaves the outcome unconfirmed to the page.
func (c *ControlPlane) SetAsideChange(
	ctx context.Context, p *genhighbay.SetAsideChangePayload,
) (*genhighbay.SetAsideChangeResult, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	principal, _ := PrincipalFromContext(ctx)
	agreement := buildAgreement{ChangeID: p.Agreement.ChangeID, RequestRevision: p.Agreement.RequestRevision}
	accepted, finish, err := c.admitBuildStart(ctx)
	if err != nil {
		return nil, err
	}
	build, prepare, ended, err := c.setAsideAgreement(accepted, principal, agreement, p.From)
	if !savePublished(err) {
		finish()
		return nil, err
	}
	if prepare {
		go c.prepareAcceptedTargets(accepted, finish, team)
	} else {
		defer finish()
		if ended != nil {
			c.stopFinishedBuildWorkers(accepted, team, *ended)
		}
	}
	if err != nil {
		return nil, err
	}
	return &genhighbay.SetAsideChangeResult{Build: build}, nil
}

// RestoreSetAsideChange returns the exact saved agreement to the design list.
// Its earlier agreements must still match before it can enter a build. A
// request whose agreement was replaced resumes only from the newer one.
func (c *ControlPlane) RestoreSetAsideChange(
	ctx context.Context, p *genhighbay.BuildAgreement,
) error {
	if _, err := c.ownedTeam(ctx); err != nil {
		return err
	}
	principal, _ := PrincipalFromContext(ctx)
	agreement := buildAgreement{ChangeID: p.ChangeID, RequestRevision: p.RequestRevision}
	return c.restoreAgreement(principal, agreement)
}

// setAsideAgreement writes the placement and any successor to the same record.
// A removed prerequisite sends its dependent suffix back for reconciliation.
// build is what the write did to the build (SetAsideChangeResult.build),
// prepare reports that the queued target can start preparing now, and ended
// names the build the write finished. They describe the saved record when
// savePublished accepts err. A declared refusal leaves the record unchanged;
// any other error can follow its publication.
func (c *ControlPlane) setAsideAgreement(
	ctx context.Context, principal Principal, agreement buildAgreement, from genhighbay.AgreementPlacement,
) (build string, prepare bool, ended *BuildIdentity, err error) {
	workspace := c.currentWorkspaceDir()
	c.mu.Lock()
	defer c.mu.Unlock()
	record, err := c.ownedCard(principal, agreement.ChangeID)
	if err != nil {
		return "", false, nil, err
	}
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return "", false, nil, err
	}
	current := record.agreedRevision() == agreement.RequestRevision
	// A repeated request finds its earlier write and claims no build effect.
	if current && slices.Contains(state.SetAside, agreement) {
		return "unchanged", false, nil, nil
	}
	if _, exists := record.agreementSummary(agreement.RequestRevision); !exists {
		return "", false, nil, genhighbay.MakeConflict(errors.New("The named revision is no longer an agreement in this placement."))
	}
	var target, observedMerge *buildTarget
	if state.Current != nil {
		target, observedMerge, _, err = c.observeTargetsInProject(ctx, workspace, *state.Current)
		if err != nil {
			return "", false, nil, err
		}
	}
	build = "unchanged"
	if base, included := from.AsCurrentTarget(); included {
		if target == nil || target.ID != string(base.TargetID) || !slices.Contains(target.Agreements, agreement) {
			return "", false, nil, buildTargetChanged(target)
		}
		keep := target.Agreements[:slices.Index(target.Agreements, agreement)]
		if len(keep) == 0 {
			build = "ended"
			ended = &BuildIdentity{ChangeID: state.Current.ChangeID, StartedAt: state.Current.StartedAt}
			state.finishCurrentBuild(nil)
		} else {
			// The build stays open with the earlier agreements whether or
			// not its setup can start preparing them now.
			build = "stays_open"
			_, last, err := c.agreementRevision(keep[len(keep)-1])
			if err != nil {
				return "", false, nil, err
			}
			id, err := newStudioAttemptID()
			if err != nil {
				return "", false, nil, err
			}
			prepare = state.Current.queueTarget(buildTargetTransition{
				PredecessorID: target.ID,
				buildTarget: buildTarget{
					ID: id, Agreements: slices.Clone(keep), DesignCommit: last.designCommit,
					ProjectCommit: target.ProjectCommit, ProjectBranch: target.ProjectBranch, Cause: buildTargetSetAside,
				},
			})
		}
	} else {
		if target != nil && slices.Contains(target.Agreements, agreement) {
			return "", false, nil, buildTargetChanged(target)
		}
		if (observedMerge != nil && slices.Contains(observedMerge.Agreements, agreement)) ||
			slices.ContainsFunc(state.Finished, func(build finishedBuild) bool {
				merged := build.mergedTarget()
				return merged != nil && slices.Contains(merged.Agreements, agreement)
			}) {
			return "", false, nil, genhighbay.MakeConflict(errors.New("This request revision has already merged."))
		}
		if !current {
			return "", false, nil, genhighbay.MakeConflict(errors.New("Review the current agreement before setting it aside."))
		}
	}
	if current {
		state.SetAside = append(slices.DeleteFunc(state.SetAside, func(older buildAgreement) bool {
			return older.ChangeID == agreement.ChangeID
		}), agreement)
	}
	return build, prepare, ended, c.cards.saveProjectBuilds(state)
}

// restoreAgreement releases the same saved placement the owner saw.
func (c *ControlPlane) restoreAgreement(principal Principal, agreement buildAgreement) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	record, err := c.ownedCard(principal, agreement.ChangeID)
	if err != nil {
		return err
	}
	brief, _, err := c.cards.loadBrief(agreement.ChangeID)
	if err != nil {
		return err
	}
	if err := c.cards.requireArchitectureRepairAuthority(brief); err != nil {
		return err
	}
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	if record.agreedRevision() != agreement.RequestRevision {
		return genhighbay.MakeConflict(errors.New("You agreed to a newer version of this request. Review that version in Work instead."))
	}
	index := slices.Index(state.SetAside, agreement)
	if index < 0 {
		return genhighbay.MakeConflict(errors.New("The named agreement is no longer set aside."))
	}
	state.SetAside = slices.Delete(state.SetAside, index, index+1)
	return c.cards.saveProjectBuilds(state)
}
