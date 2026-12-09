// This file finds requests in the retained Project channel and matches exact
// replies by the project owner.
package project

import (
	"strconv"
	"strings"
	"unicode"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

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
		if human || model == "service" || replied[message.Seq] || !addressesProjectOwner(message.Text, user) {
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
				Kind: "message", Summary: activityLine(message.Text),
				MessageID: new(channel.Name + ":" + strconv.Itoa(message.Seq)),
			})
		}
	}
	return requests, incomplete || next != 0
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
