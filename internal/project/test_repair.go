// This file binds and stops the dedicated test repair credential and terminal.
package project

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
)

// StartTestRepairWorker starts one credential-bound role without registering a
// Studio build. It reuses the owner's installed Builder client choice.
func (s *Server) StartTestRepairWorker(ctx context.Context, handle, folder string) error {
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	record, _ := s.currentTeam()
	role := teamRole{Role: string(controlplane.CallerTestRepair), Handle: handle, Folder: folder}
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
	choices, err := s.resolveChoices(ctx, []teamRole{{Role: "builder"}}, nil)
	if err != nil {
		return err
	}
	choice := choices["builder"]
	if err := s.prepareWorkerTrust(ctx, record, []teamRole{role},
		map[string]*genhighbay.RoleAgentChoice{role.Role: choice}, true); err != nil {
		return err
	}
	if err := s.saveTeamName(ctx, record.Team); err != nil {
		return userTeamError(err)
	}
	if _, err := s.registerSlotAgent(handle, false, agentRecord{Role: role.Role, Folder: folder}); err != nil {
		return userTeamError(stateUnavailable(ctx, "register_test_repair", err))
	}
	return s.startRole(ctx, client, record, role, choice)
}

// TestRepairWorkerNeedsResume uses the same terminal observation as the
// project's roster. An unknown terminal state does not authorize a restart.
func (s *Server) TestRepairWorkerNeedsResume(handle string) bool {
	role := teamRole{Role: string(controlplane.CallerTestRepair), Handle: handle}
	state := s.team.observed.roleState(s.now(), role, s.team.dependencies.Shell)
	return state.State == "ended" || state.State == "error" || state.State == "not_started"
}

// StopTestRepairWorker stops the exact role before withdrawing its credential.
// A partial credential removal can be repeated after a server restart.
func (s *Server) StopTestRepairWorker(ctx context.Context, handle string) error {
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
	role := string(controlplane.CallerTestRepair)
	if agent.Role != role {
		return errors.New("the repair handle belongs to a different project role")
	}
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return userTeamError(teamUnavailable(ctx, "dial_terminals", "hc"))
	}
	if err := s.removeManagedWorkerTerminals(ctx, client, teamRole{Role: role, Handle: handle}); err != nil {
		return userTeamError(teamUnavailable(ctx, "stop_test_repair", "hc"))
	}
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	if err := os.Remove(s.state.AgentFile(handle)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return userTeamError(stateUnavailable(ctx, "revoke_test_repair", err))
	}
	delete(s.state.Record.Agents, handle)
	if err := s.state.save(); err != nil {
		s.state.Record.Agents[handle] = agent
		return userTeamError(stateUnavailable(ctx, "revoke_test_repair", err))
	}
	return nil
}

// discoverTestRepairState recognizes the private checkout under its owning
// project's cards directory. Open verifies the canonical project record, and
// stdio then requires the exact registered repair folder for the credential.
func discoverTestRepairState(root, physical string) (*State, bool, error) {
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
		parts[1] != "cards" || !controlplane.IsTestRepairFolder(parts[2]) {
		return nil, false, nil
	}
	state, err := Open(filepath.Join(operator, parts[0]))
	return state, err == nil, err
}
