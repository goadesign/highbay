// This file wakes the project's Architect for a brief the control plane already saved.
package project

import (
	"context"
	"fmt"

	genchorus "github.com/goadesign/chorus/gen/view"
)

// WakeArchitect delivers a pointer to a saved brief, without sending its words or files
// through Chorus. It can wake either the managed Architect or the user's attached one.
func (s *Server) WakeArchitect(ctx context.Context, changeID string) error {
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
	text := fmt.Sprintf("@%s A saved brief is ready. Call get_brief for change `%s`.", guide.Handle, changeID)
	if _, err := chorus.PostMessage(ctx, &genchorus.PostMessagePayload{
		Swarm: record.Team, Sender: highbayHandle(record), Kind: "service", Role: &title,
		To: "#" + record.Team, Text: text,
	}); err != nil {
		s.team.chorus.forget(chorus)
		return userTeamError(teamUnavailable(ctx, "post_message", "chorus"))
	}
	return nil
}
