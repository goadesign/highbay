// This file gives agent work operations their browser-visible activity labels.
package controlplane

import (
	"context"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// WaitingForAssignment is the in-flight step of a Builder's or the Tester's
// assignment read. The read waits for work, and Highbay may prepare the
// Tester's tests inside it, so the Team owner shows the role waiting, never
// working, while the call is pending.
const WaitingForAssignment = "Waiting for an assignment"

type (
	// operationActivity records a work step before the endpoint starts it and
	// returns its completion callback. Polling and browsing have no step.
	operationActivity func(context.Context, Principal, string, any) func(result any, accepted bool)
	// RoleStepEnd says what a finished operation leaves as the role's current
	// work step: the step from before it, its own or a named next step, or
	// none when no step Highbay knows describes the agent's next work.
	// The Team owner applies it through RecordRoleActivity's callback.
	RoleStepEnd uint8
)

const (
	// RoleStepRestore ends a refused operation: the role shows what it would
	// have shown had the operation never run, its newest remaining call or
	// its last accepted result.
	RoleStepRestore RoleStepEnd = iota
	// RoleStepRetain ends an accepted operation whose agent works on: the
	// role keeps the operation's step, or the next step named with it.
	RoleStepRetain
	// RoleStepClear ends an accepted operation whose result asks the agent
	// to wait, or a Tester's assignment read, whose result does not show
	// what the Tester does next: the role shows no Highbay step until its
	// next operation.
	RoleStepClear
)

// beginOperationActivity reads the worker's build from its owner before the
// endpoint starts. It leaves long operations visible while they are running.
// An operation refusal restores prior work without changing a newer step. An
// Architect operation whose result tells the Architect to wait, and every
// accepted Tester assignment read, clear the step, so the terminal's later
// work is never shown as that operation.
func (c *ControlPlane) beginOperationActivity(
	ctx context.Context, principal Principal, name string, req any,
) func(result any, accepted bool) {
	if principal.ID != c.team.Owner {
		return nil
	}
	switch principal.Kind {
	case CallerGuide, CallerSkeptic, CallerBuilder, CallerTestWriter:
	default:
		return nil
	}
	changeID, step := agentWorkStep(name, req)
	if step == "" {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	var build *BuildIdentity
	if principal.Kind == CallerGuide || principal.Kind == CallerSkeptic {
		if changeID != "" {
			if _, err := c.ownedCard(principal, changeID); err == nil {
				if name == "get_brief" {
					step = "Reviewing the request"
				}
			} else {
				brief, found, briefErr := c.cards.loadBrief(changeID)
				if briefErr != nil || !found || brief.Owner != principal.ID {
					return nil
				}
			}
		}
	} else {
		saved, found, err := c.cards.loadOpenBuild()
		if err != nil || !found || changeID != "" && !slices.Contains(openBuildChangeIDs(saved), changeID) {
			return nil
		}
		active, err := c.activeBuildFound(saved, found)
		if err != nil || !active || !c.usableBuild(saved) {
			return nil
		}
		if changeID == "" {
			changeID = saved.ChangeID
		}
		build = &BuildIdentity{ChangeID: saved.ChangeID, StartedAt: saved.StartedAt}
	}
	finish := c.team.Service.RecordRoleActivity(ctx, principal, changeID, step, build)
	if finish == nil {
		return nil
	}
	return func(result any, accepted bool) {
		end, savedChangeID, completedActivity := RoleStepRestore, "", ""
		if accepted {
			end = RoleStepRetain
			switch name {
			case "propose_change":
				// A successful save always belongs to the submitted request,
				// even when Highbay could not reopen the card afterwards.
				savedChangeID = req.(*genhighbay.ProposeChangePayload).ChangeID
			case "begin_change", "begin_migration_change", "get_brief":
				var brief *genhighbay.ArchitectBrief
				if name == "get_brief" {
					brief = result.(*genhighbay.ArchitectBrief)
				} else {
					request := result.(*genhighbay.BegunChange).Request
					if saved, ok := request.AsSavedOnly(); ok {
						// The Architect still needs to open this request.
						savedChangeID = saved.GetBrief.ChangeID
						break
					}
					brief, _ = request.AsOpened()
					savedChangeID = brief.ChangeID
				}
				// A result that tells the Architect to wait hands the next action
				// to the person or Highbay, so the read is no longer its work. A
				// Skeptic's read stays its own work.
				if principal.Kind == CallerGuide && architectToldToWait(brief.NextAction) {
					end = RoleStepClear
				}
			case "record_brief_outcomes", "address_brief_correction":
				next := result.(*genhighbay.BriefDirectionStatus).NextAction
				switch kind := next.Action.Kind(); {
				case architectToldToWait(next):
					end = RoleStepClear
				case kind == genhighbay.BriefNextActionKindReadyToDraft || kind == genhighbay.BriefNextActionKindContinueDesign:
					completedActivity = "Drafting the proposal"
				}
			case "get_test_writer_assignment":
				// A Tester read ends its wait whatever it returns. Material for
				// the tests does not show that the Tester writes them, so the
				// Tester's next operation or progress report says what it does.
				end = RoleStepClear
			case "get_builder_assignment":
				// A Builder read without actionable material restores the previous step.
				outcome := result.(*genhighbay.BuilderAssignmentOutcome)
				if assignment := builderOutcomeAssignment(outcome); assignment == nil || assignment.ChangeID != changeID {
					end = RoleStepRestore
				} else {
					completedActivity = "Implementing the change"
				}
			}
		}
		finish(end, savedChangeID, completedActivity)
	}
}

// agentWorkStep names recognized operations. A new proposal has no saved
// change yet. For a worker an empty ID selects its current owned build.
func agentWorkStep(name string, req any) (changeID, step string) {
	switch name {
	case "begin_change", "begin_migration_change":
		return "", "Reading the brief"
	case "get_brief":
		return req.(*genhighbay.GetBriefPayload).ChangeID, "Reading the brief"
	case "record_brief_outcomes":
		return req.(*genhighbay.RecordBriefOutcomesPayload).ChangeID, "Defining outcomes"
	case "address_brief_correction":
		return req.(*genhighbay.AddressBriefCorrectionPayload).ChangeID, "Answering the correction"
	case "init_project":
		return "", "Preparing the project"
	case "update_draft":
		return "", "Updating the design draft"
	case "refresh_story":
		return "", "Evaluating planned behavior"
	case "refresh_drawing_review":
		return req.(*genhighbay.RefreshDrawingReviewPayload).ChangeID, "Checking the drawing review"
	case "propose_change":
		return "", "Preparing the proposal"
	case "revise_change":
		return req.(*genhighbay.ReviseChangePayload).ChangeID, "Revising the proposal"
	case "get_builder_assignment", "get_test_writer_assignment":
		return "", WaitingForAssignment
	case "generate_code":
		return "", "Generating code"
	case "check_project":
		return "", "Checking the code"
	case "update_dependencies":
		return "", "Updating dependencies"
	case "start_live_target":
		return req.(*genhighbay.StartLiveTargetPayload).ChangeID, "Trying prompts"
	case "verify_change":
		return req.(*genhighbay.VerifyChangePayload).ChangeID, "Verifying the change"
	case "report_tests_finished":
		return req.(*genhighbay.ReportTestsFinishedPayload).ChangeID, "Submitting tests"
	case "submit_design_review":
		return req.(*genhighbay.SubmitDesignReviewPayload).ChangeID, "Submitting design review"
	}
	return "", ""
}
