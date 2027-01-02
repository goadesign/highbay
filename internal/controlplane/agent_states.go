// This file binds observed agent sessions to work the control plane owns.
package controlplane

import (
	"context"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/agentstate"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// composeAgentStates projects the saved work and current observation onto each
// registered agent before a reader presents that agent's state or actions.
func composeAgentStates(team WorkspaceTeam, work roleAttentionContext) {
	for _, role := range team.Snapshot.Roles {
		state, assignment := teamAgentState(team, role, work)
		role.AgentState = state
		recovery, needed := role.AgentState.AsRecovery()
		recovering := needed && recovery.Reason != "not_started" && recovery.Reason != "launch_failed"
		hasAssignment := roleHasAssignment(role)
		if role.Role == "builder" {
			hasAssignment = assignment != nil
			if assignment != nil {
				role.ServiceKey = &assignment.ServiceKey
			}
		}
		role.LaunchAction = agentstate.LaunchAction(agentstate.LaunchFacts{
			Role:          role.Role,
			Availability:  role.Availability,
			HasAssignment: hasAssignment,
			Launching:     role.AgentState.Kind() == genhighbay.AgentStateKindStarting,
			Recovering:    recovering,
		})
	}
}

// teamAgentState returns the shared agent state and the Builder's saved
// assignment, if any. Builder recovery and launch use that service.
func teamAgentState(
	team WorkspaceTeam, role *genhighbay.TeamRoleState, work roleAttentionContext,
) (genhighbay.AgentState, *sliceAssignment) {
	activity := team.ObservedWork[role.Handle]
	pending := team.PendingActivities[RoleActivityKey(role.Role, role.Handle)]
	observation := activity.Observation
	observation.Phase = role.State
	observation.PendingOperation = pending
	observation.FirstTurnWithoutTools = role.FirstTurnWithoutTools
	observation.LastReport = activity.LastReport
	observation.CompetingTerminals = len(role.ManagedTerminalIDs) > 1 || observation.CompetingTerminals
	if role.HasTerminal && !observation.CompetingTerminals {
		observation.Terminal = "attached"
		if role.TerminalManaged {
			observation.Terminal = "managed"
		}
	}
	saved := agentstate.Work{Owed: roleHasAssignment(role), SettledReview: settledSkepticReview(role, pending)}
	var assignment *sliceAssignment
	switch role.Role {
	case "guide":
		saved.Owed = work.architectOwesWork
		saved.BeforeOpen = activity.LaunchTask.Kind == ArchitectBrief && slices.ContainsFunc(work.pendingBriefs, func(brief briefRecord) bool {
			return brief.ChangeID == activity.LaunchTask.ChangeID && brief.ArchitectReadAt == nil && brief.architectActsNext()
		})
	case "skeptic":
		// The proposal owns retrying the exact review after a confirmed stop.
		saved.Owed = saved.Owed && role.Availability != "stopped"
	case "builder", "test_writer":
		serviceKey := role.ServiceKey
		if role.Role == "builder" {
			assignment = work.builderAssignment(role, activity)
			saved.Owed = assignment != nil
			if assignment != nil {
				serviceKey = &assignment.ServiceKey
			}
		}
		if attempt, ended := team.EndedManagedWorkers[role.Handle]; ended && work.restartAllowed {
			saved.Restarting = attempt.TargetID == work.activeTargetID && attempt.AwaitingTerminal ||
				attempt.NextGeneration(work.activeTargetID, role.Role, role.Handle, work.workerNotices) != ""
		}
		if work.activeTargetID != "" && workerBelongsToTarget(role, activity, work) {
			if work.buildPaused {
				saved.PausedTarget = work.activeTargetID
			}
			if role.Role == "builder" && serviceKey != nil && work.targetPreparing {
				saved.Queued = &genhighbay.QueuedServiceWork{
					TargetID: work.activeTargetID, ServiceKey: *serviceKey, Reason: "build_setup",
				}
			}
		} else if activity.AssignedTarget != "" {
			saved.Owed = false
		}
	case "test_repair", "legacy_cleanup":
		saved.Owed = pending || observation.LaunchFailed || observation.Phase == "error"
	}
	return agentstate.Decide(observation, saved), assignment
}

// workerBelongsToTarget uses the current saved binding when a paused build has
// stopped serving assignment material to its workers.
func workerBelongsToTarget(
	role *genhighbay.TeamRoleState, observed ObservedWorkspaceWork, work roleAttentionContext,
) bool {
	if observed.AssignedTarget == work.activeTargetID {
		return true
	}
	if observed.AssignedTarget != "" && !work.buildPaused {
		return false
	}
	build := work.builds.Current
	if build == nil {
		return false
	}
	if role.Role == "builder" && len(build.WorkerSlots) != 0 {
		_, found := resolveBuilderSlot(*build, role.Handle)
		return found
	}
	return observed.BoundBuild.ChangeID == build.ChangeID &&
		observed.BoundBuild.StartedAt.Equal(build.StartedAt)
}

// builderAssignment returns the saved service with current work for the
// registered worker. Its service matches the assignment read used by Restart
// even when older terminal observation reports a different service.
func (work roleAttentionContext) builderAssignment(
	role *genhighbay.TeamRoleState, observed ObservedWorkspaceWork,
) *sliceAssignment {
	build := work.builds.Current
	if build == nil || work.activeTargetID == "" || build.TestWriterOnly || build.workerWaitReason() != "" ||
		!workerBelongsToTarget(role, observed, work) {
		return nil
	}
	slot, registered := resolveBuilderSlot(*build, role.Handle)
	if !registered {
		return nil
	}
	if work.builds.builderSlotHasWork(slot) ||
		slices.ContainsFunc(work.builderRepairs, func(repair AssignmentGeneration) bool { return repair.Handle == role.Handle }) {
		return builderDisplaySlice(*build, slot)
	}
	return nil
}

// buildAgentWork binds the accepted target and its current repair assignments
// without relying on the Build view being available.
func (c *ControlPlane) buildAgentWork(
	state projectBuilds, record storedChangeCard, runs []verifyrun.Run, team WorkspaceTeam, historyReadable bool,
) (roleAttentionContext, error) {
	var work roleAttentionContext
	build := state.Current
	if build == nil || !c.usableBuild(*build) {
		return work, nil
	}
	target := build.newestAcceptedTarget()
	if target == nil {
		return work, nil
	}
	held := heldBuild{file: *build, record: record}
	repairs, err := c.builderRepairAssignments(state, held, runs)
	if err != nil {
		return roleAttentionContext{}, err
	}
	work.builds = state
	work.activeTargetID = genhighbay.BuildTargetID(target.ID)
	work.buildPaused = build.Paused
	work.targetPreparing = build.TargetSetup.State == "preparing"
	work.builderRepairs = repairs
	work.restartAllowed = historyReadable && build.workerWaitReason() == ""
	if work.restartAllowed && !build.TestWriterOnly && team.hasEndedWorker("builder") {
		c.mu.RLock()
		outcomes, err := c.ownedBuilderOutcomes(state, &held, false)
		c.mu.RUnlock()
		if err != nil {
			return roleAttentionContext{}, err
		}
		work.workerNotices, err = builderWorkNotices(state, repairs, outcomes)
		if err != nil {
			return roleAttentionContext{}, err
		}
	}
	return work, nil
}

// testerRestartWorkAt selects the Tester's notice when the caller has not
// already read the service startup readiness for Build.
func (c *ControlPlane) testerRestartWorkAt(
	ctx context.Context, workspace string, team WorkspaceTeam, work *roleAttentionContext,
) error {
	if !work.restartAllowed || !team.hasEndedWorker("test_writer") {
		return nil
	}
	tester, err := c.testWriterWorkAt(ctx, workspace, work.builds, madeFromRecord{}, false)
	if err != nil {
		return err
	}
	return work.addTesterRestartWork(tester)
}

// addTesterRestartWork includes the Tester's current notice in restart
// selection. Opened work and outcomes do not start another Tester.
func (work *roleAttentionContext) addTesterRestartWork(tester testWriterWorkSnapshot) error {
	notice, err := tester.notice()
	if err != nil {
		return err
	}
	if notice.Generation != "" {
		work.workerNotices = append(work.workerNotices, notice)
	}
	return nil
}

// hasEndedWorker reports whether the project observation confirms an ended
// managed terminal for a registered worker of this role.
func (team WorkspaceTeam) hasEndedWorker(name string) bool {
	return len(team.EndedManagedWorkers) != 0 &&
		slices.ContainsFunc(team.Snapshot.Roles, func(role *genhighbay.TeamRoleState) bool {
			_, ended := team.EndedManagedWorkers[role.Handle]
			return role.Role == name && ended
		})
}

// roleHasAssignment recognizes active assignment observations shared by launch
// admission and the state of a worker. A completed assignment has no further work.
func roleHasAssignment(role *genhighbay.TeamRoleState) bool {
	return role.Assignment == "unread" || role.Assignment == "nothing_owed"
}
