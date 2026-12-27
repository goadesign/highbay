// This file determines whether a role has an agent that can receive work.
package project

import (
	"context"
	"errors"
	"iter"
	"slices"
	"strconv"
	"strings"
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
	for _, terminal := range terminals {
		if terminal.State != hc.StateLive && terminal.State != hc.StateFinished {
			return "unknown", userTeamError(teamUnavailable(ctx, "list_terminals", "hc"))
		}
	}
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

// reviewerDelivery classifies what Highbay currently observes of the Skeptic's
// ability to receive review notices in Project channel. The observation is locked.
func (o *teamObservation) reviewerDelivery(
	role teamRole, availability genhighbay.RoleAvailability, roleState string,
	live []observedTerminal, launching bool,
) genhighbay.ReviewDelivery {
	if o.reviewerSubscribed(role, availability, live) {
		return "subscribed"
	}
	if launching {
		return "joining"
	}
	if !o.terminalsKnown || !o.chorusConnected || o.view == nil {
		return "unknown"
	}
	if o.reviewerManagedStartup(role, availability, roleState, live) {
		return "joining"
	}
	return "unconfirmed"
}

// reviewerManagedStartup reports positive evidence that this project's sole
// live managed Skeptic terminal is still in its initial startup turn before
// joining Project channel, with no competing non-terminal watch or foreign
// process claim. While chorus.process-start has not yet reached Core, Chorus's
// TerminalAvailable flag can reflect this same terminal's join arriving before
// the matching Core label update, so it stays joining on turn 0 rather than
// briefly telling the person to reconnect. The caller holds o.mu and has
// verified o.terminalsKnown, o.chorusConnected, and o.view != nil.
func (o *teamObservation) reviewerManagedStartup(
	role teamRole, availability genhighbay.RoleAvailability, roleState string,
	live []observedTerminal,
) bool {
	if availability != "running" || role.ManagedTerminal == "" || len(live) != 1 {
		return false
	}
	terminal := live[0]
	if terminal.Address != role.ManagedTerminal || terminal.Labels[labelManaged] != "true" {
		return false
	}
	if terminal.Turn != 0 || terminal.completedTurn != 0 {
		return false
	}
	if roleState != "starting" && roleState != "working" && roleState != "needs_you" {
		return false
	}
	if terminal.Labels["chorus.process-start"] != "" {
		// reviewerSubscribed already rejected this process-start label for terminal.PID.
		return false
	}
	return !o.competingReviewerWatch(role.Handle)
}

// competingReviewerWatch reports whether Chorus shows an active watch for
// handle in Project channel without a live terminal, which proves another
// non-terminal session holds the handle. The caller holds o.mu and has verified
// o.chorusConnected and o.view != nil.
func (o *teamObservation) competingReviewerWatch(handle string) bool {
	agent := reviewerAgent(o.view, handle)
	return agent != nil && slices.Contains(agent.Channels, "#"+o.view.Swarm) &&
		agent.WatchingOnThisServer && !agent.TerminalAvailable
}

// reviewerSubscribed checks that Chorus sees the Skeptic in Project channel.
// For a managed launch the visible Chorus terminal must also match the only
// live reviewer terminal the project currently owns. The observation is locked.
func (o *teamObservation) reviewerSubscribed(
	role teamRole, availability genhighbay.RoleAvailability, live []observedTerminal,
) bool {
	if !o.chorusConnected || o.view == nil {
		return false
	}
	agent := reviewerAgent(o.view, role.Handle)
	if agent == nil || !slices.Contains(agent.Channels, "#"+o.view.Swarm) {
		return false
	}
	if availability == "connected" {
		return agent.WatchingOnThisServer || agent.TerminalAvailable
	}
	if availability != "running" || !agent.TerminalAvailable || len(live) != 1 || live[0].Address != role.ManagedTerminal {
		return false
	}
	// Chorus must have claimed this process. Its swarm view can report
	// another terminal for the handle if a claimant reached Chorus first.
	pid, start, _ := strings.Cut(live[0].Labels["chorus.process-start"], ":")
	return start != "" && pid == strconv.FormatUint(uint64(live[0].PID), 10)
}

// roleTerminalAvailability reports what the listed terminals establish. Only
// the exact managed terminal can prove the current reviewer ended.
func roleTerminalAvailability(
	role teamRole, shell string, terminals iter.Seq[hc.Terminal],
) (genhighbay.RoleAvailability, bool) {
	var sawTerminal, managedRunning, managedEnded bool
	for terminal := range terminals {
		sawTerminal = true
		running, ended := roleTerminalProgram(terminal, shell)
		if !running {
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

// roleTerminalProgram distinguishes an ended program from an idle shell.
// Core can still be starting the program when there is no foreground yet.
func roleTerminalProgram(terminal hc.Terminal, shell string) (running, ended bool) {
	if terminalProgramEnded(terminal) {
		return false, true
	}
	return terminal.Reason == "spawn_pending" || hc.RoleRunning(terminal, shell), false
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
