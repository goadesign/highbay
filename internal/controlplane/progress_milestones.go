// This file derives the server-owned milestone rows shown beside an agent's
// checklist. Every row is a function of saved state (the open build record,
// verification runs, and Change Cards), mapped for the exact assignment the
// checklist belongs to. Nothing is recorded or stored here: report_progress
// input carries only the agent's own steps, and each reader composes the
// same rows from the same derivation.
package controlplane

import (
	"cmp"
	"context"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verifyrun"
	"go.opentelemetry.io/otel/codes"
)

const (
	// milestoneKindTestsAccepted names the row for a test report the server accepted.
	milestoneKindTestsAccepted = "tests_accepted"
	// milestoneKindSliceCheckPassed names the row for a slice check the server recorded as passed.
	milestoneKindSliceCheckPassed = "slice_check_passed"
	// milestoneKindVerification names the row for the current verification attempt's state.
	milestoneKindVerification = "verification"
	// milestoneKindReviewSubmitted names the row for a Skeptic review the server saved.
	milestoneKindReviewSubmitted = "review_submitted"
	// milestoneKindDesignUpdateTaken names the row for a design update the server applied.
	milestoneKindDesignUpdateTaken = "design_update_taken"
)

// milestoneContext carries the saved facts one derivation reads: the open
// build, its verification runs, and the Change Cards bound to checklist roles.
type milestoneContext struct {
	// build is the open build record, valid only when buildFound is true.
	build buildFile
	// buildFound reports whether an open build record exists.
	buildFound bool
	// runs holds the open build's verification runs when they were loaded.
	runs []verifyrun.Run
	// records maps change ID to its saved Change Card for bound roles.
	records map[string]storedChangeCard
	// skepticRecords holds every saved card, loaded only when a Skeptic
	// role without a checklist needs its binding selected from the full
	// set. It stays separate from records: the full set must never widen
	// the bound-ID facts other roles' milestone rows derive from.
	skepticRecords map[string]storedChangeCard
	// pendingActivities identifies the role's unfinished Highbay operation.
	pendingActivities map[string]bool
}

// derivedProgressMilestones maps one exact assignment to its recorded
// milestones. Role and handle come from the authenticated caller (report
// reads) or the snapshot role entry (workspace reads); changeID bounds the
// guide and skeptic rows, and work bounds a Builder or Tester report cycle
// when the caller already derived it. Rows appear only for transitions the
// saved state records for that assignment, in catalog order.
func (c *ControlPlane) derivedProgressMilestones(
	role, handle, changeID string, work *BuildWork, facts milestoneContext,
) []*genhighbay.ProgressMilestone {
	switch role {
	case string(CallerTestWriter):
		if facts.buildFound && facts.build.TestWriter.State == testsAccepted &&
			(work == nil || work.ReportNumber == facts.build.ReportNumber) {
			return []*genhighbay.ProgressMilestone{{
				Kind: milestoneKindTestsAccepted, Title: "Tests accepted", Status: "done",
			}}
		}
	case string(CallerBuilder):
		return c.builderProgressMilestones(handle, facts)
	case string(CallerSkeptic):
		// The bound change may have been selected from the full saved
		// set (no saved checklist), so consult that set beside the
		// bound-ID facts.
		record, ok := facts.records[changeID]
		if !ok {
			record, ok = facts.skepticRecords[changeID]
		}
		if ok && skepticReviewComplete(record) {
			return []*genhighbay.ProgressMilestone{reviewSubmittedMilestone()}
		}
	case string(CallerGuide):
		if record, ok := facts.records[changeID]; ok && designUpdateTaken(record) {
			return []*genhighbay.ProgressMilestone{{
				Kind: milestoneKindDesignUpdateTaken, Title: "Design update taken", Status: "done",
			}}
		}
	}
	return nil
}

// reviewSubmittedMilestone is the one "Review submitted" row shape, shared
// by the derivation and the settled-work retire so the wording cannot drift.
func reviewSubmittedMilestone() *genhighbay.ProgressMilestone {
	return &genhighbay.ProgressMilestone{
		Kind: milestoneKindReviewSubmitted, Title: "Review submitted", Status: "done",
	}
}

// builderProgressMilestones derives a Builder's slice-check and verification
// rows from the open build bound to the builder's slot by handle. A handle
// with no slot in the current Studio build has no current assignment, so it
// derives nothing.
func (c *ControlPlane) builderProgressMilestones(
	handle string, facts milestoneContext,
) []*genhighbay.ProgressMilestone {
	if !facts.buildFound {
		return nil
	}
	build := facts.build
	var rows []*genhighbay.ProgressMilestone
	slot := -1
	for _, worker := range build.WorkerSlots {
		if worker.Handle == handle {
			slot = worker.Slot
			break
		}
	}
	if slot < 0 {
		return nil
	}
	if sliceCheckPassed(build, slot) {
		rows = append(rows, &genhighbay.ProgressMilestone{
			Kind: milestoneKindSliceCheckPassed, Title: "Slice check passed", Status: "done",
		})
	}
	if row := c.verificationProgressMilestone(build, facts); row != nil {
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil
	}
	return rows
}

// sliceCheckPassed reports whether the slot's current assignment slice has a
// passed check at the build's current base generation. While the slot has a
// working slice, earlier slices belong to finished assignments and derive
// nothing; between slices, the most recent checked slice is the assignment's
// last completed work.
func sliceCheckPassed(build buildFile, slot int) bool {
	if activeSliceIndexForSlot(build, slot) >= 0 {
		return false
	}
	for i := len(build.Slices) - 1; i >= 0; i-- {
		slice := build.Slices[i]
		if slice.WorkerSlot != slot {
			continue
		}
		if slice.State != "checked" || slice.BaseGeneration != build.BaseGeneration {
			return false
		}
		return slice.LastCheckPassed != nil && *slice.LastCheckPassed
	}
	return false
}

// verificationProgressMilestone derives the current verification attempt's
// row from the saved runs of this build whose inputs are still current:
// verificationInputsCurrent binds each run to its target, base generation,
// assembled commit, and selected tests, so runs for earlier targets or with
// superseded inputs never surface here, and among current-input runs only
// the newest attempt shows.
func (c *ControlPlane) verificationProgressMilestone(
	build buildFile, facts milestoneContext,
) *genhighbay.ProgressMilestone {
	record, ok := facts.records[build.ChangeID]
	if !ok {
		return nil
	}
	var latest *verifyrun.Run
	for i := range facts.runs {
		run := &facts.runs[i]
		if !c.verificationInputsCurrent(record, build, true, run.Request) {
			continue
		}
		if latest == nil || run.Request.AcceptedAt.After(latest.Request.AcceptedAt) {
			latest = run
		}
	}
	if latest == nil {
		return nil
	}
	row := &genhighbay.ProgressMilestone{Kind: milestoneKindVerification, Title: "Verification"}
	detail := "Did not pass"
	switch latest.State.Kind {
	case verifyrun.StateRunning:
		row.Status = "in_progress"
		detail = "Running"
	case verifyrun.StateCompleted:
		if latest.Passed() {
			row.Status = "done"
			detail = "Passed"
		} else {
			row.Status = "failed"
		}
	case verifyrun.StateNotCompleted:
		row.Status = "failed"
	default:
		return nil
	}
	row.Detail = &detail
	return row
}

// skepticReviewComplete is the one predicate for "the Skeptic's review of
// this change's latest revision is saved": a completed review of the latest
// revision, or a reported early-agreement review while that revision is in
// force. A newer pending proposal makes the earlier review a different
// assignment's fact. The milestone derivation and the settled-work retire
// both call it, and the Skeptic work read's no-work outcome must call it too,
// so the row, the retire, and the Skeptic's own read cannot disagree.
func skepticReviewComplete(record storedChangeCard) bool {
	switch record.latest().skepticStatus {
	case skepticStatusReviewed, skepticStatusSameModelFamily:
		return true
	}
	return record.proposed == nil && record.earlyAgreementReview.ReportDigest != ""
}

// designUpdateTaken reports whether the bound change's latest revision is
// the result an applied design update produced.
func designUpdateTaken(record storedChangeCard) bool {
	latest := record.latest().card.RequestRevision
	for _, update := range record.designUpdates {
		if applied, ok := update.standingResult(); ok && applied.RequestRevision == latest {
			return true
		}
	}
	return false
}

// progressMilestoneFacts loads the saved facts for one derivation beside an
// already-loaded open build: its verification runs when configured, and the
// Change Cards bound to the given change IDs. Callers hold at least the
// card store read lock, matching the other snapshot enrichment loads. A load
// failure records an errored span and leaves that fact absent, so the read
// it enriches still succeeds with fewer rows.
func (c *ControlPlane) progressMilestoneFacts(
	ctx context.Context, build buildFile, buildFound bool, changeIDs ...string,
) milestoneContext {
	facts := milestoneContext{build: build, buildFound: buildFound, records: make(map[string]storedChangeCard)}
	if build.ChangeID != "" && !slices.Contains(changeIDs, build.ChangeID) {
		changeIDs = append(changeIDs, build.ChangeID)
	}
	if buildFound && c.runsDir != "" {
		runs, damaged, err := verifyrun.ListBuild(c.runsDir, c.team.Owner, build.Number, build.StartedAt)
		if err != nil {
			_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.read_verification_runs_for_milestones")
			span.RecordError(err)
			span.SetStatus(codes.Error, "read verification runs for progress milestones")
			span.End()
		} else {
			facts.runs = runs
			c.recordDamagedRuns(ctx, "highbay.controlplane.read_verification_runs_for_milestones", build.ChangeID, damaged)
		}
	}
	seen := make(map[string]bool, len(changeIDs))
	for _, id := range changeIDs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		record, found, err := c.cards.loadWorkflow(id)
		if err != nil {
			_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.read_card_for_milestones")
			span.RecordError(err)
			span.SetStatus(codes.Error, "read Change Card for progress milestones")
			span.End()
			continue
		}
		if found && record.owner == c.team.Owner {
			facts.records[id] = record
		}
	}
	return facts
}

// composeProgressMilestoneEntries derives milestones for every snapshot role
// and attaches them to the role entry, and to the role's progress checklist
// when it has one. Binding identity comes fresh from saved facts: the open
// build by handle for Builder and Tester roles, the bound change (the
// progress change, else the active change) for guide roles, and the
// Skeptic checklist's own change (else its latest complete review's
// change) for the skeptic role.
func (c *ControlPlane) composeProgressMilestoneEntries(
	snapshot *genhighbay.TeamSnapshot, facts milestoneContext,
) {
	if snapshot == nil {
		return
	}
	for _, role := range snapshot.Roles {
		if role == nil {
			continue
		}
		changeID := boundProgressChangeID(role)
		if role.Role == string(CallerSkeptic) {
			changeID = skepticBoundChangeID(role, facts.skepticRecords)
			// A completion row belongs to the previous review. Do not
			// attach it to a different change's live work or attention.
			state := teamAgentState(WorkspaceTeam{PendingActivities: facts.pendingActivities}, role, roleAttentionContext{})
			_, needsInput := state.AsNeedsTerminalInput()
			if role.ActiveChangeID != nil && *role.ActiveChangeID != changeID &&
				(facts.pendingActivities[RoleActivityKey(role.Role, role.Handle)] ||
					role.Assignment == "unread" || role.Assignment == "nothing_owed" || needsInput) {
				role.Milestones = nil
				continue
			}
		}
		rows := c.derivedProgressMilestones(role.Role, role.Handle, changeID, nil, facts)
		if len(rows) == 0 {
			continue
		}
		role.Milestones = rows
		if role.Progress != nil {
			role.Progress.Milestones = rows
		}
	}
}

// skepticBoundChangeID returns the Change Card the Skeptic entry's
// milestones and checklist retirement are about. A saved checklist names
// its change: report_progress validated that change as the caller's own
// when the checklist was saved, so whether the checklist retires is a
// question about that change — is the review it describes complete? With
// no checklist, the binding is the change of the latest complete review
// whose design is still open — once that proposal is agreed, the
// Skeptic's work there is settled and the entry stays silent rather than
// showing the submitted row under a long-finished change forever. The
// server-observed active change is never a source: it can name a third
// card that neither the checklist nor any review is about. What the
// Skeptic owes next is a different selection (deriveSkepticOwed, oldest
// owed first) answering what to do next; this binding answers which card
// the entry's own record is about, so the two cannot disagree about the
// checklist.
func skepticBoundChangeID(
	role *genhighbay.TeamRoleState, records map[string]storedChangeCard,
) string {
	if role.Progress != nil && role.Progress.ChangeID != nil {
		return *role.Progress.ChangeID
	}
	bound := ""
	var boundSeq uint64
	for _, rec := range records {
		if rec.card == nil || !skepticReviewComplete(rec) || !roleHasOpenDesign(role.Role, rec) {
			continue
		}
		latest := rec.latest()
		seq := cmp.Or(latest.skepticPass.DraftSeq, latest.draftSeq)
		if bound == "" || seq > boundSeq || (seq == boundSeq && rec.card.ChangeID < bound) {
			bound, boundSeq = rec.card.ChangeID, seq
		}
	}
	return bound
}

// boundProgressChangeID returns the change a role's checklist or activity is
// bound to, for milestone derivation.
func boundProgressChangeID(role *genhighbay.TeamRoleState) string {
	if role.Progress != nil && role.Progress.ChangeID != nil {
		return *role.Progress.ChangeID
	}
	if role.ActiveChangeID != nil {
		return *role.ActiveChangeID
	}
	return ""
}

// composeProgressMilestonesForSnapshot loads the open build, its runs, and
// the bound Change Cards for a team snapshot that carries none of them, then
// composes milestone rows onto its roles. A load failure records an errored
// span and leaves the snapshot unchanged, matching the settled-work retire
// helper's isolation so live team reads stay available.
func (c *ControlPlane) composeProgressMilestonesForSnapshot(
	ctx context.Context, snapshot *genhighbay.TeamSnapshot, pendingActivities map[string]bool,
) {
	if snapshot == nil {
		return
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.compose_progress_milestones")
	defer span.End()
	c.mu.RLock()
	defer c.mu.RUnlock()
	build, found, err := c.cards.loadOpenBuild()
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "load open build for progress milestones")
		return
	}
	var bound []string
	for _, role := range snapshot.Roles {
		if role != nil {
			bound = append(bound, boundProgressChangeID(role))
		}
	}
	facts := c.progressMilestoneFacts(ctx, build, found, bound...)
	facts.pendingActivities = pendingActivities
	// A Skeptic role with no saved checklist binds to the change of its
	// latest complete review, selected from every saved card. Load that
	// full set only for the binding, into skepticRecords, so other
	// roles keep deriving from the bound-ID facts alone. A scan failure
	// keeps the bound-ID facts and leaves the Skeptic unbound.
	needsReviewBinding := false
	for _, role := range snapshot.Roles {
		if role != nil && role.Role == string(CallerSkeptic) &&
			(role.Progress == nil || role.Progress.ChangeID == nil) {
			needsReviewBinding = true
			break
		}
	}
	if needsReviewBinding {
		if scanned, _, scanErr := c.cards.scan(); scanErr == nil {
			facts.skepticRecords = make(map[string]storedChangeCard, len(scanned))
			for _, record := range scanned {
				if record.owner == c.team.Owner && record.card != nil {
					facts.skepticRecords[record.card.ChangeID] = record
				}
			}
		} else {
			_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.scan_cards_for_milestones")
			span.RecordError(scanErr)
			span.SetStatus(codes.Error, "scan Change Cards for progress milestones")
			span.End()
		}
	}
	c.composeProgressMilestoneEntries(snapshot, facts)
}
