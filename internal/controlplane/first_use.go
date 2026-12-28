// This file owns when a project Highbay did not initialize is in first use:
// until a change lands on it. While it lasts, each request designs only under
// the person's own Start of that request on the current checkout, and the
// first-use checks and readings apply; afterwards none of them do.
package controlplane

import (
	"context"
	"errors"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
)

// buildHistoryReadError identifies the unreadable record a fresh Build can
// set aside. Other operations keep reporting the underlying read failure.
type buildHistoryReadError struct {
	cause error
}

// establishedWorkspaceRefusal refuses a first-use step, such as a baseline
// check or a test repair of a failed baseline, once first use ended.
const establishedWorkspaceRefusal = "this workspace already has a Highbay design"

// Error reports the history read failure without changing its message.
func (e *buildHistoryReadError) Error() string { return e.cause.Error() }

// Unwrap preserves the underlying failure for callers and traces.
func (e *buildHistoryReadError) Unwrap() error { return e.cause }

// firstUseEnded reports whether the project has left first use: Highbay
// initialized it, or a change landed on it (hasLanding), counting a merge of
// the held build that Git shows before Highbay records it
// (observedHeldMerge). Until then each request designs under its own Start,
// even while an earlier request's proposal waits, builds or passes. The
// caller holds the card lock.
func (c *ControlPlane) firstUseEnded(ctx context.Context) (bool, error) {
	_, initialized, err := c.readWorkspaceRecord()
	if err != nil || initialized {
		return initialized, err
	}
	builds, err := c.cards.loadProjectBuilds()
	if err != nil {
		return false, &buildHistoryReadError{cause: err}
	}
	if builds.hasLanding() {
		return true, nil
	}
	merge, err := c.observedHeldMerge(ctx, builds)
	if errors.Is(err, errBuildRunsUnreadable) {
		// This build stays open until its verification history can be read.
		return false, nil
	}
	return merge != nil, err
}

// requireFirstUseCheck admits a first-use repository check of the inspected
// checkout (insp, observed): the baseline, its rerun and restart, or the
// step after a check. Any check runs in first use. Once first use ended, a
// check runs only on the checkout of migrationRecovery, whose held feature
// waits for the new commit's checks. The caller holds the workspace and card
// locks.
func (c *ControlPlane) requireFirstUseCheck(
	ctx context.Context, insp repoclass.Inspection, observed adoptionTarget,
) error {
	established, err := c.firstUseEnded(ctx)
	if err != nil || !established {
		return err
	}
	if _, recovers, err := c.migrationRecovery(insp, observed); err != nil || recovers {
		return err
	}
	return genhighbay.MakeUnprocessable(errors.New(establishedWorkspaceRefusal))
}

// requireFirstUseRequest admits the first-use admission of the request
// changeID on the inspected checkout (insp, observed): a new or saved
// request's scope, its dependency or design check retry, or a standalone
// migration. Any request is admitted in first use. Once first use ended,
// only the feature migrationRecovery holds is admitted, on that
// migration's checkout. A new request, another saved request or a new
// migration is refused. The caller holds the workspace and card locks.
func (c *ControlPlane) requireFirstUseRequest(
	ctx context.Context, insp repoclass.Inspection, observed adoptionTarget, changeID string,
) error {
	established, err := c.firstUseEnded(ctx)
	if err != nil || !established {
		return err
	}
	start, recovers, err := c.migrationRecovery(insp, observed)
	if err != nil {
		return err
	}
	if recovers && start.feature.ChangeID == changeID {
		return nil
	}
	return genhighbay.MakeUnprocessable(errors.New(establishedWorkspaceRefusal))
}

// readWorkspaceAdoption returns first-use readiness and the selected baseline
// outcome, with the checkout it inspected, or once first use ended only that
// fact.
func (c *ControlPlane) readWorkspaceAdoption(ctx context.Context) (adoptionReading, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.RLock()
	established, err := c.firstUseEnded(ctx)
	c.mu.RUnlock()
	if err != nil || established {
		return adoptionReading{established: established}, err
	}
	insp, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return adoptionReading{}, err
	}
	return c.inspectedWorkspaceAdoption(insp, target)
}

// readUnlandedAdoption reads first-use checks without looking for a build
// landing. GetWorkspace already looked, and a fresh Build recovering an
// unreadable history cannot use it to prove a landing. Initialization still
// ends first use in either case.
func (c *ControlPlane) readUnlandedAdoption(ctx context.Context) (adoptionReading, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.RLock()
	_, initialized, err := c.readWorkspaceRecord()
	c.mu.RUnlock()
	if err != nil || initialized {
		return adoptionReading{established: initialized}, err
	}
	insp, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return adoptionReading{}, err
	}
	return c.inspectedWorkspaceAdoption(insp, target)
}

// inspectFirstUseRepository reads the checkout before the caller locks the
// saved checks and requests. An established workspace needs no inspection.
// The caller holds the workspace read lock across inspection and use.
func (c *ControlPlane) inspectFirstUseRepository(ctx context.Context) (repoclass.Inspection, adoptionTarget, error) {
	c.mu.RLock()
	established, err := c.firstUseEnded(ctx)
	c.mu.RUnlock()
	if err != nil || established {
		return repoclass.Inspection{}, adoptionTarget{}, err
	}
	return c.inspectAdoption(ctx)
}

// requireOwnStart refuses to save a new design for brief at first use unless
// the request's own Start covers the checkout in reading (authorizedOn).
// Another request's Start on that checkout lets drafts read it
// (startCoversCheckout) but never stands in for this request's: a request the
// Architect began, or a Change Card whose checkout moved, waits for the person
// to start it on the current commit, as its page offers. ProposeChange and a
// ReviseChange that carries a new draft ask it; an established project has
// no first-use reading and passes.
//
// A new project (write_request) has no checkout for a Start to cover and runs
// no project code: get_brief gives the Architect init_project, which ends
// first use, and the person's page offers no Start. A request there that
// nobody started, planned or saved passes. One that carries a Start or a plan
// (Delivery), or that the person only saved, still needs its own Start here,
// so a Start on another checkout never covers the new project.
func (c *ControlPlane) requireOwnStart(brief briefRecord, reading adoptionReading) error {
	if reading.adoption == nil || c.authorizedOn(brief, reading.migration, reading.checkout) {
		return nil
	}
	if reading.adoption.NextAction == "write_request" && brief.Delivery == nil && !brief.savedOnly() {
		return nil
	}
	return genhighbay.MakeConflict(errors.New(
		"the person has not started this request on the current commit, and another request's Start does not cover it; " +
			"wait until they start it in Highbay",
	))
}
