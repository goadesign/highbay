// This file delivers saved Design updates while they are waiting for the
// Architect. The card owner ends delivery as soon as the Architect takes them.
package project

import (
	"context"
	"iter"
	"maps"
	"slices"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
)

type (
	// designUpdateNotice records the terminal turn when the first announcement
	// went out. One repeat after a completed turn gives an overlooked update a
	// second chance without starting a sequence of unattended agent turns.
	designUpdateNotice struct {
		first    architectTurn
		repeated bool
	}

	// architectTurn identifies one live terminal and its completed-turn count.
	// An attached Architect without a terminal has no observed turn.
	architectTurn struct {
		terminal string
		number   uint64
		waiting  bool
	}
)

// notifyDesignUpdates delivers each available queue head and forgets a notice
// when its head is taken, withdrawn, or held for the person. The supervisor
// owns notices and rebuilds them from the saved queue after a server restart.
func (s *Server) notifyDesignUpdates(
	ctx context.Context,
	pending map[controlplane.ArchitectTask]struct{},
	notices map[controlplane.ArchitectTask]designUpdateNotice,
) {
	maps.DeleteFunc(notices, func(work controlplane.ArchitectTask, _ designUpdateNotice) bool {
		_, queued := pending[work]
		return !queued
	})
	if len(pending) == 0 {
		return
	}
	record, roles := s.currentTeam()
	guide := s.guide(record, roles)
	turn := s.team.observed.designUpdateTurn(guide, s.team.dependencies.Shell)
	for work := range pending {
		notice, announced := notices[work]
		if !announced {
			firstTurn, err := s.wakeArchitect(ctx, work, nil)
			if err != nil {
				if ctx.Err() == nil {
					teamOutage(ctx, "highbay.team.design_update_notice", "team", err)
				}
				continue
			}
			notices[work] = designUpdateNotice{first: firstTurn}
			continue
		}
		if notice.repeated || !turn.waiting || turn.number == 0 ||
			(turn.terminal == notice.first.terminal && turn.number <= notice.first.number) {
			continue
		}
		posted, err := s.repeatDesignUpdate(ctx, work, turn)
		if err != nil {
			if ctx.Err() == nil {
				teamOutage(ctx, "highbay.team.design_update_notice", "team", err)
			}
			continue
		}
		if posted {
			notice.repeated = true
			notices[work] = notice
		}
	}
}

// repeatDesignUpdate verifies that the exact observed Architect is still
// between turns before posting a reminder. It never starts a terminal.
func (s *Server) repeatDesignUpdate(
	ctx context.Context, work controlplane.ArchitectTask, observed architectTurn,
) (bool, error) {
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return false, nil
	}
	record, roles := s.currentTeam()
	guide := s.guide(record, roles)
	if !s.team.observed.listening(guide.Handle, "#"+record.Team) {
		return false, nil
	}
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return false, err
	}
	terminals, err := s.listRoleTerminals(ctx, client, guide.Role)
	if err != nil {
		return false, err
	}
	if designUpdateTurn(s.team.dependencies.Shell, slices.Values(terminals)) != observed {
		return false, nil
	}
	_, message := architectLaunchTask(work, nil)
	if err := s.postArchitectNotice(ctx, record, guide, message); err != nil {
		return false, err
	}
	return true, nil
}

// designUpdateTurn reads the Architect's single live terminal from the current
// Herdr subscription. A gap or competing terminals cannot authorize a repeat.
func (o *teamObservation) designUpdateTurn(role teamRole, shell string) architectTurn {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if !o.terminalsKnown {
		return architectTurn{}
	}
	return designUpdateTurn(shell, func(yield func(hc.Terminal) bool) {
		for _, terminal := range o.terminals {
			if matchesWorkerTerminal(terminal.Terminal, role) && !yield(terminal.Terminal) {
				return
			}
		}
	})
}

// designUpdateTurn matches one running terminal and reports whether its agent
// can take another turn. It is shared by the subscription and the fresh check.
func designUpdateTurn(shell string, terminals iter.Seq[hc.Terminal]) architectTurn {
	var turn architectTurn
	for terminal := range terminals {
		if !hc.RoleRunning(terminal, shell) ||
			(terminal.Reason != "" && terminal.Reason != "spawn_pending" && terminal.PID == 0) {
			continue
		}
		if turn.terminal != "" {
			return architectTurn{}
		}
		turn = architectTurn{terminal: terminal.Address, number: terminal.Turn}
		turn.waiting = terminal.Reported && terminal.Status != nil &&
			(terminal.Status.State == "idle" || terminal.Status.State == "done")
	}
	return turn
}
