// This file derives what the owner can do now on a saved request: start it,
// let the Architect plan it, or send a notice Highbay owes the Architect. The
// request's page and its Work row show the result, and the admission of each
// action reads the same field, so a page never offers what the server refuses.
// A request with a Change Card offers only its Start (cardOffersStart): on a
// checkout the card was drafted before, or to retry a check or review its
// findings on a checkout its Start covers.
package controlplane

import (
	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// briefActions derives the owner's actions on brief, a saved request without
// a Change Card, from the reading of the current checkout and, for a request
// a migration holds, that migration's progress. Nothing is offered while
// briefHeld holds. Otherwise Plan follows canPlan, and Start and the notice
// follow briefStartAndNotice. GetWorkspace and briefResponse show the
// result; StartSavedRepositoryBrief admits a Start or a Plan, and
// SendBriefToArchitect a Retry, only where it offers them.
func (c *ControlPlane) briefActions(
	brief briefRecord, reading adoptionReading, migration *genhighbay.RepositoryMigration,
) *genhighbay.BriefActions {
	actions := &genhighbay.BriefActions{Notice: "none"}
	if c.briefHeld(brief, reading, migration) {
		return actions
	}
	actions.Start, actions.Notice = c.briefStartAndNotice(brief, reading, migration)
	actions.Plan = c.canPlan(brief, reading.adoption, reading.migration)
	return actions
}

// briefHeld reports the holds that close every action on brief until they
// clear: a notice claimed and not yet settled, a migration that needs its
// original folder, Discover's confirmation or restart of a stopped check, a
// baseline waiting while an earlier one still holds the checkout, and the
// request the Architect framed for the migration on a checkout its Start does
// not cover. A request saved or planned before the project's first merge
// starts as an established request whatever its first-use checks showed, so
// only the first two hold it.
func (c *ControlPlane) briefHeld(
	brief briefRecord, reading adoptionReading, migration *genhighbay.RepositoryMigration,
) bool {
	adoption, delivery := briefCheckout(reading, migration), brief.Delivery
	switch {
	case delivery != nil && delivery.Resume == "sending":
		// A claimed notice still names the current scope until the post settles.
		return true
	case migration != nil && migration.State == migrationOriginalFolderRequired:
		return true
	case reading.established && brief.startsEstablished():
		return false
	case adoption != nil && (adoption.NextAction == "confirm_check_stopped" || checkoutSetupStep(adoption) == "restart_check"):
		// Discover's confirmation or restart is the one action until the
		// owner takes it.
		return true
	case adoption != nil && adoption.NextAction == "wait_for_baseline" && adoption.PreviousBaseline != nil:
		return true
	}
	return reading.migration.frames(brief) && !c.authorizedOn(brief, reading.migration, reading.checkout)
}

// briefStartAndNotice derives, outside briefHeld, whether the person's Start
// applies to brief and which notice the owner can send, from the same
// conditions used when starting or retrying a saved request. Retry sends
// exactly one notice Highbay could not confirm: the first notice of a request
// the Architect has neither opened nor reported on, which can be retried while
// checks still run, or the follow-up that its checks passed. A delivery state
// of "retry" names the first; any other state with this action names the
// follow-up. Continue sends a notice the request's checks left due; see
// awaitsReadinessNotice. A Start that authorized no design on the reading's
// checkout (authorizedOn) offers Start again on the same commit; after a Plan
// whose notice Highbay could not confirm, it offers that Retry beside it while
// the checkout is on the plan's commit (noticeBesideStart), so the person can
// still let the Architect only plan. After the first merge the
// checks a held feature waits for report on its migration's card (recovery),
// so its steps offer what Discover's reading of the same checks offered in
// first use.
func (c *ControlPlane) briefStartAndNotice(
	brief briefRecord, reading adoptionReading, migration *genhighbay.RepositoryMigration,
) (bool, genhighbay.BriefNoticeAction) {
	adoption, delivery := briefCheckout(reading, migration), brief.Delivery
	if reading.established && brief.startsEstablished() {
		return true, "none"
	}
	// The Start runs the checkout's dependency or service check. A held
	// migration admits it only while it waits for its baseline; on another
	// branch, for example, its Start is refused.
	switch {
	case adoption == nil || delivery != nil && delivery.State == "sending":
	case migration != nil && migration.State != "waiting_for_baseline":
	case adoption.NextAction == "check_design_dependencies", adoption.NextAction == "retry_design_dependencies",
		adoption.NextAction == "prepare_service_imports", adoption.NextAction == "retry_service_imports":
		return true, brief.noticeBesideStart(adoption)
	}
	if delivery != nil && delivery.Strategy != nil && *delivery.Strategy == "migrate_first" {
		if migration != nil {
			switch migration.State {
			case "retry_architect":
				return false, "retry"
			case "ready_to_plan":
				return false, "continue"
			case "ready", "restart", migrationImportReviewRequired, "unowned_files":
				return true, "none"
			}
		}
		return false, "none"
	}
	if adoption == nil || adoption.NextAction == "write_request" {
		// A request without a delivery has no notice record; the Architect's
		// read or report shows it already holds the request. A delivery was
		// saved on a Go module's commit, so a new-project checkout
		// (write_request), such as a commit without a Go module or a branch
		// with no commit, is never its tree, and its unconfirmed notice is not
		// retried there. Without a reading, such as once first use ended, that
		// notice stays the owner's to retry.
		if delivery == nil && !brief.savedOnly() && brief.ArchitectReadAt == nil && brief.Outcomes == nil ||
			delivery != nil && adoption == nil && brief.firstNoticeUnconfirmed() {
			return false, "retry"
		}
		return false, "none"
	}
	// A failed or held baseline is settled on its own card in Discover. While
	// the tests fail, the Architect can still plan the request (canPlan).
	switch checkoutSetupStep(adoption) {
	case "fix_tests":
		if delivery != nil && brief.firstNoticeUnconfirmed() && briefCheckState(adoption, delivery) == "tests_failed" {
			return false, "retry"
		}
		return false, "none"
	case "retry_check_cleanup", "rerun_baseline":
		return false, "none"
	}
	if !c.adoptionAllowsBriefStart(adoption) {
		return false, "none"
	}
	if stoppedCheckSubject(adoption) != "" &&
		(delivery == nil || adoption.Repository.Commit != nil && delivery.Commit != *adoption.Repository.Commit) {
		// While the owner's stop finishes, a start would only save the scope
		// to wait for the restart, as once it finished.
		return false, "none"
	}
	if delivery == nil || (adoption.NextAction == "review_service_imports" && delivery.State != "sending") {
		return true, brief.noticeBesideStart(adoption)
	}
	if adoption.Repository.Commit != nil && delivery.Commit != *adoption.Repository.Commit {
		return delivery.State != "sending", "none"
	}
	if !c.authorizedOn(brief, reading.migration, reading.checkout) {
		// Planning authorized nothing more, and a Start saved before Highbay
		// recorded its folder, or on a folder since replaced at the same path,
		// authorized nothing here; only the person's start continues. A
		// plan's first notice stays the plan's to retry.
		if delivery.State == "sending" {
			return false, "none"
		}
		return true, brief.noticeBesideStart(adoption)
	}
	ready := adoption.NextAction == "send_request"
	if brief.firstNoticeUnconfirmed() && (ready || briefCheckState(adoption, delivery) != "") {
		return false, "retry"
	}
	if ready && delivery.Resume == "retry" {
		return false, "retry"
	}
	if brief.awaitsReadinessNotice(adoption) {
		return false, "continue"
	}
	return false, "none"
}

// noticeBesideStart is the notice offered with a Start the person still has
// to choose: Retry for a plan whose first notice Highbay could not confirm,
// while adoption, the reading of the checkout, shows the plan's own commit,
// so the person can let the Architect only plan whatever check comes next;
// none otherwise. On another commit, or one the reading does not know, that
// notice would ask for a plan of a commit the checkout left: only a new Start
// or Plan applies, and SendBriefToArchitect, which admits a Retry only where
// this offers it, refuses the click.
func (brief briefRecord) noticeBesideStart(
	adoption *genhighbay.WorkspaceAdoption,
) genhighbay.BriefNoticeAction {
	delivery, current := brief.Delivery, adoption.Repository.Commit
	if delivery != nil && delivery.Planning && brief.firstNoticeUnconfirmed() &&
		current != nil && *current == delivery.Commit {
		return "retry"
	}
	return "none"
}

// briefCheckout is the checkout reading the actions on brief follow: the
// reading of the current checkout, or after the first merge, the checks a
// held feature's migration reports (recovery).
func briefCheckout(
	reading adoptionReading, migration *genhighbay.RepositoryMigration,
) *genhighbay.WorkspaceAdoption {
	if reading.established && migration != nil && migration.Recovery != nil {
		return migration.Recovery
	}
	return reading.adoption
}
