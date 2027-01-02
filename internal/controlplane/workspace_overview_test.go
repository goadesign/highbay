// These tests exercise the project facts used by the browser workspace.
package controlplane

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhttpclient "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/goadesign/highbay/internal/agentstate"
	"github.com/goadesign/highbay/internal/designeval"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
)

// TestWorkspaceReadIdentifiesReplacedDirectory checks that the generated
// client reports a replaced project folder and can read again after restoring it.
func TestWorkspaceReadIdentifiesReplacedDirectory(t *testing.T) {
	t.Parallel()
	parent := realTempDir(t)
	workspace := filepath.Join(parent, "checkout")
	original := filepath.Join(parent, "original")
	require.NoError(t, os.Mkdir(workspace, 0o700))
	const owner = "alice"
	cp := newControlPlane(t, Options{
		WorkspaceDir: workspace, ObserveWorkspace: ObserveLocalWorkspace,
		Team: &TeamBinding{Owner: owner, Service: &teamServiceFixture{}},
	})
	server := httptest.NewServer(NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
		return Principal{ID: owner, CallerID: "browser", Kind: CallerUser}, nil
	}))
	defer server.Close()
	transport := genhttpclient.NewClient("http", strings.TrimPrefix(server.URL, "http://"),
		server.Client(), goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	client := &genhighbay.Client{GetWorkspaceEndpoint: transport.GetWorkspace()}

	_, err := client.GetWorkspace(t.Context())
	require.NoError(t, err)
	require.NoError(t, os.Rename(workspace, original))
	require.NoError(t, os.Mkdir(workspace, 0o700))
	_, err = client.GetWorkspace(t.Context())
	var refusal *goa.ServiceError
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, "workspace_replaced", refusal.Name)

	require.NoError(t, os.Rename(workspace, filepath.Join(parent, "replacement")))
	require.NoError(t, os.Rename(original, workspace))
	_, err = client.GetWorkspace(t.Context())
	require.NoError(t, err)
}

// TestWorkspaceDeliversDistinctRequests reads the workspace over HTTP and
// checks the separate identities of questions, terminal prompts and messages.
func TestWorkspaceDeliversDistinctRequests(t *testing.T) {
	t.Parallel()
	const handle = "repair-0123456789abcdef01234567"
	prompt := &genhighbay.TerminalPrompt{
		Reason: "permission", Terminal: "attached", Title: new("Run the check?"),
		Message: new("The check uses <test>."), Since: new("2026-01-01T00:00:02Z"),
	}
	team := &TeamBinding{Owner: "alice", Service: &teamServiceFixture{
		observedWork: map[string]ObservedWorkspaceWork{handle: {Observation: agentstate.Observation{Prompt: prompt}}},
		snapshot: genhighbay.TeamSnapshot{Roles: []*genhighbay.TeamRoleState{
			{Role: "test_repair", Handle: handle, Availability: "connected", State: "needs_you", Attention: "permission", Assignment: "no_work", HasTerminal: true},
			{Role: "guide", Handle: "architect", Availability: "stopped", State: "error", Attention: "none", Assignment: "no_work"},
			{Role: "builder", Handle: "builder-idle", Availability: "connected", State: "unknown", Attention: "none", Assignment: "no_work", HasTerminal: true},
			{Role: "builder", Handle: "builder-settled", Availability: "stopped", State: "error", Attention: "none", Assignment: "no_work"},
			{Role: "test_writer", Handle: "tester-settled", Availability: "stopped", State: "error", Attention: "none", Assignment: "no_work"},
			{Role: "skeptic", Handle: "skeptic-settled", Availability: "stopped", State: "error", Attention: "none", Assignment: "no_work"},
		}},
		personQuestions: []*genhighbay.PersonQuestionRequest{
			{
				QuestionID: "q-amount", Role: "test_repair", Handle: handle,
				Subject:  &genhighbay.PersonQuestionSubject{Subject: genhighbay.NewQuestionSubjectProject(&genhighbay.ProjectSubject{})},
				Question: "Which amount is allowed?", AskedAt: "2026-01-01T00:00:00Z",
				Message: &genhighbay.TeamMessageRef{Channel: fixtureTeamChannel, Seq: 7, SentAtMs: 1700000000000},
			},
			{
				QuestionID: "q-account", Role: "test_repair", Handle: handle,
				Subject:  &genhighbay.PersonQuestionSubject{Subject: genhighbay.NewQuestionSubjectProject(&genhighbay.ProjectSubject{})},
				Question: "Which account owns the refund?", AskedAt: "2026-01-01T00:00:01Z",
				Message: &genhighbay.TeamMessageRef{Channel: fixtureTeamChannel, Seq: 8, SentAtMs: 1700000000000},
			},
		},
	}}
	cp := newControlPlane(t, Options{Team: team})
	saveBriefFixture(t, cp, team.Owner, "refunds", "Cap daily refunds.")
	guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: "architect", Kind: CallerGuide})
	proposal := mustPropose(t, cp, guide, "credits", "Record store credits.", refundAnalysis("Record store credits",
		&genhighbay.CP1AnalysisAmbiguity{Question: "Which credit limit applies?", Options: []string{"$50", "$100"}},
		&genhighbay.CP1AnalysisAmbiguity{Question: "Who approves extra credit?", Options: []string{"Manager", "Owner"}},
	))
	server := httptest.NewServer(NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
		return Principal{ID: team.Owner, CallerID: "browser", Kind: CallerUser}, nil
	}))
	defer server.Close()
	transport := genhttpclient.NewClient("http", strings.TrimPrefix(server.URL, "http://"),
		server.Client(), goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	client := &genhighbay.Client{GetWorkspaceEndpoint: transport.GetWorkspace()}
	workspace, err := client.GetWorkspace(t.Context())
	require.NoError(t, err)
	observed, ok := workspace.Team.Roles[0].AgentState.AsNeedsTerminalInput()
	require.True(t, ok)
	assert.Equal(t, handle, workspace.Team.Roles[0].Handle)
	assert.Equal(t, prompt, observed)
	for _, principal := range []Principal{
		{ID: team.Owner, CallerID: "architect", Kind: CallerGuide},
		{ID: "another-owner", CallerID: "browser", Kind: CallerUser},
	} {
		denied := NewHTTPHandler(cp, func(*http.Request) (Principal, error) { return principal, nil })
		response := httptest.NewRecorder()
		denied.ServeHTTP(response, httptest.NewRequest("GET", genhttpclient.GetWorkspaceHighbayPath(), nil))
		assert.Equal(t, http.StatusForbidden, response.Code)
		assert.NotContains(t, response.Body.String(), *prompt.Message)
	}
	require.Len(t, workspace.Waiting, 6, "each active request contributes one item")
	require.Len(t, proposal.Ambiguities, 2)
	assert.NotEqual(t, proposal.Ambiguities[0].ID, proposal.Ambiguities[1].ID)
	for i, ambiguity := range proposal.Ambiguities {
		question, ok := workspace.Waiting[i].Request.AsQuestion()
		require.True(t, ok)
		assert.Equal(t, proposal.ChangeID, question.ChangeID)
		assert.Equal(t, ambiguity.ID, question.DecisionKey)
	}
	request, ok := workspace.Waiting[2].Request.AsAgent()
	require.True(t, ok)
	assert.Equal(t, "test_repair", request.Role)
	assert.Equal(t, handle, request.Handle)
	assert.Equal(t, "permission", request.Kind)
	failed, ok := workspace.Waiting[3].Request.AsAgent()
	require.True(t, ok)
	assert.Equal(t, "error", failed.Kind)
	assert.Equal(t, "architect", failed.Handle)
	for i, seq := range []int{7, 8} {
		question, ok := workspace.Waiting[4+i].Request.AsPersonQuestion()
		require.True(t, ok)
		assert.Equal(t, handle, question.Handle)
		assert.Equal(t, &genhighbay.TeamMessageRef{Channel: fixtureTeamChannel, Seq: seq, SentAtMs: 1700000000000}, question.Message)
	}

	// The project status names the proposal's open questions ahead of the
	// failed Architect, the repair agent's permission request and its
	// questions to the owner.
	attention := func(msg string) string {
		t.Helper()
		status, err := cp.ProjectStatus(t.Context())
		require.NoError(t, err, msg)
		return status.Attention
	}
	assert.Equal(t, "Answer the proposal’s questions.", attention("open questions"))
	// Answers in the owner's own words wait on the Architect, so the
	// proposal asks nothing and the status names the repair agent's request.
	record := loadMetadataRecord(t, cp, proposal.ChangeID)
	record.answers = &answerDraft{baseRevision: proposal.RequestRevision, answers: map[string]string{
		proposal.Ambiguities[0].ID: "Whatever finance approves.",
		proposal.Ambiguities[1].ID: "Whoever finance names.",
	}}
	saveMetadataRecord(t, cp, record)
	assert.Equal(t, "The Test repair agent needs your attention.", attention("answers for the Architect"))
	// When the earlier design the proposal builds on cannot be read, Needs you
	// lists none of its questions, and the status still answers, so the
	// project can still be managed and stopped.
	record.answers = nil
	record.card.BasedOn = []*genhighbay.ChangeRevision{{ChangeID: "removed", RequestRevision: strings.Repeat("e", 64)}}
	record.systemEval = &designeval.SystemEvaluation{Outcome: designeval.OutcomeSucceeded}
	record.card.RequestRevision, err = computeCanonicalRevision(record.card, record.owner, record.designCommit)
	require.NoError(t, err)
	saveMetadataRecord(t, cp, record)
	unavailable, err := client.GetWorkspace(t.Context())
	require.NoError(t, err)
	assert.Empty(t, unavailable.Unreadable, "the card itself still reads")
	assert.True(t, slices.ContainsFunc(unavailable.Designing, func(row *genhighbay.WorkspaceChange) bool {
		return row.ChangeID == proposal.ChangeID
	}), "the proposal stays in Work")
	assert.Len(t, unavailable.Waiting, 4, "the agent requests and owner questions stay")
	for _, item := range unavailable.Waiting {
		_, isQuestion := item.Request.AsQuestion()
		assert.False(t, isQuestion)
	}
	assert.Equal(t, "The Test repair agent needs your attention.", attention("unreadable earlier design"))
}

// TestDismissPersonQuestionAdvancesWorkspaceVersionAndForwardsOwner checks that
// dismiss_person_question is CallerUser-only, forwards to the team owner, and
// immediately changes ChangeList.Version so wait_for_changes wakes sibling tabs.
func TestDismissPersonQuestionAdvancesWorkspaceVersionAndForwardsOwner(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{
		personQuestions: []*genhighbay.PersonQuestionRequest{{
			QuestionID: "q-dismiss-1", Role: "guide", Handle: "architect",
			Subject:  &genhighbay.PersonQuestionSubject{Subject: genhighbay.NewQuestionSubjectProject(&genhighbay.ProjectSubject{})},
			Question: "Should reminders include the due date?",
			AskedAt:  "2026-01-01T00:00:00Z",
			Message:  &genhighbay.TeamMessageRef{Channel: fixtureTeamChannel, Seq: 12, SentAtMs: 1700000012000},
		}},
	}
	cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: "alice", Service: team}})
	user := WithPrincipal(t.Context(), Principal{ID: "alice", CallerID: "browser", Kind: CallerUser})
	other := WithPrincipal(t.Context(), Principal{ID: "bob", CallerID: "browser", Kind: CallerUser})

	before, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, before.Waiting, 1)

	assert.False(t, OperationAllowed(CallerGuide, "dismiss_person_question"))
	assert.True(t, OperationAllowed(CallerUser, "dismiss_person_question"))
	require.Error(t, cp.DismissPersonQuestion(other, &genhighbay.DismissPersonQuestionPayload{QuestionID: "q-dismiss-1"}))
	require.Error(t, cp.DismissPersonQuestion(user, &genhighbay.DismissPersonQuestionPayload{QuestionID: ""}))

	require.NoError(t, cp.DismissPersonQuestion(user, &genhighbay.DismissPersonQuestionPayload{QuestionID: "q-dismiss-1"}))
	after, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, after.Waiting)
	assert.NotEqual(t, before.Version, after.Version, "silent dismissal must advance workspace version for wait_for_changes")
	assert.Equal(t, []string{"q-dismiss-1"}, team.dismissedIDs)
}

// TestWorkspaceDeliversOwedWorkerErrors verifies that errored assignment-bearing
// workers surface in Waiting when they still owe work, and one-off helper
// roles always surface when errored. Missing assignment evidence stays quiet.
func TestWorkspaceDeliversOwedWorkerErrors(t *testing.T) {
	t.Parallel()
	team := &TeamBinding{Owner: "alice", Service: &teamServiceFixture{
		snapshot: genhighbay.TeamSnapshot{Roles: []*genhighbay.TeamRoleState{
			{Role: "builder", Handle: "builder-unread", ServiceKey: new("billing"), Availability: "stopped", State: "error", Attention: "none", Assignment: "unread"},
			{Role: "test_writer", Handle: "tester-owed", Availability: "stopped", State: "error", Attention: "none", Assignment: "nothing_owed"},
			{Role: "skeptic", Handle: "skeptic-unknown", Availability: "stopped", State: "error", Attention: "none", Assignment: "unknown"},
			{Role: "test_repair", Handle: "repair-err", Availability: "stopped", State: "error", Attention: "none", Assignment: "no_work"},
			{Role: "legacy_cleanup", Handle: "cleanup-err", Availability: "stopped", State: "error", Attention: "none", Assignment: "no_work"},
			{Role: "builder", Handle: "builder-done", ServiceKey: new("orders"), Availability: "stopped", State: "error", Attention: "none", Assignment: "no_work"},
		}},
	}}
	cp := newControlPlane(t, Options{Team: team})
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: "browser", Kind: CallerUser})
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	var errored []string
	for _, item := range workspace.Waiting {
		req, ok := item.Request.AsAgent()
		require.True(t, ok)
		assert.Equal(t, "error", req.Kind)
		errored = append(errored, req.Handle)
	}
	assert.Equal(t, []string{"tester-owed", "repair-err", "cleanup-err"}, errored,
		"an unread Builder observation without an open build does not ask the owner to restart it")
}

// TestWorkspaceKeepsReadableChanges proves that a damaged card cannot hide
// another proposal, duplicate an accepted brief, or expose untrusted identity.
func TestWorkspaceKeepsReadableChanges(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{
		Roles: []*genhighbay.TeamRoleState{{
			Role: "builder", Handle: "builder", Availability: "connected", State: "needs_you", Attention: "permission", HasTerminal: true,
		}},
	}}
	cp := newControlPlane(t, Options{
		Team: &TeamBinding{Owner: "alice", Service: team},
	})
	cp.changesWait = 30 * time.Millisecond
	user := WithPrincipal(t.Context(), Principal{ID: "alice", CallerID: "browser", Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: "alice", CallerID: "guide", Kind: CallerGuide})
	readable := mustPropose(t, cp, guide, "refunds", "Cap refunds", refundAnalysis("Cap refunds",
		&genhighbay.CP1AnalysisAmbiguity{Question: "Which limit applies?", Options: []string{"$50", "$100"}},
	))
	owned := mustPropose(t, cp, guide, "credits", "Record credits", refundAnalysis("Record credits"))
	initial, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, initial.Waiting, 3, "one ready proposal, one unanswered question, and one agent request")
	assert.Equal(t, []*genhighbay.WorkspaceProposal{{
		ChangeID: owned.ChangeID, RequestRevision: owned.RequestRevision, Summary: owned.Summary,
	}}, initial.ReadyProposals, "the unanswered question keeps the other proposal out of agreement")
	listed, err := cp.ListChanges(guide)
	require.NoError(t, err)
	assert.Equal(t, listed.Version, initial.Version)
	assert.NotNil(t, listed.UnreadableChanges, "the field is present and empty when every record read")
	assert.Empty(t, listed.UnreadableChanges)

	path := cp.cards.path(owned.ChangeID)
	good, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte("{"), 0o600))
	partial, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, partial.Designing, 1)
	assert.Equal(t, readable.ChangeID, partial.Designing[0].ChangeID)
	require.Len(t, partial.Waiting, 2)
	assert.Empty(t, partial.ReadyProposals)
	var questions []*genhighbay.WorkspaceQuestion
	for _, item := range partial.Waiting {
		if question, ok := item.Request.AsQuestion(); ok {
			questions = append(questions, question)
		}
	}
	require.Len(t, questions, 1)
	assert.Equal(t, "Which limit applies?", questions[0].Prompt)
	assert.Equal(t, readable.RequestRevision, questions[0].RequestRevision)
	require.Len(t, partial.Unreadable, 1)
	assert.Equal(t, owned.ChangeID, derefStr(partial.Unreadable[0].ChangeID))
	assert.Equal(t, "Record credits", derefStr(partial.Unreadable[0].Summary))
	// One unreadable card does not refuse the list: the readable change
	// stays, the unreadable one is omitted (and named by GetWorkspace).
	partialList, err := cp.ListChanges(guide)
	require.NoError(t, err)
	require.Len(t, partialList.Changes, 1)
	assert.Equal(t, readable.ChangeID, partialList.Changes[0].ChangeID)
	require.Len(t, partialList.UnreadableChanges, 1, "the unreadable card is named instead of silently shortening the list")
	assert.Equal(t, owned.ChangeID, derefStr(partialList.UnreadableChanges[0].ChangeID))

	// A damaged file without an owner-proven brief contributes a warning and
	// changes the version even though the readable data did not change.
	orphan := cp.cards.path("untrusted identity")
	require.NoError(t, os.WriteFile(orphan, []byte(`{"card":{"change_id":"untrusted identity"}}`), 0o600))
	waited, err := cp.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: partial.Version})
	require.NoError(t, err)
	assert.NotEqual(t, partial.Version, waited.Version)
	withOrphan, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, waited.Version, withOrphan.Version)
	require.Len(t, withOrphan.Unreadable, 2)
	assert.Contains(t, withOrphan.Unreadable, &genhighbay.UnreadableWorkspaceChange{
		Subject: "request", Recovery: "reset_project",
	})
	nonOwner := WithPrincipal(t.Context(), Principal{ID: "bob", CallerID: "browser", Kind: CallerUser})
	_, err = cp.GetWorkspace(nonOwner)
	require.Error(t, err)

	require.NoError(t, os.Remove(orphan))
	require.NoError(t, os.WriteFile(path, good, 0o600))
	waited, err = cp.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: withOrphan.Version})
	require.NoError(t, err)
	assert.Equal(t, initial.Version, waited.Version, "repair wakes the browser and restores its readable state")
	repaired, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, repaired.Unreadable)
	assert.Equal(t, initial.Waiting, repaired.Waiting)
}

// TestWorkspaceOffersAnAnswerOnAnUnfinishedFlow reads the user's question,
// submits a draft option on that revision, and reads the saved result.
func TestWorkspaceOffersAnAnswerOnAnUnfinishedFlow(t *testing.T) {
	t.Parallel()
	const flow = "draft-retry"
	const decision = "retry-timing"
	const prompt = "When should a failed request retry?"
	const choice = "Retry tomorrow"
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}}})
	guide := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "guide", Kind: CallerGuide})
	user := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "browser", Kind: CallerUser})
	eval := baseStudioSystemEval()
	eval.Flows = append(eval.Flows, &genhighbay.StudioFlow{Key: flow, Title: "Retry a request", Story: "Delivery"})
	eval.Decisions = []*genhighbay.StudioDecision{{
		Key: decision, FlowKey: flow, Prompt: prompt,
		Options: []*genhighbay.StudioDecisionOption{{Label: choice, Draft: true}},
	}}
	op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("e", 32), "draft-retry-design", eval)
	card, err := proposeWithBriefFixture(t, cp, guide, "Retry failed deliveries.", &genhighbay.ProposeChangePayload{
		ChangeID: "retry-delivery", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)

	before, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.WorkspaceProposal{{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Summary: card.Summary,
	}}, before.ReadyProposals, "the unfinished flow's question must not prevent reviewing the proposal")
	require.Len(t, before.Waiting, 1, "Needs you asks for the answer before offering the proposal")
	question, ok := before.Waiting[0].Request.AsQuestion()
	require.True(t, ok, "the request must open the unanswered question")
	assert.Equal(t, &genhighbay.WorkspaceQuestion{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Summary: card.Summary,
		DecisionKey: decision, Prompt: prompt,
	}, question)
	_, err = cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: decision, Answer: genhighbay.NewDecisionChoiceSelectedOption(choice),
		}},
	})
	require.NoError(t, err)
	answer := readDecisionSnapshot(t, cp, user, card.ChangeID, card.RequestRevision)
	saved := findAnswerByKey(answer.DecisionAnswers, decision)
	require.NotNil(t, saved)
	assert.Equal(t, choice, saved.Answer)
	assert.Equal(t, decisionStatusDraft, saved.Status)

	after, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	for _, item := range after.Waiting {
		_, isQuestion := item.Request.AsQuestion()
		assert.False(t, isQuestion, "the Architect now owes work on the saved answer")
	}
}

// TestWorkspaceNamesTheSameLiveProposalAsGetChange pins the revision that
// lets the Design view apply workspace questions and a Change Card together.
func TestWorkspaceNamesTheSameLiveProposalAsGetChange(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, buildFixtureOptions(t, Options{}))
	user := asCaller(cp.team.Owner, CallerUser)

	original := saveProposedCardFixture(t, cp, cp.team.Owner, "receipts", "Email receipts", refundAnalysis("Email receipts"))
	blocked := saveProposedCardFixture(t, cp, cp.team.Owner, "credits", "Limit store credits", refundAnalysis("Limit store credits",
		&genhighbay.CP1AnalysisAmbiguity{
			Question: "Which limit applies to credits?", Options: []string{"$50", "$100"},
		},
	))
	built := buildableChange(t, cp, "refunds")
	saveAssignedBuildFixture(t, cp, built)
	update := proposeRevision(t, cp, built.ChangeID, built.RequestRevision, "Require approval for larger refunds")
	require.NotNil(t, update.ProposedRevision)

	agreed := buildableChange(t, cp, "notifications")
	discard := proposeRevision(t, cp, agreed.ChangeID, agreed.RequestRevision, "Send notices after a delay")
	require.NotNil(t, discard.ProposedRevision)
	_, err := cp.DeclineRevision(user, &genhighbay.DeclineRevisionPayload{
		ChangeID: agreed.ChangeID, RequestRevision: discard.ProposedRevision.RequestRevision,
	})
	require.NoError(t, err)

	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.OpenBuild)
	require.Equal(t, built.ChangeID, workspace.OpenBuild.ChangeID)
	for _, proposal := range workspace.ReadyProposals {
		assert.NotEqual(t, blocked.ChangeID, proposal.ChangeID, "an open question blocks agreement")
	}
	for _, tc := range []struct {
		name     string
		changeID string
		revision string
	}{
		{name: "before agreement", changeID: original.ChangeID, revision: original.RequestRevision},
		{name: "update during a build", changeID: built.ChangeID, revision: update.ProposedRevision.RequestRevision},
		{name: "blocked proposal", changeID: blocked.ChangeID, revision: blocked.RequestRevision},
		{name: "declined proposal", changeID: agreed.ChangeID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			card := mustGetChange(t, cp, user, tc.changeID)
			// The browser compares its workspace row with this exact revision.
			var revision string
			switch {
			case card.ProposedRevision != nil:
				revision = card.ProposedRevision.RequestRevision
			case card.Status == StatusNeedsConfirmation:
				revision = card.RequestRevision
			}
			require.Equal(t, tc.revision, revision)
			var rows []string
			for _, item := range workspace.Designing {
				if item.ChangeID == tc.changeID && item.State == "proposal" {
					require.NotNil(t, item.RequestRevision)
					rows = append(rows, *item.RequestRevision)
				}
			}
			if revision == "" {
				assert.Empty(t, rows)
				return
			}
			assert.Equal(t, []string{revision}, rows)
		})
	}
}

// TestWorkspaceKeepsTheMergedAgreementAndItsWaitingReplacement reports each
// revision where the owner can read it, even after rerunning the merged checks.
func TestWorkspaceKeepsTheMergedAgreementAndItsWaitingReplacement(t *testing.T) {
	t.Parallel()
	agreed := &genhighbay.ChangeCard{ChangeID: "refunds", RequestRevision: "agreed", Summary: "Cap refunds", Status: StatusConfirmed}
	proposal := &genhighbay.ChangeCard{ChangeID: "refunds", RequestRevision: "update", Summary: "Review larger refunds", Status: StatusNeedsConfirmation}
	landed := &genhighbay.MergedChange{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Summary: agreed.Summary,
		TargetID: "merged-target", RunID: "passed-run",
	}
	cp := newControlPlane(t, Options{})
	result := cp.workspaceOverview(t.Context(), &projectChanges{
		list: &genhighbay.ChangeList{}, workspaceTeam: WorkspaceTeam{Snapshot: &genhighbay.TeamSnapshot{}},
		records: []storedChangeCard{{card: agreed, proposed: &storedRevision{card: proposal}}},
		held: &genhighbay.StartedBuild{
			RequestRevision: agreed.RequestRevision,
			Taking:          genhighbay.NewBuildDispositionMerged(&genhighbay.BuildMerged{}),
		},
		heldID:        agreed.ChangeID,
		mergedChanges: []*genhighbay.MergedChange{landed},
	})
	assert.Equal(t, []*genhighbay.MergedChange{landed}, result.Merged)
	assert.Equal(t, []*genhighbay.WorkspaceChange{{
		ChangeID: proposal.ChangeID, Summary: proposal.Summary, State: "proposal",
		RequestRevision: new(proposal.RequestRevision), Actions: &genhighbay.BriefActions{Notice: "none"},
	}}, result.Designing)
}

// TestWorkspaceOrdersMergedByLanding shows a later landing first even when
// the change in that build was proposed before an earlier landing's change.
func TestWorkspaceOrdersMergedByLanding(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	guide := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, CallerID: "guide", Kind: CallerGuide})
	user := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, CallerID: "browser", Kind: CallerUser})
	older := mustPropose(t, cp, guide, "older", "Cap refunds.", refundAnalysis("Cap refunds."))
	newer := mustPropose(t, cp, guide, "newer", "Issue credits.", refundAnalysis("Issue credits."))
	for _, card := range []*genhighbay.ChangeCard{older, newer} {
		agreed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			Answers: map[string]string{}, Examples: card.Examples,
		})
		require.NoError(t, err)
		*card = *agreed
	}
	landing := func(number int, card *genhighbay.ChangeCard, digit string) finishedBuild {
		target := strings.Repeat(digit, 32)
		return finishedBuild{
			Number: number, ChangeID: card.ChangeID, StartedAt: time.Date(2026, 12, 11, number, 0, 0, 0, time.UTC),
			Merge: &buildMerge{TargetID: target, RunID: strings.Repeat(digit, 32)},
			Targets: []buildTarget{{
				ID: target, ProjectCommit: strings.Repeat("a", 40), DesignCommit: strings.Repeat("b", 40),
				Cause:      buildTargetAgreement,
				Agreements: []buildAgreement{{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}},
			}},
		}
	}
	save := func(finished ...finishedBuild) {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		require.NoError(t, cp.cards.saveProjectBuilds(projectBuilds{Finished: finished}))
	}
	first := landing(1, newer, "1")
	save(first)
	before, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, before.Merged, 1)
	assert.Equal(t, newer.ChangeID, before.Merged[0].ChangeID)

	last := landing(2, older, "2")
	save(first, last)
	after, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, after.Merged, 2)
	assert.Equal(t, older.ChangeID, after.Merged[0].ChangeID)
	assert.Equal(t, genhighbay.BuildTargetID(last.Merge.TargetID), after.Merged[0].TargetID)
	assert.Equal(t, newer.ChangeID, after.Merged[1].ChangeID)
	assert.Equal(t, genhighbay.BuildTargetID(first.Merge.TargetID), after.Merged[1].TargetID)
}

// TestWorkspaceReportsCardWithMissingOriginalBrief makes the damage visible
// through the workspace; the list omits the card instead of refusing every
// readable change.
func TestWorkspaceReportsCardWithMissingOriginalBrief(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	guide := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, CallerID: "guide", Kind: CallerGuide})
	user := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, CallerID: "browser", Kind: CallerUser})
	card := mustPropose(t, cp, guide, "refunds", "Cap refunds.", refundAnalysis("Cap refunds."))
	require.NoError(t, os.Remove(filepath.Join(cp.cards.dir, briefsDirectory, briefDirectoryName(card.ChangeID), briefManifest)))
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, view.Designing)
	require.Len(t, view.Unreadable, 1)
	assert.Equal(t, card.ChangeID, derefStr(view.Unreadable[0].ChangeID), "the workspace row names the same card list_changes names")
	list, err := cp.ListChanges(guide)
	require.NoError(t, err)
	assert.Empty(t, list.Changes, "the only card is unreadable, so the list is empty rather than refused")
	require.Len(t, list.UnreadableChanges, 1)
	assert.Equal(t, card.ChangeID, derefStr(list.UnreadableChanges[0].ChangeID))
	status, err := cp.ProjectStatus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, card.ChangeID, status.ChangeID, "the status still names the saved change")
	assert.Empty(t, status.Attention, "the workspace cannot open the proposal, so the status asks for no review")

	// A queued Design update makes the failed Architect owe work only on a
	// card the workspace shows. The unreadable card is saved last, so the
	// status still selects it and names its stage, but none of its steps.
	for _, tc := range []struct {
		name               string
		queuedOnUnreadable bool
		want               string
	}{
		{name: "update queued on the unreadable card", queuedOnUnreadable: true},
		{name: "update queued on a readable card", want: "The Architect session failed."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const owner = "alice"
			cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: owner, Service: &teamServiceFixture{
				snapshot: genhighbay.TeamSnapshot{Roles: []*genhighbay.TeamRoleState{
					{Role: "guide", Handle: "architect", Availability: "stopped", State: "error", Attention: "none", Assignment: "no_work"},
				}},
			}}})
			guide := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "architect", Kind: CallerGuide})
			user := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "browser", Kind: CallerUser})
			agree := func(changeID, words string, queued bool) *genhighbay.ChangeCard {
				card := mustPropose(t, cp, guide, changeID, words, refundAnalysis(words))
				agreed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
					ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
					Answers: map[string]string{}, Examples: card.Examples,
				})
				require.NoError(t, err)
				if queued {
					cp.mu.Lock()
					defer cp.mu.Unlock()
					record, found, err := cp.cards.load(changeID)
					require.NoError(t, err)
					require.True(t, found)
					record.designUpdates = []savedDesignUpdate{{
						RetryKey: "retry-upd-1",
						Item: genhighbay.DesignUpdate{
							UpdateID: "upd-1", Source: "document",
							Base: &genhighbay.DesignTextOrigin{
								From: genhighbay.NewDesignTextSourceUpdate(&genhighbay.DesignTextSourceBranchUpdate{UpdateID: "upd-0"}),
							},
							Input:  genhighbay.NewDesignUpdateEditUndo(&genhighbay.DesignUpdateEditBranchUndo{TargetUpdateID: "upd-0"}),
							Status: genhighbay.NewDesignUpdateStatePending(&genhighbay.DesignUpdatePending{}),
						},
					}}
					require.NoError(t, cp.cards.save(record))
				}
				return agreed
			}
			agree("refunds", "Cap refunds.", !tc.queuedOnUnreadable)
			unreadable := agree("credits", "Issue credits.", tc.queuedOnUnreadable)
			require.NoError(t, os.Remove(filepath.Join(cp.cards.dir, briefsDirectory, briefDirectoryName(unreadable.ChangeID), briefManifest)))

			view, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			require.Len(t, view.Unreadable, 1)
			assert.Equal(t, unreadable.ChangeID, derefStr(view.Unreadable[0].ChangeID))
			var recovery []string
			for _, item := range view.Waiting {
				if request, ok := item.Request.AsAgent(); ok && request.Role == "guide" {
					recovery = append(recovery, request.Kind)
				}
			}
			status, err := cp.ProjectStatus(t.Context())
			require.NoError(t, err)
			assert.Equal(t, unreadable.ChangeID, status.ChangeID, "the status selects the most recently saved card")
			assert.Equal(t, "build", status.Stage, "an unreadable card keeps its stage")
			if tc.want == "" {
				assert.Empty(t, recovery, "Needs you offers no Architect recovery")
			} else {
				assert.Equal(t, []string{"error"}, recovery, "Needs you offers the Architect's recovery")
			}
			assert.Equal(t, tc.want, status.Attention, "the status offers the recovery Needs you offers")
		})
	}
}

// TestWorkspaceKeepsOpenBuildReplacementProposalsInDesigning verifies that a
// newer proposed revision waiting beside an agreed change in the open build
// (primary or secondary) still appears in Designing with its exact
// request_revision, while agreed open-build changes without a replacement do not.
func TestWorkspaceKeepsOpenBuildReplacementProposalsInDesigning(t *testing.T) {
	t.Parallel()
	primaryAgreed := &genhighbay.ChangeCard{
		ChangeID: "refunds", RequestRevision: "rev-refunds-agreed",
		Summary: "Cap refunds", Status: StatusConfirmed,
	}
	primaryProposed := &genhighbay.ChangeCard{
		ChangeID: "refunds", RequestRevision: "rev-refunds-next",
		Summary: "Cap refunds with escalation", Status: StatusNeedsConfirmation,
	}
	secondaryAgreed := &genhighbay.ChangeCard{
		ChangeID: "credits", RequestRevision: "rev-credits-agreed",
		Summary: "Track store credits", Status: StatusConfirmed,
	}
	secondaryProposed := &genhighbay.ChangeCard{
		ChangeID: "credits", RequestRevision: "rev-credits-next",
		Summary: "Track expiring store credits", Status: StatusNeedsConfirmation,
	}
	steadyAgreed := &genhighbay.ChangeCard{
		ChangeID: "receipts", RequestRevision: "rev-receipts-agreed",
		Summary: "Email receipts", Status: StatusConfirmed,
	}
	open := &genhighbay.OpenBuildSummary{
		ChangeID:        primaryAgreed.ChangeID,
		RequestRevision: primaryAgreed.RequestRevision,
		StartedAt:       "2026-11-06T00:00:00Z",
	}
	target, _ := viewsBuildTargetFixture(open.ChangeID, open.RequestRevision, primaryAgreed.Summary, "main")
	cp := newControlPlane(t, Options{})
	result := cp.workspaceOverview(t.Context(), &projectChanges{
		list:          &genhighbay.ChangeList{OpenBuild: open},
		workspaceTeam: WorkspaceTeam{Snapshot: &genhighbay.TeamSnapshot{}},
		records: []storedChangeCard{
			{card: primaryAgreed, proposed: &storedRevision{card: primaryProposed}},
			{card: secondaryAgreed, proposed: &storedRevision{card: secondaryProposed}},
			{card: steadyAgreed},
		},
		briefSubmissions: briefSubmissionTimes{
			primaryAgreed.ChangeID:   time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC),
			secondaryAgreed.ChangeID: time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC),
			steadyAgreed.ChangeID:    time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC),
		},
		held:   &genhighbay.StartedBuild{RequestRevision: primaryAgreed.RequestRevision},
		heldID: primaryAgreed.ChangeID,
		target: target,
	})
	require.NotNil(t, result.OpenBuild)
	assert.Equal(t, primaryAgreed.ChangeID, result.OpenBuild.ChangeID)
	assert.Equal(t, []*genhighbay.WorkspaceChange{
		{
			ChangeID:        primaryProposed.ChangeID,
			Summary:         primaryProposed.Summary,
			State:           "proposal",
			RequestRevision: new(primaryProposed.RequestRevision),
			Actions:         &genhighbay.BriefActions{Notice: "none"},
		},
		{
			ChangeID:        secondaryProposed.ChangeID,
			Summary:         secondaryProposed.Summary,
			State:           "proposal",
			RequestRevision: new(secondaryProposed.RequestRevision),
			Actions:         &genhighbay.BriefActions{Notice: "none"},
		},
	}, result.Designing)
}

// TestWorkspaceKeepsReadableChangesWhenABriefIsDamaged proves that a corrupt
// or missing brief manifest cannot hide other saved work or expose brief text.
func TestWorkspaceKeepsReadableChangesWhenABriefIsDamaged(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	cp.changesWait = 30 * time.Millisecond
	owner := "alice@example.com"
	user := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "browser", Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "guide", Kind: CallerGuide})
	saved := mustPropose(t, cp, guide, "refunds", "Cap refunds", refundAnalysis("Cap refunds"))
	saveBriefFixture(t, cp, owner, "credits", "Keep track of credits")
	initial, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, initial.Designing, 2)

	manifest := filepath.Join(cp.cards.dir, briefsDirectory, briefDirectoryName("credits"), briefManifest)
	good, err := os.ReadFile(manifest)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifest, []byte("{"), 0o600))
	partial, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, partial.Designing, 1)
	assert.Equal(t, saved.ChangeID, partial.Designing[0].ChangeID)
	assert.Equal(t, []*genhighbay.UnreadableWorkspaceChange{{
		Subject: "request", Recovery: "new_request",
	}}, partial.Unreadable)
	assert.Equal(t, initial.Waiting, partial.Waiting)
	woke, err := cp.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: initial.Version})
	require.NoError(t, err)
	assert.Equal(t, partial.Version, woke.Version)
	assert.NotEqual(t, initial.Version, woke.Version)
	// The damaged brief's pending change is omitted from the list rather
	// than refusing the readable card.
	partialList, err := cp.ListChanges(guide)
	require.NoError(t, err)
	require.Len(t, partialList.Changes, 1)
	assert.Equal(t, saved.ChangeID, partialList.Changes[0].ChangeID)
	require.Len(t, partialList.UnreadableChanges, 1, "the unreadable pending brief is named so the short list does not look complete")
	assert.Nil(t, partialList.UnreadableChanges[0].ChangeID, "no brief could be read to establish the change ID")

	require.NoError(t, os.Remove(manifest))
	missing, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, partial.Unreadable, missing.Unreadable)
	assert.Equal(t, partial.Version, missing.Version)
	require.NoError(t, os.WriteFile(manifest, good, 0o600))
	woke, err = cp.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: missing.Version})
	require.NoError(t, err)
	assert.Equal(t, initial.Version, woke.Version)
}

// TestWorkspaceServiceStartupRequests covers which saved startup states add
// one request for the current build target and which add none.
func TestWorkspaceServiceStartupRequests(t *testing.T) {
	t.Parallel()
	const id genhighbay.BuildTargetID = "11111111111111111111111111111111"
	update := &genhighbay.ServiceStartupStatus{
		Progress: genhighbay.NewServiceStartupProgressUpdateReview(&genhighbay.ServiceStartupUpdateReview{}),
	}
	currentFailure := &genhighbay.BuildVerificationProgress{
		LatestAttempt: &genhighbay.VerificationAttempt{
			InputsCurrent: true, StartupFailure: &genhighbay.VerificationStartupFailure{Resource: "shop"},
		},
	}
	staleFailure := &genhighbay.BuildVerificationProgress{
		LatestAttempt: &genhighbay.VerificationAttempt{StartupFailure: &genhighbay.VerificationStartupFailure{Resource: "shop"}},
	}
	tests := []struct {
		name         string
		phase        string
		paused       bool
		startup      *genhighbay.ServiceStartupStatus
		verification *genhighbay.BuildVerificationProgress
		action       string
	}{
		{name: "update review takes precedence", phase: "verification_blocked", startup: update, verification: currentFailure, action: "review"},
		{name: "review on a paused build", phase: "verification_blocked", startup: update, paused: true},
		{name: "current startup failure", phase: "verification_blocked", verification: currentFailure, action: "retry"},
		{name: "startup failure on a paused build", phase: "verification_blocked", verification: currentFailure, paused: true},
		{name: "stale startup failure", phase: "verification_blocked", verification: staleFailure},
		{name: "current startup failure while verifying", phase: "verifying", verification: currentFailure},
		{
			name:  "verification blocked for a different reason",
			phase: "verification_blocked",
			verification: &genhighbay.BuildVerificationProgress{
				LatestAttempt: &genhighbay.VerificationAttempt{InputsCurrent: true},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			overview := &genhighbay.WorkspaceOverview{}
			state := &projectChanges{
				held: &genhighbay.StartedBuild{},
				target: &genhighbay.BuildTargetProgress{
					Target:         &genhighbay.BuildTarget{ID: id},
					Phase:          tc.phase,
					Paused:         tc.paused,
					ServiceStartup: tc.startup,
					Verification:   tc.verification,
				},
			}
			addWorkspaceBuild(overview, "Cap refunds", &genhighbay.OpenBuildSummary{ChangeID: "refunds"}, state)
			if tc.action == "" {
				assert.Empty(t, overview.Waiting)
				return
			}
			require.Len(t, overview.Waiting, 1)
			startup, ok := overview.Waiting[0].Request.AsServiceStartup()
			require.True(t, ok)
			assert.Equal(t, &genhighbay.WorkspaceServiceStartup{TargetID: id, Action: tc.action}, startup)
		})
	}
}

// TestWorkspaceVerdictNamesTheOpenBuild verifies the identity the workspace
// exposes when a build is ready for review, including after a newer agreement.
func TestWorkspaceVerdictNamesTheOpenBuild(t *testing.T) {
	t.Parallel()
	overview := &genhighbay.WorkspaceOverview{}
	row := &genhighbay.WorkspaceChange{ChangeID: "refunds", Summary: "Cap refunds"}
	open := &genhighbay.OpenBuildSummary{
		ChangeID: row.ChangeID, RequestRevision: "agreed-revision", StartedAt: "2026-11-06T00:00:00Z",
	}
	target, _ := viewsBuildTargetFixture(open.ChangeID, open.RequestRevision, row.Summary, "main")
	held := &genhighbay.StartedBuild{
		InForce: true,
		Taking:  genhighbay.NewBuildDispositionPassed(&genhighbay.BuildPassed{RunID: "passed-run"}),
		Slices:  []*genhighbay.BuilderSliceProgress{{State: "checked"}, {State: "active"}},
	}
	state := &projectChanges{held: held, target: target}
	addWorkspaceBuild(overview, row.Summary, open, state)
	require.Len(t, overview.Waiting, 1)
	verdict, ok := overview.Waiting[0].Request.AsVerdict()
	require.True(t, ok)
	assert.Equal(t, open.RequestRevision, verdict.RequestRevision)
	assert.Equal(t, open.StartedAt, verdict.StartedAt)
	assert.Equal(t, "passed-run", verdict.RunID)
	require.NotNil(t, overview.OpenBuild.CheckedSlices)
	require.NotNil(t, overview.OpenBuild.TotalSlices)
	assert.Equal(t, 1, *overview.OpenBuild.CheckedSlices)
	assert.Equal(t, 2, *overview.OpenBuild.TotalSlices)
	assert.Nil(t, overview.TargetBranch, "the build can be reviewed without a checked-out target")

	held.InForce = false
	overview.Waiting = nil
	addWorkspaceBuild(overview, row.Summary, open, state)
	require.Len(t, overview.Waiting, 1, "the target can finish with its held agreement")
}

// TestWorkspaceHasCurrentDesign verifies that GetWorkspace derives
// has_current_design from merged changes or a committed Golden Path design
// that already has services.
func TestWorkspaceHasCurrentDesign(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cp := newControlPlane(t, Options{
		WorkspaceDir:     dir,
		ObserveWorkspace: ObserveLocalWorkspace,
		Team:             &TeamBinding{Owner: "alice", Service: &teamServiceFixture{}},
	})
	user := WithPrincipal(t.Context(), Principal{ID: "alice", CallerID: "browser", Kind: CallerUser})

	// Non-git workspace has no committed current design.
	ws, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.False(t, ws.HasCurrentDesign)

	// Unborn Git repository has no committed current design.
	runGitForTest(t, dir, "init", "-b", "main")
	runGitForTest(t, dir, "config", "user.email", "test@example.com")
	runGitForTest(t, dir, "config", "user.name", "Test")
	ws, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.False(t, ws.HasCurrentDesign)

	writeAndCommit := func(files map[string]string, remove []string, msg string) {
		t.Helper()
		for _, rel := range remove {
			require.NoError(t, os.Remove(filepath.Join(dir, rel)))
		}
		for rel, body := range files {
			full := filepath.Join(dir, rel)
			require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
			require.NoError(t, os.WriteFile(full, []byte(body), 0o644))
		}
		runGitForTest(t, dir, "add", "-A")
		runGitForTest(t, dir, "commit", "-m", msg)
	}

	// Ordinary Go repo with docs/design/notes.md and a plain non-Goa design/ package stays false.
	writeAndCommit(map[string]string{
		"go.mod":                 "module example.com/shop\n\ngo 1.24\n",
		"cmd/shop/main.go":       "package main\nfunc main() {}\n",
		"docs/design/notes.md":   "# Architecture notes\n",
		"design/types.go":        "package design\ntype Note struct{}\n",
		"services/catalog/db.go": "package catalog\n",
	}, nil, "plain go repo with docs and plain design package")
	plainWS, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.False(t, plainWS.HasCurrentDesign, "ordinary Go repos with docs/design or plain design packages must stay false")

	// Off-path Goa repo (top-level Goa design without Golden Path services/*/design) stays false.
	writeAndCommit(map[string]string{
		"go.mod": "module example.com/shop\n\ngo 1.24\n\nrequire goa.design/goa/v3 v3.20.0\n",
		"design/design.go": `package design

import . "goa.design/goa/v3/dsl"

var _ = API("shop", func() {})
`,
	}, []string{"design/types.go"}, "off-path goa repo")
	offPathWS, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.False(t, offPathWS.HasCurrentDesign, "off-path Goa repo without Golden Path service designs must stay false")

	writeAndCommit(nil, []string{"cmd/shop/main.go", "services/catalog/db.go"}, "retain only the API design")
	starterWS, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, starterWS.Adoption)
	assert.Equal(t, "goa_golden_path", starterWS.Adoption.Repository.Class)
	assert.False(t, starterWS.HasCurrentDesign, "a committed API with no services has no tab")

	// Committed service design makes Current design available.
	writeAndCommit(map[string]string{
		"services/catalog/design/design.go": `package design

import . "goa.design/goa/v3/dsl"

var _ = Service("catalog", func() {
	Method("list", func() {})
})
`,
	}, nil, "add golden path service design")
	goldenWS, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.True(t, goldenWS.HasCurrentDesign, "committed Goa Golden Path repository enables Current design")
	assert.NotEqual(t, offPathWS.Version, goldenWS.Version, "workspace version must change when Golden Path design lands")

	// Removing the Golden Path service design flips has_current_design back to false and advances version.
	writeAndCommit(nil, []string{"services/catalog/design/design.go"}, "remove golden path service design")
	clearedWS, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.False(t, clearedWS.HasCurrentDesign, "removing Golden Path service design disables Current design")
	assert.NotEqual(t, goldenWS.Version, clearedWS.Version, "workspace version must change when Golden Path design is removed")
}
