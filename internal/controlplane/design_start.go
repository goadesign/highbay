// This file owns when Highbay may run a first-use project's design code: only
// on a checkout that a saved request's Start covers. The draft operations and
// the readers of the committed design ask it before running anything. It
// decides from saved requests and a reading of the checkout's files and Git,
// never by preparing or running the design.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane/internal/records"
)

// draftWorkspace identifies the bound workspace and, during first use, the
// exact project commit the person started. An established workspace has no
// first-use approval because its draft follows its own project history.
type draftWorkspace struct {
	directory string
	device    uint64
	inode     uint64
	started   string
}

// currentDraftWorkspace binds draft access to the workspace inspected for the
// person's Start. Draft reads and writes use that directory identity even if
// Discover changes the bound workspace while the operation is preparing.
func (c *ControlPlane) currentDraftWorkspace(ctx context.Context) (draftWorkspace, error) {
	dir, dev, ino := c.currentWorkspaceTarget()
	checkout, firstUse, err := c.requireDraftCheckout(ctx)
	if err != nil {
		return draftWorkspace{}, err
	}
	workspace := draftWorkspace{directory: dir, device: dev, inode: ino}
	if firstUse {
		if checkout.Directory != dir || checkout.Device != dev || checkout.Inode != ino {
			return draftWorkspace{}, genhighbay.MakeConflict(errors.New(
				"the workspace changed while checking where design started; try the draft operation again",
			))
		}
		workspace.started = string(checkout.Commit)
	}
	return workspace, nil
}

// requireDraftCheckout is the gate of the two draft operations, refresh_story
// and update_draft. In a workspace with no first-use setup it reports
// firstUse false, and the draft keeps its own commit rules. At first use it
// inspects the checkout and returns it once setup is finished and a saved
// request's Start covers it (startCoversCheckout): the draft then reads the
// project at checkout.Commit rather than reading HEAD again. Otherwise it
// refuses with the Architect's next step (draftNotStarted). The result is a
// snapshot: a later Start or a move of the checkout can change the answer,
// so the draft records the commit it read. The caller holds none of the
// workspace, draft and card locks.
func (c *ControlPlane) requireDraftCheckout(
	ctx context.Context,
) (checkout adoptionTarget, firstUse bool, err error) {
	defer func() {
		var history *buildHistoryReadError
		switch {
		case errors.Is(err, records.ErrClosed):
			err = genhighbay.MakeUnavailable(errors.New("the control plane is shutting down"))
		case errors.As(err, &history):
			err = refuseDesignWithoutHistory(ctx, history.cause)
		}
	}()
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	insp, target, err := c.inspectFirstUseRepository(ctx)
	if err != nil {
		return adoptionTarget{}, false, err
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	reading, err := c.currentInspectedAdoption(insp, target)
	if err != nil || reading.adoption == nil {
		return adoptionTarget{}, false, err
	}
	ready := adoptionReady(reading.adoption)
	if ready {
		covered, err := c.startCoversCheckout(reading.checkout)
		if err != nil {
			return adoptionTarget{}, false, err
		}
		if covered {
			return reading.checkout, true, nil
		}
	}
	return adoptionTarget{}, false, c.draftNotStarted(ready)
}

// draftNotStarted is the draft operations' refusal before a first-use
// checkout's project checks pass under a saved request's Start (ready says
// they passed). Only the Architect calls those operations, and the person
// owns the Start and setup, so the refusal names the Architect's own next
// step. With a saved request, get_brief reports what that change waits for,
// and reading it records that the Architect was told to wait, so Highbay
// tells the Architect when the change can continue. With none, the person
// has a request to start first. The caller holds the card lock.
func (c *ControlPlane) draftNotStarted(ready bool) error {
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, nil, nil)
	if err != nil {
		return err
	}
	if len(briefs.pending) == 0 {
		return genhighbay.MakeUnprocessable(errors.New(
			"design has not started on this commit: the person starts a request, or a migration, on this " +
				"commit in Highbay. Until then, plan from the committed files",
		))
	}
	reason := "its project checks have not passed"
	if ready {
		reason = "the person has not started a request, or a migration, on it"
	}
	return genhighbay.MakeUnprocessable(fmt.Errorf(
		"design has not started on this commit: %s. Call get_brief for the change you are designing "+
			"and follow its next_action", reason,
	))
}

// startCoversCheckout reports whether a saved request's Start covers
// checkout (authorizedOn), including the request the active migration
// framed. It is the one test that lets Highbay run a first-use project's
// design code. It reads every saved request, proposed ones included: a
// request keeps its Start after it becomes a change, and first use lasts
// until a change lands (firstUseEnded). The caller holds the card lock.
func (c *ControlPlane) startCoversCheckout(checkout adoptionTarget) (bool, error) {
	active, err := c.loadActiveMigration()
	if err != nil {
		return false, err
	}
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, nil, nil)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(briefs.pending, func(brief briefRecord) bool {
		return c.authorizedOn(brief, active, checkout)
	}), nil
}

// headDesignRuns reports whether a reader of the committed design may run the
// design at commit, the repository HEAD it read: always in a workspace with
// no first-use setup, and at first use only when the checkout Highbay
// inspects is still commit and a saved request's Start covers it. Opening,
// restoring or reloading Current design, and the Architect's design reads
// while it plans, therefore run nothing before the person's Start. It
// inspects files and Git only. The caller may hold the init gate shared, and
// holds neither the workspace nor the card lock.
func (c *ControlPlane) headDesignRuns(ctx context.Context, commit string) (bool, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	insp, target, err := c.inspectFirstUseRepository(ctx)
	if err != nil || insp.Class == "" {
		return err == nil, err
	}
	if string(target.Commit) != commit {
		return false, nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.startCoversCheckout(target)
}
