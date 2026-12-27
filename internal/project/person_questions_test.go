// These tests cover the saved person questions an agent asks through
// ask_person: the save-then-post order, answer recording at reply-send
// time, exactly-once answer delivery, withdrawal, silent dismissal, and
// the deletion of each record at its terminal transition.
package project

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
)

// projectSubject is the project-wide question subject.
func projectSubject() *genhighbay.PersonQuestionSubject {
	return &genhighbay.PersonQuestionSubject{
		Subject: genhighbay.NewQuestionSubjectProject(&genhighbay.ProjectSubject{}),
	}
}

// changeSubject is a question subject naming one agreed change.
func changeSubject(changeID string) *genhighbay.PersonQuestionSubject {
	return &genhighbay.PersonQuestionSubject{
		Subject: genhighbay.NewQuestionSubjectChangeID(genhighbay.QuestionSubjectBranchChangeID(changeID)),
	}
}

// serviceErrorName reads a Goa service error's name for one assertion.
func serviceErrorName(t *testing.T, err error) string {
	t.Helper()
	var serviceErr *goa.ServiceError
	require.ErrorAs(t, err, &serviceErr)
	return serviceErr.Name
}

// TestAskPersonSavesRecordAndPosts verifies that ask_person saves one open
// question, posts exactly one service message attributed to the asking
// role (with no asker mention), and returns the question's identity.
func TestAskPersonSavesRecordAndPosts(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)

	result, err := server.AskPersonQuestion(t.Context(), "guide", guide,
		"Which amount is allowed?", "", projectSubject())
	require.NoError(t, err)
	assert.NotEmpty(t, result.QuestionID)
	assert.Equal(t, &genhighbay.TeamMessageRef{Channel: "#" + record.Team, Seq: 1, SentAtMs: result.Message.SentAtMs}, result.Message)
	assert.Empty(t, result.Answers)

	posts := fakes.chorus.posted()
	require.Len(t, posts, 1)
	assert.Equal(t, "service", posts[0].Kind)
	assert.Equal(t, teamName("highbay-architect", record.ID), posts[0].Sender,
		"the post comes from the Architect role's own per-project Highbay service sender, never the plain Highbay sender")
	assert.Equal(t, "Which amount is allowed?", posts[0].Text, "the body is the bare question, with no role prefix")
	require.NotNil(t, posts[0].Role)
	assert.Equal(t, "Architect", *posts[0].Role, "the post's author role is the asking role")
	assert.NotContains(t, posts[0].Text, "@"+guide, "the asker must not be mentioned by its own question")

	questions := server.state.Record.PersonQuestions
	require.Len(t, questions, 1)
	assert.Equal(t, result.QuestionID, questions[0].ID)
	assert.Equal(t, personQuestionOpen, questions[0].State)
	assert.Equal(t, 1, questions[0].Seq)

	workspace, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	require.Len(t, workspace.PersonQuestions, 1)
	assert.Equal(t, result.QuestionID, workspace.PersonQuestions[0].QuestionID)
	assert.Equal(t, "Which amount is allowed?", workspace.PersonQuestions[0].Question)
	assert.Equal(t, "guide", workspace.PersonQuestions[0].Role)

	saved, roles := server.currentTeam()
	labelled := teamMessage("#"+record.Team, &genchorus.Message{
		Seq: result.Message.Seq, SentAtMs: result.Message.SentAtMs,
		Sender: roleServiceHandle(saved, "guide", ""), Human: new(false), Text: "Which amount is allowed?",
	}, saved, roles)
	assert.Equal(t, "guide", labelled.SenderRole,
		"the channel label comes from the post's per-role service sender, set by the server")
}

// TestAskPersonPostsContextBeforeQuestionAndSavesBoth verifies that the
// context posts before the question in Project channel, both parts are
// saved, the open request exposes the question and its background separately,
// and the delivered answer names only the typed question.
func TestAskPersonPostsContextBeforeQuestionAndSavesBoth(t *testing.T) {
	server, fakes := teamServer(t)
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)

	contextText := "Branches differ today: Main Branch holds pickups for seventy-two hours, the others for forty-eight."
	questionText := "Should every branch use one pickup window?"
	asked, err := server.AskPersonQuestion(t.Context(), "guide", guide,
		questionText, contextText, projectSubject())
	require.NoError(t, err)

	posts := fakes.chorus.posted()
	require.Len(t, posts, 1)
	assert.Equal(t, contextText+"\n\n"+questionText, posts[0].Text,
		"the channel post carries the context before the question")

	questions := server.state.Record.PersonQuestions
	require.Len(t, questions, 1)
	assert.Equal(t, questionText, questions[0].Question)
	assert.Equal(t, contextText, questions[0].Context)

	open := server.openPersonQuestions()
	require.Len(t, open, 1)
	assert.Equal(t, questionText, open[0].Question)
	assert.Equal(t, contextText, open[0].Context)
	assert.Equal(t, asked.Message, open[0].Message)

	replyTo := asked.Message.Seq
	_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To: "team", Text: "Use one window.", ReplyTo: &replyTo,
	}, nil)
	require.NoError(t, err)
	second, err := server.AskPersonQuestion(t.Context(), "guide", guide,
		"And per week?", "", projectSubject())
	require.NoError(t, err)
	require.Len(t, second.Answers, 1)
	assert.Equal(t, questionText, second.Answers[0].Question,
		"the delivered answer names the typed question alone")
}

// TestAskPersonAtMaximumLengthsFitOnePost pins the static size contract:
// a question at its 300-character limit and a context at its 3698 limit
// plus the blank-line separator exactly fill one 4000-character Project
// channel post, so no runtime combined check is needed.
func TestAskPersonAtMaximumLengthsFitOnePost(t *testing.T) {
	server, fakes := teamServer(t)
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)

	_, err = server.AskPersonQuestion(t.Context(), "guide", guide,
		strings.Repeat("q", 300), strings.Repeat("c", 3698), projectSubject())
	require.NoError(t, err)

	posts := fakes.chorus.posted()
	require.Len(t, posts, 1)
	assert.Equal(t, chorusTextLimit, utf8.RuneCountInString(posts[0].Text),
		"max-length question plus max-length context plus separator fills one post exactly")
}

// TestAskPersonChangeSubject verifies a change subject is stored on the
// record and echoed in the result.
func TestAskPersonChangeSubject(t *testing.T) {
	server, _ := teamServer(t)
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)

	result, err := server.AskPersonQuestion(t.Context(), "guide", guide,
		"Should the cap apply per day?", "", changeSubject("chg-refunds"))
	require.NoError(t, err)
	changeID, ok := result.Subject.Subject.AsChangeID()
	require.True(t, ok)
	assert.Equal(t, "chg-refunds", string(changeID))
	questions := server.state.Record.PersonQuestions
	require.Len(t, questions, 1)
	assert.Equal(t, "chg-refunds", questions[0].ChangeID)
}

// TestAskPersonFailedPostLeavesNoRecord verifies a failed Chorus post
// leaves no saved question behind.
func TestAskPersonFailedPostLeavesNoRecord(t *testing.T) {
	server, fakes := teamServer(t)
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)

	fakes.chorus.fail(errors.New("chorus down"))
	_, err = server.AskPersonQuestion(t.Context(), "guide", guide, "Which amount?", "", projectSubject())
	require.Error(t, err)
	assert.Empty(t, server.state.Record.PersonQuestions)
	fakes.chorus.fail(nil)
}

// TestAskPersonRejectsUnregisteredCaller verifies only a registered agent
// calling under its own role may save a question.
func TestAskPersonRejectsUnregisteredCaller(t *testing.T) {
	server, _ := teamServer(t)
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)

	_, err = server.AskPersonQuestion(t.Context(), "builder", guide, "Which amount?", "", projectSubject())
	assert.Equal(t, "unprocessable", serviceErrorName(t, err))
	_, err = server.AskPersonQuestion(t.Context(), "guide", "nobody", "Which amount?", "", projectSubject())
	assert.Equal(t, "unprocessable", serviceErrorName(t, err))
	assert.Empty(t, server.state.Record.PersonQuestions)
}

// TestPersonReplyRecordsAnswerAndDeliversOnce verifies the person's Reply
// through Highbay records the answer on the open question, the posted
// reply mentions the asker, and the asker's next ask_person result carries
// the answer exactly once with the record deleted at delivery.
func TestPersonReplyRecordsAnswerAndDeliversOnce(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)

	asked, err := server.AskPersonQuestion(t.Context(), "guide", guide,
		"Which amount is allowed?", "", projectSubject())
	require.NoError(t, err)
	seq := asked.Message.Seq

	reply, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To: "team", Text: "Use $50 maximum.", ReplyTo: &seq,
	}, nil)
	require.NoError(t, err)
	assert.Equal(t, &seq, reply.ReplyTo)

	posts := fakes.chorus.posted()
	require.Len(t, posts, 2)
	assert.Equal(t, &seq, posts[1].ReplyTo, "the reply addresses the question post so Chorus wakes its subscribed asker")
	assert.Equal(t, "@"+guide+" Use $50 maximum.", posts[1].Text,
		"the reply @addresses the asker: the question author is a service sender Chorus never wakes")
	assert.NotEmpty(t, fakes.core.runs, "replying to the Architect's question starts the Architect role with the answer")

	questions := server.state.Record.PersonQuestions
	require.Len(t, questions, 1)
	assert.Equal(t, personQuestionAnswered, questions[0].State)
	assert.Equal(t, "Use $50 maximum.", questions[0].Answer)

	second, err := server.AskPersonQuestion(t.Context(), "guide", guide,
		"And per week?", "", projectSubject())
	require.NoError(t, err)
	require.Len(t, second.Answers, 1)
	assert.Equal(t, asked.QuestionID, second.Answers[0].QuestionID)
	assert.Equal(t, "Which amount is allowed?", second.Answers[0].Question)
	assert.Equal(t, "Use $50 maximum.", second.Answers[0].Answer)
	assert.NotEmpty(t, second.Answers[0].AnsweredAt)
	assert.Len(t, server.state.Record.PersonQuestions, 1, "only the second question remains after delivery")
	assert.Equal(t, second.QuestionID, server.state.Record.PersonQuestions[0].ID)

	third, err := server.AskPersonQuestion(t.Context(), "guide", guide,
		"And per month?", "", projectSubject())
	require.NoError(t, err)
	assert.Empty(t, third.Answers, "each answer is delivered exactly once")
	_, _ = record, fakes
}

// clearFakeServiceHuman rewrites the observed view as real Chorus leaves
// service posts: Human nil instead of the fake's false, which is what the
// observation scan matches.
func clearFakeServiceHuman(server *Server) {
	server.team.observed.mu.Lock()
	defer server.team.observed.mu.Unlock()
	if server.team.observed.view == nil {
		return
	}
	for _, channel := range server.team.observed.view.Channels {
		for _, message := range channel.Messages {
			message.Human = nil
		}
	}
}

// TestPersonQuestionFollowupStartsStoppedAsker verifies that a follow-up
// reply in a question thread whose record was deleted at delivery still
// addresses the asker and starts its design role when no terminal is
// running for it: the reply's mention must reach the same start decision
// as a direct message to the role. For the Skeptic the addressed text is
// what separates this from the default Architect address; for the
// Architect only the start count separates it.
func TestPersonQuestionFollowupStartsStoppedAsker(t *testing.T) {
	for _, tc := range []struct {
		role, handle string
	}{
		{role: "guide", handle: "guide-1"},
		{role: "skeptic", handle: "skeptic-1"},
	} {
		t.Run(tc.role, func(t *testing.T) {
			server, fakes := teamServer(t)
			_, err := registerTestAgent(server, tc.handle, tc.role, t.TempDir())
			require.NoError(t, err)
			asked, err := server.AskPersonQuestion(t.Context(), tc.role, tc.handle,
				"Which amount is allowed?", "", projectSubject())
			require.NoError(t, err)
			seq := asked.Message.Seq

			// The answer was delivered and its record deleted; no
			// terminal is running for the asker.
			server.state.Record.PersonQuestions = nil
			if tc.role == "skeptic" {
				observeStoppedSkeptic(t, server, tc.handle)
			}
			observeChorus(t, server, fakes)
			clearFakeServiceHuman(server)
			assert.Empty(t, fakes.core.runs)

			_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
				To: "team", Text: "Also check weekends.", ReplyTo: &seq,
			}, nil)
			require.NoError(t, err)

			posts := fakes.chorus.posted()
			last := posts[len(posts)-1]
			assert.Equal(t, &seq, last.ReplyTo)
			assert.Equal(t, "@"+tc.handle+" Also check weekends.", last.Text,
				"the follow-up addresses the asker resolved from the post's service sender")
			require.Len(t, fakes.core.runs, 1, "the follow-up starts the stopped asker role")
			assert.Equal(t, tc.role, fakes.core.runs[0].Labels[labelRole])
		})
	}
}

// TestPersonQuestionFollowupAddressesOnlyThatServicesBuilder verifies
// that a Builder's question posts from a sender naming its service, so a
// follow-up reply after the record's deletion addresses exactly that
// service's Builder, never a same-role Builder of another service.
func TestPersonQuestionFollowupAddressesOnlyThatServicesBuilder(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	require.NoError(t, server.RegisterBuildRoles(t.Context(), controlplane.SliceBuilders{
		Builders: []controlplane.BuilderWorkerSlot{
			{Slot: 1, Folder: t.TempDir(), ServiceKey: "catalog"},
			{Slot: 2, Folder: t.TempDir(), ServiceKey: "loans"},
		},
		TestWriterFolder: t.TempDir(),
	}))
	catalog := teamName("builder-1", record.ID)
	loans := teamName("builder-2", record.ID)
	assignments := controlplane.TeamAssignments{
		WorkerSlices: map[string]string{catalog: "catalog", loans: "loans"},
	}
	server.BindAssignments(func(context.Context) (controlplane.TeamAssignments, error) {
		return assignments, nil
	})

	asked, err := server.AskPersonQuestion(t.Context(), "builder", loans,
		"Which limit applies to loans?", "", projectSubject())
	require.NoError(t, err)
	seq := asked.Message.Seq
	posts := fakes.chorus.posted()
	require.Len(t, posts, 1)
	assert.Equal(t, builderServiceHandle(record, "loans"), posts[0].Sender,
		"the question posts from the loans service's own sender")
	assert.NotEqual(t, builderServiceHandle(record, "catalog"), posts[0].Sender)

	// The record is gone, as after delivery deleted it.
	server.state.Record.PersonQuestions = nil
	observeChorus(t, server, fakes)
	clearFakeServiceHuman(server)
	_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To: "team", Text: "Loans get $50 maximum.", ReplyTo: &seq,
	}, nil)
	require.NoError(t, err)

	posts = fakes.chorus.posted()
	last := posts[len(posts)-1]
	assert.Equal(t, &seq, last.ReplyTo)
	assert.Equal(t, "@"+loans+" Loans get $50 maximum.", last.Text,
		"the follow-up addresses the loans Builder resolved from the post's sender")
	assert.NotContains(t, last.Text, "@"+catalog)
}

// TestReplyAgentResolution pins replyAgent's outcomes: a reply to a
// subscribed agent's own post is for that agent, and Chorus wakes it
// through the reply; a saved record's exact asker wins while the record
// exists, without a Chorus wake; after deletion a role service sender
// resolves to that role's sole current agent (a Builder sender names its
// service, so exactly that service's Builder); every other reply has no
// agent.
func TestReplyAgentResolution(t *testing.T) {
	server, _ := teamServer(t)
	record, _ := server.currentTeam()
	channel := "#" + record.Team
	guideSeq, skepticSeq, loansSeq, unknownSeq := 6, 7, 8, 99
	observed := &teamObservation{chorusConnected: true, view: &genchorus.SwarmView{
		Agents: []*genchorus.Agent{{Handle: "guide-9", Channels: []string{channel}}},
		Channels: []*genchorus.Channel{{
			Name: channel,
			Messages: []*genchorus.Message{
				{Seq: guideSeq, Sender: "guide-9"},
				{Seq: skepticSeq, Sender: teamName("highbay-skeptic", record.ID)},
				{Seq: loansSeq, Sender: builderServiceHandle(record, "loans")},
			},
		}},
	}}
	roles := []teamRole{
		{Role: "guide", Handle: "guide-9"},
		{Role: "skeptic", Handle: "skeptic-9"},
		{Role: "builder", Handle: "builder-1", ServiceKey: "catalog"},
		{Role: "builder", Handle: "builder-2", ServiceKey: "loans"},
	}

	agent, wakes := observed.replyAgent(channel, record, roles, &guideSeq)
	assert.Equal(t, "guide-9", agent)
	assert.True(t, wakes, "Chorus wakes a subscribed author through the reply")

	// After deletion, the Skeptic's sole current agent is addressed by
	// mention, not woken through the reply.
	agent, wakes = observed.replyAgent(channel, record, roles, &skepticSeq)
	assert.Equal(t, "skeptic-9", agent)
	assert.False(t, wakes)

	// A Builder sender names its service: only that service's Builder.
	agent, wakes = observed.replyAgent(channel, record, roles, &loansSeq)
	assert.Equal(t, "builder-2", agent)
	assert.False(t, wakes)

	// A saved record's exact asker beats every resolution.
	withRecord := record
	withRecord.PersonQuestions = []personQuestion{{Seq: skepticSeq, Handle: "skeptic-4"}}
	agent, wakes = observed.replyAgent(channel, withRecord, roles, &skepticSeq)
	assert.Equal(t, "skeptic-4", agent)
	assert.False(t, wakes)

	// No reply and unknown sequences have no agent.
	agent, wakes = observed.replyAgent(channel, record, roles, nil)
	assert.Empty(t, agent)
	assert.False(t, wakes)
	agent, _ = observed.replyAgent(channel, record, roles, &unknownSeq)
	assert.Empty(t, agent)
}

// TestPendingAndTakePersonAnswersDeliverOnce verifies the work-read
// owner's peek and drain: peeking returns the answer without deleting its
// record, taking returns it and deletes the record in the same save, a
// second take returns nothing, and a later ask_person carries no answers.
func TestPendingAndTakePersonAnswersDeliverOnce(t *testing.T) {
	server, _ := teamServer(t)
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)

	asked, err := server.AskPersonQuestion(t.Context(), "guide", guide,
		"Which amount is allowed?", "", projectSubject())
	require.NoError(t, err)
	seq := asked.Message.Seq
	_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To: "team", Text: "Use $50 maximum.", ReplyTo: &seq,
	}, nil)
	require.NoError(t, err)

	pending, err := server.PendingPersonAnswers(t.Context(), guide)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	assert.Equal(t, asked.QuestionID, pending[0].QuestionID)
	assert.Equal(t, "Use $50 maximum.", pending[0].Answer)
	require.Len(t, server.state.Record.PersonQuestions, 1, "peeking deletes nothing")

	pending, err = server.PendingPersonAnswers(t.Context(), guide)
	require.NoError(t, err)
	require.Len(t, pending, 1, "peeking twice delivers nothing")

	taken, err := server.TakePersonAnswers(t.Context(), guide)
	require.NoError(t, err)
	require.Len(t, taken, 1)
	assert.Equal(t, asked.QuestionID, taken[0].QuestionID)
	assert.Empty(t, server.state.Record.PersonQuestions, "the drain deletes the answered record in the same save")

	taken, err = server.TakePersonAnswers(t.Context(), guide)
	require.NoError(t, err)
	assert.Empty(t, taken, "each answer is delivered exactly once")

	next, err := server.AskPersonQuestion(t.Context(), "guide", guide,
		"And per week?", "", projectSubject())
	require.NoError(t, err)
	assert.Empty(t, next.Answers, "a later ask_person does not redeliver a drained answer")
}

// TestRawChorusReplyLeavesQuestionOpen verifies a reply posted outside
// Highbay (the Chorus dashboard) never settles the question: it stays
// open in Needs you and delivers no answer.
func TestRawChorusReplyLeavesQuestionOpen(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)

	asked, err := server.AskPersonQuestion(t.Context(), "guide", guide,
		"Which amount is allowed?", "", projectSubject())
	require.NoError(t, err)

	channel := "#" + record.Team
	fakes.chorus.set(func(view *genchorus.SwarmView) {
		for _, existing := range view.Channels {
			if existing.Name == channel {
				existing.HeadSeq = 2
				existing.Messages = append(existing.Messages, &genchorus.Message{
					Seq: 2, Sender: userHandle(record), Human: new(true),
					Text: "Use $50 maximum.", ReplyTo: new(asked.Message.Seq), SentAtMs: 2002,
				})
			}
		}
	})
	observeChorus(t, server, fakes)

	workspace, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	require.Len(t, workspace.PersonQuestions, 1, "a raw Chorus reply must not settle the question")
	assert.Equal(t, personQuestionOpen, server.state.Record.PersonQuestions[0].State)

	next, err := server.AskPersonQuestion(t.Context(), "guide", guide, "Anything else?", "", projectSubject())
	require.NoError(t, err)
	assert.Empty(t, next.Answers, "a raw Chorus reply must not be delivered as an answer")
}

// TestWithdrawPersonQuestion covers the asker's withdrawal: open and
// dismissed questions are deleted, an answered question is a conflict,
// and a foreign or unknown ID is not_found.
func TestWithdrawPersonQuestion(t *testing.T) {
	server, _ := teamServer(t)
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)
	_, err = registerTestAgent(server, "builder-1", "builder", t.TempDir())
	require.NoError(t, err)

	asked, err := server.AskPersonQuestion(t.Context(), "guide", guide, "Which amount?", "", projectSubject())
	require.NoError(t, err)

	_, err = server.WithdrawPersonQuestion(t.Context(), "builder", "builder-1", asked.QuestionID, "not mine")
	assert.Equal(t, "not_found", serviceErrorName(t, err), "another agent cannot withdraw the question")

	withdrawn, err := server.WithdrawPersonQuestion(t.Context(), "guide", guide, asked.QuestionID, "Found it in the brief.")
	require.NoError(t, err)
	assert.Equal(t, asked.QuestionID, withdrawn.QuestionID)
	assert.Empty(t, withdrawn.Answers)
	assert.Empty(t, server.state.Record.PersonQuestions, "withdrawal deletes the record")

	_, err = server.WithdrawPersonQuestion(t.Context(), "guide", guide, asked.QuestionID, "again")
	assert.Equal(t, "not_found", serviceErrorName(t, err))

	// A dismissed question can still be withdrawn by its asker.
	second, err := server.AskPersonQuestion(t.Context(), "guide", guide, "Which account?", "", projectSubject())
	require.NoError(t, err)
	require.NoError(t, server.DismissPersonQuestion(t.Context(), second.QuestionID))
	_, err = server.WithdrawPersonQuestion(t.Context(), "guide", guide, second.QuestionID, "No longer needed.")
	require.NoError(t, err)
	assert.Empty(t, server.state.Record.PersonQuestions)

	// An answered question cannot be withdrawn; its answer is delivered instead.
	third, err := server.AskPersonQuestion(t.Context(), "guide", guide, "Which limit?", "", projectSubject())
	require.NoError(t, err)
	seq := third.Message.Seq
	_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To: "team", Text: "The daily limit.", ReplyTo: &seq,
	}, nil)
	require.NoError(t, err)
	_, err = server.WithdrawPersonQuestion(t.Context(), "guide", guide, third.QuestionID, "too late")
	assert.Equal(t, "conflict", serviceErrorName(t, err))
}

// TestDismissPersonQuestionWhileReadingAddress covers the browser dismissing
// a question while the server reads its address for another request.
func TestDismissPersonQuestionWhileReadingAddress(t *testing.T) {
	server, _, asked := personAnswerFixture(t)
	expected := server.state.Address()
	address := make(chan string, 1)
	go func() {
		address <- server.state.Address()
	}()

	err := server.DismissPersonQuestion(t.Context(), asked.QuestionID)
	assert.Equal(t, expected, <-address)
	require.NoError(t, err)
}

// TestDismissPersonQuestionSilentAndPersistent verifies dismissal posts
// nothing to Chorus, the dismissed record survives a reload, a repeat
// dismissal is a no-op, and an answered question conflicts.
func TestDismissPersonQuestionSilentAndPersistent(t *testing.T) {
	server, fakes := teamServer(t)
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)

	asked, err := server.AskPersonQuestion(t.Context(), "guide", guide, "Which amount?", "", projectSubject())
	require.NoError(t, err)

	postsBefore := len(fakes.chorus.posted())
	require.NoError(t, server.DismissPersonQuestion(t.Context(), asked.QuestionID))
	assert.Len(t, fakes.chorus.posted(), postsBefore, "silent dismissal must never post to Chorus")
	assert.Empty(t, fakes.core.runs, "silent dismissal must never wake an agent")
	require.NoError(t, server.DismissPersonQuestion(t.Context(), asked.QuestionID), "repeat dismissal is idempotent")

	workspace, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	assert.Empty(t, workspace.PersonQuestions)

	reloaded, err := Discover(filepath.Dir(server.state.Dir), server.state.Record.Directory)
	require.NoError(t, err)
	require.Len(t, reloaded.Record.PersonQuestions, 1, "the dismissed record survives reload until withdrawn")
	assert.Equal(t, personQuestionDismissed, reloaded.Record.PersonQuestions[0].State)

	assert.Equal(t, "not_found", serviceErrorName(t, server.DismissPersonQuestion(t.Context(), "q-unknown")))

	// An answered question cannot be dismissed; the answer must be delivered.
	second, err := server.AskPersonQuestion(t.Context(), "guide", guide, "Which account?", "", projectSubject())
	require.NoError(t, err)
	seq := second.Message.Seq
	_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To: "team", Text: "The refunds account.", ReplyTo: &seq,
	}, nil)
	require.NoError(t, err)
	assert.Equal(t, "conflict", serviceErrorName(t, server.DismissPersonQuestion(t.Context(), second.QuestionID)))
}

// TestReplyToDismissedQuestionDeliversAnswer verifies dismissing a
// question only hides it from Needs you: a later reply through Highbay to
// its channel post still records the answer, wakes the asker, and the
// asker's next ask_person delivers the answer and deletes the record.
func TestReplyToDismissedQuestionDeliversAnswer(t *testing.T) {
	server, fakes := teamServer(t)
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)

	asked, err := server.AskPersonQuestion(t.Context(), "guide", guide, "Which amount?", "", projectSubject())
	require.NoError(t, err)
	require.NoError(t, server.DismissPersonQuestion(t.Context(), asked.QuestionID))
	workspace, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	assert.Empty(t, workspace.PersonQuestions, "a dismissed question leaves Needs you")

	seq := asked.Message.Seq
	_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To: "team", Text: "Use $50 maximum.", ReplyTo: &seq,
	}, nil)
	require.NoError(t, err)
	posts := fakes.chorus.posted()
	require.Len(t, posts, 2)
	assert.Equal(t, &seq, posts[1].ReplyTo)
	assert.NotEmpty(t, fakes.core.runs, "the asker still wakes for a reply to its dismissed question")

	second, err := server.AskPersonQuestion(t.Context(), "guide", guide, "And per week?", "", projectSubject())
	require.NoError(t, err)
	require.Len(t, second.Answers, 1)
	assert.Equal(t, asked.QuestionID, second.Answers[0].QuestionID)
	assert.Equal(t, "Use $50 maximum.", second.Answers[0].Answer)
	require.Len(t, server.state.Record.PersonQuestions, 1, "the answered dismissed record is deleted at delivery")
	assert.Equal(t, second.QuestionID, server.state.Record.PersonQuestions[0].ID)
}

// TestQuestionAuthorSurvivesDeliveryAndReopen verifies a question post
// still shows its asker as author after the answer is delivered, the
// question record deleted, and the project reopened: the author lives in
// the post's per-role service sender, not in any stored record.
func TestQuestionAuthorSurvivesDeliveryAndReopen(t *testing.T) {
	server, _ := teamServer(t)
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)

	asked, err := server.AskPersonQuestion(t.Context(), "guide", guide, "Which amount?", "", projectSubject())
	require.NoError(t, err)
	seq := asked.Message.Seq
	_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To: "team", Text: "Use $50 maximum.", ReplyTo: &seq,
	}, nil)
	require.NoError(t, err)
	_, err = server.AskPersonQuestion(t.Context(), "guide", guide, "And per week?", "", projectSubject())
	require.NoError(t, err)
	for _, question := range server.state.Record.PersonQuestions {
		assert.NotEqual(t, asked.QuestionID, question.ID, "the answered record is deleted at delivery")
	}

	reloaded, err := Discover(filepath.Dir(server.state.Dir), server.state.Record.Directory)
	require.NoError(t, err)
	labelled := teamMessage("#"+reloaded.Record.Team, &genchorus.Message{
		Seq: seq, SentAtMs: asked.Message.SentAtMs,
		Sender: roleServiceHandle(reloaded.Record, "guide", ""), Human: new(false), Text: "Which amount?",
	}, reloaded.Record, nil)
	assert.Equal(t, "guide", labelled.SenderRole,
		"after delivery and reopen the post still shows the Architect as its author")

	workspace, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	for _, role := range workspace.Snapshot.Roles {
		assert.NotEqual(t, roleServiceHandle(reloaded.Record, "guide", ""), role.Handle,
			"a per-role service sender is not an agent role in the workspace")
	}
	for _, role := range []string{"guide", "skeptic", "builder", "test_writer", "test_repair", "legacy_cleanup"} {
		serviceKey := ""
		if role == "builder" {
			serviceKey = "catalog"
		}
		assert.LessOrEqual(t, len(roleServiceHandle(reloaded.Record, role, serviceKey)), 32,
			"every role service handle fits Chorus's 32-character limit")
		assert.LessOrEqual(t, len(roleServiceHandle(Record{ID: strings.Repeat("a", 64)}, role, serviceKey)), 32,
			"including for a long project ID")
	}
}

// TestRoleServiceHandlesFitChorusLimits pins the per-role service sender
// handles: every one matches Chorus's handle shape, fits its 32-character
// limit, is distinct per role for the same project (teamName truncates
// bases at 19 characters, so a shared prefix could collide), and maps
// back to exactly its role. A Builder's sender additionally names its
// service, so each service's Builder posts from its own sender.
func TestRoleServiceHandlesFitChorusLimits(t *testing.T) {
	roles := []string{"guide", "skeptic", "builder", "test_writer", "test_repair", "legacy_cleanup"}
	serviceKeyOf := func(role string) string {
		if role == "builder" {
			return "catalog"
		}
		return ""
	}
	for _, id := range []string{strings.Repeat("a", 64), "0123456789ab"} {
		record := Record{ID: id}
		seen := map[string]string{highbayHandle(record): "service"}
		for _, role := range roles {
			handle := roleServiceHandle(record, role, serviceKeyOf(role))
			assert.LessOrEqual(t, len(handle), 32, "handle for %s fits Chorus's limit", role)
			assert.Regexp(t, `^[a-zA-Z0-9][a-zA-Z0-9_-]*$`, handle, "handle for %s matches Chorus's handle shape", role)
			previous, duplicate := seen[handle]
			assert.False(t, duplicate, "handles for %s and %s collide: %q", previous, role, handle)
			seen[handle] = role
			back, ok := serviceSenderRole(record, handle)
			assert.True(t, ok, "sender for %s maps back", role)
			assert.Equal(t, role, back)
		}
		other := roleServiceHandle(record, "builder", "loans")
		assert.LessOrEqual(t, len(other), 32, "another service's Builder handle fits Chorus's limit")
		assert.NotEqual(t, seen["builder"], other, "each service's Builder posts from its own sender")
	}
}

// TestBuilderQuestionPostKeepsAuthorAfterBuilderRetires verifies that a
// Builder's question post still shows the Builder as its author after the
// build ended and no Builder is registered any more: the per-service
// sender is recognized by its shape, not through the live roster, so the
// channel never shows the raw service handle as author.
func TestBuilderQuestionPostKeepsAuthorAfterBuilderRetires(t *testing.T) {
	server, _ := teamServer(t)
	record, _ := server.currentTeam()
	labelled := teamMessage("#"+record.Team, &genchorus.Message{
		Seq: 9, Sender: builderServiceHandle(record, "loans"), Human: new(false),
		Text: "Which limit applies to loans?",
	}, record, nil)
	assert.Equal(t, "builder", labelled.SenderRole,
		"the post still reads as the Builder with no Builder registered")
}

// TestOpenQuestionSurvivesRetentionGap verifies an open question is
// listed from its saved record even when its Project channel post has
// fallen out of the retained Chorus view.
func TestOpenQuestionSurvivesRetentionGap(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)

	asked, err := server.AskPersonQuestion(t.Context(), "guide", guide, "Which amount?", "", projectSubject())
	require.NoError(t, err)

	// The retained view no longer contains the question's post.
	fakes.chorus.set(func(view *genchorus.SwarmView) {
		view.Channels = []*genchorus.Channel{{Name: "#" + record.Team, HeadSeq: 9}}
	})
	observeChorus(t, server, fakes)

	workspace, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	require.Len(t, workspace.PersonQuestions, 1)
	assert.Equal(t, asked.QuestionID, workspace.PersonQuestions[0].QuestionID)
	assert.Equal(t, asked.Message.Seq, workspace.PersonQuestions[0].Message.Seq)
}

// TestAtYouMessageProducesNoPersonQuestion verifies an old-style "@You"
// agent post in Project channel history surfaces no person question: only
// saved ask_person records do.
func TestAtYouMessageProducesNoPersonQuestion(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)

	fakes.chorus.set(func(view *genchorus.SwarmView) {
		view.Channels = []*genchorus.Channel{{
			Name: "#" + record.Team, HeadSeq: 1, Messages: []*genchorus.Message{
				{Seq: 1, Sender: guide, Text: "@You Should reservations expire?", SentAtMs: 1001},
			},
		}}
	})
	observeChorus(t, server, fakes)

	workspace, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	assert.Empty(t, workspace.PersonQuestions, "an @You post from channel history is not a person question")
}

// TestValidPersonQuestion verifies which persisted question records load:
// a well-formed open record loads, a malformed one is rejected.
func TestValidPersonQuestion(t *testing.T) {
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	valid := personQuestion{
		ID: "q-1", Role: "guide", Handle: "guide-1", Question: "Which amount?",
		State: personQuestionOpen, Seq: 3, SentAtMs: 1000, AskedAt: now,
	}
	assert.True(t, validPersonQuestion(valid))

	badID := valid
	badID.ID = ""
	assert.False(t, validPersonQuestion(badID))

	noPost := valid
	noPost.Seq = 0
	assert.False(t, validPersonQuestion(noPost), "a saved record always carries its post identity; seq 0 never persists")

	badRole := valid
	badRole.Role = "narrator"
	assert.False(t, validPersonQuestion(badRole))

	unanswered := valid
	unanswered.State = personQuestionAnswered
	assert.False(t, validPersonQuestion(unanswered), "an answered record without an answer time must not load")
}

// TestAskPersonConcurrentWorkspaceReads asks questions while another
// goroutine reads the workspace team, proving the conversation-version
// digest never reads a question record while an ask writes its post
// identity into it. Run under -race this test fails if either side drops
// its state lock.
func TestAskPersonConcurrentWorkspaceReads(t *testing.T) {
	server, _ := teamServer(t)
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)

	server.team.observed.chorusRead(&genchorus.SwarmView{Etag: "fixture"}, true)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			default:
				_, _ = server.ReadWorkspaceTeam(t.Context())
			}
		}
	}()
	defer close(done)
	for i := 0; i < 300; i++ {
		_, err := server.AskPersonQuestion(t.Context(), "guide", guide,
			"Concurrent question?", "", projectSubject())
		require.NoError(t, err)
	}
}
