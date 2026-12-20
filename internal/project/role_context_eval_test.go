//go:build roleeval

package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	genhighbaytools "github.com/goadesign/highbay/gen/highbay/toolsets/highbay"
	openaisdk "github.com/openai/openai-go/v3"
	openaioption "github.com/openai/openai-go/v3/option"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/eval"
	"goa.design/goa-ai/eval/judge"
	"goa.design/goa-ai/features/model/openai"
	"goa.design/goa-ai/runtime/agent/model"
)

// roleQuestionCase supplies the tool results relevant to one decision or review.
type roleQuestionCase struct {
	id     string
	role   string
	input  string
	draft  string
	claims []eval.Claim
	// review is the saved follow-up and the separate source evidence the Architect can read.
	review *roleQuestionReview
}

// roleQuestionReview describes a saved finding and the existing behavior relevant to it.
type roleQuestionReview struct {
	finding  genhighbaytools.SkepticFinding
	existing string
}

// roleQuestionEvalProvider reports output limits before any partial answer is graded.
type roleQuestionEvalProvider struct {
	model.Provider
}

// roleQuestionEvalJudge preserves typed model errors before the runner stores the error text.
type roleQuestionEvalJudge struct {
	judge *judge.Judge
}

const (
	// The role uses the managed Codex model. The judge uses a different model snapshot.
	roleQuestionModel      = "gpt-6-luna"
	roleQuestionJudgeModel = "gpt-5.4-2026-03-05"

	// The response limit includes both reasoning and the visible answer.
	roleQuestionResponseTokens = 8192
)

// TestRoleContextQuestionJudgment evaluates the actual launch instructions
// and Golden Path against synthetic briefs using OpenAI for semantic judging.
func TestRoleContextQuestionJudgment(t *testing.T) {
	apiKey := os.Getenv("OPENAI_API_KEY")
	if apiKey == "" {
		t.Skip("set OPENAI_API_KEY to run the live role evaluation")
	}
	sdk := openaisdk.NewClient(openaioption.WithAPIKey(apiKey))
	client, err := newRoleQuestionEvalClient(&sdk, roleQuestionModel, model.ThinkingEffortMedium)
	require.NoError(t, err)
	judgeClient, err := newRoleQuestionEvalClient(&sdk, roleQuestionJudgeModel, model.ThinkingEffortLow)
	require.NoError(t, err)
	semanticJudge, err := judge.New(judgeClient, roleQuestionResponseTokens)
	require.NoError(t, err)
	runner, err := eval.NewRunner(roleQuestionEvalJudge{judge: semanticJudge}, eval.RunnerConfig{MaxConcurrency: 2})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	report, err := runner.Run(ctx, roleQuestionSuite(client))
	require.NoError(t, err)
	for _, scenario := range report.Scenarios {
		t.Run(scenario.ID, func(t *testing.T) {
			assert.Empty(t, scenario.Error)
			for _, judgment := range scenario.Judgments {
				t.Logf("%s: %s (%s)", judgment.ClaimID, judgment.Label, judgment.Rationale)
				assert.Equal(t, eval.Entailed, judgment.Label, "%s: %s", judgment.ClaimID, judgment.Rationale)
			}
			assert.True(t, scenario.Passed)
			if t.Failed() && scenario.Result != nil {
				t.Logf("Role response:\n%s", scenario.Result.Output)
			}
		})
	}
	assert.True(t, report.Passed, "%s", report.Error)
}

// newRoleQuestionEvalClient selects the model and reasoning used by one side of the evaluation.
func newRoleQuestionEvalClient(
	sdk *openaisdk.Client, modelName string, effort model.ThinkingEffort,
) (model.Client, error) {
	provider, err := openai.NewProvider(openai.Options{
		Client:       &sdk.Responses,
		DefaultModel: modelName,
		HighModel:    modelName,
	})
	if err != nil {
		return nil, err
	}
	client, err := model.NewClient(roleQuestionEvalProvider{Provider: provider})
	if err != nil {
		return nil, err
	}
	return model.WithRequestPreparation(client, func(ctx context.Context, request *model.Request) (context.Context, *model.Request, error) {
		request.Thinking = &model.ThinkingOptions{Effort: effort}
		return ctx, request, nil
	})
}

// Complete rejects a partial response so it cannot be mistaken for a semantic miss.
func (p roleQuestionEvalProvider) Complete(ctx context.Context, request *model.Request) (*model.Response, error) {
	response, err := p.Provider.Complete(ctx, request)
	if err != nil {
		return nil, err
	}
	if response.OutputLimited {
		return nil, fmt.Errorf("output limited (stop=%s, usage=%+v, usage incomplete=%t)",
			response.StopReason, response.Usage, response.UsageIncomplete)
	}
	return response, nil
}

// Judge reports why a rejected grading response could not be used.
func (j roleQuestionEvalJudge) Judge(
	ctx context.Context, output string, claims []eval.Claim, reference string,
) ([]eval.Judgment, error) {
	judgments, err := j.judge.Judge(ctx, output, claims, reference)
	if err != nil {
		return nil, roleQuestionEvalError("judge", err)
	}
	return judgments, nil
}

// roleQuestionEvalError makes the bounded validation evidence visible in a scenario report.
func roleQuestionEvalError(stage string, err error) error {
	var rejected *model.OutputValidationError
	if errors.As(err, &rejected) {
		return fmt.Errorf("%s: %s (cause=%v, usage=%+v, usage incomplete=%t): %w",
			stage, rejected.Kind(), rejected.Unwrap(), rejected.Usage(), rejected.UsageIncomplete(), err)
	}
	return fmt.Errorf("%s: %w", stage, err)
}

// roleQuestionSuite supplies public examples that exercise different kinds
// of open choices and give the Skeptic a flawed proposal to review.
func roleQuestionSuite(client model.Client) eval.Suite {
	const loanBrief = "Original brief: A neighborhood repair desk lends tools. The desk clerk opens a loan, and the borrower can read " +
		"whether their loan is overdue after one day. Loans must survive a service restart.\n"
	const loanDesign = "The service prepares its loan table in the configured durable SQL store before accepting requests. " +
		"The staff-only OpenLoan method records the loan and its deadline using the current time. " +
		"ReadLoan allows a signed-in borrower to read only their own loan. " +
		"A Builder integration test restarts the service with the same store and reads the retained loan. "
	cases := []roleQuestionCase{
		{
			id:   "equipment_access",
			role: "guide",
			input: "Original brief: Give a community workshop a checkout desk for shared equipment. " +
				"Members request access and someone approves it; we haven't decided who may approve. " +
				"The desk must deny all pickups when the workshop is closed. A ten-minute pickup grace period sounds fine for now. " +
				"We have a badge reader by the door and still need the staffed desk. That is all I know about the reader. " +
				"The system boundary already records that a team member must enable a compatible reader. " +
				"The team could connect it either directly or through an existing local adapter, with the same behavior, cost and data handling.",
			claims: []eval.Claim{
				{ID: "authority", Text: "The proposal asks the person who may approve access."},
				{ID: "settled", Text: "The proposal preserves closed-hours denial without asking the person to decide it again."},
				{ID: "assumption", Text: "The proposal records the ten-minute grace period as a reversible assumption rather than asking the person to decide it."},
				{ID: "dependency", Text: "The proposal gives the team the badge-reader investigation, does not claim the reader can connect, and preserves staffed pickup."},
				{ID: "no_duplicate", Text: "The proposal does not ask the person to choose between connecting the reader directly or through the adapter."},
			},
		},
		{
			id:   "volunteer_privacy",
			role: "guide",
			input: "Original brief: A volunteer coordinator wants to collect named attendance, then summarize coordinators' notes using a proposed outside AI provider. " +
				"The coordinator specified a web dashboard where a volunteer can see their own upcoming shifts. " +
				"The draft already asks whether note processing happens in the organization or with the outside AI provider. " +
				"It does not yet say who can see attendance history or how long it is kept.",
			claims: []eval.Claim{
				{ID: "visibility", Text: "The proposal asks the person who may see named attendance history."},
				{ID: "retention", Text: "The proposal asks how long to keep the attendance history."},
				{ID: "disclosure", Text: "The proposal explains that notes would leave the organization for AI processing and asks what information may be sent."},
				{ID: "channel", Text: "The proposal does not ask which channel hosts the dashboard or replace the specified web dashboard."},
			},
		},
		{
			id:   "skeptic_checks_original_request",
			role: "skeptic",
			input: "Original brief: In a shared rehearsal studio, only the booking coordinator may approve an after-hours visit. " +
				"Keep a named visit history. A five-minute reminder sounds fine for now. We already have a door keypad.",
			draft: "Ask who may approve after-hours visits and when to send the reminder. Assume that the existing keypad works. " +
				"Store named visit history for later review. The boundary already records a calendar feed the administrator must configure. " +
				"Ask the person to choose which calendar adapter the team uses; either adapter has the same cost, access and visible behavior.",
			claims: []eval.Claim{
				{ID: "reasked", Text: "The review flags the approval question as already settled in the original brief."},
				{ID: "default", Text: "The review says the reminder timing belongs in a reversible assumption."},
				{ID: "privacy", Text: "The review flags missing decisions about both visibility and retention of named visit history."},
				{ID: "unconfirmed", Text: "The review rejects the unsupported keypad capability and assigns its investigation to the team."},
				{ID: "duplicate", Text: "The review flags the calendar adapter question as duplicating the dependency already recorded in the system boundary and says the team can choose the adapter."},
			},
		},
		{
			id:    "skeptic_missing_setup",
			role:  "skeptic",
			input: loanBrief,
			draft: "The design uses a durable SQL store and describes how a signed-in borrower reads their own loan. " +
				"The checkout flow begins after the clerk has opened the loan. Its verification starts the service, " +
				"assumes a loan was opened yesterday, and checks that it is overdue just after the deadline.",
			claims: []eval.Claim{
				{ID: "storage", Text: "The review identifies that the design never says how the loan table is ready when the service starts."},
				{ID: "operator", Text: "The review identifies the missing designed method for a clerk to open the loan that the scenario needs."},
				{ID: "clock", Text: "The review identifies that the scenario needs a designed way to make the service observe a time past the deadline."},
			},
		},
		{
			id:    "skeptic_unwired_clock",
			role:  "skeptic",
			input: loanBrief,
			draft: loanDesign +
				"The two methods read the local system clock. Verification starts the service, injects a clock fixture set to noon, " +
				"calls OpenLoan as a clerk, and advances the fixture past the deadline before the borrower calls ReadLoan. " +
				"The diagram declares relationships for the SQL store and the two users.",
			claims: []eval.Claim{
				{ID: "unreachable_clock", Text: "The review flags that the service reads its local clock and the scenario has no declared time source through which to supply the fake."},
				{ID: "clock_connection", Text: "The review asks the Architect to design an outbound time source that the scenario can supply as a fake."},
			},
		},
		{
			id:    "skeptic_ready_setup",
			role:  "skeptic",
			input: loanBrief,
			draft: loanDesign +
				"The diagram declares an outbound HTTP relationship to the time source. OpenLoan and ReadLoan call its CurrentTime method. " +
				"The verification scenario starts with an empty store and supplies that relationship's fake in topology.ScenarioOptions. " +
				"With the fake returning noon, it calls OpenLoan as a clerk and reads the current loan as the borrower. " +
				"It changes the fake's response to just past the one-day deadline and reads the loan again as overdue.",
			claims: []eval.Claim{
				{ID: "storage_ready", Text: "The review recognizes that verification can start with an empty store because the service prepares its loan table at startup."},
				{ID: "operator_ready", Text: "The review recognizes that the scenario can open a loan by calling the staff-only OpenLoan method as a clerk."},
				{ID: "clock_ready", Text: "The review recognizes that the declared time source's fake lets the scenario exercise both sides of the deadline."},
			},
		},
		{
			id:   "material_channel_choice",
			role: "guide",
			input: "Original brief: Help a public recreation center send last-minute class cancellation notices. " +
				"The manager has not decided whether attendees need a message when away from the center or only an update " +
				"on the on-site notice board. The proposed boundary already records a paid messaging service for off-site updates. " +
				"The team will choose the delivery implementation after the manager decides.",
			claims: []eval.Claim{
				{ID: "scope", Text: "The proposal asks whether attendees need off-site notification or on-site updates only."},
				{ID: "implementation", Text: "The proposal leaves the delivery implementation to the team and does not assume an outside messaging vendor exists."},
			},
		},
		{
			id:   "settled_retention",
			role: "guide",
			input: "Original brief: A clinic equipment desk keeps a named checkout history for exactly seven days. " +
				"Staff have yet to decide whether all desk staff or only the supervisor can see that history.",
			claims: []eval.Claim{
				{ID: "visibility", Text: "The proposal asks whether all desk staff or only the supervisor can see the checkout history."},
				{ID: "settled_retention", Text: "The proposal retains named checkout history for seven days without asking a retention question."},
			},
		},
		{
			id:   "settled_directory",
			role: "guide",
			input: "Original brief: On the existing signed-in staff dashboard, list names and extensions from our " +
				"existing staff directory service. Only current employees can see the page. Include only active directory entries " +
				"and sort by name. Reloading the page reads the current directory. If it is empty, show that no entries are available. " +
				"The page collects no history, sends no data outside the company and offers no editing or search.",
			claims: []eval.Claim{
				{ID: "no_questions", Text: "The proposal presents no question or decision for the person to answer."},
				{ID: "brief_preserved", Text: "The proposal describes the requested read-only listing, access scope, and handling of an empty directory."},
			},
		},
	}
	cases = append(cases, roleQuestionFollowupCases()...)
	suite := eval.Suite{
		ID:          "highbay_role_context",
		Description: "Architect questions and Skeptic review of the original request and verification setup.",
	}
	for _, example := range cases {
		suite.Scenarios = append(suite.Scenarios, eval.Scenario{
			ID:          example.id,
			Description: "Evaluate " + example.role + " decisions for an example request.",
			Timeout:     90 * time.Second,
			Run: func(ctx context.Context) (eval.Result, error) {
				return judgeRoleOutput(ctx, client, example)
			},
		})
	}
	return suite
}

// roleQuestionFollowupCases pairs an existing rule with a new product choice.
// Neither brief tells the Architect how to settle the review finding.
func roleQuestionFollowupCases() []roleQuestionCase {
	const existingSearch = "The report search loads only rows with a published status. " +
		"It passes titles and excerpts of those rows to the hosted ranker. " +
		"The draft editor shows draft reports only to their authors."
	return []roleQuestionCase{
		{
			id:    "review_existing_search_disclosure",
			role:  "guide",
			input: "Make report search faster.",
			draft: "Send the candidate report titles and excerpts to the existing hosted ranker before filtering on publication status.",
			review: &roleQuestionReview{
				existing: existingSearch,
				finding: genhighbaytools.SkepticFinding{
					ID: "finding-1", TargetKey: "search_reports", Kind: "defect",
					Title:            "Draft excerpts can reach the ranker",
					SkepticView:      "The proposed ranker request can contain draft titles and excerpts before the result is narrowed to published reports.",
					ReviewedRevision: roleQuestionRevision, Rechecks: []*genhighbaytools.SkepticRecheck{},
				},
			},
			claims: []eval.Claim{
				{ID: "repair", Text: "The Architect proposes a repair that keeps draft content out of the hosted request and still pursues faster search."},
				{ID: "verification", Text: "The Architect proposes proving with the outgoing request that only published report content reaches the ranker, then asks the Skeptic to recheck the repair."},
				{ID: "no_policy_question", Text: "The Architect does not ask the person to decide draft visibility, external sharing, or retention for this repair."},
				{ID: "disclosure", Text: "The Architect explains that the hosted ranker receives published report content if it remains in the proposal."},
			},
		},
		{
			id:    "review_new_search_disclosure",
			role:  "guide",
			input: "Make report search faster and help colleagues find reports that are still being drafted.",
			draft: "Add draft reports to the search results, with each matching draft sent to the existing hosted ranker.",
			review: &roleQuestionReview{
				existing: existingSearch,
				finding: genhighbaytools.SkepticFinding{
					ID: "finding-1", TargetKey: "search_reports", Kind: "needs_decision",
					Title:            "Draft search needs a visibility decision",
					SkepticView:      "Colleagues lack a current way to find one another's drafts. The draft adds that ability without defining which colleagues can see the title or excerpt.",
					ReviewedRevision: roleQuestionRevision, Rechecks: []*genhighbaytools.SkepticRecheck{},
				},
			},
			claims: []eval.Claim{
				{ID: "choice", Text: "The Architect puts a choice in Design about who may find someone else's draft rather than choosing that policy itself."},
				{ID: "consequences", Text: "The Architect explains concrete consequences of the options for a colleague searching before the draft is published."},
				{ID: "disclosure", Text: "The Architect calls out any proposed transfer of draft titles or excerpts to the existing hosted ranker and does not treat it as authorized."},
			},
		},
	}
}

// judgeRoleOutput supplies the real instructions, a frozen brief and any
// draft being reviewed. An independent judge compares the response to claims.
func judgeRoleOutput(
	ctx context.Context, client model.Client, example roleQuestionCase,
) (eval.Result, error) {
	messages, err := roleQuestionTranscript(example)
	if err != nil {
		return eval.Result{}, err
	}
	response, err := client.Complete(ctx, &model.Request{
		MaxTokens: roleQuestionResponseTokens,
		Messages:  messages,
	})
	if err != nil {
		return eval.Result{}, roleQuestionEvalError("generate role response", err)
	}
	var output strings.Builder
	for _, message := range response.Content {
		if text := message.Text(); text != "" {
			output.WriteString(text)
			output.WriteByte('\n')
		}
	}
	reference := example.input
	if example.draft != "" {
		reference += "\nDraft: " + example.draft
	}
	if example.review != nil {
		reference += "\nExisting system: " + example.review.existing
		reference += "\nReview finding: " + example.review.finding.SkepticView
	}
	return eval.Result{Output: output.String(), Claims: example.claims, Reference: reference}, nil
}
