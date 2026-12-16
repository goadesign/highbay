// This file carries the conversation between the user and the team: it reads
// the project's Chorus channel for the page and posts the user's messages,
// addressing the Architect when the user leaves a note for the team.
package project

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
)

type (
	// savedAttachment records one user-uploaded file planned for and persisted to
	// the project's private attachment folder during a single SendMessage call.
	savedAttachment struct {
		// displayName is the sanitized single-line file name shown in Markdown.
		displayName string
		// mediaType is the normalized MIME type (for example image/png or text/plain).
		mediaType string
		// path is the absolute path of the 0600 file in State.AttachmentsDir().
		path string
		// byteLen is the raw byte size of the uploaded file.
		byteLen int
	}
)

const (
	// chorusTextLimit is the longest message Chorus stores, in characters.
	chorusTextLimit = 4000
)

// ReadConversation returns the project's Chorus channel and the direct
// messages sent to the user, oldest first, as last read from Chorus. It calls
// nothing: before the first read, and for a project nobody has joined, the
// conversation is empty.
func (s *Server) ReadConversation(ctx context.Context) (*genhighbay.TeamConversation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	record, roles := s.currentTeam()
	effectiveRoles := s.rolesWithLiveSlices(ctx, roles)
	channel := "#" + record.Team
	conversation := &genhighbay.TeamConversation{
		Team: record.Team, Channel: channel, ChorusStatus: s.team.observed.chorusStatus(), Messages: []*genhighbay.TeamMessage{},
	}
	view := s.team.observed.chorusView()
	if view == nil {
		return conversation, nil
	}
	user := userHandle(record)
	for _, c := range view.Channels {
		if c.Name != channel {
			continue
		}
		for _, message := range c.Messages {
			conversation.Messages = append(conversation.Messages, teamMessage(channel, message, record, effectiveRoles))
		}
		if c.Pin != nil {
			pin := &genchorus.Message{Seq: c.Pin.Seq, Sender: c.Pin.Sender, Text: c.Pin.Text, Human: c.Pin.Human, Model: c.Pin.Model}
			for _, message := range c.Messages {
				if message.Seq == pin.Seq {
					pin.SentAtMs, pin.ReplyTo = message.SentAtMs, message.ReplyTo
				}
			}
			conversation.Pin = teamMessage(channel, pin, record, effectiveRoles)
		}
	}
	for _, inbox := range view.Inboxes {
		if inbox.Recipient != user {
			continue
		}
		for _, message := range inbox.Messages {
			conversation.Messages = append(conversation.Messages, teamMessage("@"+user, message, record, effectiveRoles))
		}
	}
	sort.SliceStable(conversation.Messages, func(i, j int) bool {
		return conversation.Messages[i].SentAtMs < conversation.Messages[j].SentAtMs
	})
	return conversation, nil
}

// SendMessage posts the user's message to the project's Chorus channel,
// mentioning the role it is for so that role wakes, after persisting any
// attached files into the project's private attachment folder. A missing
// Architect starts when addressed, using p.GuideChoice, then the saved
// choice or an installed default. A missing Skeptic starts on a direct
// mention, or on @all if already registered on the team.
// answers are the answers the control plane recorded for a revise_answers
// context, in question order, and nil for every other message. If posting
// fails, any files saved for this message are removed. It returns the message
// as Chorus stored it.
func (s *Server) SendMessage(
	ctx context.Context, p *genhighbay.SendTeamMessagePayload, answers []controlplane.RequestedAnswer,
) (*genhighbay.TeamMessage, error) {
	// Remember if this send started as a reply to a saved question. A
	// competing send may answer it and a work read may deliver that answer
	// before this send acquires the team lock.
	var questionAtEntry bool
	if p.ReplyTo != nil {
		s.state.mu.Lock()
		_, questionAtEntry = personQuestionForReply(s.state.Record.PersonQuestions, *p.ReplyTo)
		s.state.mu.Unlock()
	}
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.send_message")
	defer span.End()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return nil, userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	record, roles := s.currentTeam()
	var question personQuestion
	if p.ReplyTo != nil {
		var found bool
		question, found = personQuestionForReply(record.PersonQuestions, *p.ReplyTo)
		if question.State == personQuestionAnswered || questionAtEntry && !found {
			return nil, genhighbay.MakeConflict(errors.New("This question has already been answered or closed."))
		}
	}
	planned, err := s.planAttachments(ctx, p.Attachments)
	if err != nil {
		return nil, err
	}
	guide := s.guide(record, roles)
	skeptic := s.skeptic(record, roles)
	effectiveRoles := s.rolesWithLiveSlices(ctx, roles)
	channel := "#" + record.Team
	user := userHandle(record)
	repliedAgent, repliesWake := s.team.observed.replyAgent(channel, record, effectiveRoles, p.ReplyTo)
	text, mentions, err := messageText(p, guide, skeptic, effectiveRoles, repliedAgent, repliesWake, answers, planned)
	if err != nil {
		return nil, err
	}
	broadcast := slices.Contains(mentions, "all")
	if broadcast || slices.Contains(mentions, guide.Handle) ||
		repliesWake && repliedAgent == guide.Handle {
		if _, _, err := s.startDesignRole(ctx, record, roles, guide, p.GuideChoice, nil); err != nil {
			return nil, err
		}
		record, roles = s.currentTeam()
	}
	if _, registered := skepticRole(roles); broadcast && registered ||
		slices.Contains(mentions, skeptic.Handle) || repliesWake && repliedAgent == skeptic.Handle {
		if _, _, err := s.startDesignRole(ctx, record, roles, skeptic, nil, nil); err != nil {
			return nil, err
		}
		record, roles = s.currentTeam()
	}
	if err := s.writeAttachments(ctx, p.Attachments, planned); err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if !committed {
			removeSavedAttachments(planned)
		}
	}()
	chorus, err := s.team.chorus.client(ctx, s.team.dependencies.ConnectChorus)
	if err != nil {
		return nil, userTeamError(teamUnavailable(ctx, "connect_chorus", "chorus"))
	}
	title := "You"
	posted, err := chorus.PostMessage(ctx, &genchorus.PostMessagePayload{
		Swarm: record.Team, Sender: user, Kind: "human", Role: &title, To: channel, Text: text, ReplyTo: p.ReplyTo,
	})
	if err != nil {
		s.team.chorus.forget(chorus)
		return nil, userTeamError(teamUnavailable(ctx, "post_message", "chorus"))
	}
	committed = true
	var answerErr error
	if question.ID != "" {
		answerErr = s.savePersonAnswer(ctx, question.ID, strings.TrimSpace(p.Text))
	}
	message := teamMessage(posted.Target, posted.Message, record, s.rolesWithLiveSlices(ctx, roles))
	if answerErr != nil {
		failure := &genhighbay.UnrecordedPersonAnswer{
			Name:          "answer_not_recorded",
			Message:       "Your message was posted to Project channel. Highbay could not save it as the answer.",
			PostedMessage: message,
		}
		span.RecordError(failure)
		span.SetStatus(codes.Error, "save person answer")
		return nil, failure
	}
	return message, nil
}

// userHandle is the Chorus handle the user posts under in this project.
// Chorus binds a handle to one swarm, so each project has its own.
func userHandle(record Record) string {
	return teamName("you", record.ID)
}

// highbayHandle is the Chorus handle Highbay itself posts under in this
// project, for notices such as an unread assignment.
func highbayHandle(record Record) string {
	return teamName("highbay", record.ID)
}

// validateMessageTarget enforces cross-field and team-state rules not expressible
// in Goa attribute constraints: a message must carry non-blank text or at least
// one attachment, Change Card authoring contexts target only the guide, and
// worker targets must already be registered on this project's team.
func validateMessageTarget(p *genhighbay.SendTeamMessagePayload, roles []teamRole) error {
	if strings.TrimSpace(p.Text) == "" && len(p.Attachments) == 0 {
		return genhighbay.MakeUnprocessable(errors.New("Write a message or attach a file before sending."))
	}
	_, isRefine := p.Context.AsRefineChange()
	_, isAnswers := p.Context.AsReviseAnswers()
	if (isRefine || isAnswers) && p.To != "guide" {
		return genhighbay.MakeUnprocessable(errors.New("Send change authoring messages to the Architect."))
	}
	if p.ServiceKey != nil {
		if p.To != "builder" {
			return genhighbay.MakeUnprocessable(errors.New("service_key targets only a builder worker"))
		}
		at := slices.IndexFunc(roles, func(role teamRole) bool {
			return role.Role == "builder" && role.ServiceKey == *p.ServiceKey
		})
		if at < 0 {
			return genhighbay.MakeUnprocessable(errors.New("that service-scoped builder role is not part of this project's team yet; it joins when a multi-service build starts"))
		}
		return nil
	}
	if p.To == "builder" && countRole(roles, "builder") > 1 {
		return genhighbay.MakeUnprocessable(errors.New("multiple service-scoped builders are registered; specify service_key to message one"))
	}
	if p.To != "team" && p.To != "guide" && p.To != "skeptic" {
		at := slices.IndexFunc(roles, func(role teamRole) bool { return role.Role == p.To })
		if at < 0 {
			return genhighbay.MakeUnprocessable(errors.New("that role is not part of this project's team yet; it joins when a build starts"))
		}
	}
	return nil
}

// messageText builds the text Chorus stores for the user's message: a mention
// of the role it is for, the user's words, the page's context for them, if
// any (with answers naming the answers of a revise_answers context), and any
// saved file attachments. It refuses a Change Card authoring context sent to
// anyone other than guide, a message for a worker role that no build has
// registered, an empty message without attachments, and a message that
// outgrows what Chorus stores. An unaddressed team message mentions the
// Architect, and a reply mention-addresses the agent it is for (see
// replyAgent) when Chorus will not wake that agent through the reply
// itself; a reply Chorus does wake through gets no added mention. The
// returned handles let the caller start the addressed design roles.
func messageText(
	p *genhighbay.SendTeamMessagePayload,
	guide, skeptic teamRole,
	roles []teamRole,
	repliedAgent string,
	repliesWake bool,
	answers []controlplane.RequestedAnswer,
	saved []savedAttachment,
) (string, []string, error) {
	if err := validateMessageTarget(p, roles); err != nil {
		return "", nil, err
	}
	body, mentions, err := resolveRoleMentions(p.Text, guide, skeptic, roles)
	if err != nil {
		return "", nil, genhighbay.MakeUnprocessable(err)
	}
	var target string
	switch p.To {
	case "team":
		switch {
		case repliedAgent != "" && !repliesWake:
			target = repliedAgent
		case len(mentions) == 0 && repliedAgent == "":
			target = guide.Handle
		}
	case "guide":
		target = guide.Handle
	case "skeptic":
		target = skeptic.Handle
	default:
		at := slices.IndexFunc(roles, func(role teamRole) bool {
			if p.ServiceKey != nil {
				return role.Role == "builder" && role.ServiceKey == *p.ServiceKey
			}
			return role.Role == p.To
		})
		target = roles[at].Handle
	}
	var text strings.Builder
	if target != "" && !slices.Contains(mentions, target) {
		text.WriteString("@" + target + " ")
		mentions = append(mentions, target)
	}
	ctxText := messageContext(p.Context, answers)
	if p.Text == "" && ctxText != "" {
		text.WriteString(strings.TrimPrefix(ctxText, "\n\n"))
	} else {
		text.WriteString(body)
		text.WriteString(ctxText)
	}
	if len(saved) > 0 {
		hasBody := p.Text != "" || ctxText != ""
		text.WriteString(attachmentsContext(saved, hasBody))
	}
	message := text.String()
	if utf8.RuneCountInString(message) > chorusTextLimit {
		return "", nil, genhighbay.MakeUnprocessable(errors.New("the message with its context is too long; shorten it and send it again"))
	}
	return message, mentions, nil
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
		for _, role := range roles {
			if role.Role == "test_writer" {
				return role.Handle, 0, nil
			}
		}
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
	if service, hyphenated := strings.CutPrefix(alias, "builder-"); hyphenated {
		if service == "" {
			return "", 0, nil
		}
		return uniqueWorkerMention(roles, "builder", service), 0, nil
	}
	var service string
	extra := 0
	refusal := errors.New("the Builder mention needs one registered worker. Choose a Builder for a service or remove the mention")
	if trailing, ok := strings.CutPrefix(suffix, "("); ok {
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

// messageContext says, in Markdown the recipient can act on, what on the page
// the user's message is about. It is empty when the message carries no
// context. answers are the recorded answers of a revise_answers context.
func messageContext(context genhighbay.TeamMessageSubject, answers []controlplane.RequestedAnswer) string {
	var text strings.Builder
	if refine, ok := context.AsRefineChange(); ok {
		text.WriteString("\n\n**Revise this Change Card** (change `" + refine.ChangeID +
			"`, latest request revision `" + refine.RequestRevision + "`): Update the draft for this request and submit a revised Change Card with revise_change.")
	}
	if requested, ok := context.AsReviseAnswers(); ok {
		text.WriteString(answersContext(requested, answers))
	}
	if element, ok := context.AsArchitectureElement(); ok {
		text.WriteString("\n\n**About this architecture element:** " + element.ElementName + " (`" + element.ElementID + "`)")
		if element.ChangeID != nil {
			text.WriteString(", change `" + *element.ChangeID + "`")
		}
	}
	if flow, ok := context.AsStoryFlow(); ok {
		text.WriteString("\n\n**About this Story:** " + flow.Story)
		if flow.FlowKey != nil {
			text.WriteString(", flow `" + *flow.FlowKey + "`")
		}
		if flow.ChangeID != nil {
			text.WriteString(", change `" + *flow.ChangeID + "`")
		}
	}
	if trial, ok := context.AsLiveTarget(); ok {
		text.WriteString("\n\n**Try candidate `" + trial.CandidateCommit + "`**")
		if trial.TargetID != nil {
			text.WriteString(" from build target `" + string(*trial.TargetID) + "`")
		}
		if trial.ServiceKey != nil {
			text.WriteString(", service `" + *trial.ServiceKey + "`")
		}
		text.WriteString(". Read get_live_target to see whether this candidate is running before exercising it.")
	}
	return text.String()
}

// answersContext tells the guide which answers the user chose on the page.
// Answers the revision does not implement yet name the saved question and
// come first, with what a revision must do for the user to see them applied:
// revise_change is refused until it does. Answers the revision already
// implements follow, so the guide keeps accepting them, which revise_change
// also requires; when there are no others, the user has taken back an earlier
// request and no revision is needed.
func answersContext(requested *genhighbay.DraftAmbiguityAnswers, answers []controlplane.RequestedAnswer) string {
	var waiting, kept strings.Builder
	for _, answer := range answers {
		line := "\n- " + answer.Question + " → " + answer.Answer
		if answer.Implemented {
			kept.WriteString(line)
		} else {
			waiting.WriteString(line + " (question `" + answer.QuestionID + "`)")
		}
	}
	where := " (change `" + requested.ChangeID + "`, request revision `" + requested.RequestRevision + "`)"
	var text strings.Builder
	if waiting.Len() == 0 {
		text.WriteString("\n\n**My answers are now what the draft already implements**" + where +
			": no revision is needed for them, an earlier request to change them no longer applies, and a revision that stops accepting them is refused." + kept.String())
		return text.String()
	}
	text.WriteString("\n\n**Revise the draft to implement my answers**" + where + ":" + waiting.String() +
		"\nEdit these saved questions by ID in question_edits, include my exact answer in the options, set its draft_option to it," +
		" change the design, Story, examples and preserved behaviors to match, and submit the revision with revise_change," +
		" which is refused until it implements every answer above.")
	if kept.Len() > 0 {
		text.WriteString("\n\nThe draft already implements these answers; keep accepting them:" + kept.String())
	}
	return text.String()
}

// teamMessage presents a Chorus post using the project's recorded author role.
// A Chorus departure is a system notice, independent of the named member.
func teamMessage(target string, message *genchorus.Message, record Record, roles []teamRole) *genhighbay.TeamMessage {
	role := "peer"
	owner := userHandle(record)
	var kind string
	if message.Model != nil {
		kind = *message.Model
	}
	switch {
	case message.Gone != nil:
		role = "service"
	case message.Human != nil && !*message.Human || kind == "service":
		// Highbay service posts show the role their sender belongs to: the
		// plain Highbay sender is "service", and each role's own service
		// sender (person questions) shows that role as the post's author.
		// Only the server can post from these senders.
		if senderRole, ok := serviceSenderRole(record, message.Sender); ok {
			role = senderRole
		}
	case message.Human != nil || kind == "human":
		if message.Sender == owner {
			role = "you"
		}
	default:
		if retired := record.RetiredAgentRoles[message.Sender]; retired != "" {
			role = retired
		}
		for _, registered := range roles {
			if registered.Handle == message.Sender {
				role = registered.Role
				break
			}
		}
	}
	return &genhighbay.TeamMessage{
		ID:         target + ":" + strconv.Itoa(message.Seq),
		Target:     target,
		Seq:        message.Seq,
		Sender:     message.Sender,
		SenderRole: role,
		Model:      message.Model,
		Text:       message.Text,
		Mentions:   resolveMessageMentions(message.Text, record, roles),
		ReplyTo:    message.ReplyTo,
		SentAtMs:   message.SentAtMs,
	}
}

// resolveMessageMentions extracts project-owned mentions in order. Chorus
// addresses live handles without regard to case. Historic bindings are exact.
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
				if role := record.RetiredAgentRoles[handle]; role != "" {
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

// attachmentsContext renders saved attachments as a structured Markdown list
// naming each saved file on disk without copying file contents into Chorus
// channel history, so coding agents read attached files from disk and the
// browser workspace rewrites the list into path-scrubbed attachment pills.
func attachmentsContext(saved []savedAttachment, hasLeadingBody bool) string {
	var out strings.Builder
	if hasLeadingBody {
		out.WriteString("\n\n")
	}
	out.WriteString("**Attached files** (read from disk if needed):")
	for _, att := range saved {
		fmt.Fprintf(
			&out,
			"\n- `%s` (%s, %s) — saved at `%s`",
			att.displayName,
			att.mediaType,
			formatAttachmentBytes(att.byteLen),
			att.path,
		)
	}
	return out.String()
}

// removeSavedAttachments deletes uncommitted attachment files when a send fails.
func removeSavedAttachments(saved []savedAttachment) {
	for _, att := range saved {
		if err := os.Remove(att.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			otel.Handle(err)
		}
	}
}

// cleanDisplayAttachmentName strips directory components, control characters,
// and Markdown backticks from an uploaded filename and bounds its length.
func cleanDisplayAttachmentName(raw string) string {
	slashNormalized := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	base := filepath.Base(slashNormalized)
	var b strings.Builder
	for _, r := range base {
		if r == '`' || unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.Join(strings.Fields(b.String()), " ")
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return "attachment"
	}
	runes := []rune(cleaned)
	if len(runes) > 80 {
		return string(runes[:80])
	}
	return cleaned
}

// cleanSavedFileName restricts a filename leaf to portable ASCII identifier
// characters and strips leading dots so saved files never collide with temp files.
func cleanSavedFileName(displayName string) string {
	var b strings.Builder
	for _, r := range displayName {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	cleaned := strings.TrimLeft(b.String(), "._-")
	if cleaned == "" {
		return "attachment"
	}
	if len(cleaned) > 64 {
		ext := filepath.Ext(cleaned)
		if len(ext) > 0 && len(ext) <= 12 {
			return cleaned[:64-len(ext)] + ext
		}
		return cleaned[:64]
	}
	return cleaned
}

// cleanAttachmentMediaType normalizes a MIME type essence to safe token characters.
func cleanAttachmentMediaType(raw string) string {
	essence, _, _ := strings.Cut(strings.TrimSpace(strings.ToLower(raw)), ";")
	essence = strings.TrimSpace(essence)
	if essence == "" {
		return "application/octet-stream"
	}
	for _, r := range essence {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') &&
			r != '/' && r != '.' && r != '+' && r != '-' {
			return "application/octet-stream"
		}
	}
	if !strings.Contains(essence, "/") {
		return "application/octet-stream"
	}
	return essence
}

// formatAttachmentBytes formats a byte count into a short human-readable unit.
func formatAttachmentBytes(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		kb := float64(n) / 1024.0
		if kb < 10 {
			return fmt.Sprintf("%.1f KB", kb)
		}
		return fmt.Sprintf("%d KB", (n+512)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024.0*1024.0))
	}
}

// planAttachments assigns sanitized names and target paths inside the project's
// isolated attachment folder without touching disk before message validation.
func (s *Server) planAttachments(
	ctx context.Context, attachments []*genhighbay.TeamMessageAttachment,
) ([]savedAttachment, error) {
	if len(attachments) == 0 {
		return nil, nil
	}
	dir := s.state.AttachmentsDir()
	planned := make([]savedAttachment, 0, len(attachments))
	nowMs := s.now().UTC().UnixMilli()
	for idx, att := range attachments {
		var suffix [4]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			return nil, userTeamError(teamUnavailable(ctx, "attachment_id", "state"))
		}
		displayName := cleanDisplayAttachmentName(att.Name)
		safeLeaf := cleanSavedFileName(displayName)
		fileName := fmt.Sprintf("att-%d-%d-%s-%s", nowMs, idx+1, hex.EncodeToString(suffix[:]), safeLeaf)
		planned = append(planned, savedAttachment{
			displayName: displayName,
			mediaType:   cleanAttachmentMediaType(att.MediaType),
			path:        filepath.Join(dir, fileName),
			byteLen:     len(att.Data),
		})
	}
	return planned, nil
}

// writeAttachments writes planned attachments as private 0600 files inside the
// project's isolated attachment folder, rolling back partial writes on error.
func (s *Server) writeAttachments(
	ctx context.Context,
	attachments []*genhighbay.TeamMessageAttachment,
	planned []savedAttachment,
) error {
	if len(planned) == 0 {
		return nil
	}
	dir := s.state.AttachmentsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return userTeamError(teamUnavailable(ctx, "attachments_dir", "state"))
	}
	if err := privateDirectory(dir); err != nil {
		return userTeamError(teamUnavailable(ctx, "attachments_dir", "state"))
	}
	for idx, item := range planned {
		if err := writePrivate(item.path, attachments[idx].Data); err != nil {
			removeSavedAttachments(planned[:idx])
			return userTeamError(teamUnavailable(ctx, "write_attachment", "state"))
		}
	}
	return nil
}

// rolesWithLiveSlices returns a copy of roles with Builder ServiceKey bindings
// refreshed from the active Studio build's assignment reader when available.
func (s *Server) rolesWithLiveSlices(ctx context.Context, roles []teamRole) []teamRole {
	var slicesMap map[string]string
	if assignments, err := s.readAssignments(ctx); err == nil && len(assignments.WorkerSlices) > 0 {
		slicesMap = assignments.WorkerSlices
	} else if observed, known := s.team.observed.workerSlices(); known && len(observed) > 0 {
		slicesMap = observed
	}
	if len(slicesMap) == 0 {
		return roles
	}
	out := slices.Clone(roles)
	for i := range out {
		if out[i].Role == "builder" {
			out[i].ServiceKey = slicesMap[out[i].Handle]
		}
	}
	return out
}

// startDesignRole starts the managed terminal for a design role ("guide" or
// "skeptic") when no running or attached agent can receive the request. It
// reports whether a new or existing terminal carries firstTask and, if a
// single managed terminal needs a notice, returns its current turn. The team
// lock is held.
func (s *Server) startDesignRole(
	ctx context.Context, record Record, roles []teamRole, role teamRole,
	requested *genhighbay.RoleAgentChoice, firstTask *roleTask,
) (carryingTask bool, existing *hc.Terminal, err error) {
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return false, nil, userTeamError(teamUnavailable(ctx, "dial_terminals", "hc"))
	}
	terminals, err := s.listRoleTerminals(ctx, client, role.Role)
	if err != nil {
		return false, nil, userTeamError(teamUnavailable(ctx, "list_terminals", "hc"))
	}
	availability := s.team.observed.liveAvailability(s.now(), role, s.team.dependencies.Shell, terminals)
	if availability != "stopped" {
		if availability == "running" && firstTask != nil && firstTask.key.Kind != "" {
			var liveCount int
			for _, terminal := range terminals {
				if terminal.Labels[labelManaged] != "true" || !hc.RoleRunning(terminal, s.team.dependencies.Shell) {
					continue
				}
				carrying := parseLaunchTaskKey(terminal.Labels[labelLaunchTask]) == firstTask.key &&
					(firstTask.key.Kind != controlplane.ArchitectDesignUpdate || terminal.Turn == 0)
				if carrying {
					return true, nil, nil
				}
				liveCount++
				existing = &terminal
			}
			if liveCount == 1 {
				return false, existing, nil
			}
		}
		return false, nil, nil
	}
	explicit := map[string]*genhighbay.RoleAgentChoice{}
	if requested != nil {
		explicit[role.Role] = requested
	}
	choices, err := s.resolveChoices(ctx, []teamRole{role}, explicit)
	if err != nil {
		return false, nil, err
	}
	if err := s.pruneStaleWorkerTerminals(ctx, client, roles); err != nil {
		return false, nil, userTeamError(teamUnavailable(ctx, "stop_role", "hc"))
	}
	// A cold launch selects current saved work once. A distinct wake still
	// posts its own notice, so the Architect can find it after the first task.
	selected := firstTask
	if s.team.architectTask != nil {
		selected = nil
	}
	task, err := s.firstRoleTask(ctx, role, selected)
	if err != nil {
		return false, nil, err
	}
	carriesRequestedTask := firstTask != nil && task.key == firstTask.key
	if carriesRequestedTask {
		task = *firstTask
	}
	launch := choices[role.Role]
	launch.firstTask = &task
	choices[role.Role] = launch
	if err := s.launchRoles(ctx, client, record, []teamRole{role}, choices, explicit); err != nil {
		return false, nil, err
	}
	return carriesRequestedTask, nil, nil
}

// chorusView returns the swarm as last read; nil before the first read.
func (o *teamObservation) chorusView() *genchorus.SwarmView {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.view
}

// replyAgent returns the agent a reply to the given channel post is for
// and whether Chorus wakes that agent through the reply itself. While a
// question record exists, the reply is for its exact asker, whom Chorus
// does not wake (the question post's author is a service sender, and
// Chorus wakes a reply's author or its @mentions), so the caller
// addresses it by mention. After delivery deleted the record, a
// follow-up reply resolves the same way from the post's author: a role
// service sender maps to that role's current agent — for a Builder, the
// one whose per-service sender the post came from — again without a
// Chorus wake. A reply to a subscribed agent's own post is for that
// agent, and Chorus does wake it through the reply. Every other reply
// has no agent.
func (o *teamObservation) replyAgent(
	channel string, record Record, roles []teamRole, replyTo *int,
) (string, bool) {
	if replyTo == nil {
		return "", false
	}
	for _, question := range record.PersonQuestions {
		if question.Seq == *replyTo {
			return question.Handle, false
		}
	}
	author, model := o.replyAuthor(channel, replyTo)
	if author == "" {
		return "", false
	}
	if role, ok := serviceSenderRole(record, author); ok && role != "service" {
		var handle string
		for _, candidate := range roles {
			if candidate.Role != role {
				continue
			}
			if role == "builder" && roleServiceHandle(record, role, candidate.ServiceKey) != author {
				continue
			}
			if handle != "" && handle != candidate.Handle {
				return "", false
			}
			handle = candidate.Handle
		}
		return handle, false
	}
	if model != nil && (*model == "human" || *model == "service") {
		return "", false
	}
	o.mu.RLock()
	defer o.mu.RUnlock()
	if !o.chorusConnected || o.view == nil {
		return "", false
	}
	for _, agent := range o.view.Agents {
		if strings.EqualFold(agent.Handle, author) && slices.Contains(agent.Channels, channel) &&
			(agent.Model == nil || *agent.Model != "human" && *agent.Model != "service") {
			return agent.Handle, true
		}
	}
	return "", false
}

// replyAuthor returns the sender handle and model kind of one channel post
// from the last Chorus view read, or empty when the view has no such post.
// A pinned post wins over the message list, matching replyAgent.
func (o *teamObservation) replyAuthor(channel string, replyTo *int) (string, *string) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if !o.chorusConnected || o.view == nil {
		return "", nil
	}
	for _, conversation := range o.view.Channels {
		if conversation.Name != channel {
			continue
		}
		if pin := conversation.Pin; pin != nil && pin.Seq == *replyTo && pin.Human == nil {
			return pin.Sender, pin.Model
		}
		for _, message := range conversation.Messages {
			if message.Seq == *replyTo && message.Gone == nil && message.Human == nil {
				return message.Sender, message.Model
			}
		}
		break
	}
	return "", nil
}
