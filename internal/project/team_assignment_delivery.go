// This file records when a role received work and when it next used Highbay.
// The assignment supervisor uses those observations to deliver one reminder.
package project

import (
	"iter"
	"maps"
	"slices"
	"time"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
)

type (
	// assignmentNoticeKey identifies an exact assignment across its first read.
	assignmentNoticeKey struct {
		role       string
		handle     string
		generation string
	}

	// assignmentDelivery is retained while the work exists. A failed post
	// neither announces work nor consumes its one reminder.
	assignmentDelivery struct {
		observedAt time.Time
		firstTurn  assignmentTurn
		firstSeq   int
		announced  bool
		reminded   bool
	}

	// roleRequests records the real Highbay activity of one authenticated handle.
	roleRequests struct {
		lastActivity time.Time
		active       int
		turn         assignmentTurn
	}

	// assignmentTurn describes one live terminal. unknown also covers competing
	// terminals or a terminal feed that is disconnected.
	assignmentTurn struct {
		terminal string
		created  uint64
		number   uint64
		kind     assignmentTurnKind
	}
	assignmentTurnKind uint8

	// assignmentRecipient captures the evidence for one delivery decision.
	assignmentRecipient struct {
		turn     assignmentTurn
		requests roleRequests
		readSeq  int
	}
)

const (
	assignmentTurnUnknown assignmentTurnKind = iota
	assignmentTurnUnreported
	assignmentTurnBusy
	assignmentTurnComplete
)

// beginAgentOperation holds a reminder while a role uses a Highbay operation.
// The endpoint policy calls it after transport authentication released Server.mu.
func (s *Server) beginAgentOperation(principal controlplane.Principal) func() {
	switch principal.Kind {
	case controlplane.CallerGuide, controlplane.CallerSkeptic, controlplane.CallerBuilder, controlplane.CallerTestWriter:
		role := teamRole{Role: string(principal.Kind), Handle: principal.CallerID}
		s.team.observed.beginRoleRequest(role, s.team.dependencies.Shell, s.now())
		return func() { s.team.observed.finishRoleRequest(role.Handle, s.now()) }
	default:
		return nil
	}
}

// noticeKey keeps Builder slots and otherwise identical role generations
// independent.
func noticeKey(work controlplane.AssignmentGeneration) assignmentNoticeKey {
	return assignmentNoticeKey{role: work.Role, handle: work.Handle, generation: work.Generation}
}

// assignmentReminder points back to the owning read after an agent has
// already opened its work. It does not claim the assignment is unread.
func assignmentReminder(work controlplane.AssignmentGeneration) string {
	switch work.Role {
	case "guide":
		if work.DesignUpdate != nil {
			_, notice := architectLaunchTask(*work.DesignUpdate, nil)
			return "Highbay reminder: " + notice
		}
	case "skeptic":
		return "Highbay reminder: a design review still needs your action. Call get_skeptic_assignment and follow its next_actions."
	case "builder":
		return "Highbay reminder: a build assignment still needs your action. Call get_builder_assignment and follow its next_actions."
	case "test_writer":
		return "Highbay reminder: a test assignment still needs your action. Call get_test_writer_assignment and follow its next_actions."
	}
	return ""
}

// observeAssignmentTurn reports turn evidence from one role's terminals.
// A terminal at its shell or starting up cannot prove the coding agent is idle.
func observeAssignmentTurn(shell string, terminals iter.Seq[hc.Terminal]) assignmentTurn {
	turn := assignmentTurn{kind: assignmentTurnUnreported}
	seen := false
	for terminal := range terminals {
		if terminal.State != hc.StateLive {
			continue
		}
		if seen {
			return assignmentTurn{}
		}
		seen = true
		turn = assignmentTurn{
			terminal: terminal.Address, created: terminal.CreatedMS, number: terminal.Turn,
			kind: assignmentTurnBusy,
		}
		if terminal.Reason != "" || !hc.RoleRunning(terminal, shell) {
			continue
		}
		switch {
		case !terminal.Reported && terminal.Status == nil:
			turn.kind = assignmentTurnUnreported
		case terminal.Reported && terminal.Status != nil &&
			(terminal.Status.State == "idle" || terminal.Status.State == "done"):
			turn.kind = assignmentTurnComplete
		}
	}
	return turn
}

// sameTerminal compares the actual process lifetime whose turn counter is known.
func (t assignmentTurn) sameTerminal(other assignmentTurn) bool {
	return t.terminal != "" && t.terminal == other.terminal && t.created == other.created
}

// canRemind applies the same rule to every role. For a terminal without a
// turn signal, quiet time uses the existing Chorus presence horizon.
func (r assignmentRecipient) canRemind(
	now time.Time, delivery assignmentDelivery, work controlplane.AssignmentGeneration,
) bool {
	if !work.Owed() || delivery.reminded || delivery.observedAt.IsZero() || r.requests.active != 0 {
		return false
	}
	switch r.turn.kind {
	case assignmentTurnComplete:
		if r.turn.sameTerminal(r.requests.turn) && r.turn.number <= r.requests.turn.number {
			return false
		}
		if r.turn.sameTerminal(delivery.firstTurn) {
			return r.turn.number > delivery.firstTurn.number
		}
		// A new terminal's first completed turn can count if it started after
		// work was delivered. Its counter cannot be compared to an old terminal's.
		return r.turn.number > 0 && r.turn.created > 0 &&
			!terminalTime(r.turn.created).Before(delivery.observedAt.Truncate(time.Millisecond))
	case assignmentTurnUnreported:
		if delivery.firstSeq > 0 {
			if r.readSeq < delivery.firstSeq {
				return false
			}
		} else if work.Unread() {
			return false
		}
		return now.Sub(delivery.observedAt) >= chorusOnlineWindow &&
			now.Sub(r.requests.lastActivity) >= chorusOnlineWindow
	default:
		return false
	}
}

// assignmentRecipient reads the joined role's latest terminal and request
// activity together with its read sequence in the exact Project channel.
func (o *teamObservation) assignmentRecipient(
	role teamRole, channel, shell string,
) (assignmentRecipient, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if !o.listeningLocked(role.Handle, channel) {
		return assignmentRecipient{}, false
	}
	recipient := assignmentRecipient{
		turn: o.assignmentTurnLocked(role, shell), requests: o.requests[role.Handle],
	}
	for _, conversation := range o.view.Channels {
		if conversation.Name != channel {
			continue
		}
		for _, position := range conversation.Positions {
			if position.Handle == role.Handle {
				recipient.readSeq = position.ReadSeq
				return recipient, true
			}
		}
	}
	return recipient, true
}

// assignmentTurnLocked selects the terminal facts already observed for role.
// The caller holds the observation lock.
func (o *teamObservation) assignmentTurnLocked(role teamRole, shell string) assignmentTurn {
	if !o.terminalsKnown {
		return assignmentTurn{}
	}
	return observeAssignmentTurn(shell, func(yield func(hc.Terminal) bool) {
		for _, terminal := range o.terminals {
			if matchesWorkerTerminal(terminal.Terminal, role) && !yield(terminal.Terminal) {
				return
			}
		}
	})
}

// observeAssignment records when a joined role's work was first seen. When an
// agent reads work before the scan, its request's turn is the earliest known
// baseline even if the terminal is already idle by the time of this read.
func (o *teamObservation) observeAssignment(
	work controlplane.AssignmentGeneration, recipient assignmentRecipient, now time.Time,
) assignmentDelivery {
	o.mu.Lock()
	defer o.mu.Unlock()
	key := noticeKey(work)
	if delivery, found := o.notices[key]; found {
		return delivery
	}
	if o.notices == nil {
		o.notices = make(map[assignmentNoticeKey]assignmentDelivery)
	}
	delivery := assignmentDelivery{observedAt: now, firstTurn: recipient.turn}
	if !work.Unread() && recipient.turn.sameTerminal(recipient.requests.turn) {
		delivery.firstTurn = recipient.requests.turn
	}
	o.notices[key] = delivery
	return delivery
}

// currentReminders retains only the batch items still eligible immediately
// before posting. The work slice belongs to this batch.
func (o *teamObservation) currentReminders(
	now time.Time, recipient assignmentRecipient, work []controlplane.AssignmentGeneration,
) []controlplane.AssignmentGeneration {
	o.mu.RLock()
	defer o.mu.RUnlock()
	eligible := work[:0]
	for _, generation := range work {
		if recipient.canRemind(now, o.notices[noticeKey(generation)], generation) {
			eligible = append(eligible, generation)
		}
	}
	return eligible
}

// notifiedOf reports whether the first notice has been delivered.
func (o *teamObservation) notifiedOf(work controlplane.AssignmentGeneration) bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.notices[noticeKey(work)].announced
}

// assignmentPosted records a successful Chorus post or the Architect's
// first instruction delivered by its managed terminal.
func (o *teamObservation) assignmentPosted(
	work controlplane.AssignmentGeneration, repeat bool, now time.Time, turn assignmentTurn, seq int,
) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.notices == nil {
		o.notices = make(map[assignmentNoticeKey]assignmentDelivery)
	}
	key := noticeKey(work)
	if repeat {
		delivery := o.notices[key]
		delivery.reminded = true
		o.notices[key] = delivery
		return
	}
	o.notices[key] = assignmentDelivery{
		observedAt: now, firstTurn: turn, firstSeq: seq, announced: true,
	}
}

// beginRoleRequest records the recipient before its authorized handler starts.
func (o *teamObservation) beginRoleRequest(role teamRole, shell string, now time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.requests == nil {
		o.requests = make(map[string]roleRequests)
	}
	requests := o.requests[role.Handle]
	requests.active++
	if !now.Before(requests.lastActivity) {
		requests.lastActivity = now
		requests.turn = o.assignmentTurnLocked(role, shell)
	}
	o.requests[role.Handle] = requests
}

// finishRoleRequest ends the in-flight hold and starts a fresh quiet period
// for a client that has no turn status.
func (o *teamObservation) finishRoleRequest(handle string, now time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	requests := o.requests[handle]
	requests.active--
	if now.After(requests.lastActivity) {
		requests.lastActivity = now
	}
	o.requests[handle] = requests
}

// retainRoleRequests forgets activity after a recipient leaves the project
// roster. An admitted request can still finish under an older role binding.
func (o *teamObservation) retainRoleRequests(guide string, roles []teamRole) {
	o.mu.Lock()
	defer o.mu.Unlock()
	maps.DeleteFunc(o.requests, func(handle string, requests roleRequests) bool {
		return requests.active == 0 && handle != guide && !slices.ContainsFunc(roles, func(role teamRole) bool {
			return role.Handle == handle
		})
	})
}
