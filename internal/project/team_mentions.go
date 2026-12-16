// This file resolves the readable role names people send and identifies
// the recipients of stored messages using the same Chorus mention syntax.
package project

import (
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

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

// resolveRoleMentions rewrites friendly role names in the user's text to the
// exact handles Chorus wakes and returns the resolved recipients. Role names
// use the active service bindings, while an explicit handle keeps its spelling.
// An addressed worker alias that has no single recipient refuses the send.
func resolveRoleMentions(text string, guide, skeptic teamRole, roles []teamRole) (string, []string, error) {
	var rewritten strings.Builder
	var mentions []string
	last := 0
	for at, end := range chorusMentionSpans(text) {
		name := text[at+1 : end]
		handle, extra, err := resolveRoleMention(name, text[end:], guide, skeptic, roles)
		if handle == "" && err == nil {
			continue
		}
		rewrite := extra != 0 || !strings.EqualFold(name, handle)
		if rewrite && at > 0 {
			previous, _ := utf8.DecodeLastRuneInString(text[:at])
			if unicode.IsLetter(previous) || unicode.IsNumber(previous) || unicode.IsMark(previous) {
				continue
			}
		}
		if err != nil {
			return "", nil, err
		}
		if !slices.Contains(mentions, handle) {
			mentions = append(mentions, handle)
		}
		if !rewrite {
			continue
		}
		rewritten.WriteString(text[last : at+1])
		rewritten.WriteString(handle)
		last = end + extra
	}
	if last == 0 {
		return text, mentions, nil
	}
	rewritten.WriteString(text[last:])
	return rewritten.String(), mentions, nil
}

// resolveRoleMention checks an exact handle before interpreting a role alias.
// It returns how much of the suffix belongs to a multi-word worker name.
func resolveRoleMention(
	name, suffix string, guide, skeptic teamRole, roles []teamRole,
) (string, int, error) {
	alias := strings.ToLower(name)
	for _, role := range roles {
		if strings.EqualFold(role.Handle, name) {
			return role.Handle, 0, nil
		}
	}
	switch alias {
	case "all":
		return "all", 0, nil
	case "architect", "guide":
		return guide.Handle, 0, nil
	case "skeptic":
		return skeptic.Handle, 0, nil
	case "tester", "test_writer":
		handle := uniqueWorkerMention(roles, "test_writer", "")
		if handle == "" {
			return "", 0, errors.New("the Tester mention needs one registered worker. Remove it or choose another recipient")
		}
		return handle, 0, nil
	case "test":
		return resolveRepositoryWorkerMention(suffix, " repair", "test_repair", "Test repair", roles)
	case "legacy":
		return resolveRepositoryWorkerMention(suffix, " cleanup", "legacy_cleanup", "Legacy cleanup", roles)
	}
	if strings.EqualFold(guide.Handle, name) {
		return guide.Handle, 0, nil
	}
	if strings.EqualFold(skeptic.Handle, name) {
		return skeptic.Handle, 0, nil
	}
	if alias == "builder" || strings.HasPrefix(alias, "builder-") {
		return resolveBuilderMention(alias, suffix, roles)
	}
	return "", 0, nil
}

// resolveRepositoryWorkerMention recognizes the second word of a repository
// worker's name and accepts it only when one registered role can receive it.
func resolveRepositoryWorkerMention(
	suffix, word, role, label string, roles []teamRole,
) (string, int, error) {
	if len(suffix) < len(word) || !strings.EqualFold(suffix[:len(word)], word) {
		return "", 0, nil
	}
	if len(suffix) > len(word) {
		next, _ := utf8.DecodeRuneInString(suffix[len(word):])
		if unicode.IsLetter(next) || unicode.IsNumber(next) || unicode.IsMark(next) || next == '_' || next == '-' {
			return "", 0, nil
		}
	}
	handle := uniqueWorkerMention(roles, role, "")
	if handle == "" {
		return "", 0, fmt.Errorf("the %s mention needs one registered worker. Remove it or wait for the worker", label)
	}
	return handle, len(word), nil
}

// resolveBuilderMention accepts a service key after a hyphen, in parentheses,
// or after the middle dot used to display a Builder's slice. A bare name needs
// one registered Builder. A hyphenated token may instead be an exact handle.
func resolveBuilderMention(alias, suffix string, roles []teamRole) (string, int, error) {
	var service string
	extra := 0
	refusal := errors.New("the Builder mention needs one registered worker. Choose a Builder for a service or remove the mention")
	if key, hyphenated := strings.CutPrefix(alias, "builder-"); hyphenated {
		if key == "" {
			return "", 0, refusal
		}
		service = key
	} else if trailing, ok := strings.CutPrefix(suffix, "("); ok {
		key, _, closed := strings.Cut(trailing, ")")
		if !closed {
			return "", 0, refusal
		}
		service, extra = key, len(key)+2
	} else if trailing, ok := strings.CutPrefix(suffix, " · "); ok {
		end := 0
		for end < len(trailing) && isChorusHandleChar(trailing[end]) {
			end++
		}
		service, extra = trailing[:end], len(" · ")+end
	}
	if extra != 0 && (service == "" || extra < len(suffix) && isChorusHandleChar(suffix[extra])) {
		return "", 0, refusal
	}
	handle := uniqueWorkerMention(roles, "builder", service)
	if handle == "" {
		return "", 0, refusal
	}
	return handle, extra, nil
}

// uniqueWorkerMention selects an existing worker by role and, when supplied,
// service key. A missing or ambiguous binding has no address.
func uniqueWorkerMention(roles []teamRole, kind, service string) string {
	var handle string
	for _, role := range roles {
		if role.Role != kind || service != "" && !strings.EqualFold(role.ServiceKey, service) {
			continue
		}
		if handle != "" {
			return ""
		}
		handle = role.Handle
	}
	return handle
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
