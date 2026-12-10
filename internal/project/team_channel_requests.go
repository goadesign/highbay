// This file finds unanswered requests in the retained Project channel, matches
// exact owner replies and silent dismissals, and persists verified dismissals.
package project

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"unicode"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/hc"
)

// channelRequestSummaryLimit bounds the plain-text preview returned for one
// unanswered Project channel message so UI cards clamp cleanly without cutting
// mid-word on the wire.
const channelRequestSummaryLimit = 500

// DismissMessage records a silent owner dismissal for one observed Project
// channel message without posting to Chorus or waking any agent. It validates
// (channel, seq, sent_at_ms) against the observed Chorus channel so recreated
// channels posted in any later millisecond are rejected with conflict rather
// than matched by sequence number alone.
func (s *Server) DismissMessage(ctx context.Context, ref *genhighbay.TeamMessageRef) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	view := s.team.observed.chorusView()
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	record := &s.state.Record
	team := record.Team
	if team == "" {
		team = teamName(filepath.Base(record.Directory), record.ID)
	}
	expectedChannel := "#" + team
	if ref == nil || ref.Channel != expectedChannel {
		return genhighbay.MakeUnprocessable(errors.New("message does not belong to this project's Project channel"))
	}
	if view == nil {
		return genhighbay.MakeTeamUnavailable(errors.New("Project channel has not been observed yet; try again shortly"))
	}
	var channel *genchorus.Channel
	for _, candidate := range view.Channels {
		if candidate.Name == expectedChannel {
			channel = candidate
			break
		}
	}
	if channel == nil {
		return genhighbay.MakeConflict(errors.New("that Project channel message is no longer current; refresh and try again"))
	}
	headSeq := channel.HeadSeq
	oldestSeq := 0
	liveBySeq := make(map[int]*genchorus.Message, len(channel.Messages))
	for _, msg := range channel.Messages {
		if msg == nil {
			continue
		}
		headSeq = max(headSeq, msg.Seq)
		if oldestSeq == 0 || msg.Seq < oldestSeq {
			oldestSeq = msg.Seq
		}
		liveBySeq[msg.Seq] = msg
	}
	if ref.Seq > headSeq {
		return genhighbay.MakeConflict(errors.New("that Project channel message does not exist yet"))
	}
	// A sequence strictly below Chorus's retained floor can never surface as a
	// channel request anymore; treat it as an idempotent no-op without writing.
	if oldestSeq > 0 && ref.Seq < oldestSeq {
		return nil
	}
	liveMsg := liveBySeq[ref.Seq]
	if liveMsg == nil {
		return genhighbay.MakeConflict(errors.New("that Project channel message is unavailable in retained history"))
	}
	if liveMsg.SentAtMs != ref.SentAtMs {
		return genhighbay.MakeConflict(errors.New("that Project channel message changed; refresh and try again"))
	}
	entry := dismissedMessage{
		Channel:  channel.Name,
		Seq:      liveMsg.Seq,
		SentAtMs: liveMsg.SentAtMs,
	}
	before := record.DismissedMessages
	for _, existing := range before {
		if existing == entry {
			return nil
		}
	}
	// Prune only entries provably obsolete: strictly below Chorus's retention
	// floor or replaced at the same sequence by a different millisecond send
	// timestamp. Never prune an entry merely because a partial read omitted it.
	next := make([]dismissedMessage, 0, len(before)+1)
	for _, existing := range before {
		if existing.Channel == channel.Name {
			if oldestSeq > 0 && existing.Seq < oldestSeq {
				continue
			}
			if current, ok := liveBySeq[existing.Seq]; ok && current.SentAtMs != existing.SentAtMs {
				continue
			}
		}
		next = append(next, existing)
	}
	next = append(next, entry)
	record.DismissedMessages = next
	if err := s.state.save(); err != nil {
		record.DismissedMessages = before
		return userTeamError(stateUnavailable(ctx, "dismiss_message", s.recordWriteFailure(err)))
	}
	return nil
}

// messageDismissed is the single predicate deciding whether message was
// silently dismissed from Needs you across channelRequests and teamMessage.
func messageDismissed(record Record, target string, message *genchorus.Message) bool {
	if message == nil {
		return false
	}
	for _, item := range record.DismissedMessages {
		if item.Channel == target && item.Seq == message.Seq && item.SentAtMs == message.SentAtMs {
			return true
		}
	}
	return false
}

// channelRequests walks the history Chorus already retained, newest first.
// A missing sequence makes prior requests unknown rather than declaring them
// resolved. This read keeps no separate copy of the channel across calls.
func channelRequests(
	channel *genchorus.Channel, record Record, roles []*genhighbay.TeamRoleState,
) (requests []*genhighbay.WorkspaceAgentRequest, incomplete bool) {
	user := userHandle(record)
	rolesByHandle := make(map[string]*genhighbay.TeamRoleState, len(roles))
	for _, role := range roles {
		rolesByHandle[role.Handle] = role
	}
	replied := make(map[int]bool)
	next := channel.HeadSeq
	if n := len(channel.Messages); n > 0 {
		// A concurrent send can publish the message before advancing the head.
		next = max(next, channel.Messages[n-1].Seq)
	}
	for i := len(channel.Messages) - 1; i >= 0; i-- {
		message := channel.Messages[i]
		incomplete = incomplete || message.Seq != next
		next = message.Seq - 1
		if message.Gone != nil {
			continue
		}
		model := ""
		if message.Model != nil {
			model = *message.Model
		}
		human := message.Human != nil && *message.Human || model == "human"
		if message.Sender == user && human && message.ReplyTo != nil && *message.ReplyTo < message.Seq {
			replied[*message.ReplyTo] = true
		}
		if human || model == "service" || replied[message.Seq] ||
			messageDismissed(record, channel.Name, message) || !addressesProjectOwner(message.Text, user) {
			continue
		}
		role := record.RetiredAgentRoles[message.Sender]
		var serviceKey *string
		if registered := rolesByHandle[message.Sender]; registered != nil {
			role, serviceKey = registered.Role, registered.ServiceKey
		}
		if role != "" {
			requests = append(requests, &genhighbay.WorkspaceAgentRequest{
				Role: role, Handle: message.Sender, ServiceKey: serviceKey,
				Kind:    "message",
				Summary: channelRequestSummary(message.Text, user),
				Message: &genhighbay.TeamMessageRef{
					Channel:  channel.Name,
					Seq:      message.Seq,
					SentAtMs: message.SentAtMs,
				},
			})
		}
	}
	return requests, incomplete || next != 0
}

// channelRequestSummary removes control codes and a redundant leading @You or
// @<owner> prefix when prose follows, then bounds the preview cleanly on a word
// boundary so UI cards clamp without mid-word splits.
func channelRequestSummary(text, owner string) string {
	clean := strings.TrimLeftFunc(hc.PrintableText(text), unicode.IsSpace)
	if strings.HasPrefix(clean, "@") {
		for start, end := range chorusMentionSpans(clean) {
			if start == 0 {
				handle := clean[1:end]
				if strings.EqualFold(handle, "you") || strings.EqualFold(handle, owner) {
					rest := clean[end:]
					if strings.HasPrefix(rest, ":") || strings.HasPrefix(rest, ",") {
						rest = rest[1:]
					}
					rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
					if rest != "" {
						clean = rest
					}
				}
			}
			break
		}
	}
	return truncateWordSafe(clean, channelRequestSummaryLimit)
}

// addressesProjectOwner recognizes a leading user address. A mention inside
// an update, email address, or quoted example does not open a request.
func addressesProjectOwner(text, owner string) bool {
	text = strings.TrimLeftFunc(text, unicode.IsSpace)
	if !strings.HasPrefix(text, "@") {
		return false
	}
	for start, end := range chorusMentionSpans(text) {
		if start == 0 {
			handle := text[1:end]
			return strings.EqualFold(handle, "you") || strings.EqualFold(handle, owner)
		}
		break
	}
	return false
}
