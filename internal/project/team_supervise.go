// This file keeps the team observation current for the server's lifetime: it
// follows this project's terminals in herdr-core, reads the project's Chorus
// swarm, and posts assignment and review notices when a role has work to read.
package project

import (
	"context"
	"errors"
	"slices"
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
		worker teamRole
		text   string
		kind   assignmentPost
		work   []controlplane.AssignmentGeneration
		// skepticReadBefore excludes observations that preceded a served read or failure.
		skepticReadBefore uint64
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
	cancel()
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
				"Call get_studio_snapshot for that change using proposed_revision.request_revision when present, otherwise request_revision. Open its relevant review evidence with read_design_detail. " +
				"Repair open defects, then save a revised proposal for the Skeptic to recheck. " +
				"For a needs_decision finding whose stale_target is false and that has no addressed_by_decision_key, link a Decision and ask the person to answer it. " +
				"Use record_dissent_response to explain why you kept the design after a dissent."
		}
	case "skeptic":
		return "Highbay: design review is waiting. Call get_skeptic_assignment: it names the exact change and revision you owe, the defect repairs to verdict when the work is a recheck, and, for a recheck, the earlier revision in based_on. Use submit_design_review with that review_id and exact reviewed_revision. " + skepticReviewChannelUpdate + "When no reviews remain, wait for the next assignment in Project channel. Highbay does not read replies to this assignment notice."
	case "builder":
		switch owed.NoticeKind {
		case controlplane.NoticeBuilderBuildEnded:
			return "Highbay: your build stopped or was replaced. Call get_builder_assignment before continuing."
		case controlplane.NoticeBuilderCopyReady:
			return "Highbay: your working copy passed the owner's recheck. Call get_builder_assignment to continue."
		case controlplane.NoticeVerificationRepair:
			return "Highbay: verification did not pass for the assembled candidate. Call get_builder_assignment to reopen your service slice and inspect the public findings. Repair the slice and run check_project. Highbay will start verification once the candidate is ready. Highbay reads no replies."
		case controlplane.NoticeVerificationHoldout:
			return "Highbay: build-level verification did not pass on a hidden holdout check. Call get_builder_assignment to reopen your service slice. Review the agreed design, Story flows, and cross-service behavior, repair any gaps, and run check_project. Highbay will start verification once the candidate is ready. Highbay reads no replies."
		default:
			return "Highbay: you have an unread assignment. Call get_builder_assignment to read it and follow its next actions. Highbay reads no replies."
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
		if event, ok := update.(hc.Event); ok {
			s.reconcileManagedTerminalEvent(ctx, event, project)
		}
		signalChange(changed)
	})
}

// reconcileManagedTerminalEvent records confirmed ends and ownership changes
// delivered by the terminal subscription.
func (s *Server) reconcileManagedTerminalEvent(ctx context.Context, event hc.Event, project string) {
	switch change := event.Change.(type) {
	case hc.Finished, hc.Removed:
		s.recordObservedTerminalEnd(ctx, event.Terminal)
	case hc.LabelsChanged:
		for _, binding := range s.state.trackedTerminalBindings() {
			if event.Terminal == binding.address && !binding.detached && !binding.matches(change.Labels, project) {
				s.recordObservedTerminalRelease(ctx, binding.address)
			}
		}
	}
}

// reconcileManagedTerminalInventory checks saved bindings after a stream gap.
// It runs on the assignment supervisor so a snapshot can wake it without
// waiting for a concurrent launch. Core confirms each suspect address under
// the team lock, since the snapshot can predate a completed replacement.
func (s *Server) reconcileManagedTerminalInventory(ctx context.Context) {
	project := s.state.Record.ID
	bindings := slices.DeleteFunc(s.state.trackedTerminalBindings(), func(binding managedTerminalBinding) bool {
		return !s.team.observed.managedTerminalNeedsCheck(binding, project)
	})
	if len(bindings) == 0 {
		return
	}
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return
	}
	client := s.team.terminals.connected()
	if client == nil {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, managedTerminalCheckTimeout)
	defer cancel()
	for _, binding := range bindings {
		if checkCtx.Err() != nil {
			return
		}
		terminal, err := client.Get(checkCtx, binding.address)
		if err != nil && !errors.Is(err, hc.ErrNotFound) {
			teamOutage(ctx, "highbay.team.check_managed_terminal", "hc", err)
			continue
		}
		if err != nil || terminal.State == hc.StateFinished {
			s.recordObservedTerminalEnd(ctx, binding.address)
		} else if !binding.detached && !binding.matches(terminal.Labels, project) {
			s.recordObservedTerminalRelease(ctx, binding.address)
		}
	}
}

// recordObservedTerminalEnd persists an observed end and records a write failure.
func (s *Server) recordObservedTerminalEnd(ctx context.Context, terminal string) {
	if err := s.state.confirmManagedTerminalEnded(terminal); err != nil {
		teamOutage(ctx, "highbay.team.record_terminal_end", "project_state", err)
	}
}

// recordObservedTerminalRelease records the label change without treating it
// as a process exit. A subsequent Core end can still resolve the address.
func (s *Server) recordObservedTerminalRelease(ctx context.Context, terminal string) {
	if err := s.state.releaseManagedTerminal(terminal); err != nil {
		teamOutage(ctx, "highbay.team.release_terminal", "project_state", err)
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

// followAssignments runs worker reconciliation on changes and periodic wakes.
// It also owns idle shutdown so a final pass can start owed workers before
// the server decides to stop.
func (s *Server) followAssignments(ctx context.Context, read controlplane.AssignmentReader, changed <-chan struct{}) {
	ticker := time.NewTicker(teamAssignmentInterval)
	defer ticker.Stop()
	window := s.team.dependencies.IdleWindow
	_, wait := s.idleDue(window)
	idle := time.NewTimer(wait)
	defer idle.Stop()
	s.runAssignmentPass(ctx, read)
	for {
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-ticker.C:
		case <-idle.C:
			stopped, next := s.stopIfIdle(ctx, read, window)
			if stopped {
				return
			}
			idle.Reset(next)
			continue
		}
		s.runAssignmentPass(ctx, read)
	}
}

// runAssignmentPass reconciles bound terminals and acts on current work. An
// unreadable assignment or an unresolved restart prevents idle shutdown.
func (s *Server) runAssignmentPass(ctx context.Context, read controlplane.AssignmentReader) bool {
	s.reconcileManagedTerminalInventory(ctx)
	assignments, ok := s.refreshAssignments(ctx, read)
	return ok && s.resumeManagedWorkers(ctx, read, assignments)
}

// refreshAssignments records current work, ends workers of merged or dropped
// builds, and posts assignment and review notices in Chorus.
func (s *Server) refreshAssignments(
	ctx context.Context, read controlplane.AssignmentReader,
) (controlplane.TeamAssignments, bool) {
	skepticReadBefore := s.team.observed.skepticQueueRevision()
	assignments, err := read(ctx)
	if err != nil {
		s.team.observed.assignmentsRead(controlplane.TeamAssignments{}, false)
		return controlplane.TeamAssignments{}, false
	}
	s.team.observed.assignmentsRead(assignments, true)
	if len(assignments.UnresolvedSkeptic) > 0 {
		skepticReadBefore = s.team.observed.observeUnresolvedSkepticQueue(skepticReadBefore)
	}
	if build := assignments.BuildIdentity; build != nil && (assignments.Merged || assignments.Dropped) {
		if err := s.StopWorkers(ctx, *build); err != nil && ctx.Err() == nil {
			teamOutage(ctx, "highbay.team.stop_workers_failed", "hc", err)
		}
	}
	s.notifyAssignments(ctx, assignments, skepticReadBefore)
	return assignments, true
}

// notifyAssignments delivers first notices and at most one reminder per exact
// generation. A Skeptic told to wait gets a fresh wake when the work can resume.
// A batch shares one Chorus message for the same role and text.
func (s *Server) notifyAssignments(
	ctx context.Context, assignments controlplane.TeamAssignments, skepticReadBefore uint64,
) {
	record, roles := s.currentTeam()
	channel := "#" + record.Team
	guide := s.guide(record, roles)
	s.team.observed.retainAssignmentRecipients(guide.Handle, roles)
	skepticQueueRecovered := s.team.observed.skepticQueueRecovered(skepticReadBefore)
	var batches []pendingNoticeBatch
	for work := range assignments.Generations {
		var worker teamRole
		if work.Role == "guide" {
			worker = guide
		} else {
			for _, role := range roles {
				if role.Role == work.Role && (work.Handle == "" || role.Handle == work.Handle) {
					worker = role
					break
				}
			}
		}
		if work.ArchitectTask != nil && work.Unread() && !s.team.observed.notifiedOf(work) {
			started := s.now()
			seq, err := s.wakeArchitect(ctx, controlplane.ArchitectNotice{Task: *work.ArchitectTask}, nil)
			if err != nil {
				if ctx.Err() == nil {
					teamOutage(ctx, "highbay.team.design_update_notice", "team", err)
				}
			} else {
				s.team.observed.assignmentPosted(work, initialAssignmentPost, started, seq, skepticReadBefore)
			}
			continue
		}
		recipient, joined := s.team.observed.assignmentRecipient(worker, channel)
		if !joined {
			continue
		}
		now := s.now()
		delivery := s.team.observed.observeAssignment(work, now)
		kind := initialAssignmentPost
		text := assignmentNotice(work)
		switch {
		case work.Role == "skeptic" && (skepticQueueRecovered ||
			(delivery.wakeAgain && len(assignments.UnresolvedSkeptic) == 0)):
			kind = skepticQueueAvailablePost
			text = "Highbay: design review work is available. Call get_skeptic_assignment and follow its next_actions."
		case work.Role == "skeptic" && len(assignments.UnresolvedSkeptic) > 0:
			if delivery.announced {
				continue
			}
			text = "Highbay: a design review is waiting. Highbay will notify you when it can read the assignment."
		case delivery.announced || !work.Unread():
			if !recipient.canRemind(now, delivery, work) {
				continue
			}
			kind = reminderAssignmentPost
			text = assignmentReminder(work)
		}
		if text == "" {
			continue
		}
		merged := false
		for i := range batches {
			if batches[i].worker.Handle == worker.Handle && batches[i].text == text {
				batches[i].work = append(batches[i].work, work)
				merged = true
				break
			}
		}
		if !merged {
			batches = append(batches, pendingNoticeBatch{
				worker:            worker,
				text:              text,
				kind:              kind,
				work:              []controlplane.AssignmentGeneration{work},
				skepticReadBefore: skepticReadBefore,
			})
		}
	}
	for _, batch := range batches {
		postCtx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.team.assignment_notice")
		span.SetAttributes(attribute.String("team.role", batch.worker.Role), attribute.Bool("team.reminder", batch.kind == reminderAssignmentPost))
		chorus, err := s.assignmentNoticeChorus(postCtx)
		var now time.Time
		var seq int
		if err == nil {
			now = s.now()
			// Recheck after resolving Chorus. A request starting after this
			// decision can overlap the post and cost the agent one extra turn.
			batch.work = s.team.observed.currentNoticeWork(now, channel, batch)
			if len(batch.work) == 0 {
				span.End()
				continue
			}
			seq, err = s.postAssignmentNotice(postCtx, chorus, record, batch.worker.Handle, batch.text)
		}
		if err != nil {
			// Chorus's own text stays out of the span.
			span.RecordError(errors.New("assignment notice could not be posted"))
			span.SetStatus(codes.Error, "post assignment notice")
			span.End()
			return
		}
		span.End()
		for _, work := range batch.work {
			s.team.observed.assignmentPosted(work, batch.kind, now, seq, batch.skepticReadBefore)
		}
		if batch.kind == skepticQueueAvailablePost {
			s.team.observed.acknowledgeSkepticQueue(batch.skepticReadBefore)
		}
	}
}

// terminalsSeen reports whether the terminal subscription is established.
func (o *teamObservation) terminalsSeen() bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.terminalsKnown
}
