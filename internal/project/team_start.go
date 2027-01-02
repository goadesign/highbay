// This file starts a role without ending a terminal that already exists.
package project

import (
	"context"
	"errors"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
)

// occupiedRoleStart reports who can already act as the role, with the records
// a design message can use to recognize an existing first instruction.
type occupiedRoleStart struct {
	availability genhighbay.RoleAvailability
	terminals    []hc.Terminal
}

// roleLaunchRefusal preserves Core's proof that it started no terminal and
// keeps the same user-facing error for callers that start a group of roles.
type roleLaunchRefusal struct {
	cause error
}

// Error gives the person the reason a second session cannot be started.
func (e *occupiedRoleStart) Error() string {
	if e.availability == "connected" {
		return "this agent is running in an attached session"
	}
	return "this agent is already running"
}

func (e *roleLaunchRefusal) Error() string { return e.cause.Error() }

func (e *roleLaunchRefusal) Unwrap() error { return e.cause }

// launchOptionsRefusal marks an unavailable prelaunch read as a definite
// refusal. Terminal failures later in the operation can leave its outcome unknown.
func launchOptionsRefusal(err error) error {
	var result interface{ GoaErrorName() string }
	if errors.As(err, &result) && result.GoaErrorName() == "team_unavailable" {
		return genhighbay.MakeUnavailable(err)
	}
	return err
}

// confirmedRoleLaunchRefusal tells a caller that Core refused to start the
// requested terminal. Other failures can leave a replacement running.
func confirmedRoleLaunchRefusal(err error) error {
	var refused *roleLaunchRefusal
	if errors.As(err, &refused) {
		return genhighbay.MakeUnavailable(refused)
	}
	return err
}

// startRole starts a role that had no running session when the caller decided
// to start it. Core sessions can change independently while Highbay prepares
// arguments, so the last inventory determines what the start can touch.
// The team operation lock is held.
func (s *Server) startRole(
	ctx context.Context, client TeamTerminals, record Record, role teamRole, launch roleLaunch,
	requested *genhighbay.RoleAgentChoice, env map[string]string,
) error {
	if err := s.checkRoleFolder(ctx, role); err != nil {
		return err
	}
	task, err := s.firstRoleTask(ctx, role, launch.firstTask)
	if err != nil {
		return err
	}
	launch.firstTask = &task
	if err := s.releaseStoppedRoleTerminals(ctx, client, record, role); err != nil {
		return err
	}
	if err := s.saveRoleLaunch(ctx, record, role, requested); err != nil {
		return err
	}
	return s.runRole(ctx, client, record, role, launch, env)
}

// releaseStoppedRoleTerminals makes room for the role's next session. A
// concurrent agent leaves the inventory untouched. A finished managed
// terminal can be removed. A kept terminal or an idle shell stays open.
func (s *Server) releaseStoppedRoleTerminals(
	ctx context.Context, client TeamTerminals, record Record, role teamRole,
) error {
	terminals, err := s.listWorkerTerminals(ctx, client, role)
	if err != nil {
		return userTeamError(teamUnavailable(ctx, "list_terminals", "hc"))
	}
	availability, err := s.liveRoleAvailability(ctx, client, role, terminals)
	if err != nil {
		return err
	}
	if availability != "stopped" {
		return &occupiedRoleStart{availability: availability, terminals: terminals}
	}
	if role.Role == "skeptic" {
		err := removeFinishedReviewerTerminals(ctx, client, terminals)
		var unconfirmed *unconfirmedReviewer
		if err == nil || errors.As(err, &unconfirmed) {
			return err
		}
		return userTeamError(teamUnavailable(ctx, "clear_role", "hc"))
	}
	return s.releaseStoppedRoleBindings(ctx, client, record, role, terminals)
}

// releaseStoppedRoleBindings removes finished managed panes and clears the
// role's labels from panes still open at an idle shell or attached by the user.
func (s *Server) releaseStoppedRoleBindings(
	ctx context.Context, client TeamTerminals, record Record, role teamRole, terminals []hc.Terminal,
) error {
	for _, terminal := range terminals {
		managed := terminal.Labels[labelManaged] == "true"
		finished := terminal.State == hc.StateFinished
		var err error
		if managed && finished {
			// Core rejects Remove if its current record is live.
			err = client.Remove(ctx, terminal.Address)
		} else {
			_, err = client.Label(ctx, terminal.Address, clearedRoleLabels(record, role, terminal))
		}
		if err != nil && !errors.Is(err, hc.ErrNotFound) {
			return userTeamError(teamUnavailable(ctx, "clear_role", "hc"))
		}
		if managed {
			if finished || errors.Is(err, hc.ErrNotFound) {
				err = s.state.confirmManagedTerminalEnded(terminal.Address)
			} else {
				err = s.state.releaseManagedTerminal(terminal.Address)
			}
			if err != nil {
				return userTeamError(stateUnavailable(ctx, "clear_role", s.recordWriteFailure(err)))
			}
		}
	}
	return nil
}

// saveRoleLaunch binds the admitted role to the project and saves any choice
// explicitly made for this launch. The Skeptic is registered when runRole
// reserves its program, so a refused first launch can still be recognized.
func (s *Server) saveRoleLaunch(
	ctx context.Context, record Record, role teamRole, requested *genhighbay.RoleAgentChoice,
) error {
	if err := s.saveTeamName(ctx, record.Team); err != nil {
		return userTeamError(err)
	}
	agent := agentRecord{Role: role.Role, Folder: role.Folder}
	switch role.Role {
	case "guide":
		if _, err := s.registerAgent(role.Handle, agent); err != nil {
			return userTeamError(stateUnavailable(ctx, "register_guide", err))
		}
	case string(controlplane.CallerTestRepair), string(controlplane.CallerLegacyCleanup):
		if _, err := s.registerSlotAgent(role.Handle, false, agent); err != nil {
			return userTeamError(stateUnavailable(ctx, "register_repository_worker", err))
		}
	}
	if requested == nil {
		return nil
	}
	return s.saveChoices(ctx, map[string]*genhighbay.RoleAgentChoice{role.Role: requested})
}

// removeFinishedReviewerTerminals requires evidence that every listed
// reviewer's program ended. It leaves kept terminals and user terminals
// available and removes only finished records owned by Highbay.
func removeFinishedReviewerTerminals(ctx context.Context, client TeamTerminals, terminals []hc.Terminal) error {
	for _, terminal := range terminals {
		if terminal.State != hc.StateFinished {
			return reviewerConnectionConflict()
		}
	}
	for _, terminal := range terminals {
		if terminal.State == hc.StateFinished && terminal.Labels[labelManaged] == "true" {
			if err := client.Remove(ctx, terminal.Address); err != nil && !errors.Is(err, hc.ErrNotFound) {
				return err
			}
		}
	}
	return nil
}
