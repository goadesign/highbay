// This file binds and stops the dedicated test repair credential and terminal.
package project

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
)

// StartTestRepairWorker uses the Architect's client for a dependency update
// and the Builder's client for a failed baseline. Both get only repair access.
func (s *Server) StartTestRepairWorker(
	ctx context.Context, handle, folder string, reason genhighbay.RepairReasonKind,
) error {
	clientRole := "builder"
	if reason == genhighbay.RepairReasonKindDependencyFloor {
		clientRole = "guide"
	}
	return s.startRepositoryWorker(ctx, controlplane.CallerTestRepair, handle, folder, clientRole)
}

// StartLegacyCleanupWorker launches the credential assigned to this exact cleanup.
func (s *Server) StartLegacyCleanupWorker(ctx context.Context, handle, folder string) error {
	return s.startRepositoryWorker(ctx, controlplane.CallerLegacyCleanup, handle, folder, "builder")
}

// startRepositoryWorker gives the isolated role the selected coding client.
func (s *Server) startRepositoryWorker(
	ctx context.Context, kind controlplane.CallerKind, handle, folder, clientRole string,
) error {
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	record, _ := s.currentTeam()
	role := teamRole{Role: string(kind), Handle: handle, Folder: folder}
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return userTeamError(teamUnavailable(ctx, "dial_terminals", "hc"))
	}
	terminals, err := s.listWorkerTerminals(ctx, client, role)
	if err != nil {
		return userTeamError(teamUnavailable(ctx, "list_terminals", "hc"))
	}
	for _, terminal := range terminals {
		if hc.RoleRunning(terminal, s.team.dependencies.Shell) {
			return nil
		}
	}
	choices, err := s.resolveChoices(ctx, []teamRole{{Role: clientRole, Handle: handle}}, nil)
	if err != nil {
		return err
	}
	env, err := s.team.dependencies.AgentEnv(ctx, s.state)
	if err != nil {
		return userTeamError(stateUnavailable(ctx, "agent_environment", err))
	}
	launch := choices[clientRole]
	if err := s.prepareWorkerTrust(ctx, record, []teamRole{role},
		map[string]roleLaunch{role.Role: launch}, true); err != nil {
		return err
	}
	if err := s.saveTeamName(ctx, record.Team); err != nil {
		return userTeamError(err)
	}
	if _, err := s.registerSlotAgent(handle, false, agentRecord{Role: role.Role, Folder: folder}); err != nil {
		return userTeamError(stateUnavailable(ctx, "register_repository_worker", err))
	}
	err = s.startRole(ctx, client, record, role, launch, env)
	var occupied *occupiedRoleStart
	if errors.As(err, &occupied) {
		return nil
	}
	return err
}

// RepositoryWorkerNeedsResume uses the same terminal observation as the
// project's roster. An unknown terminal state does not authorize a restart.
func (s *Server) RepositoryWorkerNeedsResume(kind controlplane.CallerKind, handle string) bool {
	role := teamRole{Role: string(kind), Handle: handle}
	state := s.team.observed.roleState(s.now(), role, s.team.dependencies.Shell)
	return state.State == "ended" || state.State == "error" || state.State == "not_started"
}

// StopTestRepairWorker stops the exact role before withdrawing its credential.
// A partial credential removal can be repeated after a server restart.
func (s *Server) StopTestRepairWorker(ctx context.Context, handle string) error {
	return s.stopRepositoryWorker(ctx, controlplane.CallerTestRepair, handle)
}

// StopLegacyCleanupWorker stops one cleanup worker and revokes its credential.
func (s *Server) StopLegacyCleanupWorker(ctx context.Context, handle string) error {
	return s.stopRepositoryWorker(ctx, controlplane.CallerLegacyCleanup, handle)
}

// stopRepositoryWorker withdraws the exact terminal and credential before cleanup.
func (s *Server) stopRepositoryWorker(ctx context.Context, kind controlplane.CallerKind, handle string) error {
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	s.team.Lock()
	defer s.team.Unlock()
	s.state.mu.Lock()
	agent, found := s.state.Record.Agents[handle]
	s.state.mu.Unlock()
	if !found {
		return nil
	}
	role := string(kind)
	if agent.Role != role {
		return errors.New("the repair handle belongs to a different project role")
	}
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return userTeamError(teamUnavailable(ctx, "dial_terminals", "hc"))
	}
	if err := s.removeManagedWorkerTerminals(ctx, client, teamRole{Role: role, Handle: handle}); err != nil {
		return userTeamError(teamUnavailable(ctx, "stop_repository_worker", "hc"))
	}
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	if err := s.retireAgentLocked(handle); err != nil {
		return userTeamError(stateUnavailable(ctx, "revoke_repository_worker", err))
	}
	return nil
}

// discoverRepositoryWorktreeState recognizes the private checkout under its owning
// project's cards directory. Open verifies the canonical project record, and
// stdio then requires the exact registered repair folder for the credential.
func discoverRepositoryWorktreeState(root, physical string) (*State, bool, error) {
	operator, err := abspath.Stored(root)
	if err != nil {
		return nil, false, nil
	}
	relative, err := filepath.Rel(operator, physical)
	if err != nil || !filepath.IsLocal(relative) {
		return nil, false, nil
	}
	parts := strings.Split(filepath.ToSlash(relative), "/")
	if len(parts) < 3 || !strings.HasPrefix(parts[0], "project-") ||
		parts[1] != "cards" || (!controlplane.IsTestRepairFolder(parts[2]) && !controlplane.IsLegacyCleanupFolder(parts[2])) {
		return nil, false, nil
	}
	state, err := Open(filepath.Join(operator, parts[0]))
	return state, err == nil, err
}
