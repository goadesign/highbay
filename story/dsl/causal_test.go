package dsl_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	. "github.com/goadesign/highbay/story/dsl"
	"github.com/goadesign/highbay/story/expr"
)

func TestUngroupedFrame1CausalStoryEvaluatesStandalone(t *testing.T) {
	// H1 invariant: ten seconds into discovery, a Story-only draft with zero
	// Areas, zero InContainer mappings, and string-keyed cross-layer Calls /
	// Publishes evaluates cleanly without Goa Services or C4 Containers.
	root := runDSL(t, func() {
		Story("Orders", func() {
			Actor("buyer", "Buyer")
			Flow("place-order", "Customer places an order", func() {
				Trigger("submit-order", "buyer", "Submits cart at checkout", func() {
					Sees("Checkout summary with total and shipping address")
					Calls("gateway", "place_order")
				})
				Happens("order-recorded", "Order is recorded as pending payment", func() {
					After("submit-order")
					Chapter("Order Intake")
					Publishes("order_events", "order.placed")
				})
				Reaction("capture-payment", "Captures card payment and confirms order", func() {
					When("order-recorded")
					Calls("orders", "capture_payment")
					AsOutcome()
				})
			})
		})
	})

	require.Len(t, root.Stories, 1)
	flow := root.Stories[0].Flows[0]
	assert.True(t, flow.Complete(), "Trigger + Happens + Reaction(AsOutcome) with zero open decisions is complete")
	require.Len(t, flow.Steps, 3)
	assert.Equal(t, "Checkout summary with total and shipping address", flow.Steps[0].SeesText)
	assert.Empty(t, flow.Steps[0].AreaKey)
	require.Len(t, flow.Steps[0].Calls, 1)
	assert.Equal(t, "gateway", flow.Steps[0].Calls[0].ServiceKey)
	assert.Equal(t, "place_order", flow.Steps[0].Calls[0].OperationKey)
	assert.Equal(t, []string{"submit-order"}, flow.Steps[1].AfterKeys)
	assert.Equal(t, "Order Intake", flow.Steps[1].ChapterTitle)
	require.Len(t, flow.Steps[1].Publications, 1)
	assert.Equal(t, "order_events", flow.Steps[1].Publications[0].StreamKey)
	assert.Equal(t, "order.placed", flow.Steps[1].Publications[0].Topic)
	assert.Equal(t, "order-recorded", flow.Steps[2].WhenKey)
	assert.Equal(t, []string{"order-recorded"}, flow.Steps[2].AfterKeys)
	assert.True(t, flow.Steps[2].ResolvesOutcome())
}

func TestAreasBranchesExamplesAndDecisions(t *testing.T) {
	root := runDSL(t, func() {
		Story("Order Refunds", func() {
			Actor("buyer", "Buyer")
			Area("intake", "Order Intake", func() {
				Description("Validates customer requests and eligibility.")
				InContainer("orders")
				OwnsState("orders_table", "refund_requests_table")
			})
			Area("settlements", "Refund Settlements", func() {
				// InContainer intentionally omitted while refund boundary is open.
				OwnsState("refund_ledger")
			})

			Flow("refund-order", "Customer requests an order refund", func() {
				Trigger("request-refund", "buyer", "Submits refund request", func() {
					InArea("intake")
					Calls("gateway", "request_refund")
				})
				Happens("queue-refund", "Queues asynchronous refund job", func() {
					After("request-refund")
					InArea("intake")
					Dispatches("refund_jobs", "issue_refund")
					Assumption("The request is visible while processing.")
					Assumption("Support can look up a queued request by its order.")
				})
				Reaction("run-refund", "Agent checks SKU policy and issues refund", func() {
					When("queue-refund")
					InArea("settlements")
					ByAgent("refund_triage")
					Processes("refund_jobs", "issue_refund")
					Calls("catalog", "lookup_sku")
					RequiresConfirmation()
					AsOutcome()
				})

				Branch("ineligible-window", func() {
					Description("Return window expired past 30 days.")
					Happens("reject-refund", "Marks refund request declined with reason", func() {
						After("request-refund")
						InArea("intake")
						AsOutcome()
						Assumption("The decline reason remains visible for one day.")
					})
				})

				Example("auto-approved", "Refund under $100 within 30 days", func() {
					Description("Standard deterministic refund case.")
					Input(`{"order_id":"ord_1","amount_cents":4500}`)
					StepValue("queue-refund", `{"job_id":"job_9"}`)
					Expect(`{"status":"refunded"}`)
					Kind("deterministic")
				})
				Example("agent-explanation", "Agent explains partial restocking fee", func() {
					Input(`{"order_id":"ord_2","opened_box":true}`)
					Expect("Plain-English breakdown of the 15% restocking fee")
					Kind("model_judged")
				})

				Decision("settlement-boundary", "Should Refund Settlements run in a dedicated service?", func() {
					Description("Controls retry blast radius and payment credentials.")
					ArchitectView("Dedicated service keeps payment credentials out of order intake.")
					AddressesFinding("sk-payment-blast-radius")
					Option("Dedicated refunds service", func() {
						Commitment("A support supervisor approves before the refund is paid.")
						Description("Isolates settlement retries.")
						AddsContainer("refunds", "service")
						MovesArea("settlements", "refunds")
						AddsCall("refunds", "catalog", "mcp", "lookup_sku")
						AddsStream("order_events", "refund.completed")
						AddsConfirmation("run-refund")
					})
					Option("Keep settlements inside orders", func() {
						Commitment("A support specialist may approve the refund. ")
						ChangesContainer("orders", "Hosts both intake and refund settlement workers")
						MovesArea("settlements", "orders")
					})
					Option("Defer topology change", func() {
						NoStructuralChange()
					})
					DraftOption("Outsource to third-party RMA portal")
				})
			})
		})
	})

	story := root.Stories[0]
	require.Len(t, story.Areas, 2)
	assert.Equal(t, "orders", story.Areas[0].ContainerKey)
	assert.Equal(t, []string{"orders_table", "refund_requests_table"}, story.Areas[0].OwnedState)
	assert.Empty(t, story.Areas[1].ContainerKey)

	flow := story.Flows[0]
	assert.True(t, flow.Complete(), "structurally complete causal flow stays in finished set while Change Card owns Decision answer state")
	require.Len(t, flow.DeclaredDecisions(), 1)
	assert.Equal(t, []string{
		"The request is visible while processing.",
		"Support can look up a queued request by its order.",
	}, flow.Steps[1].Assumptions)

	require.Len(t, flow.Branches, 1)
	assert.Equal(t, "ineligible-window", flow.Branches[0].Label)
	require.Len(t, flow.Branches[0].Steps, 1)
	branchStep := flow.Branches[0].Steps[0]
	assert.True(t, branchStep.ResolvesOutcome())
	assert.Equal(t, []string{"The decline reason remains visible for one day."}, branchStep.Assumptions)

	require.Len(t, flow.Examples, 2)
	assert.Equal(t, expr.ExampleDeterministic, flow.Examples[0].Kind)
	require.Len(t, flow.Examples[0].StepValues, 1)
	assert.Equal(t, "queue-refund", flow.Examples[0].StepValues[0].StepKey)
	assert.Equal(t, expr.ExampleModelJudged, flow.Examples[1].Kind)

	require.Len(t, flow.Decisions, 1)
	dec := flow.Decisions[0]
	assert.Equal(t, "sk-payment-blast-radius", dec.AddressesFindingID)
	require.Len(t, dec.Options, 4)
	assert.Len(t, dec.Options[0].Deltas, 5)
	assert.False(t, dec.Options[0].Draft)
	assert.Equal(t, "A support supervisor approves before the refund is paid.", dec.Options[0].Commitment)
	assert.Equal(t, "A support specialist may approve the refund. ", dec.Options[1].Commitment)
	assert.True(t, dec.Options[2].NoChange)
	assert.Empty(t, dec.Options[2].Commitment)
	assert.True(t, dec.Options[3].Draft)
}

// TestAnnotationsRejectInvalidDeclarations exercises annotation scope, required
// text, and uniqueness through ordinary Story evaluation.
func TestAnnotationsRejectInvalidDeclarations(t *testing.T) {
	for _, test := range []struct {
		name    string
		declare func()
		want    string
	}{
		{
			name:    "assumption outside a step",
			declare: func() { Assumption("Record this on a step.") },
			want:    "Assumption: must appear in a Flow step",
		},
		{
			name: "blank assumption",
			declare: func() {
				Happens("paid", "Refund paid", func() { Assumption(" \t") })
			},
			want: "Assumption text must not be blank",
		},
		{
			name: "same assumption twice on a step",
			declare: func() {
				Happens("paid", "Refund paid", func() {
					Assumption("Send a receipt after payment.")
					Assumption("Send a receipt after payment.")
				})
			},
			want: "duplicate Assumption on this step",
		},
		{
			name:    "commitment outside an option",
			declare: func() { Commitment("Support can approve refunds.") },
			want:    "Commitment: must appear in a Decision Option",
		},
		{
			name: "blank commitment",
			declare: func() {
				Decision("approver", "Who can approve refunds?", func() {
					Option("Support", func() {
						Commitment(" \t")
						NoStructuralChange()
					})
				})
			},
			want: "Commitment text must not be blank",
		},
		{
			name: "commitment on a draft option",
			declare: func() {
				Decision("approver", "Who can approve refunds?", func() {
					option := DraftOption("Support")
					option.DSLFunc = func() { Commitment("Support can approve refunds.") }
				})
			},
			want: "draft option \"Support\" cannot declare a commitment",
		},
		{
			name: "two commitments on one option",
			declare: func() {
				Decision("approver", "Who can approve refunds?", func() {
					Option("Support", func() {
						Commitment("Support can approve refunds.")
						Commitment("A second approval is required.")
						NoStructuralChange()
					})
				})
			},
			want: "Commitment may only be declared once per Option",
		},
		{
			name: "two options with the same commitment",
			declare: func() {
				Decision("approver", "Who can approve refunds?", func() {
					for _, label := range []string{"Standard approval", "Separate approval"} {
						Option(label, func() {
							Commitment("Support can approve refunds.")
							NoStructuralChange()
						})
					}
				})
			},
			want: "must declare distinct commitment text",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := evaluate(t, func() {
				Story("Refunds", func() {
					Flow("refund", "Refund an order", test.declare)
				})
			})
			require.ErrorContains(t, err, test.want)
		})
	}
}

func TestDisconnectedCausalStepsRemainUnfinishedDrafts(t *testing.T) {
	root := runDSL(t, func() {
		Story("Orders", func() {
			Actor("buyer", "Buyer")
			Flow("disconnected-outcome", "Outcome lacks After link", func() {
				Trigger("submit", "buyer", "Submits cart")
				Happens("stored", "Order stored", func() {
					// Missing After("submit"): valid draft, not structurally complete.
					AsOutcome()
				})
			})
			Flow("disconnected-branch", "Branch root lacks After link", func() {
				Trigger("submit", "buyer", "Submits cart")
				Happens("stored", "Order stored", func() {
					After("submit")
					AsOutcome()
				})
				Branch("declined", func() {
					Happens("rejected", "Card declined", func() {
						// Missing After("submit"): branch is not reachable from Trigger.
						AsOutcome()
					})
				})
			})
		})
	})

	require.Len(t, root.Stories[0].Flows, 2)
	assert.False(t, root.Stories[0].Flows[0].Complete(), "disconnected causal outcome must not be marked complete")
	assert.False(t, root.Stories[0].Flows[1].Complete(), "disconnected causal branch must not be marked complete")
}

// TestStepPerformers evaluates a standalone Story that assigns different steps
// to its initiating actor, a Goa-AI agent, and a second actor.
func TestStepPerformers(t *testing.T) {
	root := runDSL(t, func() {
		Story("Refunds", func() {
			Actor("customer", "Customer")
			Actor("supervisor", "Support supervisor")
			Flow("refund", "Review a refund", func() {
				Trigger("request", "customer", "Requests a refund")
				Reaction("check", "Agent checks the order and refund policy", func() {
					When("request")
					UsesTool("order-history.lookup_order")
					ByAgent("refund-triage")
					UsesTool("refund-policy.check_eligibility")
				})
				Reaction("recheck", "Agent fetches the order before approval", func() {
					When("check")
					ByAgent("refund-triage")
					UsesTool("order-history.lookup_order")
				})
				Reaction("approve", "The supervisor approves the refund", func() {
					When("recheck")
					ByActor("supervisor")
					Calls("refunds", "approve")
					AsOutcome()
				})
				Branch("withdrawn", func() {
					Happens("withdraw", "The customer withdraws the request", func() {
						After("request")
						ByActor("customer")
						AsOutcome()
					})
				})
			})
		})
	})

	flow := root.Stories[0].Flows[0]
	assert.True(t, flow.Complete())
	assert.Equal(t, "customer", flow.Steps[0].ActorKey)
	assert.Equal(t, "refund-triage", flow.Steps[1].AgentKey)
	assert.Equal(t, []string{"order-history.lookup_order", "refund-policy.check_eligibility"}, flow.Steps[1].ToolIDs)
	assert.Equal(t, []string{"order-history.lookup_order"}, flow.Steps[2].ToolIDs)
	assert.Equal(t, "supervisor", flow.Steps[3].ActorKey)
	assert.Equal(t, []*expr.CallRefExpr{{ServiceKey: "refunds", OperationKey: "approve"}}, flow.Steps[3].Calls)
	assert.Equal(t, "customer", flow.Branches[0].Steps[0].ActorKey)
}

// TestStepPerformerValidation checks placement, Story actor membership, and
// errors that depend on the full step rather than the order of its declarations.
func TestStepPerformerValidation(t *testing.T) {
	tests := []struct {
		name string
		dsl  func()
		want string
	}{
		{
			name: "actor outside a step",
			dsl:  func() { ByActor("customer") },
			want: "ByActor: must appear in Happens or Reaction",
		},
		{
			name: "tool outside a step",
			dsl:  func() { UsesTool("refunds.check") },
			want: "UsesTool: must appear in a Flow step",
		},
		{
			name: "actor on trigger",
			dsl: func() {
				Trigger("request", "customer", "Requests a refund", func() { ByActor("customer") })
			},
			want: "ByActor: must appear in Happens or Reaction",
		},
		{
			name: "undeclared actor",
			dsl:  func() { Happens("approve", "Approves refund", func() { ByActor("supervisor") }) },
			want: `actor "supervisor" is not declared`,
		},
		{
			name: "empty actor",
			dsl:  func() { Happens("approve", "Approves refund", func() { ByActor("") }) },
			want: "ByActor requires the key of an Actor declared in the Story",
		},
		{
			name: "second actor",
			dsl: func() {
				Happens("approve", "Approves refund", func() {
					ByActor("missing-approver")
					ByActor("customer")
				})
			},
			want: `ByActor already names "missing-approver". Keep one ByActor declaration on this step`,
		},
		{
			name: "empty agent",
			dsl:  func() { Reaction("check", "Checks order", func() { ByAgent("") }) },
			want: "ByAgent requires the key of a Goa-AI Agent",
		},
		{
			name: "second agent without tools",
			dsl: func() {
				Reaction("check", "Checks order", func() {
					ByAgent("refund-triage")
					ByAgent("order-lookup")
				})
			},
			want: `ByAgent already names "refund-triage". Keep one ByAgent declaration on this step`,
		},
		{
			name: "empty tool ID",
			dsl: func() {
				Reaction("check", "Checks order", func() {
					ByAgent("refund-triage")
					UsesTool("")
				})
			},
			want: "UsesTool requires a tool ID",
		},
		{
			name: "whitespace-only tool ID",
			dsl: func() {
				Reaction("check", "Checks order", func() {
					ByAgent("refund-triage")
					UsesTool(" \t ")
				})
			},
			want: `UsesTool requires a tool ID. Got " \t "`,
		},
		{
			name: "duplicate tool ID on one step",
			dsl: func() {
				Reaction("check", "Checks order", func() {
					ByAgent("refund-triage")
					UsesTool("order-history.lookup_order")
					UsesTool("order-history.lookup_order")
				})
			},
			want: `UsesTool already lists "order-history.lookup_order". Declare each tool once per step`,
		},
		{
			name: "tool without agent",
			dsl:  func() { Reaction("check", "Checks order", func() { UsesTool("refunds.check") }) },
			want: "UsesTool requires ByAgent on the same step",
		},
		{
			name: "actor before agent",
			dsl: func() {
				Reaction("check", "Checks order", func() {
					ByActor("customer")
					ByAgent("refund-triage")
				})
			},
			want: "ByActor and ByAgent cannot appear on the same step",
		},
		{
			name: "agent before actor",
			dsl: func() {
				Reaction("check", "Checks order", func() {
					ByAgent("refund-triage")
					ByActor("customer")
				})
			},
			want: "ByActor and ByAgent cannot appear on the same step",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := evaluate(t, func() {
				Story("Refunds", func() {
					Actor("customer", "Customer")
					Flow("refund", "Review a refund", test.dsl)
				})
			})
			assert.ErrorContains(t, err, test.want)
		})
	}
}

func TestCausalValidationFailures(t *testing.T) {
	tests := []struct {
		name string
		dsl  func()
		want string
	}{
		{
			name: "undeclared area on step",
			dsl: func() {
				Actor("buyer", "Buyer")
				Flow("f", "F", func() {
					Trigger("t", "buyer", "Starts", func() { InArea("missing") })
				})
			},
			want: `area "missing" is not declared`,
		},
		{
			name: "unknown After predecessor",
			dsl: func() {
				Flow("f", "F", func() {
					Happens("h", "Happens", func() { After("ghost") })
				})
			},
			want: `depends on unknown or out-of-scope step "ghost"`,
		},
		{
			name: "causal cycle between steps",
			dsl: func() {
				Flow("f", "F", func() {
					Happens("a", "First", func() { After("b") })
					Happens("b", "Second", func() { After("a") })
				})
			},
			want: "causal cycle detected",
		},
		{
			name: "trunk step depending on branch step",
			dsl: func() {
				Actor("buyer", "Buyer")
				Flow("f", "F", func() {
					Trigger("start", "buyer", "Starts")
					Happens("end", "Ends", func() {
						After("branch-step")
						AsOutcome()
					})
					Branch("alt", func() {
						Happens("branch-step", "Branch", func() {
							After("start")
							AsOutcome()
						})
					})
				})
			},
			want: `depends on unknown or out-of-scope step "branch-step"`,
		},
		{
			name: "trigger inside branch",
			dsl: func() {
				Actor("buyer", "Buyer")
				Flow("f", "F", func() {
					Trigger("start", "buyer", "Starts")
					Branch("alt", func() {
						Trigger("second-start", "buyer", "Invalid branch trigger")
					})
				})
			},
			want: "not allowed inside a branch",
		},
		{
			name: "AsOutcome on Trigger step",
			dsl: func() {
				Actor("buyer", "Buyer")
				Flow("f", "F", func() {
					Trigger("start", "buyer", "Starts", func() { AsOutcome() })
				})
			},
			want: "AsOutcome() is not valid on trigger",
		},
		{
			name: "Sees on non-trigger step",
			dsl: func() {
				Flow("f", "F", func() {
					Happens("h", "Fact", func() { Sees("Receipt screen") })
				})
			},
			want: "Sees(...) is only valid on a Trigger",
		},
		{
			name: "Example StepValue unknown step",
			dsl: func() {
				Actor("buyer", "Buyer")
				Flow("f", "F", func() {
					Trigger("start", "buyer", "Starts")
					Example("ex", "Case", func() {
						StepValue("missing", "val")
					})
				})
			},
			want: `step_value references unknown step "missing"`,
		},
		{
			name: "Decision Option without deltas or NoStructuralChange",
			dsl: func() {
				Flow("f", "F", func() {
					Decision("d", "Choose?", func() {
						Option("Unmodeled finalized option")
					})
				})
			},
			want: "must declare at least one structural delta or NoStructuralChange()",
		},
		{
			name: "Decision Option combining NoStructuralChange and delta",
			dsl: func() {
				Flow("f", "F", func() {
					Decision("d", "Choose?", func() {
						Option("Contradictory", func() {
							NoStructuralChange()
							RemovesContainer("orders")
						})
					})
				})
			},
			want: "cannot combine NoStructuralChange() with structural deltas",
		},
		{
			name: "AddsContainer invalid container kind",
			dsl: func() {
				Flow("f", "F", func() {
					Decision("d", "Choose?", func() {
						Option("Add bad kind", func() {
							AddsContainer("orders", "lambda")
						})
					})
				})
			},
			want: "kind must be one of",
		},
		{
			name: "AddsCall invalid transport",
			dsl: func() {
				Flow("f", "F", func() {
					Decision("d", "Choose?", func() {
						Option("Add bad transport", func() {
							AddsCall("gateway", "orders", "soap", "place")
						})
					})
				})
			},
			want: "invalid transport",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := evaluate(t, func() { Story("Orders", tc.dsl) })
			require.Error(t, err)
			assert.ErrorContains(t, err, tc.want)
		})
	}
}
