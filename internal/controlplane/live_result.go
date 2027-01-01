package controlplane

import (
	"context"
	"errors"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// The user starts and stops a result on the views page. Both use the one live
// target that the Builder's tools use, and differ in what they may start and
// discard: a Builder may start any commit and replace its own drafts, while
// the user starts the open build's current result and loses only the changed
// prompt wording the page showed.

type (
	// draftDiscard decides whether a start or a stop may discard the drafts
	// sent to the bound target, returning the refusal when it may not. It runs
	// while bindMu is held, so no draft can be sent or accepted meanwhile.
	draftDiscard func(drafts map[liveDraftKey]liveDraft) error
)

const (
	// msgWordingChanged tells the user why a start or a stop did nothing. The
	// page asks again with the current list when it can read one.
	msgWordingChanged = "Prompt wording changed, so nothing was stopped. Try again."
	// msgResultEarlier and msgResultEnded tell the user why a result can't be
	// started. The page gives the same reasons in place of its Start button.
	msgResultEarlier = "This result is from an earlier version of the build, so it can't be started."
	msgResultEnded   = "This build has ended, so this result can't be started."
)

// StartResult starts the open build's current result for the user on the views
// page. It leaves the running app and its drafts as they are when the build has
// moved on or ended, or when that app has wording the user did not agree to
// lose (prompt_wording_changed). The build is checked before the start compiles
// anything, and again once it is this start's turn.
func (c *ControlPlane) StartResult(
	ctx context.Context, p *genhighbay.StartResultPayload,
) (*genhighbay.LiveTargetRecord, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	admit := func() error { return c.checkCurrentResult(principal, p.ChangeID, p.CandidateCommit) }
	c.mu.RLock()
	err := admit()
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	return c.startLive(ctx, p.ChangeID, p.CandidateCommit, admit, discardReviewed(p.DiscardPrompts))
}

// StopResult stops the running result for the user on the views page, with the
// same protection as StartResult.
func (c *ControlPlane) StopResult(
	ctx context.Context, p *genhighbay.StopResultPayload,
) (*genhighbay.StopLiveTargetResult, error) {
	return c.stopLive(ctx, p.CandidateCommit, discardReviewed(p.DiscardPrompts))
}

// startAnyCommit lets the Builder start a commit that isn't assembled yet.
func startAnyCommit() error {
	return nil
}

// checkCurrentResult refuses a commit that the open build of the owner's
// change does not hold as its current candidate. Callers hold c.mu.
func (c *ControlPlane) checkCurrentResult(principal Principal, changeID, commit string) error {
	if _, err := c.confirmedCard(principal, changeID); err != nil {
		return err
	}
	build, found, err := c.cards.loadOpenBuild()
	if err != nil {
		return err
	}
	active, err := c.activeBuildFound(build, found)
	switch {
	case err != nil:
		return err
	case !active || build.ChangeID != changeID:
		return genhighbay.MakeConflict(errors.New(msgResultEnded))
	case build.currentCandidate() != commit:
		return genhighbay.MakeConflict(errors.New(msgResultEarlier))
	}
	return nil
}

// discardAnyDraft lets the Builder's start and stop discard every draft.
func discardAnyDraft(map[liveDraftKey]liveDraft) error {
	return nil
}

// discardReviewed allows discarding drafts only when reviewed lists each of
// them at the version last sent, confirmed or not. So the user can also stop
// an app that no longer answers.
func discardReviewed(reviewed []*genhighbay.PromptVersion) draftDiscard {
	return func(drafts map[liveDraftKey]liveDraft) error {
		for key, draft := range drafts {
			seen := slices.ContainsFunc(reviewed, func(listed *genhighbay.PromptVersion) bool {
				service := ""
				if listed.ServiceKey != nil {
					service = *listed.ServiceKey
				}
				return key == liveDraftKey{serviceKey: service, promptID: listed.PromptID} &&
					draft.version == listed.Version
			})
			if !seen {
				return genhighbay.MakePromptWordingChanged(errors.New(msgWordingChanged))
			}
		}
		return nil
	}
}

// unbindLocked stops sending drafts to the bound target, unless discard
// refuses to lose one. The check and the unbinding share bindMu with
// beginDraft, so every draft is either part of the check or never sent.
// c.liveMu must be held.
func (c *ControlPlane) unbindLocked(discard draftDiscard) error {
	c.bindMu.Lock()
	defer c.bindMu.Unlock()
	if c.bound == nil {
		return nil
	}
	if err := discard(c.bound.drafts); err != nil {
		return err
	}
	c.bound = nil
	return nil
}
