// This file resolves role names in the user’s channel message to the
// registered handles Chorus uses to deliver it.
package project

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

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
