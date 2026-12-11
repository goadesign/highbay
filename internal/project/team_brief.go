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
	firstTask := "Open the saved request before reading any background guidance. " + message +
		" Make get_brief your first Highbay call."
	return s.wakeArchitect(ctx, message, firstTask)
}

// WakeRepositoryMigration asks the Architect to frame the saved migration.
func (s *Server) WakeRepositoryMigration(ctx context.Context) error {
	return s.wakeArchitect(ctx, "The owner chose to migrate this repository before starting their saved feature. Its starting tests passed. Inspect the existing Go module, then call begin_migration_change with a brief describing the existing behavior to preserve. Open the returned migration change to design it.", "")
}

// WakeDesignUpdate delivers a pointer to the saved update without publishing
// the person's document text in the project channel.
func (s *Server) WakeDesignUpdate(ctx context.Context, changeID string) error {
	return s.wakeArchitect(ctx, fmt.Sprintf("A Design update is ready. Call take_design_update for change `%s`.", changeID), "")
}

// wakeArchitect starts an Architect if needed. It posts the notice unless the
// terminal started with the task already in its first message.
func (s *Server) wakeArchitect(ctx context.Context, message, firstTask string) error {
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	record, roles := s.currentTeam()
	guide := s.guide(record, roles)
	started, err := s.startDesignRole(ctx, record, roles, guide, nil, firstTask)
	if err != nil {
		return err
	}
	if started && firstTask != "" {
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
