package controlplane

import (
	"context"
	"errors"
	"slices"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// The user starts and stops a result on the views page. Both use the one live
// target that the Builder's tools use, and differ only in what they may
// discard: a Builder may replace its own drafts, while the user loses only the
// changed prompt wording the page showed.

type (
	// draftDiscard decides whether a start or a stop may discard the drafts
	// the bound target has in force, returning the refusal when it may not.
	// It runs while bindMu is held, so no draft can be accepted meanwhile.
	draftDiscard func(drafts map[liveDraftKey]liveDraft) error
)

const (
	// msgWordingChanged tells the user why a start or a stop did nothing. The
	// page asks again with the current list when it can read one.
	msgWordingChanged = "Prompt wording changed, so nothing was stopped. Try again."
	// msgDraftNotSent answers a draft whose target was stopped or replaced
	// while it waited for an earlier draft.
	msgDraftNotSent = "the live target stopped before this text was sent to it, so nothing changed; call get_live_target before sending it again"
	// msgDraftLost answers a draft whose target was stopped or replaced while
	// it applied the text.
	msgDraftLost = "the live target stopped while this text was being applied, so the text is not in force; call get_live_target before sending it again"
)

// StartResult starts a result for the user on the views page. It refuses with
// prompt_wording_changed, leaving the running app and its drafts as they are,
// when that app has wording the user did not agree to lose.
func (c *ControlPlane) StartResult(
	ctx context.Context, p *genhighbay.StartResultPayload,
) (*genhighbay.LiveTargetRecord, error) {
	return c.startLive(ctx, p.ChangeID, p.CandidateCommit, discardReviewed(p.DiscardPrompts))
}

// StopResult stops the running result for the user on the views page, with the
// same protection as StartResult.
func (c *ControlPlane) StopResult(
	ctx context.Context, p *genhighbay.StopResultPayload,
) (*genhighbay.StopLiveTargetResult, error) {
	return c.stopLive(ctx, p.CandidateCommit, discardReviewed(p.DiscardPrompts))
}

// discardAnyDraft lets the Builder's start and stop discard every draft.
func discardAnyDraft(map[liveDraftKey]liveDraft) error {
	return nil
}

// discardReviewed allows discarding drafts only when reviewed lists each of
// them at the version in force.
func discardReviewed(reviewed []*genhighbay.PromptVersion) draftDiscard {
	return func(drafts map[liveDraftKey]liveDraft) error {
		for key, draft := range drafts {
			seen := slices.ContainsFunc(reviewed, func(prompt *genhighbay.PromptVersion) bool {
				service := ""
				if prompt.ServiceKey != nil {
					service = *prompt.ServiceKey
				}
				return key == liveDraftKey{serviceKey: service, promptID: prompt.PromptID} &&
					draft.version == prompt.Version
			})
			if !seen {
				return genhighbay.MakePromptWordingChanged(errors.New(msgWordingChanged))
			}
		}
		return nil
	}
}

// unbindLocked stops sending drafts to the bound target, unless discard
// refuses to lose one it has in force. The check and the unbinding share
// bindMu with recordDraft, so every draft is either part of the check or
// refused as ended: none is accepted and then lost. c.liveMu must be held.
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

// recordDraft keeps, on lt while it is still the bound target, the version
// now in force for (serviceKey, promptID), replacing an earlier entry only
// when the version changed: the same version keeps its first acceptance
// time, so the entry, the page and the change list's version agree. It reports
// false for a draft answered after its target was stopped or replaced: its
// text ended with that target.
func (c *ControlPlane) recordDraft(lt *liveTarget, serviceKey, promptID, version string) bool {
	c.bindMu.Lock()
	defer c.bindMu.Unlock()
	if c.bound != lt {
		return false
	}
	key := liveDraftKey{serviceKey: serviceKey, promptID: promptID}
	if earlier, ok := lt.drafts[key]; !ok || earlier.version != version {
		lt.drafts[key] = liveDraft{version: version, acceptedAt: time.Now()}
	}
	return true
}

// isBound reports whether draft_override still sends to lt.
func (c *ControlPlane) isBound(lt *liveTarget) bool {
	c.bindMu.RLock()
	defer c.bindMu.RUnlock()
	return c.bound == lt
}
