package controlplane

import (
	"context"
	"errors"
	"slices"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// The user starts and stops a result on the views page. Both use the one live
// target that the Builder's tools use, and differ in what they start and
// discard: a Builder starts any commit with its build's current tests and
// approved startup, and replaces its own drafts, while the user starts a result
// exactly as its check ran it and loses only the changed prompt wording the
// page showed.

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
	// msgOtherResultRuns refuses to stop an app that replaced the one the user
	// saw. It names no commit, because both can run the same one.
	msgOtherResultRuns = "Another result is running now, so nothing was stopped."
	// msgResultNotPassed refuses a run that has nothing to try: it still runs,
	// failed, or ended without a report.
	msgResultNotPassed = "Only a result that passed can be started."
	// msgResultUnproved refuses a saved check that is incomplete or whose
	// report describes other code.
	msgResultUnproved = "This result’s saved check doesn’t show that this code passed, so Highbay can’t start it."
	// msgResultCommitMissing and msgResultUnread tell the user why Highbay
	// can't run what the result's check ran.
	msgResultCommitMissing = "This result’s commit is no longer in your repository, so Highbay can’t start it."
	msgResultUnread        = "Highbay couldn’t read this result’s commit in your repository, so it didn’t start the app. Try again."
)

// StartResult starts the result of one passed check for the user on the views
// page, whether or not its build has moved on or ended. It leaves the running
// app and its drafts as they are when it refuses, including when that app has
// wording the user did not agree to lose (prompt_wording_changed).
func (c *ControlPlane) StartResult(
	ctx context.Context, p *genhighbay.StartResultPayload,
) (*genhighbay.LiveTargetRecord, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	prepare := func(ctx context.Context) (verify.Plan, error) { return c.checkedResult(ctx, principal, p.RunID) }
	return c.startLive(ctx, attribute.String("highbay.run_id", p.RunID), prepare, discardReviewed(p.DiscardPrompts))
}

// StopResult stops the running result for the user on the views page, with the
// same protection as StartResult.
func (c *ControlPlane) StopResult(
	ctx context.Context, p *genhighbay.StopResultPayload,
) (*genhighbay.StopLiveTargetResult, error) {
	return c.stopLive(ctx, func(_ string, appID genhighbay.LiveAppID) error {
		if appID == p.AppID {
			return nil
		}
		return genhighbay.MakeConflict(errors.New(msgOtherResultRuns))
	}, discardReviewed(p.DiscardPrompts))
}

// checkedResult returns the plan that runID's check passed, saved when Highbay
// accepted that check, so the app runs with the same commit, tests and base
// design. That plan also holds the service startup the user had approved by
// then, which names the reviewed files by content: a startup approved later
// belongs to other code. It refuses when the saved check doesn't prove that
// this plan passed, or when the repository no longer holds one of its commits.
func (c *ControlPlane) checkedResult(ctx context.Context, principal Principal, runID string) (verify.Plan, error) {
	span := trace.SpanFromContext(ctx)
	req, state, err := c.readOwnedVerificationRun(principal, runID, span)
	if err != nil {
		return verify.Plan{}, err
	}
	// Tests that the suite still lacks don't keep the user from trying what the
	// suite checked, so this reads the report and not Run.Passed.
	if state.Kind != verifyrun.StateCompleted || !state.Report.Passed {
		return verify.Plan{}, genhighbay.MakeConflict(errors.New(msgResultNotPassed))
	}
	plan := req.Plan
	type savedCommit struct{ repo, id string }
	commits := []savedCommit{{plan.CandidateRepo, plan.CandidateCommit}, {plan.SuiteRepo, plan.SuiteCommit}}
	// Only an operator's evaluator checks a commit without a base design.
	if plan.BaseCommit != "" || plan.Tests != verify.TestsEvaluator {
		commits = append(commits, savedCommit{plan.CandidateRepo, plan.BaseCommit})
	}
	unnamed := slices.ContainsFunc(commits, func(commit savedCommit) bool { return !verify.IsCommitID(commit.id) })
	if unnamed || plan.Tests.Check() != nil || !passedAsAccepted(req, state) {
		err := genhighbay.MakeConflict(errors.New(msgResultUnproved))
		span.RecordError(err)
		span.SetStatus(codes.Error, "match saved check")
		return verify.Plan{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	for _, commit := range commits {
		exists, err := commitExists(ctx, commit.repo, commit.id)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "read result commit")
			return verify.Plan{}, genhighbay.MakeLiveTargetUnavailable(errors.New(msgResultUnread))
		}
		if !exists {
			return verify.Plan{}, genhighbay.MakeConflict(errors.New(msgResultCommitMissing))
		}
	}
	return plan, nil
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
