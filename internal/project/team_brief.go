// This file wakes the project's Architect for a brief the control plane already saved.
package project

import (
	"context"
	"fmt"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// WakeArchitect delivers a pointer to a saved brief, without sending its words or files
// through Chorus. It can wake either the managed Architect or the user's attached one.
func (s *Server) WakeArchitect(ctx context.Context, changeID string, adoption *genhighbay.WorkspaceAdoption) error {
	return s.wakeArchitect(ctx, architectBriefMessage(changeID, adoption))
}

// WakeRepositoryMigration starts or contacts the Architect using a pointer to the
// queued feature. The notice owns only the migration's next action.
func (s *Server) WakeRepositoryMigration(ctx context.Context, featureID string) error {
	return s.wakeArchitect(ctx, fmt.Sprintf(
		"The owner chose to migrate this repository before feature %q. Its starting tests passed. Inspect the existing Go module, then call begin_migration_change with queued_change_id %q and describe the existing behavior to preserve. Open the returned migration change to design it.",
		featureID, featureID,
	))
}

// WakeDesignUpdate delivers a pointer to the saved update without publishing
// the person's document text in the project channel.
func (s *Server) WakeDesignUpdate(ctx context.Context, changeID string) error {
	return s.wakeArchitect(ctx, fmt.Sprintf("A Design update is ready. Call take_design_update for change `%s`.", changeID))
}

// wakeArchitect starts the Architect when needed and delivers its next action.
func (s *Server) wakeArchitect(ctx context.Context, message string) error {
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	record, roles := s.currentTeam()
	guide := s.guide(record, roles)
	if err := s.startGuide(ctx, record, roles, guide, nil); err != nil {
		return err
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
