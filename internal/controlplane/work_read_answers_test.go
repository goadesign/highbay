// These tests cover person answers riding every role's work read: the
// asking agent that waits in its work read receives the answer in that
// result (waiting outcome unchanged), each answer is delivered exactly
// once across the work reads and ask_person, and an arriving answer ends
// a waiting read early instead of at the bounded wait's end.
package controlplane

import (
	"errors"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fixturePersonAnswer builds one undelivered person answer for seeding.
func fixturePersonAnswer(questionID string, question string, answer string) *genhighbay.PersonQuestionAnswer {
	return &genhighbay.PersonQuestionAnswer{
		QuestionID: questionID, Question: question, Answer: answer,
		AnsweredAt: "2026-01-01T00:00:00Z",
	}
}

// seedPersonAnswers installs undelivered answers for one handle in the
// team fixture, mirroring answers the project owner holds for that agent.
func seedPersonAnswers(
	t *testing.T, cp *ControlPlane, handle string, answers ...*genhighbay.PersonQuestionAnswer,
) {
	t.Helper()
	fixture := cp.team.Service.(*teamServiceFixture)
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.personAnswers == nil {
		fixture.personAnswers = map[string][]*genhighbay.PersonQuestionAnswer{}
	}
	fixture.personAnswers[handle] = answers
}

// TestTesterWorkReadDeliversPersonAnswersOnce verifies the test writer's
// waiting read carries its undelivered answer and the next read carries
// none.
func TestTesterWorkReadDeliversPersonAnswersOnce(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	cp.assignmentWait = 300 * time.Millisecond
	tester := asCaller("alice@example.com", CallerTestWriter)
	seedPersonAnswers(t, cp, string(CallerTestWriter),
		fixturePersonAnswer("q-1", "Which queue?", "Use the refunds queue."))

	outcome, err := cp.GetTestWriterAssignment(tester)
	require.NoError(t, err)
	require.Len(t, outcome.Answers, 1)
	assert.Equal(t, "q-1", outcome.Answers[0].QuestionID)
	assert.Equal(t, "Which queue?", outcome.Answers[0].Question)
	assert.Equal(t, "Use the refunds queue.", outcome.Answers[0].Answer)

	outcome, err = cp.GetTestWriterAssignment(tester)
	require.NoError(t, err)
	assert.NotNil(t, outcome.Answers)
	assert.Empty(t, outcome.Answers, "each answer is delivered exactly once")
}

// TestTesterWaitingReadEndsWhenAnswerArrives verifies a waiting test
// writer read returns as soon as an answer arrives, well before the
// bounded wait ends, with the waiting outcome unchanged.
func TestTesterWaitingReadEndsWhenAnswerArrives(t *testing.T) {
	cp := newControlPlane(t, Options{})
	cp.assignmentWait = 3 * time.Second
	cp.assignmentPoll = 20 * time.Millisecond
	tester := asCaller("alice@example.com", CallerTestWriter)
	go func() {
		time.Sleep(150 * time.Millisecond)
		seedPersonAnswers(t, cp, string(CallerTestWriter),
			fixturePersonAnswer("q-1", "Which queue?", "Use the refunds queue."))
	}()

	start := time.Now()
	outcome, err := cp.GetTestWriterAssignment(tester)
	require.NoError(t, err)
	assert.Less(t, time.Since(start), 2*time.Second,
		"an arriving answer ends the wait instead of running to the bounded wait")
	require.Len(t, outcome.Answers, 1)
	assert.Equal(t, "Use the refunds queue.", outcome.Answers[0].Answer)
	kind := outcome.Work.Kind()
	assert.Contains(t,
		[]genhighbay.TestWriterWorkKind{genhighbay.TestWriterWorkKindWaiting, genhighbay.TestWriterWorkKindNoWork},
		kind, "the work outcome is unchanged by the arriving answer")
}

// TestBuilderWorkReadDeliversPersonAnswersOnce verifies the Builder's
// waiting read carries its undelivered answer exactly once.
func TestBuilderWorkReadDeliversPersonAnswersOnce(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	cp.assignmentWait = 300 * time.Millisecond
	builder := asCaller("alice@example.com", CallerBuilder)
	seedPersonAnswers(t, cp, string(CallerBuilder),
		fixturePersonAnswer("q-1", "Which schema?", "The v evolved schema."))

	outcome, err := cp.GetBuilderAssignment(builder)
	require.NoError(t, err)
	require.Len(t, outcome.Answers, 1)
	assert.Equal(t, "The v evolved schema.", outcome.Answers[0].Answer)

	outcome, err = cp.GetBuilderAssignment(builder)
	require.NoError(t, err)
	assert.NotNil(t, outcome.Answers)
	assert.Empty(t, outcome.Answers, "each answer is delivered exactly once")
}

// TestSkepticWorkReadDeliversPersonAnswersOnce verifies the Skeptic's
// no-work read carries its undelivered answer exactly once.
func TestSkepticWorkReadDeliversPersonAnswersOnce(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	cp.assignmentWait = 300 * time.Millisecond
	skeptic := asCaller("alice@example.com", CallerSkeptic)
	seedPersonAnswers(t, cp, string(CallerSkeptic),
		fixturePersonAnswer("q-1", "Replay or not?", "Replay the run."))

	outcome, err := cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	require.Len(t, outcome.Answers, 1)
	assert.Equal(t, "Replay the run.", outcome.Answers[0].Answer)

	outcome, err = cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	assert.NotNil(t, outcome.Answers)
	assert.Empty(t, outcome.Answers, "each answer is delivered exactly once")
}

// TestArchitectTakeDeliversPersonAnswersOnce verifies take_design_update
// carries the Architect's undelivered answer on its idle outcome and
// delivers it exactly once.
func TestArchitectTakeDeliversPersonAnswersOnce(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	card := confirmedChange(t, cp, "chg-answers")
	guide := asCaller("alice@example.com", CallerGuide)
	seedPersonAnswers(t, cp, string(CallerGuide),
		fixturePersonAnswer("q-1", "Which amount?", "Use $50 maximum."))

	assignment, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	_, idle := assignment.Work.AsIdle()
	require.True(t, idle, "no design update is unfinished in this fixture")
	require.Len(t, assignment.Answers, 1)
	assert.Equal(t, "Use $50 maximum.", assignment.Answers[0].Answer)

	assignment, err = cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	assert.NotNil(t, assignment.Answers)
	assert.Empty(t, assignment.Answers, "each answer is delivered exactly once")
}

// TestTesterReadServesVerdictWhenAnswerDeliveryFails verifies that a
// failed answers drain never unserves a Tester outcome whose serving
// already consumed the verdict: the read returns the verdict with an
// empty answers list, and the next read delivers the answer.
func TestTesterReadServesVerdictWhenAnswerDeliveryFails(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	cp.assignmentWait, cp.assignmentPoll = 400*time.Millisecond, 20*time.Millisecond
	card := buildableChange(t, cp, "chg")
	saved := saveAssignedBuildFixture(t, cp, card)
	writer := asCaller("alice@example.com", CallerTestWriter)

	require.Equal(t, genhighbay.TestWriterWorkKindAssigned,
		testWriterOutcome(t, cp, writer).Work.Kind())
	_, err := cp.DropBuild(asCaller("alice@example.com", CallerUser),
		&genhighbay.DropBuildPayload{ChangeID: card.ChangeID, StartedAt: verdictTime(saved.StartedAt)})
	require.NoError(t, err)

	seedPersonAnswers(t, cp, string(CallerTestWriter),
		fixturePersonAnswer("q-1", "Which queue?", "Use the refunds queue."))
	fixture := cp.team.Service.(*teamServiceFixture)
	fixture.mu.Lock()
	fixture.takeAnswersErr = errors.New("save failed")
	fixture.mu.Unlock()

	first := testWriterOutcome(t, cp, writer)
	assert.Equal(t, genhighbay.TestWriterWorkKindDropped, first.Work.Kind(),
		"the verdict is served even though answer delivery failed")
	assert.NotNil(t, first.Answers)
	assert.Empty(t, first.Answers, "a failed delivery returns no answers and deletes nothing")

	fixture.mu.Lock()
	fixture.takeAnswersErr = nil
	fixture.mu.Unlock()
	second := testWriterOutcome(t, cp, writer)
	assert.Equal(t, genhighbay.TestWriterWorkKindDropped, second.Work.Kind())
	require.Len(t, second.Answers, 1, "the next read delivers the answer")
	assert.Equal(t, "Use the refunds queue.", second.Answers[0].Answer)
}

// TestWorkReadDeliverySuppressesAskPersonAnswers verifies once-only
// delivery across delivery points: after a work read delivered the
// answer, the same agent's next ask_person carries no answers.
func TestWorkReadDeliverySuppressesAskPersonAnswers(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	cp.assignmentWait = 300 * time.Millisecond
	tester := asCaller("alice@example.com", CallerTestWriter)
	seedPersonAnswers(t, cp, string(CallerTestWriter),
		fixturePersonAnswer("q-1", "Which queue?", "Use the refunds queue."))

	outcome, err := cp.GetTestWriterAssignment(tester)
	require.NoError(t, err)
	require.Len(t, outcome.Answers, 1)

	result, err := cp.AskPerson(tester, &genhighbay.AskPersonPayload{Question: "And the priority?"})
	require.NoError(t, err)
	assert.Empty(t, result.Answers,
		"the work read already delivered the answer; ask_person must not deliver it again")
}
