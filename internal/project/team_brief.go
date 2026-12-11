// This file wakes the project's Architect for a brief the control plane already saved.
package project

import (
	"context"
	"fmt"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// WakeArchitect delivers the saved brief's ID in a new Architect's first task,
// or posts a notice to an Architect who is already running or attached.
func (s *Server) WakeArchitect(ctx context.Context, changeID string, adoption *genhighbay.WorkspaceAdoption) error {
	message := architectBriefMessage(changeID, adoption)
	return s.wakeArchitect(ctx, message, briefFirstTask(changeID, message))
}

// BindUnopenedBriefReader connects Architect startup to the saved brief owner.
// The reader runs with the team lock held and cannot call back into the team.
func (s *Server) BindUnopenedBriefReader(read func(context.Context) (string, error)) {
	s.team.Lock()
	defer s.team.Unlock()
	s.team.unopenedBrief = read
}

// briefFirstTask gives a newly started Architect the precise request to open.
func briefFirstTask(changeID, message string) roleTask {
	return roleTask{
		briefID: changeID,
		instruction: "Open the saved request before reading any background guidance. " + message +
			" Make get_brief your first Highbay call.",
	}
}

// firstRoleTask reads the brief owner only when the caller has not already assigned a task.
// An empty result records that the role can start with its ordinary first message.
func (s *Server) firstRoleTask(ctx context.Context, role teamRole, assigned *roleTask) (roleTask, error) {
	if assigned != nil {
		return *assigned, nil
	}
	if role.Role != "guide" || s.team.unopenedBrief == nil {
		return roleTask{}, nil
	}
	changeID, err := s.team.unopenedBrief(ctx)
	if err != nil {
		return roleTask{}, userTeamError(stateUnavailable(ctx, "read_architect_request", err))
	}
	if changeID == "" {
		return roleTask{}, nil
	}
	return briefFirstTask(changeID, architectBriefMessage(changeID, nil)), nil
}

// WakeRepositoryMigration asks the Architect to frame the saved migration.
func (s *Server) WakeRepositoryMigration(ctx context.Context) error {
	message := "The owner chose to migrate this repository before starting their saved feature. Its starting tests passed. Inspect the existing Go module, then call begin_migration_change with a brief describing the existing behavior to preserve. Open the returned migration change to design it."
	return s.wakeArchitect(ctx, message, roleTask{instruction: message})
}

// WakeDesignUpdate delivers a pointer to the saved update without publishing
// the person's document text in the project channel.
func (s *Server) WakeDesignUpdate(ctx context.Context, changeID string) error {
	message := fmt.Sprintf("A Design update is ready. Call take_design_update for change `%s`.", changeID)
	return s.wakeArchitect(ctx, message, roleTask{instruction: message})
}

// wakeArchitect starts an Architect if needed. It posts the notice unless a
// managed terminal already carries the same task in its first message.
func (s *Server) wakeArchitect(ctx context.Context, message string, task roleTask) error {
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	record, roles := s.currentTeam()
	guide := s.guide(record, roles)
	carryingTask, err := s.startDesignRole(ctx, record, roles, guide, nil, &task)
	if err != nil {
		return err
	}
	if carryingTask {
		return nil
	}
	chorus, err := s.team.chorus.client(ctx, s.team.dependencies.ConnectChorus)
	if err != nil {
		return userTeamError(teamUnavailable(ctx, "connect_chorus", "chorus"))
	}
	title := "Highbay"
	text := "@" + guide.Handle + " " + message
	if _, err := chorus.PostMessage(ctx, &genchorus.PostMessagePayload{
		Swarm: record.Team, Sender: highbayHandle(record), Kind: "service", Role: &title,
		To: "#" + record.Team, Text: text,
	}); err != nil {
		s.team.chorus.forget(chorus)
		return userTeamError(teamUnavailable(ctx, "post_message", "chorus"))
	}
	return nil
}
