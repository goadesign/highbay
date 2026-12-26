// This file determines whether a role has an agent that can receive work.
package project

import (
	"context"
	"errors"
	"iter"
	"slices"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/hc"
)

// unconfirmedReviewer lets a message continue through Chorus while an
// explicit launch surfaces the conflict carried by the wrapped error.
type unconfirmedReviewer struct{ error }

// Unwrap exposes the public conflict to the owning HTTP method.
func (e *unconfirmedReviewer) Unwrap() error { return e.error }

// reviewerConnectionConflict refuses a launch without confirmed availability.
func reviewerConnectionConflict() error {
	return &unconfirmedReviewer{genhighbay.MakeConflict(
		errors.New("Highbay cannot confirm that the Skeptic stopped. Reconnect the existing session to Project channel if it is available."))}
}

// liveRoleAvailability checks the terminals from a fresh Herdr Core read.
// For a registered Skeptic, a fresh Chorus read can confirm a terminal-less
// listener. Silence or a failed read cannot authorize a launch.
func (s *Server) liveRoleAvailability(
	ctx context.Context, client TeamTerminals, role teamRole, terminals []hc.Terminal,
) (genhighbay.RoleAvailability, error) {
	now := s.now()
	if role.Role == "skeptic" {
		terminal, ended := roleTerminalAvailability(role, s.team.dependencies.Shell, slices.Values(terminals))
		// A label change can remove the exact terminal from the filtered list
		// while it still runs. Only Core can confirm the end of that address.
		address := role.ManagedTerminal
		if address == "" {
			address = role.ReleasedReviewerTerminal
		}
		if (terminal == "unknown" || terminal == "stopped") && address != "" && !ended {
			bound, err := client.Get(ctx, address)
			if err != nil && !errors.Is(err, hc.ErrNotFound) {
				return "unknown", userTeamError(teamUnavailable(ctx, "observe_skeptic", "hc"))
			}
			ended = errors.Is(err, hc.ErrNotFound) || terminalProgramEnded(bound)
			if !ended {
				role.ManagedStopped = false
			} else {
				if err := s.state.confirmManagedTerminalEnded(address); err != nil {
					return "unknown", userTeamError(stateUnavailable(ctx, "observe_skeptic", s.recordWriteFailure(err)))
				}
			}
		}
		var view *genchorus.SwarmView
		if role.Registered && (terminal == "unknown" || terminal == "stopped") && (address == "" || ended) {
			var err error
			view, err = s.readChorus(ctx, "")
			if err != nil {
				return "unknown", userTeamError(teamUnavailable(ctx, "observe_skeptic", "chorus"))
			}
		}
		availability := reviewerAvailability(role, terminal, true, ended, view)
		if availability == "unknown" {
			return "unknown", reviewerConnectionConflict()
		}
		return availability, nil
	}
	o := &s.team.observed
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.roleAvailability(now, role, s.team.dependencies.Shell, slices.Values(terminals), true), nil
}

// roleAvailability uses live terminal ownership first, then the outcome of
// the last managed session. A Chorus listing can identify a terminal-less
// attachment only when Highbay has no terminal evidence that it stopped.
// The caller holds the observation's read lock.
func (o *teamObservation) roleAvailability(
	now time.Time, role teamRole, shell string, terminals iter.Seq[hc.Terminal], terminalsKnown bool,
) genhighbay.RoleAvailability {
	terminal, ended := roleTerminalAvailability(role, shell, terminals)
	if role.Role == "skeptic" {
		var view *genchorus.SwarmView
		if o.chorusConnected {
			view = o.view
		}
		return reviewerAvailability(role, terminal, terminalsKnown, ended, view)
	}
	if terminal != "unknown" {
		return terminal
	}
	if role.Role == "guide" && role.ManagedTerminal == "" && !role.ManagedStopped &&
		o.chorusConnected && chorusAgentPresent(o.view, now, role.Handle) {
		return "connected"
	}
	if !terminalsKnown {
		return "unknown"
	}
	return "stopped"
}

// roleTerminalAvailability reports what the listed terminals establish. Only
// the exact managed terminal can prove the current reviewer ended.
func roleTerminalAvailability(
	role teamRole, shell string, terminals iter.Seq[hc.Terminal],
) (genhighbay.RoleAvailability, bool) {
	var sawTerminal, managedRunning, managedEnded bool
	for terminal := range terminals {
		sawTerminal = true
		ended := terminalProgramEnded(terminal)
		if ended || !hc.RoleRunning(terminal, shell) {
			managedEnded = managedEnded || (ended &&
				(terminal.Address == role.ManagedTerminal || terminal.Address == role.ReleasedReviewerTerminal))
			continue
		}
		if terminal.Labels[labelManaged] != "true" || role.Role == "skeptic" && terminal.Address != role.ManagedTerminal {
			return "connected", false
		}
		managedRunning = true
	}
	if managedRunning {
		return "running", false
	}
	if sawTerminal {
		return "stopped", managedEnded
	}
	return "unknown", false
}

// terminalProgramEnded recognizes Core's finished record or the exit reason
// of a kept terminal whose program ended.
func terminalProgramEnded(terminal hc.Terminal) bool {
	return terminal.State == hc.StateFinished ||
		(terminal.Reason != "" && terminal.Reason != "spawn_pending" && terminal.PID == 0)
}

// reviewerAvailability lets a verified stop or a previously unregistered
// role start. A missing terminal or Chorus registration leaves a registered
// reviewer unresolved.
func reviewerAvailability(
	role teamRole, terminal genhighbay.RoleAvailability, known, ended bool,
	view *genchorus.SwarmView,
) genhighbay.RoleAvailability {
	switch {
	case terminal == "connected" || terminal == "running":
		return terminal
	case !known:
		return "unknown"
	case (role.ManagedTerminal == "" && role.ReleasedReviewerTerminal == "" || ended || role.ManagedStopped) &&
		reviewerWatching(view, role.Handle):
		return "connected"
	case ended || role.ManagedStopped || !role.Registered:
		return "stopped"
	case role.FirstReviewerStartRefused && view != nil && reviewerAgent(view, role.Handle) == nil:
		return "stopped"
	default:
		return "unknown"
	}
}

// reviewerWatching checks Chorus's current watch for the exact reviewer in
// Project channel. Recent activity alone does not establish a listener.
func reviewerWatching(view *genchorus.SwarmView, handle string) bool {
	agent := reviewerAgent(view, handle)
	return agent != nil && agent.WatchingOnThisServer && slices.Contains(agent.Channels, "#"+view.Swarm)
}

// reviewerAgent selects the registration for the Skeptic's exact handle.
func reviewerAgent(view *genchorus.SwarmView, handle string) *genchorus.Agent {
	if view != nil {
		for _, agent := range view.Agents {
			if agent.Handle == handle {
				return agent
			}
		}
	}
	return nil
}
