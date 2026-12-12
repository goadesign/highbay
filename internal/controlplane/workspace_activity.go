// This file selects activity from the saved work and observed roles in one workspace read.
package controlplane

import (
	"cmp"
	"slices"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// activityWork records work and its source time while selecting each subject's current entry.
type activityWork struct {
	subject genhighbay.WorkspaceActivitySubject
	key     string
	work    *genhighbay.WorkspaceActivityWork
	at      time.Time
}

// selectWorkspaceActivity relates live role work to its exact saved subject.
// A report bound to an old build target cannot describe its successor.
func selectWorkspaceActivity(state *projectChanges, owner string, baselineChecking bool) []*genhighbay.WorkspaceActivity {
	project := genhighbay.NewWorkspaceActivitySubjectProject(&genhighbay.ProjectActivitySubject{})
	briefs := make(map[string]briefRecord, len(state.pendingBriefs))
	for _, brief := range state.pendingBriefs {
		briefs[brief.ChangeID] = brief
	}
	updates := make(map[string]*savedDesignUpdate)
	for _, record := range state.records {
		update := record.firstUnfinishedDesignUpdate()
		if workspaceActiveDesignUpdate(update) {
			updates[record.card.ChangeID] = update
		}
	}
	attention := make(map[string]string, len(state.terminalRequests))
	for _, request := range state.terminalRequests {
		attention[request.Handle] = request.Kind
	}
	var entries []activityWork
	for _, role := range state.workspaceTeam.Snapshot.Roles {
		facts := state.workspaceTeam.ObservedWork[role.Handle]
		work, changeID := selectAgentActivity(role, facts.LaunchTask, briefs, updates, attention[role.Handle])
		if work == nil {
			continue
		}
		subject, key := project, "project"
		if role.Role == "builder" || role.Role == "test_writer" {
			if state.target != nil && workerHasActiveTarget(facts, state.target.Target.ID, state.target.Paused) {
				subject = genhighbay.NewWorkspaceActivitySubjectBuild(facts.AssignedTarget)
				key = "build:" + string(facts.AssignedTarget)
			} else {
				// A terminal can start work before Highbay observes its assignment.
				// Show the role's activity without assigning its work to a build.
				workingWithoutTarget := facts.AssignedTarget == "" && role.Assignment == "unknown" &&
					(work.State == "starting" || work.State == "working")
				if attention[role.Handle] == "" && !workingWithoutTarget {
					continue
				}
				work.Headline = nil
				work.Steps = []*genhighbay.ProgressStep{}
			}
		} else if changeID != "" {
			subject = genhighbay.NewWorkspaceActivitySubjectChange(genhighbay.WorkspaceActivitySubjectBranchChange(changeID))
			key = "change:" + changeID
		}
		entries = append(entries, activityWork{
			subject: subject, key: key, at: roleActivityTime(role),
			work: &genhighbay.WorkspaceActivityWork{Actor: genhighbay.NewWorkspaceActivityActorAgent(work)},
		})
	}

	// Server-owned operations join the same ordered work without a second read.
	operation := func(
		subject genhighbay.WorkspaceActivitySubject, key string,
		kind genhighbay.WorkspaceOperationActivity, at time.Time,
	) {
		entries = append(entries, activityWork{
			subject: subject, key: key, at: at,
			work: &genhighbay.WorkspaceActivityWork{Actor: genhighbay.NewWorkspaceActivityActorHighbay(kind)},
		})
	}
	// Saved updates keep their queue phase even when no Architect is connected.
	for _, record := range state.records {
		changeID := record.card.ChangeID
		for _, update := range record.designUpdates {
			phase := update.Item.Status.Kind()
			if phase != genhighbay.DesignUpdateStateKindPending &&
				phase != genhighbay.DesignUpdateStateKindApplying {
				continue
			}
			kind := update.Item.Input.Kind()
			queued := &genhighbay.WorkspaceDesignUpdateActivity{
				UpdateID: update.Item.UpdateID, RequestRevision: record.latest().card.RequestRevision,
				Kind: string(kind), Phase: string(phase),
				HasAnswers: kind == genhighbay.DesignUpdateEditKindAnswer || update.Item.Reply != nil,
			}
			entries = append(entries, activityWork{
				subject: genhighbay.NewWorkspaceActivitySubjectChange(genhighbay.WorkspaceActivitySubjectBranchChange(changeID)),
				key:     "change:" + changeID,
				at:      activityTimestamp(update.Item.AcceptedAt),
				work:    &genhighbay.WorkspaceActivityWork{Actor: genhighbay.NewWorkspaceActivityActorDesignUpdate(queued)},
			})
		}
	}
	if state.list.InitializingPhase != nil {
		operation(project, "project", "initializing", time.Time{})
	} else if baselineChecking {
		operation(project, "project", "baseline", time.Time{})
	}
	if state.storyRefreshState == storyRefreshStateRunning {
		if changeID, _ := activeWorkspaceProposal(state.records, owner); changeID != "" {
			subject := genhighbay.NewWorkspaceActivitySubjectChange(genhighbay.WorkspaceActivitySubjectBranchChange(changeID))
			operation(subject, "change:"+changeID, "evaluating_design", time.Time{})
		}
	}
	if open, target := state.list.OpenBuild, state.target; open != nil && target != nil && !target.Paused {
		if _, preparing := target.Setup.Progress.AsPreparing(); preparing {
			subject := genhighbay.NewWorkspaceActivitySubjectBuild(target.Target.ID)
			operation(subject, "build:"+string(target.Target.ID), "build_setup", activityTimestamp(open.StartedAt))
		}
		if check := target.Verification; check != nil {
			attempt := check.LatestAttempt
			passing := state.workspacePassingBuild()
			if attempt.TargetID == target.Target.ID && (attempt.State == "running" ||
				(attempt.State == "passed" && attempt.InputsCurrent && (passing == nil || passing.RunID != attempt.RunID))) {
				subject := genhighbay.NewWorkspaceActivitySubjectVerification(&genhighbay.VerificationActivitySubject{
					ChangeID: open.ChangeID, RunID: attempt.RunID,
				})
				kind := genhighbay.WorkspaceOperationActivity("verification_running")
				if attempt.State == "passed" {
					kind = "verification_passed"
				}
				operation(subject, "run:"+attempt.RunID, kind, activityTimestamp(attempt.AcceptedAt))
			}
		}
	}

	slices.SortStableFunc(entries, func(a, b activityWork) int { return b.at.Compare(a.at) })
	groups := make(map[string]*genhighbay.WorkspaceActivity)
	result := make([]*genhighbay.WorkspaceActivity, 0)
	for _, entry := range entries {
		group := groups[entry.key]
		if group == nil {
			group = &genhighbay.WorkspaceActivity{Subject: entry.subject}
			groups[entry.key] = group
			result = append(result, group)
		}
		group.Work = append(group.Work, entry.work)
	}
	return result
}

// selectAgentActivity describes live or actionable role work without claiming that
// an ended terminal is still applying an update or reading a request.
func selectAgentActivity(
	role *genhighbay.TeamRoleState, launch ArchitectTask, briefs map[string]briefRecord,
	updates map[string]*savedDesignUpdate, attention string,
) (*genhighbay.WorkspaceAgentActivity, string) {
	_, pending := briefs[launch.ChangeID]
	changeID := workspaceAgentChange(role, launch, pending, updates[launch.ChangeID])
	brief, hasBrief := briefs[changeID]
	unopened := role.Role == "guide" && hasBrief && brief.ArchitectReadAt == nil
	reading := role.Role == "guide" && hasBrief && brief.ArchitectReadAt != nil && brief.Outcomes == nil && role.Progress == nil
	kind := "working"
	switch {
	case role.Availability == "stopped":
		worker := role.Role == "builder" || role.Role == "test_writer"
		if attention == "" && !unopened && !worker && (role.Role != "guide" || len(updates) == 0) {
			return nil, ""
		}
		kind = "stopped"
		if unopened {
			kind = "stopped_before_open"
		}
	case attention == "unknown":
		kind = "input"
	case attention != "":
		kind = attention
	case reading && (role.State == "working" || role.State == "starting"):
		kind = "reading"
	case role.State == "starting":
		kind = "starting"
	case unopened && (role.Availability == "running" || role.Availability == "connected"):
		kind = "waiting_to_open"
	case role.State == "waiting" && role.Progress != nil:
		kind = "between_steps"
	}
	result := &genhighbay.WorkspaceAgentActivity{Handle: role.Handle, State: kind, Steps: []*genhighbay.ProgressStep{}}
	if kind != "stopped" && kind != "stopped_before_open" && kind != "error" && role.Progress != nil &&
		(role.State == "working" || role.State == "waiting" || attention != "") {
		result.Headline = &role.Progress.Headline
		result.Steps = nonNilSlice(role.Progress.Steps)
	}
	if kind == "working" && result.Headline == nil {
		if role.State != "working" {
			return nil, ""
		}
		headline := cmp.Or(strings.TrimSpace(derefString(role.ObservedActivity)), strings.TrimSpace(derefString(role.Activity)))
		// A worker can begin a turn before reporting its step or assignment.
		if headline != "" {
			result.Headline = &headline
		} else if role.Assignment == "no_work" {
			return nil, ""
		}
	}
	return result, changeID
}

// workspaceAgentChange associates a role's progress or its checked launch
// with the exact change that appears in the workspace and its agent detail.
func workspaceAgentChange(
	role *genhighbay.TeamRoleState, launch ArchitectTask, pending bool, update *savedDesignUpdate,
) string {
	if role.Progress != nil {
		return derefString(role.Progress.ChangeID)
	}
	if changeID := derefString(role.ActiveChangeID); changeID != "" {
		return changeID
	}
	if launch.Kind == ArchitectBrief && pending ||
		launch.Kind == ArchitectDesignUpdate && workspaceActiveDesignUpdate(update) &&
			update.Item.UpdateID == launch.UpdateID {
		return launch.ChangeID
	}
	return ""
}

// workspaceActiveDesignUpdate accepts only a saved update still in the
// Architect's queue or currently being applied.
func workspaceActiveDesignUpdate(update *savedDesignUpdate) bool {
	return update != nil && (update.Item.Status.Kind() == genhighbay.DesignUpdateStateKindPending ||
		update.Item.Status.Kind() == genhighbay.DesignUpdateStateKindApplying)
}

// workerHasActiveTarget lets work appear on a build only while the exact
// assigned target is current and the build is open for work.
func workerHasActiveTarget(facts ObservedWorkspaceWork, current genhighbay.BuildTargetID, paused bool) bool {
	return !paused && current != "" && facts.AssignedTarget == current
}

// roleActivityTime orders roles using only timestamps already observed in the snapshot.
func roleActivityTime(role *genhighbay.TeamRoleState) time.Time {
	if role.Progress != nil {
		return activityTimestamp(role.Progress.UpdatedAt)
	}
	return activityTimestamp(cmp.Or(derefString(role.ActivitySince), derefString(role.StateSince)))
}

// activityTimestamp orders a missing or unknown time after observed times.
func activityTimestamp(raw string) time.Time {
	at, _ := time.Parse(time.RFC3339Nano, raw)
	return at
}
