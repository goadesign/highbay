//go:build roleeval

package project

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	genhighbaytools "github.com/goadesign/highbay/gen/highbay/toolsets/highbay"
	"github.com/goadesign/highbay/internal/goldenpath"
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
	claims []eval.Claim
}

// roleQuestionModel pins the snapshot used for role responses and their semantic judge.
const roleQuestionModel = "gpt-5.4-2026-03-05"

// TestRoleContextQuestionJudgment evaluates the actual launch instructions
// and Golden Path against synthetic briefs using OpenAI for semantic judging.
func TestRoleContextQuestionJudgment(t *testing.T) {
	apiKey := os.Getenv("OPENAI_API_KEY")
	if apiKey == "" {
		t.Skip("set OPENAI_API_KEY to run the live role evaluation")
	}
	sdk := openaisdk.NewClient(openaioption.WithAPIKey(apiKey))
	client, err := openai.New(openai.Options{
		Client:       &sdk.Responses,
		DefaultModel: roleQuestionModel,
		HighModel:    roleQuestionModel,
	})
	require.NoError(t, err)
	semanticJudge, err := judge.New(client, 4096)
	require.NoError(t, err)
	runner, err := eval.NewRunner(semanticJudge, eval.RunnerConfig{MaxConcurrency: 2})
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

// roleQuestionSuite supplies public examples that exercise different kinds
// of open choices and give the Skeptic a flawed proposal to review.
func roleQuestionSuite(client model.Client) eval.Suite {
	const loanBrief = "Original brief: A neighborhood repair desk lends tools. The desk clerk opens a loan, and the borrower can read " +
		"whether their loan is overdue after one day. Loans must survive a service restart.\n"
	const loanDesign = "Draft: The service prepares its loan table in the configured durable SQL store before accepting requests. " +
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
				"Keep a named visit history. A five-minute reminder sounds fine for now. We already have a door keypad.\n" +
				"Draft: Ask who may approve after-hours visits and when to send the reminder. Assume that the existing keypad works. " +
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
			id:   "skeptic_missing_setup",
			role: "skeptic",
			input: loanBrief +
				"Draft: The design uses a durable SQL store and describes how a signed-in borrower reads their own loan. " +
				"The checkout flow begins after the clerk has opened the loan. Its verification starts the service, " +
				"assumes a loan was opened yesterday, and checks that it is overdue just after the deadline.",
			claims: []eval.Claim{
				{ID: "storage", Text: "The review identifies that the design never says how the loan table is ready when the service starts."},
				{ID: "operator", Text: "The review identifies the missing designed method for a clerk to open the loan that the scenario needs."},
				{ID: "clock", Text: "The review identifies that the scenario needs a designed way to make the service observe a time past the deadline."},
			},
		},
		{
			id:   "skeptic_unwired_clock",
			role: "skeptic",
			input: loanBrief + loanDesign +
				"The two methods read the local system clock. Verification starts the service, injects a clock fixture set to noon, " +
				"calls OpenLoan as a clerk, and advances the fixture past the deadline before the borrower calls ReadLoan. " +
				"The diagram declares relationships for the SQL store and the two users.",
			claims: []eval.Claim{
				{ID: "unreachable_clock", Text: "The review flags that the service reads its local clock and the scenario has no declared time source through which to supply the fake."},
				{ID: "clock_connection", Text: "The review asks the Architect to design an outbound time source that the scenario can supply as a fake."},
			},
		},
		{
			id:   "skeptic_ready_setup",
			role: "skeptic",
			input: loanBrief + loanDesign +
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
	var architectInputs strings.Builder
	for _, spec := range genhighbaytools.Specs() {
		switch spec.Name {
		case genhighbaytools.ProposeChange, genhighbaytools.ReviseChange:
			fmt.Fprintf(&architectInputs, "\n\n%s: %s\nInput schema: %s", spec.Name, spec.Description, spec.Payload.Schema)
		}
	}
	suite := eval.Suite{
		ID:          "highbay_role_context",
		Description: "Architect questions and Skeptic review of the original request and verification setup.",
	}
	for _, example := range cases {
		instructions := roleInstructions(example.role) + "\n\n" + goldenpath.ResourceMarkdown()
		if example.role == "guide" {
			instructions += architectInputs.String()
		}
		suite.Scenarios = append(suite.Scenarios, eval.Scenario{
			ID:          example.id,
			Description: "Evaluate " + example.role + " decisions for an example request.",
			Timeout:     90 * time.Second,
			Run: func(ctx context.Context) (eval.Result, error) {
				return judgeRoleOutput(ctx, client, instructions, example)
			},
		})
	}
	return suite
}

// judgeRoleOutput supplies the real instructions, a frozen brief and any
// draft being reviewed. An independent judge compares the response to claims.
func judgeRoleOutput(
	ctx context.Context, client model.Client, instructions string, example roleQuestionCase,
) (eval.Result, error) {
	request := example.input + "\n\nUse these excerpts as the available tool results. " +
		"Return the proposed decisions, assumptions and team work, or the review findings for a supplied draft. Use plain English."
	response, err := client.Complete(ctx, &model.Request{
		MaxTokens: 1800,
		Messages: []*model.Message{
			{Role: model.ConversationRoleSystem, Parts: []model.Part{model.TextPart{Text: instructions}}},
			{Role: model.ConversationRoleUser, Parts: []model.Part{model.TextPart{Text: request}}},
		},
	})
	if err != nil {
		return eval.Result{}, err
	}
	var output strings.Builder
	for _, message := range response.Content {
		if text := message.Text(); text != "" {
			output.WriteString(text)
			output.WriteByte('\n')
		}
	}
	return eval.Result{Output: output.String(), Claims: example.claims, Reference: example.input}, nil
}
