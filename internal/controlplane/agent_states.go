// This file binds observed agent sessions to work the control plane owns.
package controlplane

import (
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/agentstate"
)

// composeAgentStates projects the saved work and current observation onto each
// registered agent before a reader presents that agent's state or actions.
func composeAgentStates(team WorkspaceTeam, work roleAttentionContext) {
	for _, role := range team.Snapshot.Roles {
		role.AgentState = teamAgentState(team, role, work)
		recovery, needed := role.AgentState.AsRecovery()
		recovering := needed && recovery.Reason != "not_started" && recovery.Reason != "launch_failed"
		role.LaunchAction = agentstate.LaunchAction(agentstate.LaunchFacts{
			Role:          role.Role,
			Availability:  role.Availability,
			HasAssignment: roleHasAssignment(role),
			Launching:     role.AgentState.Kind() == genhighbay.AgentStateKindStarting,
			Recovering:    recovering,
		})
	}
}

// teamAgentState uses the same state decision in the workspace, Build and CLI.
func teamAgentState(
	team WorkspaceTeam, role *genhighbay.TeamRoleState, work roleAttentionContext,
) genhighbay.AgentState {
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
		if role.Role == "builder" {
			saved.Owed = slices.ContainsFunc(work.assignedWorkers, func(worker *genhighbay.BuildWorker) bool {
				return worker.Handle == role.Handle && worker.Role == "builder"
			})
		}
		saved.Restarting = work.activeTargetID != "" && work.restartingWorkers[role.Handle] == work.activeTargetID
		if work.activeTargetID != "" && workerBelongsToTarget(role, activity, work) {
			if work.buildPaused {
				saved.PausedTarget = work.activeTargetID
			}
			if role.Role == "builder" && role.ServiceKey != nil && work.targetPreparing {
				saved.Queued = &genhighbay.QueuedServiceWork{
					TargetID: work.activeTargetID, ServiceKey: *role.ServiceKey, Reason: "build_setup",
				}
			}
		} else if activity.AssignedTarget != "" {
			saved.Owed = false
		}
	case "test_repair", "legacy_cleanup":
		saved.Owed = pending || observation.LaunchFailed || observation.Phase == "error"
	}
	return agentstate.Decide(observation, saved)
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
	if work.build == nil {
		return false
	}
	if role.Role == "builder" && len(work.build.WorkerSlots) != 0 {
		_, found := resolveBuilderSlot(*work.build, role.Handle)
		return found
	}
	return observed.BoundBuild.ChangeID == work.build.ChangeID &&
		observed.BoundBuild.StartedAt.Equal(work.build.StartedAt)
}

// roleHasAssignment recognizes active assignment observations shared by launch
// admission and the state of a worker. A completed assignment has no further work.
func roleHasAssignment(role *genhighbay.TeamRoleState) bool {
	return role.Assignment == "unread" || role.Assignment == "nothing_owed"
}
