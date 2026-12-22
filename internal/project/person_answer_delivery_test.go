// These tests exercise reply publication and delivery through the project team.
package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type (
	// cancelAtStagedAnswer cancels the work read only once the next project
	// record exists on disk beside the record readers can open.
	cancelAtStagedAnswer struct {
		context.Context
		dir    string
		cancel context.CancelFunc
	}

	// secondReplyKey identifies the concurrent send at the accepted-operation seam.
	secondReplyKey struct{}
)

// TestPersonAnswerWaitsForPost proves that only confirmed delivery records
// an answer. A work read during a post never sees a provisional answer.
func TestPersonAnswerWaitsForPost(t *testing.T) {
	for _, outcome := range []struct {
		name          string
		err           error
		errorName     string
		appendedFirst bool
		posts         int
	}{
		{name: "confirmed"},
		{name: "refused", err: genchorus.MakeChannelClosed(errors.New("channel closed before posting")),
			errorName: "team_unavailable", posts: 1},
		// The fake records the intercepted call and the call that appends the one message.
		{name: "receipt lost", err: errors.New("Chorus reply receipt was lost"),
			errorName: "delivery_unknown", appendedFirst: true, posts: 2},
	} {
		t.Run(outcome.name, func(t *testing.T) {
			server, fakes, question := personAnswerFixture(t)
			fakes.chorus.interceptPosts(func(ctx context.Context, post *genchorus.PostMessagePayload) error {
				pending, err := server.PendingPersonAnswers(t.Context(), "guide-1")
				require.NoError(t, err)
				assert.Empty(t, pending)

				taken, err := server.TakePersonAnswers(t.Context(), "guide-1")
				require.NoError(t, err)
				assert.Empty(t, taken)
				if outcome.appendedFirst {
					fakes.chorus.interceptPosts(nil)
					_, err := fakes.chorus.PostMessage(ctx, post)
					require.NoError(t, err)
				}
				return outcome.err
			})

			_, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
				To: "team", Text: "Use $50 maximum.", ReplyTo: &question.Message.Seq,
			}, nil)
			taken, takeErr := server.TakePersonAnswers(t.Context(), "guide-1")
			require.NoError(t, takeErr)
			if outcome.err != nil {
				assert.Equal(t, outcome.errorName, serviceErrorName(t, err))
				assert.Empty(t, taken)
				require.Len(t, server.state.Record.PersonQuestions, 1)
				assert.Equal(t, personQuestionOpen, server.state.Record.PersonQuestions[0].State)
				assert.Len(t, fakes.chorus.posted(), outcome.posts)
				return
			}
			require.NoError(t, err)
			require.Len(t, taken, 1)
			assert.Equal(t, question.QuestionID, taken[0].QuestionID)
		})
	}
}

// TestCancelledAskKeepsEarlierAnswer proves that the accepted second
// question still reaches the person and the earlier answer survives reopen.
func TestCancelledAskKeepsEarlierAnswer(t *testing.T) {
	server, fakes, first := personAnswerFixture(t)
	_, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To: "team", Text: "Use $50 maximum.", ReplyTo: &first.Message.Seq,
	}, nil)
	require.NoError(t, err)

	caller, cancel := context.WithCancel(t.Context())
	defer cancel()
	fakes.chorus.interceptPosts(func(ctx context.Context, _ *genchorus.PostMessagePayload) error {
		cancel()
		assert.NoError(t, ctx.Err(), "the project owns the accepted post")
		return nil
	})
	second, err := server.AskPersonQuestion(caller, "guide", "guide-1", "And per week?", "", projectSubject())
	require.NoError(t, err)
	assert.Empty(t, second.Answers)
	assert.Len(t, fakes.chorus.posted(), 3)
	reopened, err := Open(server.state.Dir)
	require.NoError(t, err)
	require.Len(t, reopened.Record.PersonQuestions, 2)
	assert.Equal(t, second.QuestionID, reopened.Record.PersonQuestions[1].ID)
	assert.Equal(t, personQuestionOpen, reopened.Record.PersonQuestions[1].State)
	assert.Equal(t, second.Message.Seq, reopened.Record.PersonQuestions[1].Seq)

	answers, err := server.TakePersonAnswers(t.Context(), "guide-1")
	require.NoError(t, err)
	require.Len(t, answers, 1)
	assert.Equal(t, first.QuestionID, answers[0].QuestionID)
}

// TestCancelledDeliveryKeepsStagedAnswer cancels after staging and verifies
// that only the next live work read can commit removal of the answer.
func TestCancelledDeliveryKeepsStagedAnswer(t *testing.T) {
	server, _, first := personAnswerFixture(t)
	_, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To: "team", Text: "Use $50 maximum.", ReplyTo: &first.Message.Seq,
	}, nil)
	require.NoError(t, err)
	caller, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := cancelAtStagedAnswer{Context: caller, dir: server.state.Dir, cancel: cancel}
	answers, err := server.TakePersonAnswers(ctx, "guide-1")
	assert.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, answers)

	reopened, err := Open(server.state.Dir)
	require.NoError(t, err)
	require.Len(t, reopened.Record.PersonQuestions, 1)
	assert.Equal(t, personQuestionAnswered, reopened.Record.PersonQuestions[0].State)
	answers, err = server.TakePersonAnswers(t.Context(), "guide-1")
	require.NoError(t, err)
	require.Len(t, answers, 1)
	assert.Equal(t, first.QuestionID, answers[0].QuestionID)
	answers, err = server.TakePersonAnswers(t.Context(), "guide-1")
	require.NoError(t, err)
	assert.Empty(t, answers)
}

// TestCancelledWithdrawKeepsQuestions verifies that canceling at commit
// leaves both the withdrawn question and the answer the result would carry.
func TestCancelledWithdrawKeepsQuestions(t *testing.T) {
	server, _, first := personAnswerFixture(t)
	second, err := server.AskPersonQuestion(t.Context(), "guide", "guide-1", "And per week?", "", projectSubject())
	require.NoError(t, err)
	_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To: "team", Text: "Use $50 maximum.", ReplyTo: &first.Message.Seq,
	}, nil)
	require.NoError(t, err)

	caller, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := cancelAtStagedAnswer{Context: caller, dir: server.state.Dir, cancel: cancel}
	_, err = server.WithdrawPersonQuestion(ctx, "guide", "guide-1", second.QuestionID, "No longer needed.")
	assert.ErrorIs(t, err, context.Canceled)
	reopened, err := Open(server.state.Dir)
	require.NoError(t, err)
	require.Len(t, reopened.Record.PersonQuestions, 2)

	withdrawn, err := server.WithdrawPersonQuestion(t.Context(), "guide", "guide-1", second.QuestionID, "No longer needed.")
	require.NoError(t, err)
	require.Len(t, withdrawn.Answers, 1)
	assert.Equal(t, first.QuestionID, withdrawn.Answers[0].QuestionID)
}

// TestPostedPersonReplyReportsAnswerSaveFailure checks the two effects the
// browser needs to distinguish when the project file cannot be replaced.
func TestPostedPersonReplyReportsAnswerSaveFailure(t *testing.T) {
	server, fakes, question := personAnswerFixture(t)
	fakes.chorus.interceptPosts(func(context.Context, *genchorus.PostMessagePayload) error {
		path := filepath.Join(server.state.Dir, "project.json")
		require.NoError(t, os.Rename(path, path+".before-reply"))
		require.NoError(t, os.Mkdir(path, 0o700))
		return nil
	})
	_, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To: "team", Text: "Use $50 maximum.", ReplyTo: &question.Message.Seq,
		Attachments: []*genhighbay.TeamMessageAttachment{{
			Name: "limits.txt", MediaType: "text/plain", Data: []byte("Daily maximum is $50."),
		}},
	}, nil)
	var failure *genhighbay.UnrecordedPersonAnswer
	require.ErrorAs(t, err, &failure)
	assert.Equal(t, "answer_not_recorded", failure.Name)
	assert.Contains(t, failure.Message, "Your message was posted to Project channel")
	assert.Contains(t, failure.Message, "Highbay could not save it as the answer")
	require.NotNil(t, failure.PostedMessage)
	assert.Equal(t, question.Message.Channel, failure.PostedMessage.Target)
	assert.Equal(t, 2, failure.PostedMessage.Seq)
	assert.Equal(t, &question.Message.Seq, failure.PostedMessage.ReplyTo)
	assert.Len(t, fakes.chorus.posted(), 2)
	attachments := server.state.AttachmentsDir()
	entries, err := os.ReadDir(attachments)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	saved, err := os.ReadFile(filepath.Join(attachments, entries[0].Name()))
	require.NoError(t, err)
	assert.Equal(t, "Daily maximum is $50.", string(saved))
	pending, err := server.PendingPersonAnswers(t.Context(), "guide-1")
	require.NoError(t, err)
	assert.Empty(t, pending)
}

// TestConcurrentPersonRepliesPostOnce starts a second send while the first
// is waiting for Chorus, and verifies the second reply never reaches Chorus.
func TestConcurrentPersonRepliesPostOnce(t *testing.T) {
	server, fakes, question := personAnswerFixture(t)
	posting := make(chan struct{})
	release := make(chan struct{})
	fakes.chorus.interceptPosts(func(ctx context.Context, p *genchorus.PostMessagePayload) error {
		if p.Text == "@guide-1 First reply." {
			close(posting)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	secondStarted := make(chan struct{})
	server.team.withTimeout = func(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
		if ctx.Value(secondReplyKey{}) != nil {
			close(secondStarted)
		}
		return context.WithTimeout(ctx, timeout)
	}
	first := make(chan error, 1)
	second := make(chan error, 1)
	browser := userContext(server.state)
	go func() {
		_, err := server.SendMessage(browser, &genhighbay.SendTeamMessagePayload{
			To: "team", Text: "First reply.", ReplyTo: &question.Message.Seq,
		}, nil)
		first <- err
	}()
	<-posting
	go func() {
		_, err := server.SendMessage(context.WithValue(browser, secondReplyKey{}, true), &genhighbay.SendTeamMessagePayload{
			To: "team", Text: "Second reply.", ReplyTo: &question.Message.Seq,
		}, nil)
		second <- err
	}()
	<-secondStarted
	close(release)
	require.NoError(t, <-first)
	err := <-second
	assert.Equal(t, "conflict", serviceErrorName(t, err))
	assert.Contains(t, err.Error(), "already been answered")
	assert.Len(t, fakes.chorus.posted(), 2)
}

// personAnswerFixture opens one project with a saved question from its Architect.
func personAnswerFixture(t *testing.T) (*Server, *teamFakes, *genhighbay.AskPersonResult) {
	t.Helper()
	server, fakes := teamServer(t)
	_, err := registerTestAgent(server, "guide-1", "guide", t.TempDir())
	require.NoError(t, err)
	asked, err := server.AskPersonQuestion(t.Context(), "guide", "guide-1",
		"Which amount is allowed?", "", projectSubject())
	require.NoError(t, err)
	return server, fakes, asked
}

// Err triggers cancellation only after examining the actual staging file.
func (ctx cancelAtStagedAnswer) Err() error {
	files, err := filepath.Glob(filepath.Join(ctx.dir, ".write-*"))
	if err == nil && len(files) > 0 {
		ctx.cancel()
	}
	return ctx.Context.Err()
}
