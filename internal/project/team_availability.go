// This file determines whether a role has an agent that can receive work.
package project

import (
	"iter"
	"slices"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/hc"
)

// liveAvailability classifies the terminals from a fresh Herdr Core read
// before a command starts, restarts, or routes a message to a role.
func (o *teamObservation) liveAvailability(
	now time.Time, role teamRole, shell string, terminals []hc.Terminal,
) genhighbay.RoleAvailability {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.roleAvailability(now, role, shell, slices.Values(terminals), true)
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
	if !role.HasManagedBinding && !role.ManagedStopped &&
		(role.Role == "guide" || role.Role == "skeptic") && o.present(now, role.Handle) {
		return "connected"
	}
	if !terminalsKnown {
		return "unknown"
	}
	return "stopped"
}
