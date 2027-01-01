// This file checks the answers a user chooses before confirming a revision:
// how send_team_message records them, what reads report, which revisions
// revise_change refuses because of them, and what a revision carries over.
package controlplane

import (
	"context"
	"errors"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// payoutQuestion and noticeQuestion are the two questions of the answer
	// fixtures. The draft implements payoutDraft for the first; every option
	// of the second works with the draft.
	payoutQuestion = "Where does an instant refund go?"
	noticeQuestion = "Who is told about the refund?"
	// payoutDraft is the option the fixture draft implements for payoutQuestion.
	payoutDraft = "Original payment"
)

// TestSendTeamMessageRecordsTheUsersAnswers sends revise_answers messages for
// an unconfirmed change and checks, after each, what the team owner received
// and what a read reports: an answer the revision accepts is a draft answer,
// any other answer, including the user's own text, is pending, the latest
// answer for a question replaces the earlier one, and the question's
// explanation is returned with it.
func TestSendTeamMessageRecordsTheUsersAnswers(t *testing.T) {
	t.Parallel()
	cp, team, card := answerFixture(t)
	payout, notice := card.Ambiguities[0].ID, card.Ambiguities[1].ID
	require.NotNil(t, card.Ambiguities[0].Explanation, "the question keeps the guide's explanation")
	assert.Contains(t, *card.Ambiguities[0].Explanation, "Card refunds take days")
	assert.Nil(t, card.Ambiguities[1].Explanation)
	first := readChange(t, cp)
	assert.Nil(t, first.DraftAnswers)
	assert.Nil(t, first.PendingAnswers)

	for _, step := range []struct {
		name    string
		answers map[string]string
		// sent is what the team owner receives, in question order.
		sent []RequestedAnswer
		// draft and pending are what a read reports afterwards.
		draft, pending map[string]string
		// reviewed pairs each accepted answer with the question shown at Agreement.
		reviewed []*genhighbay.AgreementAnswer
	}{
		{
			// Text that equals an option apart from surrounding spaces is
			// that option.
			name:    "another option waits for the guide; an option the draft accepts does not",
			answers: map[string]string{notice: "Nobody", payout: "  Store credit "},
			sent: []RequestedAnswer{
				{QuestionID: payout, Question: payoutQuestion, Answer: "Store credit", Option: true},
				{QuestionID: notice, Question: noticeQuestion, Answer: "Nobody", Option: true, Implemented: true},
			},
			draft: map[string]string{notice: "Nobody"}, pending: map[string]string{payout: "Store credit"},
			reviewed: []*genhighbay.AgreementAnswer{{QuestionID: notice, Question: noticeQuestion, Answer: "Nobody"}},
		},
		{
			name:    "the user's own text waits for the guide, without surrounding spaces, beside the answer recorded earlier",
			answers: map[string]string{notice: "\tOnly the store manager\n"},
			sent:    []RequestedAnswer{{QuestionID: notice, Question: noticeQuestion, Answer: "Only the store manager"}},
			pending: map[string]string{payout: "Store credit", notice: "Only the store manager"},
		},
		{
			name:    "choosing the draft's option again takes the request back",
			answers: map[string]string{payout: payoutDraft},
			sent:    []RequestedAnswer{{QuestionID: payout, Question: payoutQuestion, Answer: payoutDraft, Option: true, Implemented: true}},
			draft:   map[string]string{payout: payoutDraft}, pending: map[string]string{notice: "Only the store manager"},
			reviewed: []*genhighbay.AgreementAnswer{{QuestionID: payout, Question: payoutQuestion, Answer: payoutDraft}},
		},
	} {
		t.Run(step.name, func(t *testing.T) {
			require.NoError(t, sendAnswers(cp, card.RequestRevision, step.answers))
			assert.Equal(t, step.sent, team.sentAnswers)
			read := readChange(t, cp)
			assert.Equal(t, step.draft, read.DraftAnswers)
			assert.Equal(t, step.pending, read.PendingAnswers)
			assert.Equal(t, card.RequestRevision, read.RequestRevision, "recorded answers are not part of the revision")
			snapshot := readDecisionSnapshot(t, cp, agreedUser, card.ChangeID, card.RequestRevision)
			require.NotNil(t, snapshot.Agreement)
			require.NotNil(t, snapshot.Agreement.Review)
			assert.Equal(t, nonNilSlice(step.reviewed), snapshot.Agreement.Review.Answers)
		})
	}
}

// TestSendTeamMessageRefusesAnswersItCannotRecord checks each refusal of a
// revise_answers message, and a message the team owner could not post: a
// refused message is never posted, and in every case the answers recorded
// before stay exactly as they were.
func TestSendTeamMessageRefusesAnswersItCannotRecord(t *testing.T) {
	t.Parallel()
	cp, team, card := answerFixture(t)
	payout := card.Ambiguities[0].ID
	require.NoError(t, sendAnswers(cp, card.RequestRevision, map[string]string{payout: "Store credit"}))
	before := readChange(t, cp)
	posted := len(team.calls)

	for _, tc := range []struct {
		name string
		// send sends the refused message.
		send func() error
		want string
		// reachesTeam reports that the team owner is asked to post.
		reachesTeam bool
	}{
		{
			name: "a revision that is no longer the latest",
			send: func() error { return sendAnswers(cp, "0000", map[string]string{payout: "Store credit"}) },
			want: "conflict",
		},
		{
			name: "a question the revision does not ask",
			send: func() error {
				return sendAnswers(cp, card.RequestRevision, map[string]string{"chg-ambiguity-09": "Yes"})
			},
			want: "unprocessable",
		},
		{
			name: "a blank answer",
			send: func() error { return sendAnswers(cp, card.RequestRevision, map[string]string{payout: " \t"}) },
			want: "unprocessable",
		},
		{
			name: "no answer at all",
			send: func() error { return sendAnswers(cp, card.RequestRevision, map[string]string{}) },
			want: "unprocessable",
		},
		{
			name: "a change that does not exist",
			send: func() error {
				_, err := cp.SendTeamMessage(agreedUser, &genhighbay.SendTeamMessagePayload{
					To: "guide", Text: "Update it.",
					Context: genhighbay.NewTeamMessageSubjectReviseAnswers(&genhighbay.DraftAmbiguityAnswers{
						ChangeID: "missing", RequestRevision: card.RequestRevision, Answers: map[string]string{payout: "Store credit"},
					}),
				})
				return err
			},
			want: "not_found",
		},
		{
			name: "a blank message without attachments",
			send: func() error {
				_, err := cp.SendTeamMessage(agreedUser, &genhighbay.SendTeamMessagePayload{
					To: "guide", Text: " \t\n",
				})
				return err
			},
			want: "unprocessable",
		},
		{
			name: "a message the team owner cannot post",
			send: func() error {
				team.send = func(context.Context, *genhighbay.SendTeamMessagePayload) (*genhighbay.TeamMessage, error) {
					return nil, genhighbay.MakeTeamUnavailable(errors.New("Chorus is not running"))
				}
				defer func() { team.send = nil }()
				return sendAnswers(cp, card.RequestRevision, map[string]string{payout: payoutDraft, card.Ambiguities[1].ID: "My own rule"})
			},
			want: "team_unavailable", reachesTeam: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertServiceError(t, tc.send(), tc.want)
			if tc.reachesTeam {
				posted++
			}
			assert.Len(t, team.calls, posted)
			assert.Equal(t, before, readChange(t, cp), "the recorded answers are as they were")
		})
	}

	t.Run("an attachment-only message without text forwards to the team owner", func(t *testing.T) {
		_, err := cp.SendTeamMessage(agreedUser, &genhighbay.SendTeamMessagePayload{
			To:   "guide",
			Text: "",
			Attachments: []*genhighbay.TeamMessageAttachment{
				{Name: "notes.md", MediaType: "text/markdown", Data: []byte("Spec details")},
			},
		})
		require.NoError(t, err)
		assert.Len(t, team.calls, posted+1)
		require.NotNil(t, team.sent)
		assert.Len(t, team.sent.Attachments, 1)
	})
}

// TestAnswersAreRecordedOnlyOnceTheirMessageIsPosted follows what a read
// reports around the posting of a revise_answers message. While the message
// is being posted nothing is recorded, so a server that stops then leaves no
// answer waiting for a guide who never heard of it. A second message waits
// for the first to be posted and recorded, so the answers end as the later
// message gave them. A revision that becomes the latest while a message is
// being posted makes that message a conflict and records nothing on it.
func TestAnswersAreRecordedOnlyOnceTheirMessageIsPosted(t *testing.T) {
	t.Parallel()
	t.Run("nothing is recorded while the message is being posted", func(t *testing.T) {
		cp, team, card := answerFixture(t)
		payout := card.Ambiguities[0].ID
		var during *genhighbay.ChangeCard
		team.send = func(context.Context, *genhighbay.SendTeamMessagePayload) (*genhighbay.TeamMessage, error) {
			during = readChange(t, cp)
			return fixtureTeamMessage("posted"), nil
		}
		require.NoError(t, sendAnswers(cp, card.RequestRevision, map[string]string{payout: "Store credit"}))
		require.NotNil(t, during)
		assert.Nil(t, during.PendingAnswers, "an answer is not reported before its message is posted")
		assert.Equal(t, map[string]string{payout: "Store credit"}, readChange(t, cp).PendingAnswers)
	})

	t.Run("a second message waits for the first", func(t *testing.T) {
		cp, team, card := answerFixture(t)
		payout := card.Ambiguities[0].ID
		second := make(chan error, 1)
		posting := 0
		team.send = func(context.Context, *genhighbay.SendTeamMessagePayload) (*genhighbay.TeamMessage, error) {
			posting++
			if posting == 1 {
				go func() { second <- sendAnswers(cp, card.RequestRevision, map[string]string{payout: payoutDraft}) }()
				// Were the second message not made to wait, it would be
				// posted and recorded within this pause, and the first
				// message's answer would then replace it.
				select {
				case err := <-second:
					second <- err
				case <-time.After(200 * time.Millisecond):
				}
			}
			return fixtureTeamMessage("posted"), nil
		}
		require.NoError(t, sendAnswers(cp, card.RequestRevision, map[string]string{payout: "Store credit"}))
		require.NoError(t, <-second)

		read := readChange(t, cp)
		assert.Equal(t, map[string]string{payout: payoutDraft}, read.DraftAnswers, "the later message's answer is the recorded one")
		assert.Nil(t, read.PendingAnswers)
	})

	t.Run("a revision that lands while the message is being posted", func(t *testing.T) {
		cp, team, card := answerFixture(t)
		payout, notice := card.Ambiguities[0].ID, card.Ambiguities[1].ID
		var revised *genhighbay.ChangeCard
		team.send = func(context.Context, *genhighbay.SendTeamMessagePayload) (*genhighbay.TeamMessage, error) {
			var err error
			revised, err = reviseAnswered(cp, card.RequestRevision, reviseQuestionEdit(payout, answerQuestions("Store credit")[0]))
			require.NoError(t, err)
			return fixtureTeamMessage("posted"), nil
		}
		err := sendAnswers(cp, card.RequestRevision, map[string]string{payout: "Store credit", notice: "My own rule"})
		assertServiceError(t, err, "conflict")
		assert.ErrorContains(t, err, "The plan changed while your answers were being sent")

		read := readChange(t, cp)
		assert.Equal(t, revised.RequestRevision, read.RequestRevision)
		assert.Nil(t, read.DraftAnswers, "answers for the replaced revision are not recorded on the new one")
		assert.Nil(t, read.PendingAnswers)
	})
}

// TestReviseChangeImplementsTheAnswersTheUserWaitsFor records a pending
// option and a pending answer in the user's own words, then revises. A
// revision that drops either question, or keeps it without naming the answer
// as its draft option, is refused and changes nothing. The revision that
// implements both keeps the two questions' IDs, numbers its new question
// after them, and starts with both answers as draft answers, which
// confirm_intent accepts as they stand; confirming drops the record.
func TestReviseChangeImplementsTheAnswersTheUserWaitsFor(t *testing.T) {
	t.Parallel()
	cp, _, card := answerFixture(t)
	payout, notice := card.Ambiguities[0].ID, card.Ambiguities[1].ID
	const custom = "Only the store manager"
	require.NoError(t, sendAnswers(cp, card.RequestRevision, map[string]string{payout: "Store credit", notice: custom}))
	waiting := readChange(t, cp)

	// The implementing revision also offers a third payout option: an answer
	// the user was waiting for carries over all the same.
	implemented := func() []*genhighbay.CP1AnalysisAmbiguity {
		questions := answerQuestions("Store credit", "Gift card")
		questions[1].Options = append(questions[1].Options, custom)
		questions[1].DraftOption = &questions[1].Options[2]
		return questions
	}
	for _, tc := range []struct {
		name string
		// edits are the changes the refused revision attempts.
		edits func() []*genhighbay.AmbiguityEdit
		// names are the questions the refusal must name, with their answers.
		names []string
	}{
		{
			name: "the draft still implements the earlier option",
			edits: func() []*genhighbay.AmbiguityEdit {
				q := implemented()
				q[0].DraftOption = &q[0].Options[0]
				return []*genhighbay.AmbiguityEdit{reviseQuestionEdit(payout, q[0]), reviseQuestionEdit(notice, q[1])}
			},
			names: []string{`"` + payoutQuestion + `": "Store credit"`},
		},
		{
			name: "the user's own answer is offered but not what the draft implements",
			edits: func() []*genhighbay.AmbiguityEdit {
				q := implemented()
				q[1].DraftOption = nil
				return []*genhighbay.AmbiguityEdit{reviseQuestionEdit(payout, q[0]), reviseQuestionEdit(notice, q[1])}
			},
			names: []string{`"` + noticeQuestion + `": "` + custom + `"`},
		},
		{
			name: "a pending question is reworded and the other is dropped",
			edits: func() []*genhighbay.AmbiguityEdit {
				q := implemented()
				q[0].Question = "Where should refunds go?"
				return []*genhighbay.AmbiguityEdit{reviseQuestionEdit(payout, q[0]), removeQuestionEdit(notice)}
			},
			names: []string{`"` + noticeQuestion + `": "` + custom + `"`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := reviseAnswered(cp, card.RequestRevision, tc.edits()...)
			assertServiceError(t, err, "unprocessable")
			assert.ErrorContains(t, err, "invalid analysis: the user is waiting for the draft to implement these answers")
			for _, name := range tc.names {
				assert.ErrorContains(t, err, name)
			}
			assert.Equal(t, waiting, readChange(t, cp), "a refused revision changes nothing")
		})
	}

	questions := implemented()
	questions[0].Question = "Where should refunds go?"
	newQuestion := &genhighbay.CP1AnalysisAmbiguity{
		Question: "Is store credit refundable?", Options: []string{"Yes", "No"},
	}
	revised, err := reviseAnswered(cp, card.RequestRevision,
		reviseQuestionEdit(payout, questions[0]), reviseQuestionEdit(notice, questions[1]), addQuestionEdit(newQuestion))
	require.NoError(t, err)
	require.Len(t, revised.Ambiguities, 3)
	added := revised.Ambiguities[2].ID
	assert.Equal(t, []string{payout, notice, "chg-ambiguity-03"}, []string{revised.Ambiguities[0].ID, revised.Ambiguities[1].ID, added})
	assert.Equal(t, map[string]string{payout: "Store credit", notice: custom}, revised.DraftAnswers)
	assert.Nil(t, revised.PendingAnswers, "nothing waits once the revision implements the answers")

	answers := map[string]string{added: "No"}
	for id, answer := range revised.DraftAnswers {
		answers[id] = answer
	}
	confirmed, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: revised.RequestRevision, Answers: answers, Examples: revised.Examples,
	})
	require.NoError(t, err)
	assert.Equal(t, answers, confirmed.Answers)
	read := readChange(t, cp)
	assert.Nil(t, read.DraftAnswers, "confirmed answers are no longer a draft")
	assert.Nil(t, read.PendingAnswers)
}

// TestAgreementRefusesAChangedDraftAnswer keeps the proposal revision fixed
// while another tab records a newer answer. Only the newer answer can agree.
func TestAgreementRefusesAChangedDraftAnswer(t *testing.T) {
	t.Parallel()
	cp, _, card := answerFixture(t)
	payout, notice := card.Ambiguities[0].ID, card.Ambiguities[1].ID
	require.NoError(t, sendAnswers(cp, card.RequestRevision, map[string]string{notice: "The customer"}))
	opened := readChange(t, cp)
	require.Equal(t, "The customer", opened.DraftAnswers[notice])
	require.NoError(t, sendAnswers(cp, card.RequestRevision, map[string]string{notice: "Nobody"}))
	current := readChange(t, cp)
	require.Equal(t, opened.RequestRevision, current.RequestRevision)
	require.Equal(t, "Nobody", current.DraftAnswers[notice])

	// Confirm can still supply the payout answer that neither tab saved.
	payload := &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: opened.RequestRevision, Examples: opened.Examples,
		Answers: map[string]string{payout: payoutDraft, notice: opened.DraftAnswers[notice]},
	}
	_, err := cp.ConfirmIntent(agreedUser, payload)
	assertServiceError(t, err, "conflict")
	assert.ErrorContains(t, err, "review the updated answers")
	require.Equal(t, current, readChange(t, cp), "a stale agreement must preserve the newer answer")

	payload.Answers[notice] = current.DraftAnswers[notice]
	confirmed, err := cp.ConfirmIntent(agreedUser, payload)
	require.NoError(t, err)
	assert.Equal(t, payload.Answers, confirmed.Answers)
}

// TestARevisionKeepsTheAnswersTheUserChose asks for another option and then
// takes the request back by choosing the draft's option again, so both
// recorded answers are ones the revision accepts. A revision made from the
// earlier request, which keeps that question but implements the option the
// user took back, is refused and changes nothing. A revision that rewords the
// other question is accepted and both answers carry over. A later revision
// that adds an option to one
// question leaves that question open and keeps the other answer.
func TestARevisionKeepsTheAnswersTheUserChose(t *testing.T) {
	t.Parallel()
	cp, _, card := answerFixture(t)
	payout, notice := card.Ambiguities[0].ID, card.Ambiguities[1].ID
	require.NoError(t, sendAnswers(cp, card.RequestRevision, map[string]string{payout: "Store credit"}))
	require.NoError(t, sendAnswers(cp, card.RequestRevision, map[string]string{payout: payoutDraft, notice: "Nobody"}))
	chosen := readChange(t, cp)
	require.Equal(t, map[string]string{payout: payoutDraft, notice: "Nobody"}, chosen.DraftAnswers)
	require.Nil(t, chosen.PendingAnswers)

	_, err := reviseAnswered(cp, card.RequestRevision, reviseQuestionEdit(payout, answerQuestions("Store credit")[0]))
	assertServiceError(t, err, "unprocessable")
	assert.ErrorContains(t, err, "invalid analysis: this revision keeps these questions but no longer accepts the answer the user chose on the page")
	assert.ErrorContains(t, err, `"`+payoutQuestion+`": "`+payoutDraft+`"`)
	assert.NotContains(t, err.Error(), noticeQuestion, "the answer the revision still accepts is not named")
	assert.Equal(t, chosen, readChange(t, cp), "a refused revision changes nothing")

	questions := answerQuestions(payoutDraft)
	questions[1].Question = "Who hears about the refund?"
	revised, err := reviseAnswered(cp, card.RequestRevision, reviseQuestionEdit(notice, questions[1]))
	require.NoError(t, err)
	assert.Equal(t, payout, revised.Ambiguities[0].ID)
	assert.Equal(t, notice, revised.Ambiguities[1].ID, "editing the question keeps its identity")
	assert.Equal(t, map[string]string{payout: payoutDraft, notice: "Nobody"}, revised.DraftAnswers)
	assert.Nil(t, revised.PendingAnswers)

	// The kept question gains an option the user never saw. The revision
	// still accepts their answer, so it is not refused, but the question
	// stays open for them to decide again.
	widened := answerQuestions(payoutDraft, "Gift card")
	again, err := reviseAnswered(cp, revised.RequestRevision, reviseQuestionEdit(payout, widened[0]))
	require.NoError(t, err)
	assert.Equal(t, payout, again.Ambiguities[0].ID)
	assert.Equal(t, map[string]string{notice: "Nobody"}, again.DraftAnswers)
	assert.Nil(t, again.PendingAnswers)
	require.Len(t, again.EarlierAnswerReviews, 1)
	assert.Equal(t, "new_options", again.EarlierAnswerReviews[0].Change)
	assert.Equal(t, payout, again.EarlierAnswerReviews[0].Previous.QuestionID)
	assert.Equal(t, payoutDraft, again.EarlierAnswerReviews[0].Previous.Answer)
}

// TestAnswersOnAConfirmedChangeCarryIntoItsProposal asks to change one answer
// of a confirmed change. The request waits on the confirmed revision, and a
// confirmed answer sent with it records nothing. Agreeing to the unchanged
// plan drops the request, which the user then makes again. Choosing the confirmed
// answer again takes the request back and is recorded, so a proposal that
// still implements the earlier request is refused. Asked again, the proposal
// that implements the answer starts with it and with the confirmed answer to
// the question it kept, reported on the proposal only. Answers are then
// recorded against the proposal, not the confirmed revision, and declining
// the proposal drops them.
func TestAnswersOnAConfirmedChangeCarryIntoItsProposal(t *testing.T) {
	t.Parallel()
	cp, _, card := answerFixture(t)
	payout, notice := card.Ambiguities[0].ID, card.Ambiguities[1].ID
	confirmed, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: card.RequestRevision,
		Answers: map[string]string{payout: payoutDraft, notice: "Nobody"}, Examples: card.Examples,
	})
	require.NoError(t, err)

	change := map[string]string{payout: "Store credit", notice: "Nobody"}
	require.NoError(t, sendAnswers(cp, confirmed.RequestRevision, change))
	waiting := readChange(t, cp)
	assert.Equal(t, map[string]string{payout: "Store credit"}, waiting.PendingAnswers)
	assert.Nil(t, waiting.DraftAnswers, "a confirmed answer is not recorded again")

	again, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: confirmed.RequestRevision,
		Answers: confirmed.Answers, Examples: confirmed.Examples,
	})
	require.NoError(t, err)
	assert.Equal(t, confirmed.RequestRevision, again.RequestRevision)
	assert.Nil(t, again.PendingAnswers, "agreeing to the unchanged plan takes the request back")
	assert.Nil(t, readChange(t, cp).PendingAnswers)
	require.NoError(t, sendAnswers(cp, confirmed.RequestRevision, change))

	require.NoError(t, sendAnswers(cp, confirmed.RequestRevision, map[string]string{payout: payoutDraft}))
	takenBack := readChange(t, cp)
	assert.Nil(t, takenBack.PendingAnswers)
	assert.Equal(t, map[string]string{payout: payoutDraft}, takenBack.DraftAnswers, "taking a request back is recorded")
	_, err = reviseAnswered(cp, confirmed.RequestRevision, reviseQuestionEdit(payout, answerQuestions("Store credit")[0]))
	assertServiceError(t, err, "unprocessable")
	assert.ErrorContains(t, err, "no longer accepts the answer the user chose on the page")
	assert.Nil(t, readChange(t, cp).ProposedRevision, "the refused revision proposed nothing")

	require.NoError(t, sendAnswers(cp, confirmed.RequestRevision, change))
	proposed, err := reviseAnswered(cp, confirmed.RequestRevision, reviseQuestionEdit(payout, answerQuestions("Store credit")[0]))
	require.NoError(t, err)
	require.NotNil(t, proposed.ProposedRevision)
	assert.Nil(t, proposed.PendingAnswers, "the revision in force reports no answers while a proposal waits")
	assert.Nil(t, proposed.DraftAnswers)
	assert.Equal(t, map[string]string{payout: "Store credit", notice: "Nobody"}, proposed.ProposedRevision.DraftAnswers)
	assert.Nil(t, proposed.ProposedRevision.PendingAnswers)

	assertServiceError(t, sendAnswers(cp, confirmed.RequestRevision, map[string]string{notice: "The customer"}), "conflict")
	require.NoError(t, sendAnswers(cp, proposed.ProposedRevision.RequestRevision, map[string]string{notice: "Someone else"}))
	onProposal := readChange(t, cp).ProposedRevision
	assert.Equal(t, map[string]string{payout: "Store credit"}, onProposal.DraftAnswers)
	assert.Equal(t, map[string]string{notice: "Someone else"}, onProposal.PendingAnswers)

	declined, err := cp.DeclineRevision(agreedUser, &genhighbay.DeclineRevisionPayload{
		ChangeID: "chg", RequestRevision: proposed.ProposedRevision.RequestRevision,
	})
	require.NoError(t, err)
	assert.Nil(t, declined.ProposedRevision)
	assert.Nil(t, declined.PendingAnswers, "the answers belonged to the declined proposal")
	assert.Nil(t, declined.DraftAnswers)
}

// TestRecordedAnswersSurviveANewControlPlane checks that chosen answers
// survive reopening, including after a revision rewords their question.
func TestRecordedAnswersSurviveANewControlPlane(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	opts := Options{CardsDir: dir, WorkspaceDir: realTempDir(t), Team: testTeamBinding()}
	first := newControlPlane(t, opts)
	card := saveProposedCardFixture(t, first, agreedOwner, "chg", "Refunds up to $50 are instant.",
		refundAnalysis("Refunds up to $50 are instant.", answerQuestions(payoutDraft)...))
	payout, notice := card.Ambiguities[0].ID, card.Ambiguities[1].ID
	answers := map[string]string{payout: "Store credit", notice: "Nobody"}
	require.NoError(t, sendAnswers(first, card.RequestRevision, answers))
	before := readChange(t, first)
	require.NoError(t, first.Close())

	reopened := newControlPlane(t, opts)
	assert.Equal(t, before, readChange(t, reopened))
	questions := answerQuestions("Store credit")
	questions[1].Question = "Who should hear about the refund?"
	revised, err := reviseAnswered(reopened, card.RequestRevision,
		reviseQuestionEdit(payout, questions[0]), reviseQuestionEdit(notice, questions[1]))
	require.NoError(t, err)
	require.NoError(t, reopened.Close())
	after := readChange(t, newControlPlane(t, opts))
	assert.Equal(t, revised.RequestRevision, after.RequestRevision)
	assert.Equal(t, notice, after.Ambiguities[1].ID)
	assert.Equal(t, questions[1].Question, after.Ambiguities[1].Question)
	assert.Equal(t, answers, after.DraftAnswers)
}

// TestViewsPageAsksBeforeDroppingAChosenQuestion checks that an omitted
// question with an earlier answer remains visible before Agreement.
func TestViewsPageAsksBeforeDroppingAChosenQuestion(t *testing.T) {
	t.Parallel()
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t), Team: testTeamBinding()}
	cp := newControlPlane(t, opts)
	card := saveProposedCardFixture(t, cp, agreedOwner, "chg", "Refunds up to $50 are instant.",
		refundAnalysis("Refunds up to $50 are instant.", answerQuestions(payoutDraft)...))
	payout, notice := card.Ambiguities[0].ID, card.Ambiguities[1].ID
	agreed, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Examples: card.Examples,
		Answers: map[string]string{payout: payoutDraft, notice: "Nobody"},
	})
	require.NoError(t, err)
	revised, err := reviseAnswered(cp, agreed.RequestRevision, removeQuestionEdit(notice))
	require.NoError(t, err)
	proposal := revised.ProposedRevision
	require.NotNil(t, proposal)
	assert.Equal(t, "Nobody", revised.Answers[notice])

	workspace, err := cp.GetWorkspace(agreedUser)
	require.NoError(t, err)
	var questions []*genhighbay.WorkspaceQuestion
	for _, entry := range workspace.Waiting {
		if question, ok := entry.Request.AsQuestion(); ok && question.ChangeID == card.ChangeID {
			questions = append(questions, question)
		}
	}
	if assert.Len(t, questions, 1) {
		assert.Equal(t, notice, questions[0].DecisionKey)
		assert.Equal(t, proposal.RequestRevision, questions[0].RequestRevision)
	}
	_, err = cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: proposal.RequestRevision, Examples: proposal.Examples,
		Answers: map[string]string{payout: payoutDraft},
	})
	assert.ErrorContains(t, err, "1 earlier agreement")
	assert.ErrorContains(t, err, "Needs you")

	page := startPageServer(t, cp)
	runPageScript(t, page, map[string]any{
		"change": card.ChangeID, "revision": proposal.RequestRevision, "decision": notice, "prompt": noticeQuestion,
	}, `
const search = "?" + new URLSearchParams({
  change: input.change, revision: input.revision, decision: input.decision,
});
const view = await openPage(origin, { search, link: input.link });
const remove = await until(() => view.$$("button").find((button) =>
  button.textContent.trim() === "Let this change drop it"), "the removed question offered no response");
expect(view.text(".decision-stepper h2") === input.prompt, "the removed question must be the heading");
expect(view.text(".decision-stepper").includes("You chose Nobody. This proposal drops this question."),
  "the removal should state the earlier answer without repeating the current change title");
expect(!view.$$("button").some((button) => ["Read agreed design", "Read your request"].includes(button.textContent.trim())),
  "the focused removal displayed unrelated reading controls");
remove.click();
const request = await until(() => view.sent("POST", "/changes/" + input.change + "/decisions/answers")
  .find((entry) => entry.status !== undefined), "the browser did not submit the response");
expect(request.status === 200, "the server did not accept the response: " + request.answer);
expect(request.body.request_revision === input.revision, "the response named a different proposal");
const submission = request.body.answers[0];
expect(submission.decision_key === input.decision && submission.answer.type === "resolve_removal" &&
  submission.answer.value.action === "remove", "the browser sent a different response");
view.close();
`)
	workspace, err = cp.GetWorkspace(agreedUser)
	require.NoError(t, err)
	for _, entry := range workspace.Waiting {
		question, ok := entry.Request.AsQuestion()
		assert.False(t, ok && question.DecisionKey == notice, "the answered question stayed in Needs you")
	}

	assignment, err := cp.TakeDesignUpdate(agreedGuide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, "revise_change", work.ApplyWith)
	payload := answerRevision(work.RequestRevision)
	payload.RevisionNote = "Apply the user's approval to remove the notification question."
	payload.DesignUpdateID = &work.UpdateID
	applied, err := testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, payload))
	require.NoError(t, err)
	require.NotNil(t, applied.ProposedRevision)
	assert.Empty(t, applied.ProposedRevision.EarlierAnswerReviews)
	require.NoError(t, cp.Close())

	reopened := newControlPlane(t, opts)
	current := readChange(t, reopened)
	require.NotNil(t, current.ProposedRevision)
	assert.Equal(t, applied.ProposedRevision.RequestRevision, current.ProposedRevision.RequestRevision)
	assert.Empty(t, current.ProposedRevision.EarlierAnswerReviews)
	assert.Equal(t, "Nobody", current.Answers[notice])
	confirmed, err := reopened.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: current.ProposedRevision.RequestRevision,
		Examples: current.ProposedRevision.Examples, Answers: map[string]string{payout: payoutDraft},
	})
	require.NoError(t, err)
	assert.NotContains(t, confirmed.Answers, notice)
}

// TestNormalizedAnswer checks how the page's text is recorded for a question
// whose options include one with surrounding spaces: text that equals an
// option apart from such spaces is that option, exactly as the card writes
// it, and any other text loses its surrounding spaces and nothing else.
func TestNormalizedAnswer(t *testing.T) {
	t.Parallel()
	q := &genhighbay.AmbiguityQuestion{Options: []string{"Any seller ", "Nobody"}}
	for _, tc := range []struct{ name, answer, want string }{
		{"an option as written", "Nobody", "Nobody"},
		{"an option written with spaces, typed without", "Any seller", "Any seller "},
		{"an option typed with other spaces", "\tAny seller\n", "Any seller "},
		{"text that differs from an option in case", " nobody ", "nobody"},
		{"the user's own text", "  Only verified sellers ", "Only verified sellers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, normalizedAnswer(q, tc.answer))
		})
	}
}

// TestQuestionEditsUseSavedIdentity covers additions and exact edit targets
// while a confirmed revision still owns an older question.
func TestQuestionEditsUseSavedIdentity(t *testing.T) {
	t.Parallel()
	const first, retired = "chg-ambiguity-01", "chg-ambiguity-02"
	q := &genhighbay.AmbiguityQuestion{ID: first, Question: "How are refunds handled?", Options: []string{"Card", "Cash"}}
	prior := &genhighbay.ChangeCard{ChangeID: "chg", Ambiguities: []*genhighbay.AmbiguityQuestion{q}}
	inForce := &genhighbay.ChangeCard{Ambiguities: []*genhighbay.AmbiguityQuestion{{ID: retired}}}
	reworded := &genhighbay.CP1AnalysisAmbiguity{Question: "How should we send a refund?", Options: q.Options}
	added := &genhighbay.CP1AnalysisAmbiguity{Question: q.Question, Options: q.Options}

	result, err := reviseAmbiguities(prior, inForce, nil, []*genhighbay.AmbiguityEdit{
		addQuestionEdit(added), reviseQuestionEdit(first, reworded),
	})
	require.NoError(t, err)
	require.Len(t, result, 2)
	assert.Equal(t, first, result[0].ID)
	assert.Equal(t, reworded.Question, result[0].Question)
	assert.Equal(t, "chg-ambiguity-03", result[1].ID)
	assert.Equal(t, added.Question, q.Question, "the saved prior question was not edited")

	_, err = reviseAmbiguities(prior, inForce, nil, []*genhighbay.AmbiguityEdit{removeQuestionEdit(retired)})
	assert.ErrorContains(t, err, "references unknown question")
	_, err = reviseAmbiguities(prior, inForce, nil, []*genhighbay.AmbiguityEdit{
		removeQuestionEdit(first), reviseQuestionEdit(first, reworded),
	})
	assert.ErrorContains(t, err, "repeats question")
}

// answerFixture saves an unconfirmed change "chg" with the two fixture
// questions, the first with an explanation, on a control plane whose team
// owner records what it is sent. It returns the control plane, that team
// owner, and the saved card.
func answerFixture(t *testing.T) (*ControlPlane, *teamServiceFixture, *genhighbay.ChangeCard) {
	t.Helper()
	team := &teamServiceFixture{}
	cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: agreedOwner, Service: team}})
	card := saveProposedCardFixture(t, cp, agreedOwner, "chg", "Refunds up to $50 are instant.",
		refundAnalysis("Refunds up to $50 are instant.", answerQuestions(payoutDraft)...))
	require.Equal(t, []string{"chg-ambiguity-01", "chg-ambiguity-02"}, []string{card.Ambiguities[0].ID, card.Ambiguities[1].ID})
	return cp, team, card
}

// answerQuestions returns the two fixture questions, the first naming
// payoutDraftOption as its draft option and offering extra beside its two
// listed options.
func answerQuestions(payoutDraftOption string, extra ...string) []*genhighbay.CP1AnalysisAmbiguity {
	explanation := "Card refunds take days to arrive; store credit is instant but can only be spent here."
	return []*genhighbay.CP1AnalysisAmbiguity{
		{
			Question: payoutQuestion, Options: append([]string{payoutDraft, "Store credit"}, extra...),
			DraftOption: &payoutDraftOption, Explanation: &explanation,
		},
		{Question: noticeQuestion, Options: []string{"The customer", "Nobody"}},
	}
}

// sendAnswers sends a revise_answers message for revision of "chg" as the
// change's owner.
func sendAnswers(cp *ControlPlane, revision string, answers map[string]string) error {
	_, err := cp.SendTeamMessage(agreedUser, &genhighbay.SendTeamMessagePayload{
		To: "guide", Text: "Please update the plan for my answers.",
		Context: genhighbay.NewTeamMessageSubjectReviseAnswers(&genhighbay.DraftAmbiguityAnswers{
			ChangeID: "chg", RequestRevision: revision, Answers: answers,
		}),
	})
	return err
}

// readChange reads "chg" as its owner.
func readChange(t *testing.T, cp *ControlPlane) *genhighbay.ChangeCard {
	t.Helper()
	card := mustGetChange(t, cp, agreedUser, "chg")
	return card
}

// reviseAnswered revises "chg" from revision with the given question edits,
// keeping its one example.
func reviseAnswered(
	cp *ControlPlane, revision string, edits ...*genhighbay.AmbiguityEdit,
) (*genhighbay.ChangeCard, error) {
	return testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, answerRevision(revision, edits...)))
}

// answerRevision prepares a revision of "chg" using its existing example.
func answerRevision(revision string, edits ...*genhighbay.AmbiguityEdit) *genhighbay.ReviseChangePayload {
	kept := "check_01"
	return &genhighbay.ReviseChangePayload{
		ChangeID: "chg", RequestRevision: revision, Prompt: "Refunds up to $50 are instant.",
		RevisionNote: "Implement the user's answers.",
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary: "Refunds up to $50 are instant.", QuestionEdits: nonNilSlice(edits),
			Examples: []*genhighbay.CP1RevisionAnalysisExample{{
				PriorID: &kept, Scenario: "Refund at the limit", InputSummary: "Order total $50.00",
				ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
			}},
			RemovedExampleIds:  []string{},
			PreservedBehaviors: []string{"Cross-tenant order lookups return 404 Not Found."},
		},
	}
}
