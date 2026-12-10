// This file gives agent work operations their browser-visible activity labels.
package controlplane

import (
	"slices"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

type (
	// operationActivity records a work step before the endpoint starts it and
	// returns its completion callback. Polling and browsing have no step.
	operationActivity func(Principal, string, any) func(result any, accepted bool)

	// roleDesignActivityTag records whether an authenticated Architect or Skeptic
	// operation represents pre-agreement design work so settled-change retirement
	// filters on typed producer phase instead of presentation strings.
	roleDesignActivityTag struct {
		changeID string
		isDesign bool
		at       time.Time
		pending  bool
		previous *roleDesignActivityTag
	}
)

// WaitingForBuilderAssignment is the in-flight activity for a Builder waiting
// for changes to a version of its assignment list.
const WaitingForBuilderAssignment = "Waiting for an assignment"

// beginOperationActivity reads the worker's build from its owner before the
// endpoint starts. It leaves long operations visible while they are running.
// An operation refusal restores prior work without changing a newer step.
func (c *ControlPlane) beginOperationActivity(
	principal Principal, name string, req any,
) func(result any, accepted bool) {
	if principal.ID != c.team.Owner {
		return nil
	}
	switch principal.Kind {
	case CallerGuide, CallerSkeptic, CallerBuilder, CallerTestWriter:
	default:
		return nil
	}
	changeID, step, isDesign := agentWorkStep(name, req)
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
	finish := c.team.Service.RecordRoleActivity(string(principal.Kind), principal.CallerID, changeID, step, build)
	if finish == nil {
		return nil
	}
	var finishTag func(accepted bool, savedChangeID string)
	if principal.Kind == CallerGuide || principal.Kind == CallerSkeptic {
		finishTag = c.beginDesignActivityTag(string(principal.Kind), principal.CallerID, changeID, isDesign)
	}
	return func(result any, accepted bool) {
		var savedChangeID, completedActivity string
		if accepted {
			switch name {
			case "propose_change":
				savedChangeID = result.(*genhighbay.ChangeCard).ChangeID
			case "record_brief_outcomes":
				completedActivity = "Drafting the proposal"
			}
		}
		// The wait ends when the call returns. Restore the Builder's previous
		// work step even if the wait returned a successful response.
		ok := accepted && step != WaitingForBuilderAssignment
		finish(ok, savedChangeID, completedActivity)
		if finishTag != nil {
			finishTag(ok, savedChangeID)
		}
	}
}

// agentWorkStep names recognized operations and classifies whether each belongs
// to pre-agreement design work (isDesign=true) vs post-agreement delivery or
// verification. A new proposal has no saved change yet. For a worker an empty
// ID selects its current owned build.
func agentWorkStep(name string, req any) (changeID, step string, isDesign bool) {
	switch name {
	case "get_brief":
		return req.(*genhighbay.GetBriefPayload).ChangeID, "Reading the brief", true
	case "record_brief_outcomes":
		return req.(*genhighbay.RecordBriefOutcomesPayload).ChangeID, "Defining outcomes", true
	case "init_project":
		return "", "Preparing the project", false
	case "update_draft":
		return "", "Updating the design draft", false
	case "refresh_story":
		return "", "Evaluating planned behavior", false
	case "propose_change":
		return "", "Preparing the proposal", true
	case "revise_change":
		return req.(*genhighbay.ReviseChangePayload).ChangeID, "Revising the proposal", true
	case "get_builder_assignment":
		return req.(*genhighbay.GetBuilderAssignmentPayload).ChangeID, "Implementing the change", false
	case "wait_for_builder_assignment":
		if version := req.(*genhighbay.WaitForBuilderAssignmentPayload).SinceVersion; version != nil && *version != "" {
			return "", WaitingForBuilderAssignment, false
		}
	case "generate_code":
		return "", "Generating code", false
	case "check_project":
		return "", "Checking the code", false
	case "update_dependencies":
		return "", "Updating dependencies", false
	case "start_live_target":
		return req.(*genhighbay.StartLiveTargetPayload).ChangeID, "Trying prompts", false
	case "verify_change":
		return req.(*genhighbay.VerifyChangePayload).ChangeID, "Verifying the change", false
	case "get_test_writer_assignment":
		return req.(*genhighbay.GetTestWriterAssignmentPayload).ChangeID, "Writing tests", false
	case "report_tests_finished":
		return req.(*genhighbay.ReportTestsFinishedPayload).ChangeID, "Submitting tests", false
	case "submit_design_review":
		return req.(*genhighbay.SubmitDesignReviewPayload).ChangeID, "Submitting design review", true
	}
	return "", "", false
}

// roleActivityKey mirrors teamObservation's per-caller activity map key.
func roleActivityKey(role, callerID string) string {
	if callerID != "" {
		return role + ":" + callerID
	}
	return role
}

// beginDesignActivityTag tracks an in-flight Architect or Skeptic operation's
// phase and restores the prior tag if the operation is refused.
func (c *ControlPlane) beginDesignActivityTag(
	role, callerID, changeID string, isDesign bool,
) func(accepted bool, savedChangeID string) {
	key := roleActivityKey(role, callerID)
	c.designWorkMu.Lock()
	previous := c.roleDesignActivity[key]
	if previous != nil && previous.pending {
		previous = previous.previous
	}
	tag := &roleDesignActivityTag{
		changeID: changeID,
		isDesign: isDesign,
		at:       time.Now().UTC(),
		pending:  true,
		previous: previous,
	}
	if c.roleDesignActivity == nil {
		c.roleDesignActivity = make(map[string]*roleDesignActivityTag)
	}
	c.roleDesignActivity[key] = tag
	c.designWorkMu.Unlock()
	return func(accepted bool, savedChangeID string) {
		c.designWorkMu.Lock()
		defer c.designWorkMu.Unlock()
		if c.roleDesignActivity[key] != tag {
			return
		}
		if accepted {
			next := *tag
			next.pending, next.previous = false, nil
			next.at = time.Now().UTC()
			if savedChangeID != "" {
				next.changeID = savedChangeID
			}
			c.roleDesignActivity[key] = &next
		} else if tag.previous != nil {
			c.roleDesignActivity[key] = tag.previous
		} else {
			delete(c.roleDesignActivity, key)
		}
	}
}

// lookupDesignActivityTag returns the active phase tag for role/handle, if any.
func (c *ControlPlane) lookupDesignActivityTag(role, handle string) *roleDesignActivityTag {
	c.designWorkMu.RLock()
	defer c.designWorkMu.RUnlock()
	if tag := c.roleDesignActivity[roleActivityKey(role, handle)]; tag != nil {
		return tag
	}
	return c.roleDesignActivity[role]
}
