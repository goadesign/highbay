// This file determines whether a role has an agent that can receive work.
package project

import (
	"context"
	"iter"
	"slices"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/hc"
)

// liveRoleAvailability checks the terminals from a fresh Herdr Core read.
// If a registered Skeptic can still be attached outside those terminals,
// read Chorus before starting a replacement. An outage proves no absence.
func (s *Server) liveRoleAvailability(
	ctx context.Context, role teamRole, terminals []hc.Terminal,
) (genhighbay.RoleAvailability, error) {
	now := s.now()
	if len(terminals) == 0 && skepticMayBeAttached(role) {
		view, err := s.readChorus(ctx, "")
		if err != nil {
			return "unknown", userTeamError(teamUnavailable(ctx, "observe_skeptic", "chorus"))
		}
		if chorusAgentPresent(view, now, role.Handle) {
			return "connected", nil
		}
		return "stopped", nil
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
	var sawTerminal, managedRunning bool
	for terminal := range terminals {
		sawTerminal = true
		if terminal.Reason != "spawn_pending" && terminal.Reason != "" && terminal.PID == 0 {
			continue
		}
		if !hc.RoleRunning(terminal, shell) {
			continue
		}
		if terminal.Labels[labelManaged] != "true" {
			return "connected"
		}
		managedRunning = true
	}
	if managedRunning {
		return "running"
	}
	if sawTerminal {
		return "stopped"
	}
	if skepticMayBeAttached(role) {
		if !o.chorusConnected || o.view == nil {
			return "unknown"
		}
		if chorusAgentPresent(o.view, now, role.Handle) {
			return "connected"
		}
	}
	if role.Role == "guide" && !role.HasManagedBinding && !role.ManagedStopped &&
		o.chorusConnected && chorusAgentPresent(o.view, now, role.Handle) {
		return "connected"
	}
	if !terminalsKnown {
		return "unknown"
	}
	return "stopped"
}

// skepticMayBeAttached identifies a registered reviewer whose managed binding
// and last managed stop cannot establish who currently holds the role.
func skepticMayBeAttached(role teamRole) bool {
	return role.Role == "skeptic" && role.Registered && !role.HasManagedBinding && !role.ManagedStopped
}
