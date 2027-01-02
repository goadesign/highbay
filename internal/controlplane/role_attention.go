// This file is the single owner for deciding when a team role needs user input
// or error recovery across GetWorkspace, BuildTargetProgress, and ProjectStatus.
package controlplane

import (
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// roleAttentionContext supplies the project-level state that determines whether
// a role's observed terminal state requires user input or error recovery.
type roleAttentionContext struct {
	builds            projectBuilds
	buildPaused       bool
	targetPreparing   bool
	activeTargetID    genhighbay.BuildTargetID
	builderRepairs    []AssignmentGeneration
	restartAllowed    bool
	workerNotices     []AssignmentGeneration
	architectOwesWork bool
	pendingBriefs     []briefRecord
	testerOwesWork    bool
}

// workspaceRoleAttention projects the typed state onto the requests the owner
// can act on in the workspace. Missing observation is informational.
func workspaceRoleAttention(state genhighbay.AgentState) (kind, summary string, ok bool) {
	if prompt, blocked := state.AsNeedsTerminalInput(); blocked {
		switch prompt.Reason {
		case "auth":
			return "auth", "Sign-in needed", true
		case "permission":
			return "permission", "Needs permission", true
		case "question":
			return "question", "Needs your input", true
		default:
			return "unknown", "Needs your input", true
		}
	}
	if recovery, needed := state.AsRecovery(); needed {
		switch recovery.Reason {
		case "first_turn_without_tools":
			return "first_turn_without_tools", "Finished the first turn without using Highbay's tools", true
		case "launch_failed":
			return "error", "Agent could not start", true
		case "not_started":
			return "error", "An agent needs to start", true
		case "stopped_while_owed", "stopped_before_open":
			return "error", "Agent stopped with work left", true
		default:
			return "error", "Agent session failed", true
		}
	}
	return "", "", false
}

// buildWorkerBlocker projects the shared state of a worker assigned to the
// exact target. A working-copy review is handled by the build's saved records.
func buildWorkerBlocker(
	role *genhighbay.TeamRoleState, team WorkspaceTeam, ctx roleAttentionContext,
) (genhighbay.BuildWorkerBlock, bool) {
	state, _ := teamAgentState(team, role, ctx)
	kind, _, needs := workspaceRoleAttention(state)
	if !needs {
		return genhighbay.BuildWorkerBlock{}, false
	}
	if recovery, needed := state.AsRecovery(); needed && (role.Role != "test_writer" || ctx.testerOwesWork) {
		if _, ended := team.EndedManagedWorkers[role.Handle]; ended {
			return genhighbay.NewBuildWorkerBlockEndedManaged(&genhighbay.EndedManagedWorker{}), true
		}
		if !role.HasTerminal && recovery.Reason != "first_turn_without_tools" {
			return genhighbay.NewBuildWorkerBlockUnavailable(&genhighbay.UnavailableBuildWorker{}), true
		}
	}
	if role.HasTerminal {
		return genhighbay.NewBuildWorkerBlockNeedsAttention(&genhighbay.BuildWorkerBlockBranchNeedsAttention{Reason: kind}), true
	}
	return genhighbay.BuildWorkerBlock{}, false
}

// projectStatusRoleAttention renders the attention recommendation for the CLI.
func projectStatusRoleAttention(role string, state genhighbay.AgentState) string {
	if _, blocked := state.AsNeedsTerminalInput(); blocked {
		return projectRoleAttention(role)
	}
	if recovery, needed := state.AsRecovery(); needed {
		switch recovery.Reason {
		case "first_turn_without_tools":
			return "Restart the managed agent that finished its first turn without using Highbay's tools."
		case "session_failed":
			return projectRoleErrorAttention(role)
		default:
			return projectRoleAttention(role)
		}
	}
	return ""
}

// projectStatusPersonQuestionAttention summarizes the first open person
// question for ProjectStatus so GetWorkspace and ProjectStatus share one owner.
func projectStatusPersonQuestionAttention(requests []*genhighbay.PersonQuestionRequest) string {
	for _, request := range requests {
		if request == nil {
			continue
		}
		if text := projectRoleAttention(request.Role); text != "" {
			return text
		}
	}
	return ""
}

// projectRoleAttention returns the status sentence for a role waiting on input.
func projectRoleAttention(role string) string {
	switch role {
	case "guide":
		return "The Architect needs your attention."
	case "skeptic":
		return "The Skeptic needs your attention."
	case "builder":
		return "The Builder needs your attention."
	case "test_writer":
		return "The Tester needs your attention."
	case "test_repair":
		return "The Test repair agent needs your attention."
	case "legacy_cleanup":
		return "The Legacy cleanup agent needs your attention."
	default:
		return ""
	}
}

// projectRoleErrorAttention returns the status sentence for an errored role that
// owes active recovery.
func projectRoleErrorAttention(role string) string {
	switch role {
	case "guide":
		return "The Architect session failed."
	case "skeptic":
		return "The Skeptic session failed."
	case "builder":
		return "The Builder session failed."
	case "test_writer":
		return "The Tester session failed."
	case "test_repair":
		return "The Test repair agent session failed."
	case "legacy_cleanup":
		return "The Legacy cleanup agent session failed."
	default:
		return ""
	}
}

// architectRecoveryNeedsWork checks whether an observed failure needs the
// drawing-refresh read to establish that there is still owed work.
func architectRecoveryNeedsWork(team WorkspaceTeam) bool {
	for _, role := range team.Snapshot.Roles {
		if role == nil || role.Role != "guide" {
			continue
		}
		state, _ := teamAgentState(team, role, roleAttentionContext{architectOwesWork: true})
		recovery, failed := state.AsRecovery()
		return failed && recovery.Reason == "session_failed"
	}
	return false
}

// drawingRefreshOwesArchitect excludes a refresh whose notice still requires
// the person's action. The proposal already offers that action.
func drawingRefreshOwesArchitect(refresh pendingDrawingRefresh) bool {
	return refresh.notice == "none"
}

// architectOwesWork reports whether the Architect currently owes work based on
// persisted unevaluated briefs and owned Change Cards. Both GetWorkspace and
// ProjectStatus call this single owner over the same saved records, so an
// errored or blocked Architect is offered for recovery only while it owes
// work, never while only Highbay or the person can act.
func architectOwesWork(briefs []briefRecord, records []storedChangeCard, starts []migrationAuthorization) bool {
	for _, brief := range briefs {
		if brief.architectActsNext() {
			return true
		}
	}
	for _, start := range starts {
		if (start.standalone == nil || !start.standalone.Stopped) &&
			(start.binding.Notice == "sent" || start.binding.Notice == "sending") &&
			!migrationChangeOpened(start.changeID, briefs, records) {
			return true
		}
	}
	return architectOwesCardWork(records)
}

// architectActsNext reports whether the last step Highbay gave the Architect
// for this pending request asks it to act. It reads saved records only: a
// correction's own step comes first, as in the Architect's next step; a
// follow-up owed or awaiting the owner's retry means the Architect was told
// to wait; otherwise a request the Architect opened, or was sent, is its work.
// A request without a delivery is the Architect's until it proposes, unless
// the person only saved it.
func (brief briefRecord) architectActsNext() bool {
	if briefNeedsMigration(brief) {
		return false
	}
	if next := brief.correctionNextAction(); next != nil {
		return next.Actor == "architect"
	}
	delivery := brief.Delivery
	if delivery == nil {
		return !brief.savedOnly()
	}
	switch delivery.Resume {
	case "owed", "retry":
		return false
	case "sending":
		return true
	}
	return brief.ArchitectReadAt != nil || delivery.State == "sent" || delivery.State == "sending"
}

// migrationChangeOpened reports whether the separate migration change for a
// queued feature brief has already been opened as a brief or saved card.
func migrationChangeOpened(changeID string, briefs []briefRecord, records []storedChangeCard) bool {
	for _, brief := range briefs {
		if brief.ChangeID == changeID {
			return true
		}
	}
	for _, rec := range records {
		if rec.card != nil && rec.card.ChangeID == changeID {
			return true
		}
	}
	return false
}

// architectOwesCardWork reports whether any owned Change Card has a pending or
// applying Design update or an open Skeptic follow-up waiting on the Architect.
func architectOwesCardWork(records []storedChangeCard) bool {
	for _, rec := range records {
		for _, update := range rec.designUpdates {
			switch update.Item.Status.Kind() {
			case genhighbay.DesignUpdateStateKindPending, genhighbay.DesignUpdateStateKindApplying:
				return true
			}
		}
		if slices.ContainsFunc(rec.skepticFollowupFindings(), skepticFindingNeedsFollowup) {
			return true
		}
	}
	return false
}
