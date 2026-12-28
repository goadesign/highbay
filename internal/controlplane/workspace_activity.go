// This file selects activity from the saved work and observed roles in one workspace read.
package controlplane

import (
	"cmp"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// activityWork associates each entry with its exact, stable subject.
type activityWork struct {
	subject genhighbay.WorkspaceActivitySubject
	key     string
	work    *genhighbay.WorkspaceActivityWork
}

// activitySubjectOrder puts subject kinds in the order of the project journey.
var activitySubjectOrder = map[genhighbay.WorkspaceActivitySubjectKind]int{
	genhighbay.WorkspaceActivitySubjectKindProject:      0,
	genhighbay.WorkspaceActivitySubjectKindChange:       1,
	genhighbay.WorkspaceActivitySubjectKindBuild:        2,
	genhighbay.WorkspaceActivitySubjectKindVerification: 3,
}

// selectWorkspaceActivity relates live role work to its exact saved subject.
// New reports do not move their subject or change team order within it.
// slotCheck is the repository check holding the slot, from adoptionVersion's
// read (slotCheckActivity): a first-use check, or after the first merge a
// check of a pending migration's recovery. It is nil for none; the
// project's initialization comes first.
func selectWorkspaceActivity(
	state *projectChanges, slotCheck *genhighbay.RepositoryCheckActivity,
) []*genhighbay.WorkspaceActivity {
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
	recordsByID := make(map[string]storedChangeCard, len(state.records))
	for _, record := range state.records {
		if record.card != nil {
			recordsByID[record.card.ChangeID] = record
		}
	}
	var entries []activityWork
	for _, role := range state.workspaceTeam.Snapshot.Roles {
		facts := state.workspaceTeam.ObservedWork[role.Handle]
		pending := state.workspaceTeam.PendingActivities[RoleActivityKey(role.Role, role.Handle)]
		work, changeID := selectAgentActivity(role, facts, briefs, updates, attention[role.Handle], pending)
		if work == nil {
			continue
		}
		// A completed Skeptic review belongs to the card the review covered.
		// Live work retains its own subject even if an earlier review exists.
		if role.Role == string(CallerSkeptic) && role.Progress == nil && len(role.Milestones) > 0 &&
			work.State.Kind() != genhighbay.AgentActivityStateKindCurrent {
			if bound := skepticBoundChangeID(role, recordsByID); bound != "" {
				changeID = bound
			}
		}
		subject, key := project, "project"
		if role.Role == "builder" || role.Role == "test_writer" {
			if state.target != nil && workerHasActiveTarget(facts, state.target.Target.ID, state.target.Paused) {
				subject = genhighbay.NewWorkspaceActivitySubjectBuild(facts.AssignedTarget)
				key = "build:" + string(facts.AssignedTarget)
			} else {
				// A terminal can start work before Highbay observes its assignment.
				// Show the role's activity without assigning its work to a build.
				if current, ok := work.State.AsCurrent(); ok {
					workingWithoutTarget := facts.AssignedTarget == "" && role.Assignment == "unknown" &&
						(current.Status == "starting" || current.Status == "working")
					if attention[role.Handle] == "" && !workingWithoutTarget {
						continue
					}
					current.Headline = nil
					current.Steps = []*genhighbay.ProgressStep{}
				} else if build, ok := lastReportBuild(facts.LastReport); ok && state.target != nil && build == state.target.Target.ID {
					// A worker's last report on the build this stage shows
					// stays with that build, for example while Highbay has
					// not read whether it is still the role's assignment. It
					// stays dated history, or Stopped when the worker's
					// program has stopped, and claims no current work.
					subject = genhighbay.NewWorkspaceActivitySubjectBuild(build)
					key = "build:" + string(build)
				} else if attention[role.Handle] == "" {
					// A report from a completed assignment does not create new
					// work after the project's build has finished.
					continue
				}
			}
		} else if changeID != "" {
			subject = genhighbay.NewWorkspaceActivitySubjectChange(genhighbay.WorkspaceActivitySubjectBranchChange(changeID))
			key = "change:" + changeID
		}
		entries = append(entries, activityWork{
			subject: subject, key: key,
			work: &genhighbay.WorkspaceActivityWork{Actor: genhighbay.NewWorkspaceActivityActorAgent(work)},
		})
	}

	// Server-owned operations join the same ordered work without a second read.
	operation := func(
		subject genhighbay.WorkspaceActivitySubject, key string,
		kind genhighbay.WorkspaceOperationActivity,
	) {
		entries = append(entries, activityWork{
			subject: subject, key: key,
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
				HasAnswers: kind == genhighbay.DesignUpdateEditKindAnswer ||
					kind == genhighbay.DesignUpdateEditKindResolveRemoval ||
					kind == genhighbay.DesignUpdateEditKindResolveQuestionAnswer ||
					kind == genhighbay.DesignUpdateEditKindResolveExampleReview ||
					kind == genhighbay.DesignUpdateEditKindResolvePreservedReview || update.Item.Reply != nil,
			}
			entries = append(entries, activityWork{
				subject: genhighbay.NewWorkspaceActivitySubjectChange(genhighbay.WorkspaceActivitySubjectBranchChange(changeID)),
				key:     "change:" + changeID,
				work:    &genhighbay.WorkspaceActivityWork{Actor: genhighbay.NewWorkspaceActivityActorDesignUpdate(queued)},
			})
		}
	}
	if state.list.InitializingPhase != nil {
		operation(project, "project", "initializing")
	} else if slotCheck != nil {
		entries = append(entries, activityWork{
			subject: project, key: "project",
			work: &genhighbay.WorkspaceActivityWork{Actor: genhighbay.NewWorkspaceActivityActorRepositoryCheck(slotCheck)},
		})
	}
	if state.testRepair != nil && state.testRepair.RunningCheck != nil {
		operation(project, "project", "repair_check")
	}
	// The draft names no change, so its check in progress belongs to the
	// project and stays there when the Architect stops or moves to another
	// request.
	if check := state.storyEvaluation; check.Step != "" {
		entries = append(entries, activityWork{
			subject: project, key: "project",
			work: &genhighbay.WorkspaceActivityWork{Actor: genhighbay.NewWorkspaceActivityActorDesignCheck(
				&genhighbay.DesignCheckProgress{Step: check.Step},
			)},
		})
	}
	if open, target := state.list.OpenBuild, state.target; open != nil && target != nil && !target.Paused {
		if _, preparing := target.Setup.Progress.AsPreparing(); preparing {
			subject := genhighbay.NewWorkspaceActivitySubjectBuild(target.Target.ID)
			operation(subject, "build:"+string(target.Target.ID), "build_setup")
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
				operation(subject, "run:"+attempt.RunID, kind)
			}
		}
	}

	// Preserve team and saved queue order among entries for the same subject.
	slices.SortStableFunc(entries, func(a, b activityWork) int {
		return cmp.Or(
			cmp.Compare(activitySubjectOrder[a.subject.Kind()], activitySubjectOrder[b.subject.Kind()]),
			strings.Compare(a.key, b.key),
		)
	})
	result := make([]*genhighbay.WorkspaceActivity, 0)
	var group *genhighbay.WorkspaceActivity
	var key string
	for _, entry := range entries {
		if group == nil || key != entry.key {
			group = &genhighbay.WorkspaceActivity{Subject: entry.subject}
			key = entry.key
			result = append(result, group)
		}
		group.Work = append(group.Work, entry.work)
	}
	return result
}

// selectAgentActivity describes live or actionable role work without claiming that
// an ended terminal is still applying an update or reading a request.
func selectAgentActivity(
	role *genhighbay.TeamRoleState, facts ObservedWorkspaceWork, briefs map[string]briefRecord,
	updates map[string]*savedDesignUpdate, attention string, pendingActivity bool,
) (*genhighbay.WorkspaceAgentActivity, string) {
	launch := facts.LaunchTask
	_, pendingBrief := briefs[launch.ChangeID]
	changeID := workspaceAgentChange(role, launch, pendingBrief, updates[launch.ChangeID])
	brief, hasBrief := briefs[changeID]
	// The Architect opens or reads only a request whose last step asks it to
	// act, as for the work it owes. Told to wait, or not yet sent, the request
	// waits for the person or for Highbay, read or not.
	owed := role.Role == "guide" && hasBrief && brief.architectActsNext()
	unopened := owed && brief.ArchitectReadAt == nil
	reading := owed && brief.ArchitectReadAt != nil && brief.Outcomes == nil && role.Progress == nil
	result := &genhighbay.WorkspaceAgentActivity{Handle: role.Handle}
	if role.Availability == "stopped" {
		worker := role.Role == "builder" || role.Role == "test_writer"
		// Derived milestone rows keep a stopped role's entry visible after its
		// own report is gone; the rows are saved state, not model output.
		if facts.LastReport == nil && attention == "" && !unopened && !worker && len(role.Milestones) == 0 && (role.Role != "guide" || len(updates) == 0) {
			return nil, ""
		}
		stopped := &genhighbay.StoppedAgentActivity{
			Reason: "stopped", LastReport: genhighbay.NewLastAgentReportNone(&genhighbay.EmptyAgentReport{}),
		}
		if unopened {
			stopped.Reason = "before_open"
		}
		if report := facts.LastReport; report != nil {
			stopped.LastReport = genhighbay.NewLastAgentReportReported(report)
			if request, ok := report.Subject.AsRequest(); ok && changeID == "" {
				changeID = string(request)
			}
		}
		result.State = genhighbay.NewAgentActivityStateStopped(stopped)
		return result, changeID
	}
	current := &genhighbay.CurrentAgentActivity{Status: "working", Steps: []*genhighbay.ProgressStep{}}
	switch {
	case attention == "unknown":
		current.Status = "input"
	case attention != "":
		current.Status = attention
	case reading && (role.State == "working" || role.State == "starting"):
		current.Status = "reading"
	case role.State == "starting":
		current.Status = "starting"
	case unopened && (role.Availability == "running" || role.Availability == "connected"):
		current.Status = "waiting_to_open"
	case role.State == "waiting" && role.Progress != nil:
		current.Status = "between_steps"
	}
	if current.Status != "error" && role.Progress != nil &&
		(role.State == "working" || role.State == "waiting" || attention != "") {
		current.Headline = &role.Progress.Headline
		current.Steps = nonNilSlice(role.Progress.Steps)
	}
	if current.Status == "working" && role.Role == string(CallerSkeptic) && pendingActivity && current.Headline == nil {
		current.Headline = role.Activity
	}
	if current.Status == "working" && current.Headline == nil {
		// A role Highbay does not see working shows its last report as dated
		// history when available. A submitted review with no new assignment
		// or pending operation stays visible as a completed milestone.
		if role.State != "working" || settledSkepticReview(role, pendingActivity) {
			if report := facts.LastReport; report != nil {
				if request, ok := report.Subject.AsRequest(); ok && changeID == "" {
					changeID = string(request)
				}
				result.State = genhighbay.NewAgentActivityStateReported(&genhighbay.ReportedAgentActivity{LastReport: report})
				return result, changeID
			}
			if len(role.Milestones) == 0 {
				return nil, ""
			}
			result.State = genhighbay.NewAgentActivityStateIdle(&genhighbay.IdleAgentActivity{})
			return result, changeID
		}
		headline := cmp.Or(strings.TrimSpace(derefString(role.ObservedActivity)), strings.TrimSpace(derefString(role.Activity)))
		// A worker can begin a turn before reporting its step or assignment.
		if headline != "" {
			current.Headline = &headline
		} else if role.Assignment == "no_work" && len(role.Milestones) == 0 {
			return nil, ""
		}
	}
	result.State = genhighbay.NewAgentActivityStateCurrent(current)
	return result, changeID
}

// settledSkepticReview recognizes a submitted review that is no longer work.
// Terminal activity can outlast the review without opening another assignment.
func settledSkepticReview(role *genhighbay.TeamRoleState, pending bool) bool {
	return role.Role == string(CallerSkeptic) && role.Assignment == "no_work" && !pending &&
		slices.ContainsFunc(role.Milestones, func(milestone *genhighbay.ProgressMilestone) bool {
			return milestone.Kind == milestoneKindReviewSubmitted && milestone.Status == "done"
		})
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

// lastReportBuild names the build a worker's last report describes.
func lastReportBuild(report *genhighbay.AgentReport) (genhighbay.BuildTargetID, bool) {
	if report == nil {
		return "", false
	}
	build, ok := report.Subject.AsBuild()
	if !ok {
		return "", false
	}
	return build.TargetID, true
}

// slotCheckActivity is the project's Activity for the first-use check whose
// operation active holds the slot, or nil for none, from the saved checks and
// observed, one load of runningCheck. It follows the slot's operation, never
// the selected checkout, so a check of an earlier checkout reads as itself
// while Discover waits for it. The owner's stop comes first, because it
// outlives the check's own record. Otherwise the check savedCheckAtSlot finds
// keeps its name while it holds the slot: a dependency check whose passed
// result waits for the next step, and the service boundary check that reuses
// the baseline's operation and reports no progress. Progress follows the same
// rules as the check's card in Discover. A check waiting for the owner to
// confirm that its commands ended, and a free slot, have no Activity. The
// caller holds mu.
func (c *ControlPlane) slotCheckActivity(
	saved savedAdoption, active string, observed *runningCheckObservation,
) *genhighbay.RepositoryCheckActivity {
	if _, unconfirmed := saved.unconfirmedCheck(); active == "" || unconfirmed == active {
		return nil
	}
	var state genhighbay.RepositoryCheckActivityState
	stop := slices.IndexFunc(saved.Stopped, func(entry stoppedCheck) bool { return entry.OpID == active })
	if stop >= 0 {
		check := saved.Stopped[stop].Check
		if saving := c.stoppingCheckProgress(observed, active); saving != nil {
			state = genhighbay.NewRepositoryCheckActivityStateProgress(
				&genhighbay.ObservedRepositoryCheck{Check: check, Observation: &genhighbay.RepositoryCheckObservation{
					OpID: saving.OpID, Progress: saving.Progress,
				}},
			)
		} else {
			state = genhighbay.NewRepositoryCheckActivityStateStopping(
				&genhighbay.StoppingRepositoryCheck{Check: check},
			)
		}
		return &genhighbay.RepositoryCheckActivity{State: state}
	}
	switch _, check := savedCheckAtSlot(saved, active); {
	case check == "service_imports":
		state = genhighbay.NewRepositoryCheckActivityStateServiceImports(&genhighbay.ServiceImportCheck{})
	case check == stoppedDependencies && saved.Dependencies.State == "passed":
		state = genhighbay.NewRepositoryCheckActivityStateDependenciesPassed(&genhighbay.PassedDependencyCheck{})
	case check != "":
		observation := &genhighbay.RepositoryCheckObservation{
			OpID: active, Progress: c.runningCheckProgress(observed, active),
		}
		if observation.Progress.Kind() == genhighbay.RepositoryCheckProgressKindTesting {
			observation.LastCompleted = observed.progress.lastCompletedPackage()
		}
		state = genhighbay.NewRepositoryCheckActivityStateProgress(&genhighbay.ObservedRepositoryCheck{
			Check: check, Observation: observation,
		})
	default:
		return nil
	}
	return &genhighbay.RepositoryCheckActivity{State: state}
}
