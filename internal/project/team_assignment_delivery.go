// This file records when a role received work and when it next used Highbay.
// The assignment supervisor uses those observations to deliver one reminder.
package project

import (
	"maps"
	"slices"
	"time"

	"github.com/goadesign/highbay/internal/controlplane"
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
		firstSeq   int
		announced  bool
		reminded   bool
		// wakeAgain means the Skeptic was served no work after this review was
		// excluded by landing. Only this exact review can owe the extra wake.
		wakeAgain bool
		// skepticReadRevision orders served reads against notice reads and posts.
		skepticReadRevision uint64
	}

	// skepticQueueDelivery tracks whether an unavailable queue still needs a
	// recovery wake. Revision orders that fact against exact reads and posts.
	skepticQueueDelivery struct {
		revision uint64
		pending  bool
	}

	// assignmentPost determines which delivery fact a successful post records.
	assignmentPost uint8

	// roleRequests records the real Highbay activity of one authenticated handle.
	roleRequests struct {
		lastActivity time.Time
		active       int
	}

	// assignmentRecipient captures the evidence for one delivery decision.
	assignmentRecipient struct {
		requests roleRequests
		readSeq  int
	}
)

const (
	initialAssignmentPost assignmentPost = iota
	reminderAssignmentPost
	skepticQueueAvailablePost
)

// BeginOperation holds a reminder while a role uses a Highbay operation.
// The endpoint policy calls it after the caller is allowed to use that operation.
func (s *Server) BeginOperation(principal controlplane.Principal) func() {
	switch principal.Kind {
	case controlplane.CallerGuide, controlplane.CallerSkeptic, controlplane.CallerBuilder, controlplane.CallerTestWriter:
		role := teamRole{Role: string(principal.Kind), Handle: principal.CallerID}
		s.team.observed.beginRoleRequest(role, s.now())
		return func() { s.team.observed.finishRoleRequest(role.Handle, s.now()) }
	default:
		return func() {}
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
		if work.ArchitectTask != nil {
			_, notice := architectLaunchTask(*work.ArchitectTask, nil)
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

// canRemind applies one rule to every role and client. Delivery evidence
// is either the agent reading through the first notice posted in Project
// channel or opening the work before any notice was posted, or the work
// arriving in the agent's launch instruction, which is itself the
// delivery. The agent must then have stayed quiet for the whole Chorus
// presence window since the work was first observed and since its last
// Highbay request, with no request in flight. A terminal's turn status
// never qualifies or holds a reminder on its own: under watcher-first
// delivery a running watcher keeps a turn looking busy, and clients that
// report no turn were always judged by this same evidence.
func (r assignmentRecipient) canRemind(
	now time.Time, delivery assignmentDelivery, work controlplane.AssignmentGeneration,
) bool {
	if !work.Owed() || delivery.reminded || delivery.observedAt.IsZero() || r.requests.active != 0 {
		return false
	}
	if delivery.firstSeq > 0 && r.readSeq < delivery.firstSeq {
		return false
	}
	return now.Sub(delivery.observedAt) >= chorusOnlineWindow &&
		now.Sub(r.requests.lastActivity) >= chorusOnlineWindow
}

// assignmentRecipient reads the joined role's request activity together
// with its read sequence in the exact Project channel.
func (o *teamObservation) assignmentRecipient(
	role teamRole, channel string,
) (assignmentRecipient, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.assignmentRecipientLocked(role.Handle, channel)
}

// assignmentRecipientLocked reads the delivery evidence with o.mu held.
func (o *teamObservation) assignmentRecipientLocked(handle, channel string) (assignmentRecipient, bool) {
	if !o.listeningLocked(handle, channel) {
		return assignmentRecipient{}, false
	}
	recipient := assignmentRecipient{requests: o.requests[handle]}
	for _, conversation := range o.view.Channels {
		if conversation.Name != channel {
			continue
		}
		for _, position := range conversation.Positions {
			if position.Handle == handle {
				recipient.readSeq = position.ReadSeq
				return recipient, true
			}
		}
	}
	return recipient, true
}

// observeAssignment records when a joined role's work was first seen.
func (o *teamObservation) observeAssignment(
	work controlplane.AssignmentGeneration, now time.Time,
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
	delivery := assignmentDelivery{observedAt: now}
	o.notices[key] = delivery
	return delivery
}

// SkepticQueueReadBlocked starts a new recovery when the Skeptic could not
// read its queue, even between two observations by the team supervisor.
func (s *Server) SkepticQueueReadBlocked() {
	observation := &s.team.observed
	observation.mu.Lock()
	defer observation.mu.Unlock()
	observation.skepticQueue.revision++
	observation.skepticQueue.pending = true
}

// BeginSkepticQueueRead captures the delivery facts the Skeptic's next work
// read can supersede. The caller records the outcome it serves.
func (s *Server) BeginSkepticQueueRead() controlplane.SkepticQueueRead {
	observation := &s.team.observed
	revision := observation.skepticQueueRevision()
	return controlplane.SkepticQueueRead{
		Assignment: func(work controlplane.AssignmentGeneration) {
			observation.serveSkepticWork(revision, work)
		},
		NoWork: func(ended []controlplane.AssignmentGeneration) bool {
			return observation.serveSkepticNoWork(revision, ended)
		},
	}
}

// serveSkepticWork satisfies a wake for the exact review returned to the
// worker and any queue failure observed before the read.
func (o *teamObservation) serveSkepticWork(revision uint64, work controlplane.AssignmentGeneration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	key := noticeKey(work)
	delivery, found := o.notices[key]
	currentReview := found && delivery.skepticReadRevision <= revision
	currentQueue := o.skepticQueue.revision == revision
	if !currentReview && !currentQueue {
		return
	}
	o.skepticQueue.revision++
	if currentQueue {
		o.skepticQueue.pending = false
	}
	if currentReview {
		delivery.wakeAgain = false
		delivery.skepticReadRevision = o.skepticQueue.revision
		o.notices[key] = delivery
	}
}

// serveSkepticNoWork marks previously observed notices for the exact reviews
// excluded by landing. An observation after this read must see a marked
// review owed again before the team sends the wake.
func (o *teamObservation) serveSkepticNoWork(
	revision uint64, ended []controlplane.AssignmentGeneration,
) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	next := o.skepticQueue.revision + 1
	changed := false
	for _, work := range ended {
		key := noticeKey(work)
		delivery, found := o.notices[key]
		if !found || delivery.skepticReadRevision > revision {
			continue
		}
		delivery.wakeAgain = true
		delivery.skepticReadRevision = next
		o.notices[key] = delivery
		changed = true
	}
	if changed {
		o.skepticQueue.revision = next
	}
	return changed
}

// skepticQueueRevision identifies the delivery state before a read.
func (o *teamObservation) skepticQueueRevision() uint64 {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.skepticQueue.revision
}

// observeUnresolvedSkepticQueue makes an observed partial queue eligible for
// a recovery wake even when the Skeptic has not attempted to read the work.
func (o *teamObservation) observeUnresolvedSkepticQueue(revision uint64) uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.skepticQueue.revision == revision && !o.skepticQueue.pending {
		o.skepticQueue.revision++
		o.skepticQueue.pending = true
		return o.skepticQueue.revision
	}
	return revision
}

// acknowledgeSkepticQueue records a posted recovery wake. A failure during
// the post needs a fresh observation.
func (o *teamObservation) acknowledgeSkepticQueue(revision uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.skepticQueue.revision == revision && o.skepticQueue.pending {
		o.skepticQueue.revision++
		o.skepticQueue.pending = false
	}
}

// skepticQueueRecovered reports whether a delivered review needs a wake
// because the owning work read can determine the queue again.
func (o *teamObservation) skepticQueueRecovered(readBefore uint64) bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.skepticQueue.revision == readBefore && o.skepticQueue.pending &&
		o.assignmentsKnown && len(o.assignments.UnresolvedSkeptic) == 0
}

// currentNoticeWork checks channel membership, the read position, request
// activity and reminder eligibility under the same lock. The work slice
// belongs to this batch.
func (o *teamObservation) currentNoticeWork(
	now time.Time, channel string, batch pendingNoticeBatch,
) []controlplane.AssignmentGeneration {
	o.mu.RLock()
	defer o.mu.RUnlock()
	recipient, joined := o.assignmentRecipientLocked(batch.worker.Handle, channel)
	if !joined {
		return nil
	}
	if batch.worker.Role == "skeptic" && batch.skepticReadBefore != o.skepticQueue.revision &&
		(batch.kind == skepticQueueAvailablePost || o.skepticQueue.pending || len(o.assignments.UnresolvedSkeptic) > 0) {
		return nil
	}
	if batch.kind == skepticQueueAvailablePost {
		if len(o.assignments.UnresolvedSkeptic) > 0 || recipient.requests.active != 0 {
			return nil
		}
	}
	eligible := batch.work[:0]
	for _, generation := range batch.work {
		delivery := o.notices[noticeKey(generation)]
		if batch.worker.Role == "skeptic" && delivery.skepticReadRevision > batch.skepticReadBefore {
			continue
		}
		switch batch.kind {
		case initialAssignmentPost:
			eligible = append(eligible, generation)
		case reminderAssignmentPost:
			if recipient.canRemind(now, delivery, generation) {
				eligible = append(eligible, generation)
			}
		case skepticQueueAvailablePost:
			if o.skepticQueue.pending || delivery.wakeAgain {
				eligible = append(eligible, generation)
			}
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
	work controlplane.AssignmentGeneration, kind assignmentPost, now time.Time, seq int,
	skepticReadBefore uint64,
) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.notices == nil {
		o.notices = make(map[assignmentNoticeKey]assignmentDelivery)
	}
	key := noticeKey(work)
	delivery := o.notices[key]
	if work.Role == "skeptic" && delivery.wakeAgain && delivery.skepticReadRevision > skepticReadBefore {
		return
	}
	if kind == reminderAssignmentPost {
		delivery.reminded = true
		o.notices[key] = delivery
		return
	}
	if kind == skepticQueueAvailablePost {
		delivery.wakeAgain = false
		if delivery.announced {
			o.notices[key] = delivery
			return
		}
	}
	delivery.observedAt, delivery.firstSeq, delivery.announced = now, seq, true
	o.notices[key] = delivery
}

// beginRoleRequest records the recipient before its authorized handler starts.
func (o *teamObservation) beginRoleRequest(role teamRole, now time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.requests == nil {
		o.requests = make(map[string]roleRequests)
	}
	requests := o.requests[role.Handle]
	requests.active++
	if !now.Before(requests.lastActivity) {
		requests.lastActivity = now
	}
	o.requests[role.Handle] = requests
}

// finishRoleRequest ends the in-flight hold and starts a fresh quiet period.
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

// retainAssignmentRecipients forgets launch and request activity after a
// recipient leaves the project roster. An admitted request can still finish
// under an older role binding.
func (o *teamObservation) retainAssignmentRecipients(guide string, roles []teamRole) {
	o.mu.Lock()
	defer o.mu.Unlock()
	retired := func(handle string) bool {
		return handle != guide && !slices.ContainsFunc(roles, func(role teamRole) bool {
			return role.Handle == handle
		})
	}
	maps.DeleteFunc(o.requests, func(handle string, requests roleRequests) bool {
		return requests.active == 0 && retired(handle)
	})
	maps.DeleteFunc(o.launches, func(handle string, _ *managedLaunch) bool {
		return retired(handle)
	})
}
