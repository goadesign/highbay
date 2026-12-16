// This file reads whom a Project channel message addresses, the way Chorus
// reads @ tokens and wakes readers: the project roles its text mentions,
// for the page to name, and its one recipient, if it has one, for the page to
// track whether that agent read it.
package project

import (
	"iter"
	"slices"
	"strings"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// chorusHandleLimit is the longest handle Chorus registers or wakes, in
// bytes; it ignores a longer @ token.
const chorusHandleLimit = 32

// messageRecipient resolves whom a message addresses the way Chorus wakes
// its readers. A channel message addresses every handle its text mentions,
// everyone for @all, and the author of the message it replies to, which
// Chorus stores with the reply. A direct message addresses its thread's
// owner. The sender, the person, Highbay and its role service senders read
// no delivery and do not count: an answer to an agent's question replies to
// a service sender, and Highbay mentions the asker instead. A handle the
// project does not know counts, so a message never names one recipient
// while Chorus woke another.
func messageRecipient(target string, message *genchorus.Message, record Record) genhighbay.MessageRecipient {
	var addressed []string
	add := func(handle string) {
		handle = strings.ToLower(handle)
		if _, service := serviceSenderRole(record, handle); service ||
			handle == strings.ToLower(message.Sender) || handle == strings.ToLower(userHandle(record)) ||
			slices.Contains(addressed, handle) {
			return
		}
		addressed = append(addressed, handle)
	}
	if channel, ok := strings.CutPrefix(target, "@"); ok {
		add(channel)
	} else {
		for at, end := range chorusMentionSpans(message.Text) {
			handle := message.Text[at+1 : end]
			switch {
			case len(handle) > chorusHandleLimit:
				// Chorus ignores a token no handle can spell.
			case strings.EqualFold(handle, "all"):
				return genhighbay.NewMessageRecipientSeveral(&genhighbay.SeveralRecipients{})
			default:
				add(handle)
			}
		}
		if message.ReplyToSender != nil {
			add(*message.ReplyToSender)
		}
	}
	switch len(addressed) {
	case 0:
		return genhighbay.NewMessageRecipientNone(&genhighbay.NoRecipient{})
	case 1:
		return genhighbay.NewMessageRecipientOne(genhighbay.MessageRecipientBranchOne(addressed[0]))
	default:
		return genhighbay.NewMessageRecipientSeveral(&genhighbay.SeveralRecipients{})
	}
}

// resolveMessageMentions extracts project-owned mentions in order. Chorus
// addresses handles without regard to case, so a mention keeps naming the
// agent it woke after that agent retires; an exact retired spelling wins.
func resolveMessageMentions(text string, record Record, roles []teamRole) []*genhighbay.TeamMessageMention {
	mentions := []*genhighbay.TeamMessageMention{}
	if !strings.Contains(text, "@") {
		return mentions
	}
	seen := make(map[string]bool)
	for at, end := range chorusMentionSpans(text) {
		handle := text[at+1 : end]
		if seen[handle] {
			continue
		}
		var resolved *genhighbay.TeamMessageMention
		for _, registered := range roles {
			if strings.EqualFold(registered.Handle, handle) {
				mention := &genhighbay.TeamMessageMention{Handle: handle, Role: registered.Role}
				if registered.ServiceKey != "" {
					sk := registered.ServiceKey
					mention.ServiceKey = &sk
				}
				resolved = mention
				break
			}
		}
		if resolved == nil {
			switch {
			case strings.EqualFold(handle, userHandle(record)):
				resolved = &genhighbay.TeamMessageMention{Handle: handle, Role: "you"}
			case strings.EqualFold(handle, highbayHandle(record)):
				resolved = &genhighbay.TeamMessageMention{Handle: handle, Role: "service"}
			default:
				role := record.RetiredAgentRoles[handle]
				for retired, recorded := range record.RetiredAgentRoles {
					if role == "" && strings.EqualFold(retired, handle) {
						role = recorded
					}
				}
				if role != "" {
					resolved = &genhighbay.TeamMessageMention{Handle: handle, Role: role}
				}
			}
		}
		if resolved != nil {
			seen[handle] = true
			mentions = append(mentions, resolved)
		}
	}
	return mentions
}

// chorusMentionSpans reports each mention from its '@' to the end of the
// handle. The word boundary follows Chorus and excludes addresses such as
// me@builder.dev. Outbound aliases can add a service key after this span.
func chorusMentionSpans(text string) iter.Seq2[int, int] {
	return func(yield func(int, int) bool) {
		for i := 0; i+1 < len(text); i++ {
			if text[i] != '@' || !isChorusHandleStart(text[i+1]) || i > 0 && isChorusHandleChar(text[i-1]) {
				continue
			}
			end := i + 2
			for end < len(text) && isChorusHandleChar(text[end]) {
				end++
			}
			if !yield(i, end) {
				return
			}
			i = end - 1
		}
	}
}

// isChorusHandleStart reports whether b can start a Chorus handle.
func isChorusHandleStart(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

// isChorusHandleChar reports whether b can appear inside a Chorus handle.
func isChorusHandleChar(b byte) bool {
	return isChorusHandleStart(b) || b == '_' || b == '-'
}
