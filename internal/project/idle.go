// This file ends a project server's lifetime after its requests and owned work stop.
package project

import (
	"context"
	"time"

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
		// roleHandle identifies the assignment recipient using this request.
		roleHandle string
	}

	// requestActivityKey carries the HTTP request's lifetime to its authenticator.
	requestActivityKey struct{}
)

// idleWorkRecheck bounds how long a quiet server waits to recheck continuing work.
const idleWorkRecheck = 15 * time.Second

// StopWhenIdle watches the server until ctx ends or it can ask the owner to
// stop. A request admitted while the work owners are checked invalidates the
// decision. An unknown or busy owner leaves the server running.
func (s *Server) StopWhenIdle(ctx context.Context, window time.Duration) {
	s.mu.Lock()
	s.idle.lastRequest = s.now()
	s.mu.Unlock()
	timer := time.NewTimer(window)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		wait := s.idleDelay(window)
		if wait <= 0 {
			if s.checkIdle(ctx, window) {
				return
			}
			wait = min(window, idleWorkRecheck)
		}
		timer.Reset(wait)
	}
}

// checkIdle reads the busy owners first, then commits the stop under the same
// lock that admits an authenticated request.
func (s *Server) checkIdle(ctx context.Context, window time.Duration) bool {
	if !s.team.TryLock() {
		return false
	}
	defer s.team.Unlock()
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.check_idle")
	defer span.End()
	stopped, _, err := s.stopWhileIdle(ctx, func() bool { return s.commitIdleStop(ctx, window) })
	if err != nil {
		if ctx.Err() == nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "read project work")
		}
		return false
	}
	if stopped {
		span.AddEvent("idle_stop")
	}
	return stopped
}

// commitIdleStop holds terminal observation and request admission steady until
// stop cancels the server's lifetime.
func (s *Server) commitIdleStop(ctx context.Context, window time.Duration) bool {
	o := &s.team.observed
	o.mu.RLock()
	defer o.mu.RUnlock()
	if o.managedWorkMayBeRunningLocked(s.team.dependencies.Shell) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idle.active+s.idle.following > 0 || s.now().Sub(s.idle.lastRequest) < window || ctx.Err() != nil {
		return false
	}
	s.idle.stopping = true
	s.stop()
	return true
}

// idleDelay waits for the request window before asking other work owners.
func (s *Server) idleDelay(window time.Duration) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idle.active+s.idle.following > 0 {
		return min(window, idleWorkRecheck)
	}
	return window - s.now().Sub(s.idle.lastRequest)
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
	if activity.following {
		s.idle.following--
	} else {
		s.idle.active--
	}
	finished := s.now()
	s.idle.lastRequest = finished
	s.mu.Unlock()
	if activity.roleHandle != "" {
		s.team.observed.finishRoleRequest(activity.roleHandle, finished)
	}
}

// managedWorkMayBeRunningLocked trusts only a connected Herdr observation and
// checks managed processes even when their roles have no current assignment.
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
