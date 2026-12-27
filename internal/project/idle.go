// This file ends a project server's lifetime after its requests and owned work stop.
package project

import (
	"context"
	"time"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
)

type (
	// idleActivity records the authenticated use of this server. Server.mu owns it.
	idleActivity struct {
		// lastRequest is when the most recent authenticated request started or finished.
		lastRequest time.Time
		// active counts authenticated handlers other than workspace waits.
		active int
		// following counts the browser's cancellable waits for workspace changes.
		following int
		// stopping refuses new requests after the idle decision commits.
		stopping bool
	}

	// requestActivity is shared by authentication and the enclosing HTTP handler.
	// Only that handler and the authentication it calls use this request's flag.
	requestActivity struct {
		admitted  bool
		following bool
	}

	// requestActivityKey carries the HTTP request's lifetime to its authenticator.
	requestActivityKey struct{}
)

// idleWorkRecheck bounds how long a quiet server waits to recheck continuing work.
const idleWorkRecheck = 15 * time.Second

// stopIfIdle decides one expiry of the idle timer on the assignment
// supervisor's goroutine (followAssignments). It returns true once it has
// asked the composition root to stop, otherwise the wait before the next
// decision. Stopping must not interrupt work the server still owes:
//
//  1. A request in progress or inside the window postpones the decision,
//     without reading anything else.
//  2. A probe asks the work owner, the terminals and the requests whether the
//     server is idle, without stopping. A busy answer rechecks later and
//     reads no assignments.
//  3. Only then does the supervisor's assignment pass run, starting any
//     worker the assignments owe. The stop commits when the pass resolved
//     every restart, the probe's checks still hold, and no request or owned
//     work was admitted since the probe. A worker the pass just started keeps
//     the server running: its terminal is bound before the stream lists it.
//
// A work owner not yet bound (the supervisor starts with the control plane,
// before the composition root binds it) counts as busy.
func (s *Server) stopIfIdle(
	ctx context.Context, read controlplane.AssignmentReader, window time.Duration,
) (bool, time.Duration) {
	recheck := min(window, idleWorkRecheck)
	work, wait := s.idleDue(window)
	if wait > 0 {
		return false, wait
	}
	if work == nil {
		return false, recheck
	}
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.check_idle")
	defer span.End()
	var (
		idle             bool
		probedAt         time.Time
		probedGeneration controlplane.WorkGeneration
	)
	_, err := s.checkIdle(ctx, work, window, func(now time.Time, generation controlplane.WorkGeneration) bool {
		idle, probedAt, probedGeneration = true, now, generation
		return false
	})
	stopped := false
	if err == nil && idle && s.runAssignmentPass(ctx, read) {
		stopped, err = s.checkIdle(ctx, work, window, func(_ time.Time, generation controlplane.WorkGeneration) bool {
			return generation == probedGeneration && s.commitIdleStopLocked(probedAt)
		})
	}
	if err != nil && ctx.Err() == nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read project work")
	}
	if !stopped {
		return false, recheck
	}
	span.AddEvent("idle_stop")
	return true, 0
}

// idleDue returns the wait until the request window ends, or no wait and the
// work owner bound so far. A request in progress rechecks after at most
// idleWorkRecheck.
func (s *Server) idleDue(window time.Duration) (ShutdownWork, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idle.active+s.idle.following > 0 {
		return nil, min(window, idleWorkRecheck)
	}
	return s.shutdownWork, window - s.now().Sub(s.idle.lastRequest)
}

// checkIdle runs decide while this process holds the team lock, so no start,
// attach or stop runs, and while work holds back new owned work and confirms
// that no accepted work, live target or verification run needs the server.
// decide runs only when no managed program may be running, the terminal
// stream lists every managed terminal Highbay bound, and no request is in
// progress or inside the window. It runs with Server.mu held, which admits
// requests, and receives the time and work generation of the check. A busy
// team lock reports false.
func (s *Server) checkIdle(
	ctx context.Context, work ShutdownWork, window time.Duration,
	decide func(time.Time, controlplane.WorkGeneration) bool,
) (bool, error) {
	if !s.team.TryLock() {
		return false, nil
	}
	defer s.team.Unlock()
	// Launches bind under the team lock, so this copy stays current. It is
	// read before the work and observation locks, which never hold the
	// project state lock inside them.
	bindings := s.state.trackedTerminalBindings()
	decided, _, err := work.StopWhileIdle(ctx, func(generation controlplane.WorkGeneration) bool {
		o := &s.team.observed
		o.mu.RLock()
		defer o.mu.RUnlock()
		if o.managedWorkMayBeRunningLocked(s.team.dependencies.Shell) || o.unlistedBindingLocked(bindings) {
			return false
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		now := s.now()
		if s.idle.active+s.idle.following > 0 || now.Sub(s.idle.lastRequest) < window || ctx.Err() != nil {
			return false
		}
		return decide(now, generation)
	})
	return decided, err
}

// commitIdleStopLocked refuses a stop when a request was admitted or finished
// at or after the probe, so the pass it saw is stale; otherwise it refuses new
// requests and asks the composition root to stop. Server.mu is held.
func (s *Server) commitIdleStopLocked(probedAt time.Time) bool {
	if !s.idle.lastRequest.Before(probedAt) {
		return false
	}
	s.idle.stopping = true
	s.stop()
	return true
}

// admitRequestLocked records a successful authorization while Server.mu is held.
// Direct in-process callers have no enclosing HTTP request to track.
func (s *Server) admitRequestLocked(ctx context.Context) bool {
	if s.idle.stopping {
		return false
	}
	activity, ok := ctx.Value(requestActivityKey{}).(*requestActivity)
	if ok && !activity.admitted {
		activity.admitted = true
		if activity.following {
			s.idle.following++
		} else {
			s.idle.active++
		}
		s.idle.lastRequest = s.now()
	}
	return true
}

// finishRequest starts the quiet window when an authenticated handler returns.
func (s *Server) finishRequest(activity *requestActivity) {
	if !activity.admitted {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if activity.following {
		s.idle.following--
	} else {
		s.idle.active--
	}
	s.idle.lastRequest = s.now()
}

// managedWorkMayBeRunningLocked trusts only a connected Herdr observation and
// checks managed programs and recovery even when their roles have no current
// assignment.
// The caller holds the observation's read lock.
func (o *teamObservation) managedWorkMayBeRunningLocked(shell string) bool {
	if !o.terminalsKnown {
		return true
	}
	for _, terminal := range o.terminals {
		if terminal.Labels[labelManaged] == "true" && hc.RoleRunning(terminal.Terminal, shell) {
			return true
		}
	}
	return false
}

// unlistedBindingLocked reports a managed terminal Highbay bound that the
// terminal stream has not listed yet, such as a worker started moments ago,
// which may be running an agent. A Skeptic terminal Highbay released while
// live is no longer Highbay's to wait for. The caller holds the observation's
// read lock.
func (o *teamObservation) unlistedBindingLocked(bindings []managedTerminalBinding) bool {
	for _, binding := range bindings {
		if _, listed := o.terminals[binding.address]; !listed && !binding.detached {
			return true
		}
	}
	return false
}
