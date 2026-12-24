// These tests cover the forwarding half of ask_person: the Architect
// supplies and Highbay validates the subject, every other role omits it
// and Highbay derives it, and withdrawal and dismissal forward to the
// team owner. The saved-record contract itself is owned by the project
// server's person-question tests.
package controlplane

import (
	"context"
	"errors"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
)

// personQuestionErrorName reads a Goa service error's name for one assertion.
func personQuestionErrorName(t *testing.T, err error) string {
	t.Helper()
	var serviceErr *goa.ServiceError
	require.ErrorAs(t, err, &serviceErr)
	return serviceErr.Name
}

// personQuestionChangeSubjectOf builds a change subject for one ask.
func personQuestionChangeSubjectOf(changeID string) *genhighbay.PersonQuestionSubject {
	return &genhighbay.PersonQuestionSubject{
		Subject: genhighbay.NewQuestionSubjectChangeID(genhighbay.QuestionSubjectBranchChangeID(changeID)),
	}
}

// personQuestionProjectSubjectOf builds the project subject for one ask.
func personQuestionProjectSubjectOf() *genhighbay.PersonQuestionSubject {
	return &genhighbay.PersonQuestionSubject{
		Subject: genhighbay.NewQuestionSubjectProject(&genhighbay.ProjectSubject{}),
	}
}

// askedChangeID reads the change a fixture-recorded ask was given, or
// empty when the subject is the project.
func askedChangeID(asked fixtureAskedQuestion) string {
	if asked.subject == nil {
		return ""
	}
	changeID, ok := asked.subject.Subject.AsChangeID()
	if !ok {
		return ""
	}
	return string(changeID)
}

// TestAskPersonGuideSubjectValidation verifies the Architect must supply
// a subject and that a named change must be a card or brief this caller
// owns; accepted asks reach the team owner with the supplied subject.
func TestAskPersonGuideSubjectValidation(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{}
	cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: "alice@example.com", Service: team}})
	card := saveCard(t, cp, nil)
	guide := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "guide-1", Kind: CallerGuide})

	_, err := cp.AskPerson(guide, &genhighbay.AskPersonPayload{Question: "Which amount?"})
	assert.Equal(t, "unprocessable", personQuestionErrorName(t, err), "the Architect must supply a subject")
	assert.Empty(t, team.asked)

	_, err = cp.AskPerson(guide, &genhighbay.AskPersonPayload{
		Question: "Which amount?", Subject: personQuestionChangeSubjectOf("chg-missing"),
	})
	assert.Equal(t, "not_found", personQuestionErrorName(t, err))
	assert.Empty(t, team.asked)

	result, err := cp.AskPerson(guide, &genhighbay.AskPersonPayload{
		Question: "Which amount?", Context: "  Branches differ today.  ",
		Subject: personQuestionChangeSubjectOf(card.ChangeID),
	})
	require.NoError(t, err)
	assert.Equal(t, card.ChangeID, askedChangeID(team.asked[0]))
	assert.Equal(t, "guide", team.asked[0].role)
	assert.Equal(t, "guide-1", team.asked[0].handle)
	assert.Equal(t, "Which amount?", team.asked[0].question)
	assert.Equal(t, "Branches differ today.", team.asked[0].context,
		"context reaches the team owner trimmed at the edge, beside the question")
	assert.Equal(t, "q-fixture-1", result.QuestionID)

	_, err = cp.AskPerson(guide, &genhighbay.AskPersonPayload{
		Question: "Anything else?", Subject: personQuestionProjectSubjectOf(),
	})
	require.NoError(t, err)
	assert.Equal(t, "", askedChangeID(team.asked[1]), "the project subject carries no change")
	assert.Empty(t, team.asked[1].context, "no context asked means an empty context, never an absent one")
}

// TestAskPersonDerivedSubjects verifies non-Architect roles must omit the
// subject: a supplied one is refused, and Highbay derives the open
// build's change for a Builder and the project when no build is open.
func TestAskPersonDerivedSubjects(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{}
	cp := newBuildControlPlane(t, Options{Team: &TeamBinding{Owner: "alice@example.com", Service: team}})
	builder := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder-1", Kind: CallerBuilder})

	_, err := cp.AskPerson(builder, &genhighbay.AskPersonPayload{
		Question: "Which amount?", Subject: personQuestionProjectSubjectOf(),
	})
	assert.Equal(t, "unprocessable", personQuestionErrorName(t, err), "only the Architect supplies a subject")
	assert.Empty(t, team.asked)

	_, err = cp.AskPerson(builder, &genhighbay.AskPersonPayload{Question: "Which amount?"})
	require.NoError(t, err)
	assert.Equal(t, "", askedChangeID(team.asked[0]), "with no open build the subject is the project")

	card := buildableChange(t, cp, "chg")
	require.NoError(t, cp.cards.saveOpenBuild(fixtureOpenBuild(t, cp, card, buildRolesBuilderOnly)))
	_, err = cp.AskPerson(builder, &genhighbay.AskPersonPayload{Question: "Which key signs it?"})
	require.NoError(t, err)
	assert.Equal(t, card.ChangeID, askedChangeID(team.asked[1]), "the open build's change is the subject")
}

// TestAskPersonSkepticSubjectIsOwedReview proves a Skeptic's derived
// subject names the change whose review it owes — here the unreported
// early-agreement review — from the same derivation assignmentGenerations
// uses to give the Skeptic work.
func TestAskPersonSkepticSubjectIsOwedReview(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: team}})
	guide := asCaller(studioOwner, CallerGuide)
	user := asCaller(studioOwner, CallerUser)
	design := baseStudioSystemEval()
	design.Decisions = nil
	op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("a", 32), "approval", design)
	proposal, err := proposeWithBriefFixture(t, cp, guide, "Require an unexpired rollback approval.", &genhighbay.ProposeChangePayload{
		ChangeID: "chg-early-agreement", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	agreed, err := confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
		ChangeID: proposal.ChangeID, RequestRevision: proposal.RequestRevision,
		Answers: map[string]string{}, Examples: proposal.Examples, WaiveSkeptic: true,
	})
	require.NoError(t, err)

	owed, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, owed.SkepticHasWork, "the same saved state gives the Skeptic work")

	skeptic := asCaller(studioOwner, CallerSkeptic)
	_, err = cp.AskPerson(skeptic, &genhighbay.AskPersonPayload{Question: "Which rollback window?"})
	require.NoError(t, err)
	require.Len(t, team.asked, 1)
	assert.Equal(t, agreed.ChangeID, askedChangeID(team.asked[0]),
		"the Skeptic's subject is the change whose review it owes")
}

// TestWithdrawQuestionForwardsAndPropagates verifies withdrawal reaches
// the team owner under the caller's identity and surfaces owner errors.
func TestWithdrawQuestionForwardsAndPropagates(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{}
	cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: "alice@example.com", Service: team}})
	builder := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder-1", Kind: CallerBuilder})

	result, err := cp.WithdrawQuestion(builder, &genhighbay.WithdrawQuestionPayload{
		QuestionID: "q-1", Reason: "Found it myself.",
	})
	require.NoError(t, err)
	assert.Equal(t, "q-1", result.QuestionID)

	team.withdrawQuestion = func(context.Context, string, string, string, string) (*genhighbay.WithdrawQuestionResult, error) {
		return nil, genhighbay.MakeNotFound(errors.New("unknown question_id for this agent"))
	}
	_, err = cp.WithdrawQuestion(builder, &genhighbay.WithdrawQuestionPayload{
		QuestionID: "q-unknown", Reason: "redo",
	})
	assert.Equal(t, "not_found", personQuestionErrorName(t, err))
}
