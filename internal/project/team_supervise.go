// This file keeps the team observation current for the server's lifetime: it
// follows this project's terminals in herdr-core, reads the project's Chorus
// swarm, and posts assignment and review notices when a role has work to read.
package project

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	goa "goa.design/goa/v3/pkg"
)

type (
	// pendingNoticeBatch groups unnotified assignment generations that resolve to
	// the same Chorus recipient handle and wakeup text within one supervisor pass.
	pendingNoticeBatch struct {
		handle string
		role   string
		text   string
		owed   []controlplane.AssignmentGeneration
	}
)

const (
	// skepticReviewChannelUpdate tells both newly started and already waiting reviewers where to report a saved outcome.
	skepticReviewChannelUpdate = "After Highbay accepts a review or recheck, post one short update in Project channel. " +
		"Say what you checked and what you found. Leave proposal readiness to Highbay. " +
		"Name anyone who must act next in plain words without @mentions. Highbay alerts the Architect and shows the person any decision. " +
		"Keep detailed findings in the saved review. Never repeat a posted update when retrying a review. " +
		"If you cannot post in Project channel, leave the review saved and continue. "

	// teamRetryDelay is the pause before herdr-core or Chorus is tried again
	// after a failure. The loops retry for as long as the server runs.
	teamRetryDelay = 2 * time.Second
	// managedTerminalCheckTimeout bounds the time one terminal lookup can hold
	// the team lock and pause delivery of other terminal events.
	managedTerminalCheckTimeout = 2 * time.Second
	// teamAssignmentInterval is how often assignments are read when nothing
	// else prompts a read.
	teamAssignmentInterval = 30 * time.Second
	// chorusViewWait is how long one Chorus read waits for the swarm to
	// change, in seconds.
	chorusViewWait = 60
)

// Supervise keeps the team observation current until ctx or the server's
// lifetime ends, then returns nil. Losing herdr-core or Chorus is not a
// reason to return: each loop marks its facts unknown and tries again.
func (s *Server) Supervise(
	ctx context.Context, assignments controlplane.AssignmentReader, changed chan struct{},
) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.team.dependencies.Lifetime, cancel)
	defer stop()
	s.team.Lock()
	s.team.wakeAssignments = changed
	s.team.Unlock()
	var loops sync.WaitGroup
	loops.Go(func() { s.followTerminals(ctx, changed) })
	loops.Go(func() { s.followChorus(ctx, changed) })
	s.followAssignments(ctx, assignments, changed)
	loops.Wait()
	return nil
}

// assignmentNotice tells a role how to find and act on current work.
func assignmentNotice(owed controlplane.AssignmentGeneration) string {
	switch owed.Role {
	case "guide":
		if owed.NoticeKind == controlplane.NoticeSkepticFollowup {
			// Quoting the ID keeps it readable as data. Escape @ so a
			// change ID cannot mention another Chorus participant.
			changeID := strings.ReplaceAll(strconv.Quote(owed.ChangeID), "@", "\\u0040")
			return "Highbay: The Skeptic's review needs your attention. " +
				"Call get_change with change_id " + changeID + ". " +
				"Call get_studio_snapshot for that change using proposed_revision.request_revision when present, otherwise request_revision. " +
				"Repair open defects, then save a revised proposal for the Skeptic to recheck. " +
				"For a needs_decision finding whose stale_target is false and that has no addressed_by_decision_key, link a Decision and ask the person to answer it. " +
				"Use record_dissent_response to explain why you kept the design after a dissent."
		}
	case "skeptic":
		return "Highbay: design review is waiting. For each change from list_changes, read get_change to find pending proposals and any early_agreement_review whose reported field is false. Read that review's proposal_revision with get_studio_snapshot and submit it with empty rechecks. For a current proposal, read the exact earlier revisions in based_on and check that the combined design fulfills their commitments together. Check each issue listed in defects_to_recheck. Use submit_design_review on the exact reviewed_revision. " + skepticReviewChannelUpdate + "When no reviews remain, wait for the next assignment in Project channel. Highbay does not read replies to this assignment notice."
	case "builder":
		switch owed.NoticeKind {
		case controlplane.NoticeBuilderCopyReady:
			return fmt.Sprintf("Highbay: your working copy passed the owner's recheck. Call get_builder_assignment for change %q to continue.", owed.ChangeID)
		case controlplane.NoticeVerificationRepair:
			return "Highbay: verification did not pass for the assembled candidate. Use list_builder_assignments, get_builder_assignment, list_verifications, and get_verification to reopen your service slice and inspect the public findings, repair the slice, run check_project, and call verify_change again. Highbay reads no replies."
		case controlplane.NoticeVerificationHoldout:
			return "Highbay: build-level verification did not pass on a hidden holdout check. Use list_builder_assignments, get_builder_assignment, and get_verification to reopen your service slice, review the agreed design, Story flows, and cross-service behavior, repair any gaps, run check_project, and call verify_change again. Highbay reads no replies."
		default:
			return "Highbay: you have an unread assignment. Use list_builder_assignments and get_builder_assignment to read it. Highbay reads no replies."
		}
	case "test_writer":
		return "Highbay: you have unread test work or a verdict. Call get_test_writer_assignment to read it and follow its next_actions. Highbay reads no replies."
	}
	return ""
}

// teamOutage records that herdr-core or Chorus could not be used, without
// the dependency's own text, which may hold paths or peer output.
func teamOutage(ctx context.Context, name, dependency string, err error) {
	_, span := otel.Tracer("highbay/project").Start(ctx, name)
	defer span.End()
	span.SetAttributes(attribute.String("team.dependency", dependency), attribute.Bool("team.connection_closed", errors.Is(err, hc.ErrClosed)))
	span.RecordError(errors.New(dependency + " is unavailable"))
	span.SetStatus(codes.Error, "team dependency unavailable")
}

// notModified reports Chorus's answer that the swarm did not change within
// the wait.
func notModified(err error) bool {
	var refusal *goa.ServiceError
	return errors.As(err, &refusal) && refusal.Name == "not_modified"
}

// signalChange asks for a fresh assignment read unless one is already asked
// for.
func signalChange(changed chan<- struct{}) {
	select {
	case changed <- struct{}{}:
	default:
	}
}

// waitTeamRetry pauses before a retry. It reports false when ctx ended.
func waitTeamRetry(ctx context.Context) bool {
	timer := time.NewTimer(teamRetryDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// owedNoticeKey distinguishes per-handle Studio Builder notices from role-wide notices.
func owedNoticeKey(owed controlplane.AssignmentGeneration) string {
	if owed.Handle != "" {
		return owed.Role + "/" + owed.Handle
	}
	return owed.Role
}

// owedGenerationKey pairs owedNoticeKey with owed.Generation so overlapping
// Change Card reviews track independent notification state per revision.
func owedGenerationKey(owed controlplane.AssignmentGeneration) [2]string {
	return [2]string{owedNoticeKey(owed), owed.Generation}
}

// followTerminals keeps a subscription to this project's terminals open,
// dialing herdr-core again whenever the connection ends.
func (s *Server) followTerminals(ctx context.Context, changed chan<- struct{}) {
	project := s.state.Record.ID
	outage := false
	for ctx.Err() == nil {
		err := s.subscribeTerminals(ctx, project, changed)
		established := s.team.observed.terminalsSeen()
		s.team.observed.terminalsLost()
		signalChange(changed)
		if ctx.Err() != nil {
			return
		}
		if established || !outage {
			// One span per outage, not one per retry.
			teamOutage(ctx, "highbay.team.terminals_unavailable", "hc", err)
		}
		outage = true
		if !waitTeamRetry(ctx) {
			return
		}
	}
}

// subscribeTerminals follows the project's terminals over the shared
// connection until that connection or ctx ends.
func (s *Server) subscribeTerminals(ctx context.Context, project string, changed chan<- struct{}) error {
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return err
	}
	return client.SubscribeEvents(ctx, map[string]string{labelProject: project}, func(update hc.StreamUpdate) {
		s.team.observed.applyTerminals(update, project)
		s.reconcileObservedManagedTerminals(ctx, client, update, project)
		signalChange(changed)
	})
}

// reconcileObservedManagedTerminals records the end of saved sessions when
// Herdr Core confirms they ended or the role no longer owns their terminal.
// A snapshot can predate a completed restart, so it only triggers a lookup.
func (s *Server) reconcileObservedManagedTerminals(
	ctx context.Context, client TeamTerminals, update hc.StreamUpdate, project string,
) {
	switch update := update.(type) {
	case hc.Event:
		switch change := update.Change.(type) {
		case hc.Finished, hc.Removed, hc.Lost:
			s.recordObservedTerminalEnd(ctx, update.Terminal)
		case hc.LabelsChanged:
			for _, binding := range s.state.managedTerminalBindings() {
				if update.Terminal == binding.address && !binding.matches(change.Labels, project) {
					s.recordObservedTerminalEnd(ctx, binding.address)
				}
			}
		}
	case hc.Snapshot, hc.Missed:
		if !s.team.TryLock() {
			return
		}
		defer s.team.Unlock()
		if s.team.closed {
			return
		}
		// A fresh lookup under the team lock distinguishes a stale snapshot
		// from a real end without changing a replacement's binding.
		checkCtx, cancel := context.WithTimeout(ctx, managedTerminalCheckTimeout)
		defer cancel()
		for _, binding := range s.state.managedTerminalBindings() {
			if checkCtx.Err() != nil {
				return
			}
			if s.team.observed.hasLiveManagedTerminal(binding, project) {
				continue
			}
			terminal, err := client.Get(checkCtx, binding.address)
			if err != nil && !errors.Is(err, hc.ErrNotFound) {
				teamOutage(ctx, "highbay.team.check_managed_terminal", "hc", err)
				continue
			}
			if err != nil || terminal.State != hc.StateLive || !binding.matches(terminal.Labels, project) {
				s.recordObservedTerminalEnd(ctx, binding.address)
			}
		}
	}
}

// recordObservedTerminalEnd persists an observed end and records a write failure.
func (s *Server) recordObservedTerminalEnd(ctx context.Context, terminal string) {
	if err := s.state.confirmManagedTerminalEnded(terminal); err != nil {
		teamOutage(ctx, "highbay.team.record_terminal_end", "project_state", err)
	}
}

// followChorus reads the project's swarm from Chorus, waiting for each
// change, and resolves the Chorus server again after a failed read.
func (s *Server) followChorus(ctx context.Context, changed chan<- struct{}) {
	etag := ""
	connected := true
	for ctx.Err() == nil {
		view, err := s.readChorus(ctx, etag)
		switch {
		case err == nil:
			etag, connected = view.Etag, true
			s.team.observed.chorusRead(view, true)
			signalChange(changed)
			continue
		case notModified(err):
			connected = true
			s.team.observed.chorusRead(nil, true)
			continue
		case ctx.Err() != nil:
			return
		}
		s.team.observed.chorusRead(nil, false)
		signalChange(changed)
		if connected {
			teamOutage(ctx, "highbay.team.chorus_unavailable", "chorus", err)
		}
		etag, connected = "", false
		if !waitTeamRetry(ctx) {
			return
		}
	}
}

// readChorus reads the project's swarm, waiting up to chorusViewWait for it
// to differ from the view named by etag.
func (s *Server) readChorus(ctx context.Context, etag string) (*genchorus.SwarmView, error) {
	chorus, err := s.team.chorus.client(ctx, s.team.dependencies.ConnectChorus)
	if err != nil {
		return nil, err
	}
	record, _ := s.currentTeam()
	payload := &genchorus.ViewPayload{Swarm: record.Team, Wait: chorusViewWait}
	if etag != "" {
		payload.IfNoneMatch = &etag
	}
	view, err := chorus.View(ctx, payload)
	if err != nil && !notModified(err) {
		s.team.chorus.forget(chorus)
	}
	return view, err
}

// followAssignments reads the open build's assignments at start, whenever
// the build, terminals or swarm change, and every teamAssignmentInterval.
func (s *Server) followAssignments(ctx context.Context, read controlplane.AssignmentReader, changed <-chan struct{}) {
	ticker := time.NewTicker(teamAssignmentInterval)
	defer ticker.Stop()
	designNotices := make(map[controlplane.ArchitectTask]designUpdateNotice)
	for {
		assignments, ok := s.refreshAssignments(ctx, read)
		if ok {
			s.notifyDesignUpdates(ctx, assignments.PendingDesignUpdates, designNotices)
			s.resumeManagedWorkers(ctx, read, assignments)
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-ticker.C:
		}
	}
}

// refreshAssignments records current work, ends workers of merged or dropped
// builds, and posts assignment and review notices in Chorus.
func (s *Server) refreshAssignments(
	ctx context.Context, read controlplane.AssignmentReader,
) (controlplane.TeamAssignments, bool) {
	assignments, err := read(ctx)
	if err != nil {
		s.team.observed.assignmentsRead(controlplane.TeamAssignments{}, false)
		return controlplane.TeamAssignments{}, false
	}
	s.team.observed.assignmentsRead(assignments, true)
	if build := assignments.BuildIdentity; build != nil && (assignments.Merged || assignments.Dropped) {
		if err := s.StopWorkers(ctx, *build); err != nil && ctx.Err() == nil {
			teamOutage(ctx, "highbay.team.stop_workers_failed", "hc", err)
		}
	}
	s.notifyAssignments(ctx, assignments)
	return assignments, true
}

// notifyAssignments posts at most one Chorus message per recipient and notice
// text across newly owed generations. Chorus wakes an idle agent for a mention.
// A recipient becomes eligible when it joins the channel.
func (s *Server) notifyAssignments(ctx context.Context, assignments controlplane.TeamAssignments) {
	record, roles := s.currentTeam()
	channel := "#" + record.Team
	var batches []pendingNoticeBatch
	for _, owed := range assignments.Unread {
		var worker teamRole
		if owed.Role == "guide" {
			worker = s.guide(record, roles)
		} else {
			for _, role := range roles {
				if role.Role == owed.Role && (owed.Handle == "" || role.Handle == owed.Handle) {
					worker = role
				}
			}
		}
		text := assignmentNotice(owed)
		if worker.Handle == "" || text == "" || s.team.observed.notifiedOf(owed) || !s.team.observed.listening(worker.Handle, channel) {
			continue
		}
		merged := false
		for i := range batches {
			if batches[i].handle == worker.Handle && batches[i].role == owed.Role && batches[i].text == text {
				batches[i].owed = append(batches[i].owed, owed)
				merged = true
				break
			}
		}
		if !merged {
			batches = append(batches, pendingNoticeBatch{
				handle: worker.Handle,
				role:   owed.Role,
				text:   text,
				owed:   []controlplane.AssignmentGeneration{owed},
			})
		}
	}
	for _, batch := range batches {
		chorus, err := s.team.chorus.client(ctx, s.team.dependencies.ConnectChorus)
		if err != nil {
			return
		}
		title := "Highbay"
		_, err = chorus.PostMessage(ctx, &genchorus.PostMessagePayload{
			Swarm: record.Team, Sender: highbayHandle(record), Kind: "service", Role: &title,
			To: channel, Text: "@" + batch.handle + " " + batch.text,
		})
		_, span := otel.Tracer("highbay/project").Start(ctx, "highbay.team.assignment_notice")
		span.SetAttributes(attribute.String("team.role", batch.role))
		if err != nil {
			s.team.chorus.forget(chorus)
			// Chorus's own text stays out of the span.
			span.RecordError(errors.New("assignment notice could not be posted"))
			span.SetStatus(codes.Error, "post assignment notice")
			span.End()
			return
		}
		span.End()
		s.team.observed.markNotified(batch.owed...)
	}
}

// terminalsSeen reports whether the terminal subscription is established.
func (o *teamObservation) terminalsSeen() bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.terminalsKnown
}

// notifiedOf reports whether Highbay already posted a notice for owed.
func (o *teamObservation) notifiedOf(owed controlplane.AssignmentGeneration) bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.notified[owedGenerationKey(owed)]
}

// markNotified records that Highbay posted a notice covering owed.
func (o *teamObservation) markNotified(owed ...controlplane.AssignmentGeneration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.notified == nil {
		o.notified = make(map[[2]string]bool, len(owed))
	}
	for _, item := range owed {
		o.notified[owedGenerationKey(item)] = true
	}
}
