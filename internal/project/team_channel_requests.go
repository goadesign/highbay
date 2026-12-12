// This file finds unanswered requests in the retained Project channel, matches
// exact owner replies and silent dismissals, and persists verified dismissals.
package project

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	goldtext "github.com/yuin/goldmark/text"
)

// channelAddress holds the prose around the first top-level owner mention.
type channelAddress struct {
	// body starts immediately after the mention in the addressed paragraph.
	body string
	// following is the next top-level paragraph, if the message has one.
	following string
}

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

// channelRequests walks retained history newest first to match replies, then
// returns outstanding requests in the order they arrived.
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
	type replyKey struct {
		sequence int
		sender   string
	}
	replied := make(map[replyKey]bool)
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
		agent := message.Human == nil && model != "human" && model != "service"
		// A reply settles a request only from its author or the verified owner.
		canSettle := (agent && message.Sender != user) || (human && message.Sender == user)
		if canSettle && message.ReplyTo != nil && *message.ReplyTo < message.Seq {
			replied[replyKey{sequence: *message.ReplyTo, sender: message.Sender}] = true
		}
		if !agent || replied[replyKey{sequence: message.Seq, sender: user}] ||
			replied[replyKey{sequence: message.Seq, sender: message.Sender}] ||
			messageDismissed(record, channel.Name, message) {
			continue
		}
		role := record.RetiredAgentRoles[message.Sender]
		var serviceKey *string
		if registered := rolesByHandle[message.Sender]; registered != nil {
			role, serviceKey = registered.Role, registered.ServiceKey
		}
		if role == "" {
			continue
		}
		address, addressed := channelOwnerAddress(message.Text, user)
		if !addressed {
			continue
		}
		requests = append(requests, &genhighbay.WorkspaceAgentRequest{
			Role: role, Handle: message.Sender, ServiceKey: serviceKey,
			Kind:    "message",
			Summary: channelRequestSummary(address),
			Message: &genhighbay.TeamMessageRef{
				Channel:  channel.Name,
				Seq:      message.Seq,
				SentAtMs: message.SentAtMs,
			},
		})
	}
	slices.Reverse(requests)
	return requests, incomplete || next != 0
}

// channelRequestSummary previews the addressed paragraph, or the next
// paragraph when the address stands alone. It removes control codes and cuts
// long previews on a word boundary before the workspace renders them.
func channelRequestSummary(address channelAddress) string {
	body := address.body
	if strings.HasPrefix(body, ":") || strings.HasPrefix(body, ",") {
		body = body[1:]
	}
	clean := strings.TrimLeftFunc(hc.PrintableText(body), unicode.IsSpace)
	if clean == "" {
		clean = strings.TrimLeftFunc(hc.PrintableText(address.following), unicode.IsSpace)
	}
	if clean == "" {
		return "Mentioned you in Project channel."
	}
	return truncateWordSafe(clean, channelRequestSummaryLimit)
}

// channelOwnerAddress finds the first top-level paragraph addressed to the
// owner. An address in a quote, code example, or the middle of a paragraph is
// ordinary prose.
// Remove this convention when structured questions replace channel requests.
func channelOwnerAddress(message, owner string) (channelAddress, bool) {
	if !strings.Contains(message, "@") {
		return channelAddress{}, false
	}
	document := goldmark.DefaultParser().Parse(goldtext.NewReader([]byte(message)))
	for node := document.FirstChild(); node != nil; node = node.NextSibling() {
		prose := channelParagraphText(message, node)
		if !strings.HasPrefix(prose, "@") {
			continue
		}
		for start, end := range chorusMentionSpans(prose) {
			mention := prose[start+1 : end]
			if start != 0 || !strings.EqualFold(mention, "you") && !strings.EqualFold(mention, owner) {
				break
			}
			address := channelAddress{body: prose[end:]}
			for next := node.NextSibling(); next != nil; next = next.NextSibling() {
				if address.following = channelParagraphText(message, next); address.following != "" {
					break
				}
			}
			return address, true
		}
	}
	return channelAddress{}, false
}

// channelParagraphText reads the original prose for one Markdown paragraph.
// Other block types supply no prose to the address or its preview.
func channelParagraphText(message string, node ast.Node) string {
	paragraph, ok := node.(*ast.Paragraph)
	if !ok || paragraph.Lines().Len() == 0 {
		return ""
	}
	lines := paragraph.Lines()
	first, last := lines.At(0), lines.At(lines.Len()-1)
	return strings.TrimLeftFunc(message[first.Start:last.Stop], unicode.IsSpace)
}
