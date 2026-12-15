package dsl_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goadsl "goa.design/goa/v3/dsl"
	"goa.design/goa/v3/eval"
	goaexpr "goa.design/goa/v3/expr"

	. "github.com/goadesign/highbay/story/dsl"
	"github.com/goadesign/highbay/story/expr"
)

func TestStoryFinishedAndUnfinishedFlows(t *testing.T) {
	root := runDSL(t, func() {
		Story("Refunds", func() {
			Description("Return money after a refund request.")
			Actor("customer", "Customer", func() { Description("Requests a refund.") })
			Flow("refund-over-limit", "Refund above the limit", func() {
				Description("Approve and pay a refund.")
				Trigger("request-refund", "customer", "Requests a refund", func() {
					Description("The request exceeds the automatic approval limit.")
				})
				Happens("approve-refund", "The insurance agent approves the refund", func() {
					After("request-refund")
					Assumption("The receipt is available during approval.")
				})
				Happens("refund-paid", "The customer receives the refund", func() {
					After("approve-refund")
					AsOutcome()
				})
				Happens("stock-returned", "The warehouse worker receives the returned goods", func() {
					After("approve-refund")
					AsOutcome()
				})
			})
			Flow("empty", "Still being explored", func() {})
			Flow("no-trigger", "No trigger yet", func() {
				Happens("paid", "The customer receives money", func() { AsOutcome() })
			})
			Flow("no-outcome", "No outcome yet", func() {
				Trigger("request", "customer", "Requests money")
			})
		})
	})
	require.Len(t, root.Stories, 1)
	story := root.Stories[0]
	assert.Equal(t, "Return money after a refund request.", story.Description)
	assert.Equal(t, "Requests a refund.", story.Actors[0].Description)
	require.Len(t, story.Flows, 4)
	for i, flow := range story.Flows {
		assert.Equal(t, i == 0, flow.Complete(), flow.Key)
		assert.Same(t, story, flow.Story)
	}
	finished := story.Flows[0]
	assert.Equal(t, "Approve and pay a refund.", finished.Description)
	assert.Equal(t, "The request exceeds the automatic approval limit.", finished.Steps[0].Description)
	assert.Equal(t, []string{"The receipt is available during approval."}, finished.Steps[1].Assumptions)
	assert.Equal(t, []expr.StepKind{expr.TriggerKind, expr.HappensKind, expr.HappensKind, expr.HappensKind}, []expr.StepKind{
		finished.Steps[0].Kind, finished.Steps[1].Kind, finished.Steps[2].Kind, finished.Steps[3].Kind,
	})
	assert.True(t, finished.Steps[2].ResolvesOutcome())
	assert.True(t, finished.Steps[3].ResolvesOutcome())
}

func TestStableKeysSurviveWordingAndOrderEdits(t *testing.T) {
	declare := func(revised bool) func() {
		return func() {
			Story("Refunds", func() {
				Actor("claims-agent", "Claims agent")
				key, title := "refund-a_2", "Refund"
				if revised {
					title = "Refund above the automatic approval limit"
				}
				Flow(key, title, func() {
					Trigger("request", "claims-agent", "Requests a refund")
					first, second := "approve-refund", "notify-customer"
					if revised {
						first, second = second, first
					}
					Happens(first, title, func() { After("request") })
					Happens(second, title, func() { After("request") })
					Happens("refund-paid", "Refund is paid", func() {
						After("approve-refund", "notify-customer")
						AsOutcome()
					})
				})
			})
		}
	}
	original := runDSL(t, declare(false)).Stories[0].Flows[0]
	revised := runDSL(t, declare(true)).Stories[0].Flows[0]
	assert.Equal(t, original.Key, revised.Key)
	assert.NotEqual(t, original.Title, revised.Title)
	assert.Equal(t, original.Steps[1].Key, revised.Steps[2].Key)
	assert.Equal(t, original.Steps[2].Key, revised.Steps[1].Key)
	assert.True(t, revised.Complete())
}

func TestIndependentKeyScopesAndPortableNames(t *testing.T) {
	runDSL(t, func() {
		for _, storyName := range []string{"Refunds", "Returns"} {
			Story(storyName, func() {
				Actor("a", "A")
				// These keys may collide after evaluator-specific normalization,
				// or name reserved generated symbols. Neither concerns this DSL.
				for _, key := range []string{"a", "refund-paid", "refund_paid", "hooks", "new"} {
					Flow(key, key, func() {
						Trigger("a", "a", "Starts")
						Happens("done", "Done", func() {
							After("a")
							AsOutcome()
						})
						Decision("a", "What remains?")
					})
				}
			})
		}
	})
}

func TestStoryCoexistsWithGoaAPI(t *testing.T) {
	goaexpr.ResetDSL(t)
	expr.Root = new(expr.RootExpr)
	require.NoError(t, eval.Register(expr.Root))
	require.True(t, eval.Execute(func() {
		goadsl.API("refunds", func() { goadsl.Description("Refund service") })
		goadsl.Service("refunds", func() {
			goadsl.Method("request", func() { goadsl.Result(goadsl.String) })
		})
		Story("Refunds", func() {
			Actor("customer", "Customer")
			Flow("refund", "Refund", func() {
				Trigger("request", "customer", "Requests a refund")
				Happens("paid", "The customer receives money", func() {
					After("request")
					AsOutcome()
				})
			})
		})
	}, nil), eval.Context.Error())
	require.NoError(t, eval.RunDSL())
	assert.Equal(t, "refunds", goaexpr.Root.API.Name)
	require.Len(t, goaexpr.Root.Services, 1)
	assert.Equal(t, "request", goaexpr.Root.Services[0].Methods[0].Name)
	assert.True(t, expr.Root.Stories[0].Flows[0].Complete())
}

func TestInvalidKeys(t *testing.T) {
	for _, key := range []string{"", "A", "a b", " a", "a ", "a--b", "a__b", "a-", "1a", "a/b"} {
		for _, kind := range []string{"actor", "flow", "step", "decision"} {
			t.Run(fmt.Sprintf("%s/%q", kind, key), func(t *testing.T) {
				err := evaluate(t, func() {
					Story("Refunds", func() {
						actorKey, flowKey, stepKey, decisionKey := "customer", "refund", "request", "currency"
						switch kind {
						case "actor":
							actorKey = key
						case "flow":
							flowKey = key
						case "step":
							stepKey = key
						case "decision":
							decisionKey = key
						}
						Actor(actorKey, "Customer")
						Flow(flowKey, "Refund", func() {
							Trigger(stepKey, actorKey, "Requests refund")
							Decision(decisionKey, "Which currency?")
						})
					})
				})
				assert.ErrorContains(t, err, "invalid key")
			})
		}
	}
}

func TestInvalidRelationships(t *testing.T) {
	tests := []struct {
		name string
		dsl  func()
		want string
	}{
		{"duplicate actors", func() { Actor("a", "A"); Actor("a", "Again") }, "duplicate key"},
		{"duplicate flows", func() {
			Flow("f", "F", func() {})
			Flow("f", "Again", func() {})
		}, "duplicate key"},
		{"duplicate step keys across kinds", func() {
			Actor("a", "A")
			Flow("f", "F", func() {
				Trigger("same", "a", "Starts")
				Happens("same", "Ends")
			})
		}, "duplicate key"},
		{"duplicate attached decision", func() {
			Flow("f", "F", func() {
				Decision("d", "First?")
				Happens("s", "Acts", func() { Decision("d", "Second?") })
			})
		}, "duplicate key"},
		{"undeclared actor in unfinished flow", func() {
			Flow("f", "F", func() { Trigger("s", "unknown", "Acts") })
		}, `actor "unknown" is not declared`},
		{"multiple triggers", func() {
			Actor("a", "A")
			Flow("f", "F", func() {
				Trigger("first", "a", "Starts")
				Trigger("second", "a", "Starts again")
			})
		}, "more than one starting step"},
		{"empty option", func() {
			Flow("f", "F", func() { Decision("d", "Choose?", func() { Option(" \t") }) })
		}, "option label must not be empty"},
		{"duplicate options", func() {
			Flow("f", "F", func() {
				Decision("d", "Choose?", func() {
					Option("First", func() { NoStructuralChange() })
					Option("First", func() { NoStructuralChange() })
				})
			})
		}, "duplicate decision option"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := evaluate(t, func() { Story("Refunds", test.dsl) })
			assert.ErrorContains(t, err, test.want)
		})
	}
	// Actor references resolve against the owning Story, even when another
	// Story declares the requested key.
	err := evaluate(t, func() {
		Story("First", func() { Actor("a", "A") })
		Story("Second", func() {
			Flow("f", "F", func() { Trigger("s", "a", "Starts") })
		})
	})
	assert.ErrorContains(t, err, `actor "a" is not declared in Story "Second"`)
}

func TestWrongDSLContexts(t *testing.T) {
	tests := []struct {
		name string
		dsl  func()
	}{
		{"actor at top", func() { Actor("a", "A") }},
		{"flow at top", func() { Flow("f", "F", func() {}) }},
		{"trigger at top", func() { Trigger("s", "a", "Starts") }},
		{"happens at top", func() { Happens("s", "Acts") }},
		{"reaction at top", func() { Reaction("s", "Responds") }},
		{"decision at top", func() { Decision("d", "Why?") }},
		{"option at top", func() { Option("Yes") }},
		{"description at top", func() { Description("Details") }},
		{"nested Story", func() { Story("S", func() { Story("Nested", func() {}) }) }},
		{"decision in actor", func() {
			Story("S", func() { Actor("a", "A", func() { Decision("d", "Why?") }) })
		}},
		{"step in decision", func() {
			Story("S", func() {
				Flow("f", "F", func() { Decision("d", "Why?", func() { Happens("s", "Acts") }) })
			})
		}},
		{"option in flow", func() { Story("S", func() { Flow("f", "F", func() { Option("Yes") }) }) }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.ErrorContains(t, evaluate(t, test.dsl), "invalid use")
		})
	}
}

func TestOnlyOneOptionalDSLFunction(t *testing.T) {
	tests := []struct {
		name string
		dsl  func()
	}{
		{"actor", func() { Actor("a", "A", func() {}, func() {}) }},
		{"trigger", func() {
			Flow("f", "F", func() { Trigger("s", "a", "Starts", func() {}, func() {}) })
		}},
		{"happens", func() {
			Flow("f", "F", func() { Happens("s", "Acts", func() {}, func() {}) })
		}},
		{"reaction", func() {
			Flow("f", "F", func() { Reaction("s", "Responds", func() {}, func() {}) })
		}},
		{"decision", func() {
			Flow("f", "F", func() { Decision("d", "Why?", func() {}, func() {}) })
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.ErrorContains(t, evaluate(t, func() { Story("S", test.dsl) }), "too many arguments")
		})
	}
}

// runDSL executes public declarations through Goa and requires valid results.
func runDSL(t *testing.T, dsl func()) *expr.RootExpr {
	t.Helper()
	require.NoError(t, evaluate(t, dsl))
	return expr.Root
}

// evaluate follows Goa's test reset pattern. Tests intentionally run serially
// because the actual Goa DSL context and registered roots are process globals.
func evaluate(t *testing.T, dsl func()) error {
	t.Helper()
	eval.Reset()
	expr.Root = new(expr.RootExpr)
	require.NoError(t, eval.Register(expr.Root))
	if !eval.Execute(dsl, nil) {
		return eval.Context.Errors
	}
	return eval.RunDSL()
}
