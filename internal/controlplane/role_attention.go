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
	helperOwesWork    map[string]bool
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
// "unknown", or "silent").
//
// Explicit terminal prompts (auth, permission, question, and unknown blocked
// states) always surface unless suppressed. Silent terminals (started with no
// status reported after the startup window) surface only when the role owes work.
func roleNeedsUserInput(role *genhighbay.TeamRoleState, ctx roleAttentionContext) (string, bool) {
	if roleSuppressed(role, ctx) || role.State != "needs_you" {
		return "", false
	}
	switch role.Attention {
	case "auth", "permission", "question", "unknown":
		return role.Attention, true
	case "silent":
		if roleOwesSilentWork(role, ctx) {
			return "silent", true
		}
		return "", false
	default:
		return "", false
	}
}

// roleOwesSilentWork reports whether a silent role currently owes work to the
// project owner (an unread assignment for Builder/Tester/Skeptic, pending design
// work for Architect, or an active repair/cleanup for helper roles).
func roleOwesSilentWork(role *genhighbay.TeamRoleState, ctx roleAttentionContext) bool {
	switch role.Role {
	case "builder", "test_writer", "skeptic":
		return role.Assignment == "unread"
	case "guide":
		return ctx.architectOwesWork
	case "test_repair", "legacy_cleanup":
		return ctx.helperOwesWork[role.Role]
	default:
		return false
	}
}

// roleOwesErrorRecovery reports whether an errored role still owns active work
// and therefore needs user recovery. Settled assignment-bearing workers
// (builder, test_writer, skeptic with assignment == "no_work"), paused build
// workers, and automatically restarting workers stay quiet.
func roleOwesErrorRecovery(role *genhighbay.TeamRoleState, ctx roleAttentionContext) bool {
	if roleSuppressed(role, ctx) || role.State != "error" {
		return false
	}
	switch role.Role {
	case "builder", "test_writer", "skeptic":
		return role.Assignment != "no_work"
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
		case "silent":
			return "silent", "No status reported yet in terminal", true
		}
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
	if reason, needs := roleNeedsUserInput(role, ctx); needs && role.HasTerminal {
		return genhighbay.NewBuildWorkerBlockNeedsAttention(&genhighbay.BuildWorkerBlockBranchNeedsAttention{Reason: reason}), true
	}
	if roleOwesErrorRecovery(role, ctx) {
		if role.HasTerminal {
			return genhighbay.NewBuildWorkerBlockNeedsAttention(&genhighbay.BuildWorkerBlockBranchNeedsAttention{Reason: "error"}), true
		}
		return genhighbay.NewBuildWorkerBlockUnavailable(&genhighbay.UnavailableBuildWorker{}), true
	}
	if role.State == "ended" || role.State == "not_started" {
		return genhighbay.NewBuildWorkerBlockUnavailable(&genhighbay.UnavailableBuildWorker{}), true
	}
	return genhighbay.BuildWorkerBlock{}, false
}

// projectStatusRoleAttention summarizes the first role needing user input or
// error recovery for ProjectStatus.
func projectStatusRoleAttention(role *genhighbay.TeamRoleState, ctx roleAttentionContext) string {
	if _, needs := roleNeedsUserInput(role, ctx); needs {
		return projectRoleAttention(role.Role)
	}
	if roleOwesErrorRecovery(role, ctx) {
		return projectRoleErrorAttention(role.Role)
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

// briefDeliveryWaitingForArchitect reports whether a saved brief's delivery
// state means the Architect has been asked to draft a proposal or open a migration.
func briefDeliveryWaitingForArchitect(deliveryState string, hasDelivery, architectRead, migrationNotified bool) bool {
	if architectRead || migrationNotified || !hasDelivery {
		return true
	}
	return deliveryState == "sent" || deliveryState == "sending"
}

// architectOwesWorkFromWorkspace reports whether the Architect currently owes
// work based on the workspace overview's pending briefs, migration state, and cards.
func architectOwesWorkFromWorkspace(
	designing []*genhighbay.DesigningChange,
	migration *genhighbay.RepositoryMigration,
	records []storedChangeCard,
) bool {
	if migration != nil && migration.State == "waiting_for_architect" {
		return true
	}
	for _, brief := range designing {
		if brief == nil {
			continue
		}
		state := ""
		if brief.Delivery != nil {
			state = brief.Delivery.State
		}
		if briefDeliveryWaitingForArchitect(state, brief.Delivery != nil, brief.ArchitectReadAt != nil, false) {
			return true
		}
	}
	return architectOwesCardWork(records)
}

// architectOwesWorkFromStore reports whether the Architect currently owes work
// based on persisted unevaluated briefs and owned Change Cards.
func architectOwesWorkFromStore(briefs []briefRecord, records []storedChangeCard) bool {
	for _, brief := range briefs {
		state := ""
		migrationNotified := false
		if brief.Delivery != nil {
			state = brief.Delivery.State
			if brief.Delivery.Migration != nil &&
				(brief.Delivery.Migration.Notice == "sent" || brief.Delivery.Migration.Notice == "sending") &&
				!migrationChangeOpened(migrationChangeID(brief), briefs, records) {
				migrationNotified = true
			}
		}
		if briefDeliveryWaitingForArchitect(state, brief.Delivery != nil, brief.ArchitectReadAt != nil, migrationNotified) {
			return true
		}
	}
	return architectOwesCardWork(records)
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
		if !isCompleteStudioDraft(latest.systemEval) {
			continue
		}
		switch latest.skepticStatus {
		case skepticStatusReviewed, skepticStatusSameModelFamily, skepticStatusWaivedWhileRunning:
			if hasOpenSkepticFollowup(latest.skepticFindings) {
				return true
			}
		}
	}
	return false
}

// hasOpenSkepticFollowup reports whether findings contain an open defect or an
// unlinked decision requirement that the Architect owes addressing.
func hasOpenSkepticFollowup(findings []*genhighbay.SkepticFinding) bool {
	for _, finding := range findings {
		if finding == nil {
			continue
		}
		needsLink := finding.Kind == "needs_decision" && !finding.StaleTarget &&
			finding.AddressedByDecisionKey == nil
		if openDefect(finding) || needsLink {
			return true
		}
	}
	return false
}

// helperRolesOweWorkFromWorkspace reports which one-off repository helper roles
// (test_repair, legacy_cleanup) currently owe active worker progress.
func helperRolesOweWorkFromWorkspace(
	repair *genhighbay.TestRepair,
	migration *genhighbay.RepositoryMigration,
) map[string]bool {
	var owed map[string]bool
	if repair != nil && repair.State == "working" {
		owed = map[string]bool{"test_repair": true}
	}
	if migration != nil && migration.Cleanup != nil && migration.Cleanup.State == "working" {
		if owed == nil {
			owed = make(map[string]bool, 1)
		}
		owed["legacy_cleanup"] = true
	}
	return owed
}

// helperRolesOweWorkFromStore reports which one-off repository helper roles
// currently owe active worker progress from persisted store records.
func helperRolesOweWorkFromStore(
	repair testRepairRecord,
	hasRepair bool,
	briefs []briefRecord,
) map[string]bool {
	var owed map[string]bool
	if hasRepair && repair.State == "working" {
		owed = map[string]bool{"test_repair": true}
	}
	for _, brief := range briefs {
		if brief.Delivery != nil && brief.Delivery.Migration != nil &&
			brief.Delivery.Migration.Cleanup != nil &&
			brief.Delivery.Migration.Cleanup.State == "working" {
			if owed == nil {
				owed = make(map[string]bool, 1)
			}
			owed["legacy_cleanup"] = true
			break
		}
	}
	return owed
}
