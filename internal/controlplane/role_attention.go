// This file is the single owner for deciding when a team role needs user input
// or error recovery across GetWorkspace, BuildTargetProgress, and ProjectStatus.
package controlplane

import (
	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// roleAttentionContext supplies the project-level state that determines whether
// a role's observed terminal state requires user input or error recovery.
type roleAttentionContext struct {
	buildPaused       bool
	activeTargetID    genhighbay.BuildTargetID
	restartingWorkers map[string]genhighbay.BuildTargetID
	architectOwesWork bool
}

// workerIsRestarting reports whether handle has an automatic restart due or
// underway for the active build target.
func workerIsRestarting(
	restarting map[string]genhighbay.BuildTargetID,
	handle string,
	activeTargetID genhighbay.BuildTargetID,
) bool {
	if handle == "" {
		return false
	}
	targetID := restarting[handle]
	if targetID == "" {
		return false
	}
	return activeTargetID == "" || targetID == activeTargetID
}

// roleSuppressed reports whether user-facing attention or recovery for role is
// suppressed because its worker is automatically restarting or its build is paused.
func roleSuppressed(role *genhighbay.TeamRoleState, ctx roleAttentionContext) bool {
	if role == nil {
		return true
	}
	if workerIsRestarting(ctx.restartingWorkers, role.Handle, ctx.activeTargetID) {
		return true
	}
	return ctx.buildPaused && (role.Role == "builder" || role.Role == "test_writer")
}

// roleNeedsUserInput reports whether role is waiting for terminal input and
// returns the canonical attention kind ("auth", "permission", "question",
// or "unknown").
//
// Explicit terminal prompts ("auth", "permission", "question") always surface
// on GetWorkspace and ProjectStatus unless suppressed—even for a finished
// worker (assignment == "no_work"), such as a Builder the owner asked to start
// a live target on Try it live. BuildTargetProgress.WorkerBlockers intentionally
// excludes no_work workers because the open build is no longer waiting on them.
//
// An unspecified blocked terminal ("unknown") surfaces for the Architect
// while design work is owed, for helper roles, and for assignment-bearing
// workers only while their assignment is active ("unread" or "nothing_owed").
func roleNeedsUserInput(role *genhighbay.TeamRoleState, ctx roleAttentionContext) (string, bool) {
	if roleSuppressed(role, ctx) || role.State != "needs_you" {
		return "", false
	}
	switch role.Attention {
	case "auth", "permission", "question":
		return role.Attention, true
	case "unknown":
		if roleOwesUnknownBlock(role, ctx) {
			return "unknown", true
		}
		return "", false
	default:
		return "", false
	}
}

// roleOwesUnknownBlock reports whether an unspecified blocked terminal needs
// the user. Assignment-bearing workers only need attention while they have an
// active assignment ("unread" or "nothing_owed"). The Architect needs
// attention only while it owes design work.
func roleOwesUnknownBlock(role *genhighbay.TeamRoleState, ctx roleAttentionContext) bool {
	switch role.Role {
	case "builder", "test_writer", "skeptic":
		return role.Assignment == "unread" || role.Assignment == "nothing_owed"
	case "guide":
		return ctx.architectOwesWork
	default:
		return true
	}
}

// roleOwesErrorRecovery reports whether an errored role still owns active work
// and therefore needs user recovery. Settled assignment-bearing workers
// (builder, test_writer, skeptic with assignment == "no_work"), paused build
// workers, and automatically restarting workers stay quiet. An Architect's
// failed session requires recovery only when it owes design work.
func roleOwesErrorRecovery(role *genhighbay.TeamRoleState, ctx roleAttentionContext) bool {
	if roleSuppressed(role, ctx) || role.State != "error" {
		return false
	}
	switch role.Role {
	case "builder", "test_writer", "skeptic":
		return role.Assignment != "no_work"
	case "guide":
		return ctx.architectOwesWork
	default:
		return true
	}
}

// workspaceRoleAttention projects one role's terminal attention or failure onto
// GetWorkspace's Waiting list.
func workspaceRoleAttention(role *genhighbay.TeamRoleState, ctx roleAttentionContext) (kind, summary string, ok bool) {
	if reason, needs := roleNeedsUserInput(role, ctx); needs {
		switch reason {
		case "auth":
			return "auth", "Sign-in requested", true
		case "permission":
			return "permission", "Permission requested", true
		case "question":
			return "question", "Question for you", true
		case "unknown":
			return "unknown", "Waiting for input in terminal", true
		}
	}
	if !roleSuppressed(role, ctx) && role.FirstTurnWithoutTools {
		return "first_turn_without_tools", "Finished the first turn without using Highbay's tools", true
	}
	if roleOwesErrorRecovery(role, ctx) {
		return "error", "Agent session failed", true
	}
	return "", "", false
}

// buildWorkerBlocker projects one assigned build worker's observed state onto
// BuildTargetProgress.WorkerBlockers using the same attention and recovery rules
// as GetWorkspace and ProjectStatus.
func buildWorkerBlocker(
	role *genhighbay.TeamRoleState,
	team WorkspaceTeam,
	ctx roleAttentionContext,
) (genhighbay.BuildWorkerBlock, bool) {
	if roleSuppressed(role, ctx) {
		return genhighbay.BuildWorkerBlock{}, false
	}
	if team.EndedManagedWorkers[role.Handle] {
		return genhighbay.NewBuildWorkerBlockEndedManaged(&genhighbay.EndedManagedWorker{}), true
	}
	if kind, _, needs := workspaceRoleAttention(role, ctx); needs {
		if role.HasTerminal {
			return genhighbay.NewBuildWorkerBlockNeedsAttention(&genhighbay.BuildWorkerBlockBranchNeedsAttention{Reason: kind}), true
		}
		if kind == "error" {
			return genhighbay.NewBuildWorkerBlockUnavailable(&genhighbay.UnavailableBuildWorker{}), true
		}
	}
	if role.State == "ended" || role.State == "not_started" {
		return genhighbay.NewBuildWorkerBlockUnavailable(&genhighbay.UnavailableBuildWorker{}), true
	}
	return genhighbay.BuildWorkerBlock{}, false
}

// projectStatusRoleAttention summarizes the first role needing user input or
// error recovery for ProjectStatus.
func projectStatusRoleAttention(role *genhighbay.TeamRoleState, ctx roleAttentionContext) string {
	switch kind, _, _ := workspaceRoleAttention(role, ctx); kind {
	case "":
		return ""
	case "error":
		return projectRoleErrorAttention(role.Role)
	case "first_turn_without_tools":
		return "Restart the managed agent that finished its first turn without using Highbay's tools."
	default:
		return projectRoleAttention(role.Role)
	}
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

// architectOwesWork reports whether the Architect currently owes work based on
// persisted unevaluated briefs and owned Change Cards. Both GetWorkspace and
// ProjectStatus call this single owner over the same saved records, so an
// errored or blocked Architect is offered for recovery only while it owes
// work, never while only Highbay or the person can act.
func architectOwesWork(briefs []briefRecord, records []storedChangeCard) bool {
	for _, brief := range briefs {
		if brief.architectActsNext() {
			return true
		}
		if brief.Delivery != nil && brief.Delivery.Migration != nil &&
			(brief.Delivery.Migration.Notice == "sent" || brief.Delivery.Migration.Notice == "sending") &&
			!migrationChangeOpened(migrationChangeID(brief), briefs, records) {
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
// A request without a delivery is the Architect's until it proposes.
func (brief briefRecord) architectActsNext() bool {
	if briefNeedsMigration(brief) {
		return false
	}
	if next := brief.correctionNextAction(); next != nil {
		return next.Actor == "architect"
	}
	delivery := brief.Delivery
	if delivery == nil {
		return true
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
		if rec.proposed == nil && rec.card.Status != StatusNeedsConfirmation {
			if hasOpenSkepticFollowup(rec.earlyAgreementReview.Findings) {
				return true
			}
			continue
		}
		latest := rec.latest()
		switch latest.skepticStatus {
		case skepticStatusReviewed, skepticStatusSameModelFamily, skepticStatusWaivedWhileRunning:
			if hasOpenSkepticFollowup(latest.skepticFindings) {
				return true
			}
		}
	}
	return false
}

// hasOpenSkepticFollowup reports whether findings contain any observation that
// requires Architect follow-up.
func hasOpenSkepticFollowup(findings []*genhighbay.SkepticFinding) bool {
	for _, finding := range findings {
		if skepticFindingNeedsFollowup(finding) {
			return true
		}
	}
	return false
}
