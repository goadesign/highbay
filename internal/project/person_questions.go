// This file owns the questions agents ask the project owner: it saves each
// question, posts it to Project channel as a service message, records the
// person's answer when the person replies through Highbay, and delivers
// each answer exactly once in the asking agent's next ask_person or
// withdraw_question result. A record is deleted once its answer is
// delivered or the asker withdraws it.
package project

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel"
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

// AskPersonQuestion saves one registered agent's question, posts it to
// Project channel as a service message attributed to the asking role, and
// returns the saved question with every answer to this agent's earlier
// questions that no earlier result delivered. The caller identity (role
// and handle) is established by authentication in the control plane; the
// subject arrives already derived or validated. A failed post or save
// saves nothing.
func (s *Server) AskPersonQuestion(
	ctx context.Context, role, handle, question string, subject *genhighbay.PersonQuestionSubject,
) (*genhighbay.AskPersonResult, error) {
	ctx, cancel := s.acceptedTeamContext(ctx)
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
		State:      personQuestionOpen,
		AskedAt:    now,
	}
	if err := s.appendPersonQuestion(ctx, entry); err != nil {
		return nil, err
	}
	posted, err := s.postPersonQuestion(ctx, record, role, question)
	if err != nil {
		s.removePersonQuestion(entry.ID)
		return nil, err
	}
	if err := s.setPersonQuestionPost(ctx, entry.ID, posted.Message); err != nil {
		s.removePersonQuestion(entry.ID)
		return nil, err
	}
	answers := s.takeUndeliveredAnswers(handle)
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
	before := record.PersonQuestions
	remaining := slices.Delete(slices.Clone(before), index, index+1)
	remaining, answers := takePersonAnswers(remaining, handle)
	record.PersonQuestions = remaining
	if err := s.state.save(); err != nil {
		record.PersonQuestions = before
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
	before := record.PersonQuestions[index].State
	record.PersonQuestions[index].State = personQuestionDismissed
	if err := s.state.save(); err != nil {
		record.PersonQuestions[index].State = before
		return userTeamError(stateUnavailable(ctx, "dismiss_person_question", s.recordWriteFailure(err)))
	}
	return nil
}

// appendPersonQuestion saves one new question record before its Project
// channel post exists, so a failed post rolls the record back instead of
// leaving a question Needs you cannot open.
func (s *Server) appendPersonQuestion(ctx context.Context, entry personQuestion) error {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	record := &s.state.Record
	record.PersonQuestions = append(record.PersonQuestions, entry)
	if err := s.state.save(); err != nil {
		record.PersonQuestions = record.PersonQuestions[:len(record.PersonQuestions)-1]
		return userTeamError(stateUnavailable(ctx, "ask_person", s.recordWriteFailure(err)))
	}
	return nil
}

// removePersonQuestion deletes one question record by ID and saves the
// record. It rolls back a failed ask_person post.
func (s *Server) removePersonQuestion(id string) {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	record := &s.state.Record
	index := slices.IndexFunc(record.PersonQuestions, func(q personQuestion) bool { return q.ID == id })
	if index < 0 {
		return
	}
	before := record.PersonQuestions
	record.PersonQuestions = slices.Delete(slices.Clone(before), index, index+1)
	if err := s.state.save(); err != nil {
		record.PersonQuestions = before
		otel.Handle(err)
	}
}

// postPersonQuestion posts one question to Project channel as a service
// message attributed to the asking role. The asking agent is not mentioned,
// so it is not woken by its own question.
func (s *Server) postPersonQuestion(
	ctx context.Context, record Record, role, question string,
) (*genchorus.PostMessageResult, error) {
	chorus, err := s.team.chorus.client(ctx, s.team.dependencies.ConnectChorus)
	if err != nil {
		return nil, userTeamError(teamUnavailable(ctx, "connect_chorus", "chorus"))
	}
	title := "Highbay"
	text := roleTitle(role) + " asks: " + question
	posted, err := chorus.PostMessage(ctx, &genchorus.PostMessagePayload{
		Swarm: record.Team, Sender: highbayHandle(record), Kind: "service", Role: &title,
		To: "#" + record.Team, Text: text,
	})
	if err != nil {
		s.team.chorus.forget(chorus)
		return nil, userTeamError(teamUnavailable(ctx, "post_message", "chorus"))
	}
	return posted, nil
}

// setPersonQuestionPost records the Project channel post identity on a
// question whose post succeeded.
func (s *Server) setPersonQuestionPost(ctx context.Context, id string, message *genchorus.Message) error {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	record := &s.state.Record
	index := slices.IndexFunc(record.PersonQuestions, func(q personQuestion) bool { return q.ID == id })
	if index < 0 {
		return userTeamError(stateUnavailable(ctx, "ask_person", s.recordWriteFailure(errors.New("question record missing"))))
	}
	record.PersonQuestions[index].Seq = message.Seq
	record.PersonQuestions[index].SentAtMs = message.SentAtMs
	if err := s.state.save(); err != nil {
		record.PersonQuestions[index].Seq = 0
		record.PersonQuestions[index].SentAtMs = 0
		return userTeamError(stateUnavailable(ctx, "ask_person", s.recordWriteFailure(err)))
	}
	return nil
}

// takeUndeliveredAnswers deletes this agent's answered questions from the
// saved record and returns their answers for one ask_person result. If the
// save fails the records stay for the next result and the returned list is
// empty, so no answer is marked delivered by a result nobody saved.
func (s *Server) takeUndeliveredAnswers(handle string) []*genhighbay.PersonQuestionAnswer {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	record := &s.state.Record
	before := record.PersonQuestions
	remaining, answers := takePersonAnswers(before, handle)
	if len(answers) == 0 {
		return []*genhighbay.PersonQuestionAnswer{}
	}
	record.PersonQuestions = remaining
	if err := s.state.save(); err != nil {
		record.PersonQuestions = before
		otel.Handle(err)
		return []*genhighbay.PersonQuestionAnswer{}
	}
	return answers
}

// takePersonAnswers splits one agent's answered questions out of a record
// list, oldest answer first, and returns the remaining questions.
func takePersonAnswers(questions []personQuestion, handle string) ([]personQuestion, []*genhighbay.PersonQuestionAnswer) {
	var answered []personQuestion
	remaining := make([]personQuestion, 0, len(questions))
	for _, question := range questions {
		if question.Handle == handle && question.State == personQuestionAnswered {
			answered = append(answered, question)
			continue
		}
		remaining = append(remaining, question)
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
	return remaining, answers
}

// recordPersonAnswer marks the open question whose Project channel post
// seq a person reply addresses as answered, at the moment the reply is
// sent through Highbay. It returns the question ID, whether one matched,
// and any save failure (nothing was posted yet when it fails).
func (s *Server) recordPersonAnswer(ctx context.Context, replyTo *int, answer string) (string, bool, error) {
	if replyTo == nil {
		return "", false, nil
	}
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	record := &s.state.Record
	index := slices.IndexFunc(record.PersonQuestions, func(q personQuestion) bool {
		return q.State == personQuestionOpen && q.Seq == *replyTo
	})
	if index < 0 {
		return "", false, nil
	}
	now := s.now().UTC()
	record.PersonQuestions[index].State = personQuestionAnswered
	record.PersonQuestions[index].Answer = answer
	record.PersonQuestions[index].AnsweredAt = &now
	if err := s.state.save(); err != nil {
		record.PersonQuestions[index].State = personQuestionOpen
		record.PersonQuestions[index].Answer = ""
		record.PersonQuestions[index].AnsweredAt = nil
		return "", false, userTeamError(stateUnavailable(ctx, "answer_person_question", s.recordWriteFailure(err)))
	}
	return record.PersonQuestions[index].ID, true, nil
}

// clearPersonAnswer returns one answered question to open when the reply
// recording it could not be posted to Project channel after all.
func (s *Server) clearPersonAnswer(questionID string) {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	record := &s.state.Record
	index := slices.IndexFunc(record.PersonQuestions, func(q personQuestion) bool { return q.ID == questionID })
	if index < 0 || record.PersonQuestions[index].State != personQuestionAnswered {
		return
	}
	record.PersonQuestions[index].State = personQuestionOpen
	record.PersonQuestions[index].Answer = ""
	record.PersonQuestions[index].AnsweredAt = nil
	if err := s.state.save(); err != nil {
		otel.Handle(err)
	}
}

// openPersonQuestions returns the open questions for Needs you, oldest
// post first. A question whose post has not landed yet (seq 0, only inside
// one ask_person call) is not listed.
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
		if question.State == personQuestionOpen && question.Seq > 0 {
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
// well-formed enough to load. A seq of 0 is the in-flight state inside one
// ask_person call and loads as an unlisted open question.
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
	if question.Seq < 0 || question.SentAtMs < 0 {
		return false
	}
	if question.State == personQuestionAnswered && question.AnsweredAt == nil {
		return false
	}
	return true
}
