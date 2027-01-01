package controlplane

import (
	"errors"
	"time"

	"goa.design/goa-ai/runtime/agent/prompt"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genprompts "github.com/goadesign/highbay/internal/targetprompt/gen/prompts"
)

// draftLive sends one prompt draft to the live target. This file lists that
// draft around the call, so that a start or a stop always knows which wording
// the app may use, and words the outcomes that change nothing or are unknown.

const (
	// msgDraftNotSent answers a draft whose target was stopped or replaced
	// while it waited for an earlier draft.
	msgDraftNotSent = "the live target stopped before this text was sent to it, so nothing changed; call get_live_target before sending it again"
	// msgDraftLost answers a draft whose target was stopped or replaced while
	// it applied the text.
	msgDraftLost = "the live target stopped while this text was being applied, so the text is not in force; call get_live_target before sending it again"
)

// beginDraft lists template as the newest wording of key before it is sent, and
// returns the entry it replaces, which is zero for a prompt's first draft. It
// reports false once lt is stopped or replaced: nothing may be sent then. Text
// that is already listed keeps its entry, because sending it again changes
// nothing about what the user would lose.
func (c *ControlPlane) beginDraft(
	lt *liveTarget, key liveDraftKey, template string,
) (liveDraft, bool) {
	c.bindMu.Lock()
	defer c.bindMu.Unlock()
	if c.bound != lt {
		return liveDraft{}, false
	}
	earlier := lt.drafts[key]
	if version := prompt.VersionFromTemplate(template); version != earlier.version {
		lt.drafts[key] = liveDraft{version: version, sentAt: time.Now()}
	}
	return earlier, true
}

// restoreDraft puts back the entry that beginDraft replaced, after the target
// refused the text.
func (c *ControlPlane) restoreDraft(lt *liveTarget, key liveDraftKey, earlier liveDraft) {
	c.bindMu.Lock()
	defer c.bindMu.Unlock()
	if earlier.version == "" {
		delete(lt.drafts, key)
		return
	}
	lt.drafts[key] = earlier
}

// confirmDraft records that the target uses the text it returned version for.
// A version that was listed before keeps the time it was first sent. It reports
// false for a draft answered after its target was stopped or replaced: its text
// ended with that target.
func (c *ControlPlane) confirmDraft(
	lt *liveTarget, key liveDraftKey, earlier liveDraft, version string,
) bool {
	c.bindMu.Lock()
	defer c.bindMu.Unlock()
	if c.bound != lt {
		return false
	}
	draft := lt.drafts[key]
	if version == earlier.version {
		draft = earlier
	}
	draft.version, draft.confirmed = version, true
	lt.drafts[key] = draft
	return true
}

// liveDraftRejection maps an answer that the target refused the text, and so
// changed nothing, to draft_override's error, or returns nil for any other
// failure. The explanations are fixed, because the target's own messages are
// untrusted.
func liveDraftRejection(err error) error {
	var unauthorized genprompts.Unauthorized
	var serviceErr *goa.ServiceError
	switch {
	case errors.As(err, &unauthorized):
		return genhighbay.MakeTargetRejectedCredential(errors.New("the live target rejected this server's key; nothing changed. Start it again with start_live_target"))
	case errors.As(err, &serviceErr) && serviceErr.Name == "unknown_prompt":
		return genhighbay.MakePromptNotFound(errors.New("the live target has no prompt with this ID; nothing changed"))
	case errors.As(err, &serviceErr) && serviceErr.Name == "invalid_prompt":
		return genhighbay.MakeInvalidPrompt(errors.New("the live target rejected the template because it does not render with the prompt's registered spec; nothing changed"))
	default:
		return nil
	}
}

// liveDraftUnconfirmed is draft_override's error for an update whose outcome
// was lost, so lt may or may not use its text.
func liveDraftUnconfirmed(lt *liveTarget) error {
	select {
	case <-lt.proc.Done():
		return genhighbay.MakeLiveTargetEnded(errors.New("the live target stopped during the update, so it may or may not have applied it; start it again with start_live_target"))
	default:
	}
	return genhighbay.MakeUpdateNotConfirmed(errors.New("the live target did not confirm the update, so it may or may not have applied it; keep the draft and send it again"))
}
