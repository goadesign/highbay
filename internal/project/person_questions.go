// This file owns the questions agents ask the project owner: it saves each
// question, posts it to Project channel as a service message, records the
// person's answer when the person replies through Highbay, and delivers
// each answer exactly once in the asking agent's next work-read,
// ask_person, or withdraw_question result. A record is deleted once its
// answer is delivered or the asker withdraws it.
package project

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	// personQuestionOpen is the state of a question Needs you shows.
	personQuestionOpen = "open"
	// personQuestionAnswered is the state of a question whose answer
	// awaits delivery to the asking agent.
	personQuestionAnswered = "answered"
	// personQuestionDismissed is the state of a question the owner
	// silently dismissed; the asker can still withdraw it.
	personQuestionDismissed = "dismissed"
)

// AskPersonQuestion posts one registered agent's question to Project
// channel as a service message attributed to the asking role, saves its
// record, and returns the saved question with every answer to this agent's
// earlier questions that no earlier result delivered. The caller identity
// (role and handle) is established by authentication in the control plane;
// the subject arrives already derived or validated. A failed post saves
// nothing. If the save after a successful post fails, the caller gets the
// error and the post stands in the channel without a record; the agent
// never learned the question_id, so nothing references the missing record.
func (s *Server) AskPersonQuestion(
	caller context.Context, role, handle, question, contextText string, subject *genhighbay.PersonQuestionSubject,
) (*genhighbay.AskPersonResult, error) {
	ctx, cancel := s.acceptedTeamContext(caller)
	defer cancel()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return nil, userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	record, _ := s.currentTeam()
	agent, registered := record.Agents[handle]
	if !registered || agent.Role != role {
		return nil, genhighbay.MakeUnprocessable(errors.New("the calling agent is not a registered project role"))
	}
	now := s.now().UTC()
	entry := personQuestion{
		ID:         newPersonQuestionID(now),
		Role:       role,
		Handle:     handle,
		ServiceKey: agent.ServiceKey,
		ChangeID:   personQuestionChangeOf(subject),
		Question:   question,
		Context:    contextText,
		State:      personQuestionOpen,
		AskedAt:    now,
	}
	// Post before saving: SendMessage holds s.team.Lock() just as this
	// call does, so no reply can land between the post and the save below.
	// Saving first would strand a record with no post identity if the
	// process died before the identity was recorded — a record nobody
	// could list, answer, or delete.
	posted, err := s.postPersonQuestion(ctx, record, role, entry.ServiceKey, entry.Context, entry.Question)
	if err != nil {
		return nil, err
	}
	entry.Seq = posted.Message.Seq
	entry.SentAtMs = posted.Message.SentAtMs
	answers, err := s.saveAskedPersonQuestion(caller, entry)
	if err != nil {
		return nil, err
	}
	return &genhighbay.AskPersonResult{
		QuestionID: entry.ID,
		Subject:    subject,
		Message: &genhighbay.TeamMessageRef{
			Channel:  posted.Target,
			Seq:      posted.Message.Seq,
			SentAtMs: posted.Message.SentAtMs,
		},
		Answers: answers,
	}, nil
}

// WithdrawPersonQuestion deletes the calling agent's own open or dismissed
// question and returns every answer to this agent's questions that no
// earlier result delivered. An unknown or foreign question_id is not_found;
// an already-answered question is conflict.
func (s *Server) WithdrawPersonQuestion(
	ctx context.Context, role, handle, questionID, _ string,
) (*genhighbay.WithdrawQuestionResult, error) {
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return nil, userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	record := &s.state.Record
	index := slices.IndexFunc(record.PersonQuestions, func(q personQuestion) bool { return q.ID == questionID })
	if index < 0 || record.PersonQuestions[index].Handle != handle || record.PersonQuestions[index].Role != role {
		return nil, genhighbay.MakeNotFound(errors.New("unknown question_id for this agent"))
	}
	if record.PersonQuestions[index].State == personQuestionAnswered {
		return nil, genhighbay.MakeConflict(errors.New("the person already answered this question"))
	}
	remaining := slices.Delete(slices.Clone(record.PersonQuestions), index, index+1)
	answers, err := s.commitPersonAnswerDelivery(ctx, remaining, handle)
	if isContextEnd(err) {
		return nil, err
	}
	if err != nil {
		return nil, userTeamError(stateUnavailable(ctx, "withdraw_question", s.recordWriteFailure(err)))
	}
	return &genhighbay.WithdrawQuestionResult{QuestionID: questionID, Answers: answers}, nil
}

// DismissPersonQuestion silently dismisses one open person question without
// posting to Chorus or waking any agent. Dismissing an already-dismissed
// question is a no-op success; an answered question is conflict, and an
// unknown or settled-and-deleted ID is not_found.
func (s *Server) DismissPersonQuestion(ctx context.Context, questionID string) error {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	record := &s.state.Record
	index := slices.IndexFunc(record.PersonQuestions, func(q personQuestion) bool { return q.ID == questionID })
	if index < 0 {
		return genhighbay.MakeNotFound(errors.New("unknown question_id"))
	}
	switch record.PersonQuestions[index].State {
	case personQuestionDismissed:
		return nil
	case personQuestionAnswered:
		return genhighbay.MakeConflict(errors.New("the person already answered this question"))
	}
	questions := slices.Clone(record.PersonQuestions)
	questions[index].State = personQuestionDismissed
	if err := s.state.savePersonQuestions(context.WithoutCancel(ctx), questions); err != nil {
		return userTeamError(stateUnavailable(ctx, "dismiss_person_question", s.recordWriteFailure(err)))
	}
	return nil
}

// saveAskedPersonQuestion saves a posted question and delivers earlier answers
// to a live caller in the same replacement. A caller who cancels while
// asking still leaves their new question for the person.
func (s *Server) saveAskedPersonQuestion(
	ctx context.Context, entry personQuestion,
) ([]*genhighbay.PersonQuestionAnswer, error) {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	questions := append(slices.Clone(s.state.Record.PersonQuestions), entry)
	answers, err := s.commitPersonAnswerDelivery(ctx, questions, entry.Handle)
	if isContextEnd(err) {
		err = s.state.savePersonQuestions(context.WithoutCancel(ctx), questions)
		answers = []*genhighbay.PersonQuestionAnswer{}
	}
	if err != nil {
		return nil, userTeamError(stateUnavailable(ctx, "ask_person", s.recordWriteFailure(err)))
	}
	return answers, nil
}

// isContextEnd distinguishes canceled delivery from failure to write project state.
func isContextEnd(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// postPersonQuestion posts one question to Project channel from the asking
// role's own Highbay service sender (a Builder's sender names its service),
// with that role as the post's author role. The body is the context (when
// the agent sent any) and then the question, so the person reading the
// channel gets the background Needs you never shows. The asking agent is
// not mentioned, so it is not woken by its own question. Only the server
// can post from a service sender, so no agent can appear under another
// role's name this way.
func (s *Server) postPersonQuestion(
	ctx context.Context, record Record, role, serviceKey, contextText, question string,
) (*genchorus.PostMessageResult, error) {
	chorus, err := s.team.chorus.client(ctx, s.team.dependencies.ConnectChorus)
	if err != nil {
		return nil, userTeamError(teamUnavailable(ctx, "connect_chorus", "chorus"))
	}
	title := roleTitle(role)
	body := question
	if contextText != "" {
		body = contextText + "\n\n" + question
	}
	posted, err := chorus.PostMessage(ctx, &genchorus.PostMessagePayload{
		Swarm: record.Team, Sender: roleServiceHandle(record, role, serviceKey), Kind: "service", Role: &title,
		To: "#" + record.Team, Text: body,
	})
	if err != nil {
		s.team.chorus.forget(chorus)
		return nil, userTeamError(teamUnavailable(ctx, "post_message", "chorus"))
	}
	return posted, nil
}

// roleServiceHandle returns the Highbay-owned Chorus sender one role's
// person questions post from, derived per project the same way the plain
// Highbay handle is (teamName("highbay", id)): for example
// teamName("highbay-architect", id) for the Architect. A Builder's
// questions instead post from a sender naming its service
// (builderServiceHandle), so a follow-up reply after the question record
// was deleted can still address exactly that service's Builder. One fixed
// sender per role (and service) per project, so a question post's author
// lives in the post itself for exactly as long as the post does, with no
// stored state. teamName bounds every handle to Chorus's 32-character
// limit by construction. Agent handles never carry the highbay- prefix,
// so these cannot collide with them.
func roleServiceHandle(record Record, role, serviceKey string) string {
	if role == "builder" {
		return builderServiceHandle(record, serviceKey)
	}
	slug := strings.ReplaceAll(strings.ToLower(roleTitle(role)), " ", "-")
	return teamName("highbay-"+slug, record.ID)
}

// builderServiceHandle returns the Highbay-owned Chorus sender one
// service's Builder questions post from:
// highbay-builder-<project id prefix>-<short stable digest of the service
// key>, within Chorus's 32-character handle limit. The digest is stable,
// so the sender is recomputed — never stored — wherever a question post's
// author must map back to its service.
func builderServiceHandle(record Record, serviceKey string) string {
	sum := sha256.Sum256([]byte(serviceKey))
	return builderServicePrefix(record) + hex.EncodeToString(sum[:])[:6]
}

// builderServicePrefix is the fixed opening every per-service Builder
// sender for this project carries: highbay-builder-<id prefix>-. The
// sender builder and the shape check in isBuilderServiceSender share it
// so the two cannot drift.
func builderServicePrefix(record Record) string {
	return "highbay-builder-" + record.ID[:min(8, len(record.ID))] + "-"
}

// serviceSenderRole maps a Highbay service sender handle back to the role
// it posts as: the plain Highbay handle is "service" (ordinary notices),
// a per-role handle is that role, and a Builder's per-service handle is
// "builder". A Builder sender is recognized by its fixed shape rather
// than through the live roster, so a Builder's question posts keep their
// author label after the Builder retires at the end of its build; only
// reply resolution needs the roster, to pick the live Builder. The
// second result is false for every other sender.
func serviceSenderRole(record Record, sender string) (string, bool) {
	if sender == highbayHandle(record) {
		return "service", true
	}
	for _, role := range []string{"guide", "skeptic", "test_writer", "test_repair", "legacy_cleanup"} {
		if roleServiceHandle(record, role, "") == sender {
			return role, true
		}
	}
	if isBuilderServiceSender(record, sender) {
		return "builder", true
	}
	return "", false
}

// isBuilderServiceSender reports whether sender has a Builder service
// sender's shape for this project: builderServicePrefix followed by the
// 6-hex service digest.
func isBuilderServiceSender(record Record, sender string) bool {
	digest, ok := strings.CutPrefix(sender, builderServicePrefix(record))
	if !ok || len(digest) != 6 {
		return false
	}
	for _, c := range digest {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// PendingPersonAnswers returns one handle's answered questions whose
// answers no earlier result delivered, oldest answer first, without
// deleting them. A waiting work read uses it to end the wait when an answer
// arrives and TakePersonAnswers commits delivery in the final result.
func (s *Server) PendingPersonAnswers(
	ctx context.Context, handle string,
) ([]*genhighbay.PersonQuestionAnswer, error) {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return personAnswersFor(s.state.Record.PersonQuestions, handle), nil
}

// TakePersonAnswers deletes one handle's answered questions and returns
// their answers in the same save, so a failed save delivers nothing and
// deletes nothing. It is the delivery the work reads finalize with, next
// to AskPersonQuestion and WithdrawPersonQuestion.
func (s *Server) TakePersonAnswers(
	ctx context.Context, handle string,
) ([]*genhighbay.PersonQuestionAnswer, error) {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	answers, err := s.commitPersonAnswerDelivery(ctx, s.state.Record.PersonQuestions, handle)
	if isContextEnd(err) {
		return nil, err
	}
	if err != nil {
		return nil, userTeamError(stateUnavailable(ctx, "take_person_answers", s.recordWriteFailure(err)))
	}
	return answers, nil
}

// commitPersonAnswerDelivery removes answers only when it can include them
// in a live caller's result. The caller holds the state lock and provides
// the questions after any addition or withdrawal needed by that result.
func (s *Server) commitPersonAnswerDelivery(
	ctx context.Context, questions []personQuestion, handle string,
) ([]*genhighbay.PersonQuestionAnswer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	answers := personAnswersFor(questions, handle)
	remaining := questions
	if len(answers) > 0 {
		remaining = slices.DeleteFunc(slices.Clone(questions), func(question personQuestion) bool {
			return question.isAnswerFor(handle)
		})
	}
	if !slices.Equal(s.state.Record.PersonQuestions, remaining) {
		if err := s.state.savePersonQuestions(ctx, remaining); err != nil {
			return nil, err
		}
	}
	return answers, nil
}

// isAnswerFor reports whether the question carries a deliverable answer
// for this exact agent, including when a role has multiple workers.
func (q personQuestion) isAnswerFor(handle string) bool {
	return q.Handle == handle && q.State == personQuestionAnswered
}

// personAnswersFor returns one agent's undelivered answers, oldest answer
// first, without removing their records.
func personAnswersFor(questions []personQuestion, handle string) []*genhighbay.PersonQuestionAnswer {
	var answered []personQuestion
	for _, question := range questions {
		if question.isAnswerFor(handle) {
			answered = append(answered, question)
		}
	}
	slices.SortFunc(answered, func(a, b personQuestion) int {
		if a.AnsweredAt == nil || b.AnsweredAt == nil {
			return a.Seq - b.Seq
		}
		return a.AnsweredAt.Compare(*b.AnsweredAt)
	})
	answers := make([]*genhighbay.PersonQuestionAnswer, 0, len(answered))
	for _, question := range answered {
		answers = append(answers, &genhighbay.PersonQuestionAnswer{
			QuestionID: question.ID,
			Question:   question.Question,
			Answer:     question.Answer,
			AnsweredAt: question.AnsweredAt.Format(time.RFC3339),
		})
	}
	return answers
}

// personQuestionForReply finds the saved question with this Chorus post's sequence.
func personQuestionForReply(questions []personQuestion, seq int) (personQuestion, bool) {
	index := slices.IndexFunc(questions, func(q personQuestion) bool { return q.Seq == seq })
	if index < 0 {
		return personQuestion{}, false
	}
	return questions[index], true
}

// savePersonAnswer makes a confirmed Chorus reply available to work reads.
// The team lock prevents withdrawal or another reply between selection and
// saving. Dismissal during the post still permits saving the answer.
func (s *Server) savePersonAnswer(ctx context.Context, questionID, answer string) error {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	questions := slices.Clone(s.state.Record.PersonQuestions)
	index := slices.IndexFunc(questions, func(q personQuestion) bool { return q.ID == questionID })
	now := s.now().UTC()
	questions[index].State = personQuestionAnswered
	questions[index].Answer = answer
	questions[index].AnsweredAt = &now
	return s.state.savePersonQuestions(context.WithoutCancel(ctx), questions)
}

// savePersonQuestions replaces the question list on disk and in memory under
// the state lock. Once renamed, every reader can see the new list. A later
// directory-sync failure affects crash durability and is recorded separately
// so the operation reports the state readers can already see.
func (s *State) savePersonQuestions(ctx context.Context, questions []personQuestion) error {
	record := s.Record
	record.PersonQuestions = questions
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	published, err := publishPrivate(ctx, filepath.Join(s.Dir, "project.json"), data, s.syncFolder)
	if !published {
		return err
	}
	s.Record.PersonQuestions = questions
	if err != nil {
		span := trace.SpanFromContext(ctx)
		failure := errors.New("the project record was replaced but its directory could not be synced")
		span.RecordError(failure)
		span.SetStatus(codes.Error, failure.Error())
	}
	return nil
}

// openPersonQuestions returns open questions for Needs you and the asking
// agents’ Activity, oldest post first. Each question includes the saved
// background and the exact Project channel post a reply must address.
func (s *Server) openPersonQuestions() []*genhighbay.PersonQuestionRequest {
	record, _ := s.currentTeam()
	s.state.mu.Lock()
	questions := slices.Clone(s.state.Record.PersonQuestions)
	team := s.state.Record.Team
	s.state.mu.Unlock()
	if team == "" {
		team = record.Team
	}
	var open []personQuestion
	for _, question := range questions {
		if question.State == personQuestionOpen {
			open = append(open, question)
		}
	}
	slices.SortFunc(open, func(a, b personQuestion) int { return a.Seq - b.Seq })
	requests := make([]*genhighbay.PersonQuestionRequest, 0, len(open))
	for _, question := range open {
		request := &genhighbay.PersonQuestionRequest{
			QuestionID: question.ID,
			Role:       question.Role,
			Handle:     question.Handle,
			Subject:    personQuestionSubjectOf(question.ChangeID),
			Question:   question.Question,
			Context:    question.Context,
			Message: &genhighbay.TeamMessageRef{
				Channel: "#" + team, Seq: question.Seq, SentAtMs: question.SentAtMs,
			},
			AskedAt: question.AskedAt.Format(time.RFC3339),
		}
		if question.ServiceKey != "" {
			request.ServiceKey = &question.ServiceKey
		}
		requests = append(requests, request)
	}
	return requests
}

// newPersonQuestionID returns one saved question identifier that cannot
// collide with a live record.
func newPersonQuestionID(now time.Time) string {
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return fmt.Sprintf("q-%d", now.UnixMilli())
	}
	return fmt.Sprintf("q-%d-%s", now.UnixMilli(), hex.EncodeToString(suffix[:]))
}

// personQuestionChangeOf reads the change_id a validated subject names, or
// empty for the project subject.
func personQuestionChangeOf(subject *genhighbay.PersonQuestionSubject) string {
	if subject == nil {
		return ""
	}
	changeID, ok := subject.Subject.AsChangeID()
	if !ok {
		return ""
	}
	return strings.TrimSpace(string(changeID))
}

// personQuestionSubjectOf builds the subject a saved question records.
func personQuestionSubjectOf(changeID string) *genhighbay.PersonQuestionSubject {
	if changeID == "" {
		return &genhighbay.PersonQuestionSubject{
			Subject: genhighbay.NewQuestionSubjectProject(&genhighbay.ProjectSubject{}),
		}
	}
	return &genhighbay.PersonQuestionSubject{
		Subject: genhighbay.NewQuestionSubjectChangeID(genhighbay.QuestionSubjectBranchChangeID(changeID)),
	}
}

// validPersonQuestion reports whether one persisted question record is
// well-formed enough to load. Every saved record carries its Project
// channel post identity, so seq is always positive.
func validPersonQuestion(question personQuestion) bool {
	if question.ID == "" || !validTeamName(question.Handle) || question.AskedAt.IsZero() {
		return false
	}
	switch question.Role {
	case "guide", "skeptic", "builder", "test_writer", "test_repair", "legacy_cleanup":
	default:
		return false
	}
	switch question.State {
	case personQuestionOpen, personQuestionAnswered, personQuestionDismissed:
	default:
		return false
	}
	if question.Seq <= 0 || question.SentAtMs < 0 {
		return false
	}
	if question.State == personQuestionAnswered && question.AnsweredAt == nil {
		return false
	}
	return true
}
