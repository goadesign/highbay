// This file derives the one action the owner can take now on a saved request,
// shown on the request's page and its Work row. A request with a Change Card
// uses it only for its Start (cardStartAction): on a checkout the card was
// drafted before, or to retry a check or review its findings on a checkout
// its Start covers.
package controlplane

import (
	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// briefAction is the one action the owner can take now on a saved request:
// start, plan, continue, retry or none.
type briefAction string

// briefNextAction derives the owner's next button from the same conditions
// used when starting or retrying a saved request. Retry sends exactly one
// notice Highbay could not confirm: the first notice of a request the
// Architect has neither opened nor reported on, which can be retried while
// checks still run, or the follow-up that its checks passed. A delivery state
// of "retry" names the first; any other state with this action names the
// follow-up. Continue sends a notice the request's checks left due; see
// awaitsReadinessNotice. A Start that authorized no design on the reading's
// checkout (authorizedOn) offers Start again on the same commit, except on the
// request the Architect framed for the migration: the person's Start migration
// covers it, and Discover's migration names the way back to its checkout.
// After the first merge the checks a held feature waits for report on its
// migration's card (recovery), so its steps offer what Discover's reading of
// the same checks offered in first use.
func (c *ControlPlane) briefNextAction(
	brief briefRecord, reading adoptionReading, migration *genhighbay.RepositoryMigration,
) briefAction {
	adoption, delivery := reading.adoption, brief.Delivery
	if reading.established && migration != nil && migration.Recovery != nil {
		adoption = migration.Recovery
	}
	if delivery != nil && delivery.Resume == "sending" {
		// A claimed notice still names the current scope until the post settles.
		return "none"
	}
	if migration != nil && migration.State == migrationOriginalFolderRequired {
		return "none"
	}
	if reading.established && brief.startsEstablished() {
		return "start"
	}
	if adoption != nil && (adoption.NextAction == "confirm_check_stopped" || checkoutSetupStep(adoption) == "restart_check") {
		// Discover's confirmation or restart is the one action until the
		// owner takes it.
		return "none"
	}
	if adoption != nil && adoption.NextAction == "wait_for_baseline" && adoption.PreviousBaseline != nil {
		return "none"
	}
	if reading.migration.frames(brief) && !c.authorizedOn(brief, reading.migration, reading.checkout) {
		return "none"
	}
	// The Start runs the checkout's dependency or service check. A held
	// migration admits it only while it waits for its baseline; on another
	// branch, for example, its Start is refused.
	switch {
	case adoption == nil || delivery != nil && delivery.State == "sending":
	case migration != nil && migration.State != "waiting_for_baseline":
	case adoption.NextAction == "check_design_dependencies", adoption.NextAction == "retry_design_dependencies",
		adoption.NextAction == "prepare_service_imports", adoption.NextAction == "retry_service_imports":
		return "start"
	}
	if delivery != nil && delivery.Strategy != nil && *delivery.Strategy == "migrate_first" {
		if migration != nil {
			switch migration.State {
			case "retry_architect":
				return "retry"
			case "ready_to_plan":
				return "continue"
			case "ready", "restart", migrationImportReviewRequired, "unowned_files":
				return "start"
			}
		}
		return "none"
	}
	if adoption == nil || adoption.NextAction == "write_request" {
		// A request without a delivery has no notice record; the Architect's
		// read or report shows it already holds the request.
		if delivery == nil && !brief.savedOnly() && brief.ArchitectReadAt == nil && brief.Outcomes == nil ||
			delivery != nil && brief.firstNoticeUnconfirmed() {
			return "retry"
		}
		return "none"
	}
	// A failed or held baseline is settled on its own card in Discover. While
	// the tests fail, the Architect can plan the request meanwhile.
	switch checkoutSetupStep(adoption) {
	case "fix_tests":
		switch {
		case brief.canPlan(adoption):
			return "plan"
		case delivery != nil && brief.firstNoticeUnconfirmed() && briefCheckState(adoption, delivery) == "tests_failed":
			return "retry"
		}
		return "none"
	case "retry_check_cleanup", "rerun_baseline":
		return "none"
	}
	if !c.adoptionAllowsBriefStart(adoption) {
		return "none"
	}
	if stoppedCheckSubject(adoption) != "" &&
		(delivery == nil || adoption.Repository.Commit != nil && delivery.Commit != *adoption.Repository.Commit) {
		// While the owner's stop finishes, a start would only save the scope
		// to wait for the restart, as once it finished.
		return "none"
	}
	if delivery == nil || (adoption.NextAction == "review_service_imports" && delivery.State != "sending") {
		return "start"
	}
	if adoption.Repository.Commit != nil && delivery.Commit != *adoption.Repository.Commit {
		if delivery.State != "sending" {
			return "start"
		}
		return "none"
	}
	if !c.authorizedOn(brief, reading.migration, reading.checkout) {
		// Planning authorized nothing more, and a Start saved before Highbay
		// recorded its folder, or on a folder since replaced at the same path,
		// authorized nothing here; only the person's start continues.
		if delivery.State == "sending" {
			return "none"
		}
		return "start"
	}
	ready := adoption.NextAction == "send_request"
	if brief.firstNoticeUnconfirmed() && (ready || briefCheckState(adoption, delivery) != "") {
		return "retry"
	}
	if ready && delivery.Resume == "retry" {
		return "retry"
	}
	if brief.awaitsReadinessNotice(adoption) {
		return "continue"
	}
	return "none"
}

// actions reports action as the request's page and its Work row read it: at
// most one of start, plan, or a notice to send.
func (action briefAction) actions() *genhighbay.BriefActions {
	result := &genhighbay.BriefActions{Start: action == "start", Plan: action == "plan", Notice: "none"}
	if action == "retry" || action == "continue" {
		result.Notice = genhighbay.BriefNoticeAction(action)
	}
	return result
}
