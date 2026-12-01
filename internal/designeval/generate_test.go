package designeval

import (
	"context"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"

	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/verify/suite"
)

// starterEvalFixture shares one prepared Studio system and evaluator across
// the tests that compile changes to its Story. It holds no mutable directories.
type starterEvalFixture struct {
	// parent contains the authored system and its generated Go contracts.
	parent map[string]string
	// base binds the authored parent and its selected design dependencies.
	base ContractFilesClosure
	// input contains the eval sources and manifests the generator reads.
	input map[string]string
	// fullTree contains all hand-written sources used to build the generated command.
	fullTree map[string]string
	// generated is the starter's evaluator compiled from its actual Story.
	generated map[string][]byte
}

// starterModule is the module path used to render both sides of the fixture.
const starterModule = "example.com/shop"

// Legacy targets exercise generation and inspection with their own pinned Goa.
const (
	preCompleteSourcesGoa = testmodule.MinimumGoaAIGoaVersion
	completeSourcesGoa    = testmodule.CompleteSourcesGoaVersion
)

var (
	// starterEvalOnce prepares the identical baseline at most once per test binary.
	starterEvalOnce sync.Once
	// preparedStarter is published only after the preparing test succeeds.
	preparedStarter *starterEvalFixture
	// starterEvalOwner identifies the test whose diagnostics own preparation failure.
	starterEvalOwner string
)

func TestGenerateReturnsWhatGoaGenWrites(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	files := testmodule.Snapshot(t, completeSourcesGoa, minimalDesign)
	out, err := testEvaluator.Generate(t.Context(), files)
	require.NoError(t, err)
	require.Contains(t, out, "gen/orders/service.go")
	assert.Contains(t, string(out["gen/goa.json"]), "goa_version", "the gen command's version file is included")
	assert.Contains(t, string(out["gen/orders/service.go"]), "$ highbay gen", "headers name the command that generated them")
	for p := range out {
		assert.True(t, strings.HasPrefix(p, "gen/") || p == "AGENTS_QUICKSTART.md", p)
	}

	res, err := testEvaluator.Evaluate(t.Context(), files)
	require.NoError(t, err, "evaluation of the same module is unchanged")
	assert.Contains(t, res.Declarations, "Service:orders/Method:get_order")
}

// TestGenerateUsesTheEffectiveGoaVersion covers released single-service
// targets and projects using a versioned replacement.
func TestGenerateUsesTheEffectiveGoaVersion(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	for _, tc := range []struct{ required, replaced string }{
		{preCompleteSourcesGoa, completeSourcesGoa},
		{completeSourcesGoa, preCompleteSourcesGoa},
	} {
		t.Run(tc.replaced, func(t *testing.T) {
			out, err := testEvaluator.Generate(t.Context(), withGoaReplace(t, tc.required, tc.replaced))
			require.NoError(t, err)
			require.Contains(t, out, "gen/goa.json")
			assert.Contains(t, out, "gen/orders/service.go")
		})
	}
}

// withGoaReplace returns the minimal design's module requiring goa at
// required and replacing it with goa at replaced, tidied.
func withGoaReplace(t *testing.T, required, replaced string) map[string]string {
	t.Helper()
	files := map[string]string{
		"go.mod": "module example.com/design\n\ngo 1.24\n\nrequire goa.design/goa/v3 " + required +
			"\n\nreplace goa.design/goa/v3 => goa.design/goa/v3 " + replaced + "\n",
		"design/design.go": minimalDesign,
	}
	return testmodule.Tidy(t, files)
}

// TestGenerateWritesHighbaysQuickstartSections runs the generation
// program on designs with an agent, without and with an evaluation suite.
// AGENTS_QUICKSTART.md carries Highbay's header, liftoff and golden-rules
// sections, and Highbay's evaluations section only when no suite is declared;
// Goa-AI's description of the design, its suites and the generated example
// code stays.
func TestGenerateWritesHighbaysQuickstartSections(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	const design = `package design
import (
 . "goa.design/goa-ai/dsl"
 evaldsl "goa.design/goa-ai/eval/dsl"
 . "goa.design/goa/v3/dsl"
)
var _ = evaldsl.Suite
var _ = Service("helpdesk", func() {
 Agent("triage", "Routes support questions", func() {
  Use("lookup", func() {
   Tool("find_ticket", "Find a ticket", func() {
    Args(func() { Attribute("id", String); Required("id") })
    Return(func() { Attribute("title", String); Required("title") })
   })
  })
  SUITE
 })
})`
	const suite = `evaldsl.Suite("routing", func() {
   Description("Routes questions to the right queue.")
   Timeout("30s")
   evaldsl.Scenario("billing_question", func() { Description("A billing question is routed to billing.") })
  })`
	cases := []struct {
		name, suite string
		replaced    []string
		kept        string
	}{
		{"no suite", "", []string{"header", "liftoff", "evaluations", "golden-rules"}, ""},
		{"declared suite", suite, []string{"header", "liftoff", "golden-rules"}, "### Suite `routing`"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := testmodule.Snapshot(t, "", strings.Replace(design, "SUITE", tc.suite, 1))
			out, err := testEvaluator.Generate(t.Context(), files)
			require.NoError(t, err)
			guide := string(out[quickstartPath])
			require.NotEmpty(t, guide)
			for _, name := range tc.replaced {
				assert.Contains(t, guide, quickstartSections[name], "Highbay's %s section", name)
			}
			assert.Contains(t, guide, "helpdesk.triage", "Goa-AI's design overview stays")
			assert.Contains(t, guide, "### Understanding the Generated Code", "Goa-AI's liftoff-guide stays")
			assert.NotContains(t, guide, "goa example <module>/design")
			if tc.kept != "" {
				assert.Contains(t, guide, tc.kept, "Goa-AI's suite description stays")
				assert.NotContains(t, guide, quickstartSections["evaluations"])
			}
		})
	}
}

// TestGenerateWithAStoryTableStarterEvaluatorLifecycle generates the
// starter's test module with Story tables through three rounds of a Story:
// each finished flow adds its scenario and hook, a draft adds none, and a
// removed or renamed flow's hook leaves while its hand-written method still
// compiles. Each compilation uses the adjacent system's contract.
func TestGenerateWithAStoryTableStarterEvaluatorLifecycle(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	starter := starterEvalModule(t)
	fullTree := starter.fullTree

	// Round 1: two finished flows and one incomplete draft.
	round1Stories := []StorySummary{
		{
			Name: "Refunds",
			Flows: []StoryFlow{
				{
					Key:      "refund-over-limit",
					Title:    "A refund above the automatic limit waits for a manager.",
					Complete: true,
					Steps: []StoryStep{
						{Key: "ask-refund", ActorKey: "customer", Summary: "Customer asks for a refund", Kind: "start"},
						{Key: "refund-paid", ActorKey: "manager", Summary: "Manager approves and pays", Kind: "outcome"},
					},
				},
				{
					Key:      "store-credit-within-limit",
					Title:    "A small refund is issued as instant store credit.",
					Complete: true,
					Steps: []StoryStep{
						{Key: "ask-credit", ActorKey: "customer", Summary: "Customer asks for credit", Kind: "start"},
						{Key: "credit-issued", ActorKey: "agent", Summary: "Agent issues store credit", Kind: "outcome"},
					},
				},
				{
					Key:      "disputed-chargeback",
					Title:    "A customer opens a bank chargeback.",
					Complete: false,
				},
			},
		},
	}

	gen1, err := starter.generateWithTable(t, round1Stories)
	require.NoError(t, err)
	assert.Equal(t, []StoryScenario{
		{
			Story:    "Refunds",
			Key:      "refund-over-limit",
			Scenario: "refund_over_limit",
			Hook:     "RefundOverLimit",
		},
		{
			Story:    "Refunds",
			Key:      "store-credit-within-limit",
			Scenario: "store_credit_within_limit",
			Hook:     "StoreCreditWithinLimit",
		},
	}, gen1.Included)
	assert.Equal(t, []StoryDraft{
		{Story: "Refunds", Key: "disputed-chargeback"},
	}, gen1.Excluded)

	suiteGo1 := string(gen1.Files["gen/evals/shop_acceptance/suite.go"])
	require.NotEmpty(t, suiteGo1)
	assert.Contains(t, suiteGo1, "RefundOverLimit(context.Context) (eval.Result, error)")
	assert.Contains(t, suiteGo1, "StoreCreditWithinLimit(context.Context) (eval.Result, error)")
	assert.NotContains(t, suiteGo1, "DisputedChargeback")

	// With the starter's unchanged hooks, building the suite command fails
	// naming the missing methods on *acceptance.Hooks.
	modDir := starter.stage(t, fullTree, gen1.Files)
	_, buildOut, buildErr := buildEvalCommand(t, modDir)
	require.Error(t, buildErr, "unchanged starter hooks must fail to compile until flow methods are implemented")
	assert.Contains(t, buildOut, "RefundOverLimit")

	// Implementing the two methods allows the suite command to build and
	// --describe lists the Story scenarios after the starter's own scenarios.
	hooksWithRound1 := fullTree["acceptance/acceptance.go"] + `
func (h *Hooks) RefundOverLimit(ctx context.Context) (eval.Result, error) {
	return eval.Result{}, nil
}

func (h *Hooks) StoreCreditWithinLimit(ctx context.Context) (eval.Result, error) {
	return eval.Result{}, nil
}
`
	require.NoError(t, os.WriteFile(filepath.Join(modDir, "acceptance", "acceptance.go"), []byte(hooksWithRound1), 0o600))
	bin1, buildOut, buildErr := buildEvalCommand(t, modDir)
	require.NoError(t, buildErr, "compile with round 1 hooks:\n%s", buildOut)
	decl1 := describeEvalSuite(t, bin1)
	assert.Equal(t, "shop_acceptance", decl1.ID)
	assert.Equal(t, []string{
		"prices_tea",
		"unknown_item",
		"refund_over_limit",
		"store_credit_within_limit",
	}, scenarioIDs(decl1))

	// Round 2: remove one flow (store-credit-within-limit), rename a flow key
	// (disputed-chargeback -> chargeback-review, now complete, plus test
	// renaming store-credit-within-limit -> instant-store-credit while removing
	// a prior flow), and only relabel a step on refund-over-limit.
	// First establish a 3-flow state so Round 2 removes one finished flow,
	// renames another finished flow's key, and relabels a step on the third.
	baseline3Stories := []StorySummary{
		{
			Name: "Refunds",
			Flows: []StoryFlow{
				{
					Key:      "refund-over-limit",
					Title:    "A refund above the automatic limit waits for a manager.",
					Complete: true,
					Steps: []StoryStep{
						{Key: "ask-refund", ActorKey: "customer", Summary: "Customer asks for a refund", Kind: "start"},
						{Key: "refund-paid", ActorKey: "manager", Summary: "Manager approves and pays", Kind: "outcome"},
					},
				},
				{
					Key:      "store-credit-within-limit",
					Title:    "A small refund is issued as instant store credit.",
					Complete: true,
				},
				{
					Key:      "vip-exchange",
					Title:    "A VIP exchange ships immediately.",
					Complete: true,
				},
			},
		},
	}
	gen3, err := starter.generateWithTable(t, baseline3Stories)
	require.NoError(t, err)
	hooksWith3 := hooksWithRound1 + `
func (h *Hooks) VipExchange(ctx context.Context) (eval.Result, error) {
	return eval.Result{}, nil
}
`
	fullTree["acceptance/acceptance.go"] = hooksWith3
	modDir3 := starter.stage(t, fullTree, gen3.Files)
	bin3, buildOut, buildErr := buildEvalCommand(t, modDir3)
	require.NoError(t, buildErr, "compile with 3-flow hooks:\n%s", buildOut)
	assert.Equal(t, []string{
		"prices_tea",
		"unknown_item",
		"refund_over_limit",
		"store_credit_within_limit",
		"vip_exchange",
	}, scenarioIDs(describeEvalSuite(t, bin3)))

	// Now run the second round with:
	// - vip-exchange removed,
	// - store-credit-within-limit key renamed to instant-store-credit,
	// - refund-over-limit's step summary relabeled without changing its key.
	round2Stories := []StorySummary{
		{
			Name: "Refunds",
			Flows: []StoryFlow{
				{
					Key:      "refund-over-limit",
					Title:    "A refund above the automatic limit waits for a manager.",
					Complete: true,
					Steps: []StoryStep{
						{
							Key:      "ask-refund",
							ActorKey: "customer",
							Summary:  "Customer submits a refund request with receipt",
							Kind:     "start",
						},
						{
							Key:      "refund-paid",
							ActorKey: "manager",
							Summary:  "Regional manager approves and triggers payout",
							Kind:     "outcome",
						},
					},
				},
				{
					Key:      "instant-store-credit",
					Title:    "A small refund is issued as instant store credit.",
					Complete: true,
				},
			},
		},
	}
	gen2, err := starter.generateWithTable(t, round2Stories)
	require.NoError(t, err)
	assert.Equal(t, []StoryScenario{
		{
			Story:    "Refunds",
			Key:      "refund-over-limit",
			Scenario: "refund_over_limit",
			Hook:     "RefundOverLimit",
		},
		{
			Story:    "Refunds",
			Key:      "instant-store-credit",
			Scenario: "instant_store_credit",
			Hook:     "InstantStoreCredit",
		},
	}, gen2.Included)
	assert.Empty(t, gen2.Excluded)

	suiteGo2 := string(gen2.Files["gen/evals/shop_acceptance/suite.go"])
	assert.Contains(t, suiteGo2, "RefundOverLimit(context.Context) (eval.Result, error)")
	assert.Contains(t, suiteGo2, "InstantStoreCredit(context.Context) (eval.Result, error)")
	assert.NotContains(t, suiteGo2, "StoreCreditWithinLimit")
	assert.NotContains(t, suiteGo2, "VipExchange")

	// Before adding InstantStoreCredit, compilation fails naming only the
	// renamed method (RefundOverLimit is unchanged).
	modDir2 := starter.stage(t, fullTree, gen2.Files)
	_, buildOut, buildErr = buildEvalCommand(t, modDir2)
	require.Error(t, buildErr)
	assert.Contains(t, buildOut, "InstantStoreCredit")

	// Adding InstantStoreCredit while keeping the old StoreCreditWithinLimit and
	// VipExchange methods on *Hooks compiles cleanly and updates --describe for
	// only the removed and renamed scenarios.
	hooksWithRound2 := hooksWith3 + `
func (h *Hooks) InstantStoreCredit(ctx context.Context) (eval.Result, error) {
	return eval.Result{}, nil
}
`
	require.NoError(t, os.WriteFile(filepath.Join(modDir2, "acceptance", "acceptance.go"), []byte(hooksWithRound2), 0o600))
	bin2, buildOut, buildErr := buildEvalCommand(t, modDir2)
	require.NoError(t, buildErr, "old hand-written methods must still compile alongside the renamed hook:\n%s", buildOut)
	decl2 := describeEvalSuite(t, bin2)
	assert.Equal(t, []string{
		"prices_tea",
		"unknown_item",
		"refund_over_limit",
		"instant_store_credit",
	}, scenarioIDs(decl2))
}

// TestGenerateWithAnEmptyStoryTableAddsNoScenario generates a standalone
// evaluator with a Story table that has no row, for no Story and for a Story
// with only drafts: gen/ is what the module generates without a table, and
// only the test program's section in AGENTS_QUICKSTART.md says what the table
// declares.
func TestGenerateWithAnEmptyStoryTableAddsNoScenario(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	files := legacyEvalModule(t)
	files["acceptance/hooks.go"] = "package acceptance\n"
	plain, err := testEvaluator.Generate(t.Context(), files)
	require.NoError(t, err)
	const sentence = "`design/story_tests.go` declares one scenario per finished flow"
	assert.NotContains(t, string(plain[quickstartPath]), sentence, "a module without a table is not told about one")

	cases := []struct {
		name         string
		stories      []StorySummary
		wantExcluded []StoryDraft
	}{
		{
			name:    "nil stories",
			stories: nil,
		},
		{
			name: "only incomplete drafts",
			stories: []StorySummary{
				{
					Name: "Refunds",
					Flows: []StoryFlow{
						{Key: "draft-one", Title: "First draft", Complete: false},
						{Key: "draft-two", Title: "Second draft", Complete: false},
					},
				},
			},
			wantExcluded: []StoryDraft{
				{Story: "Refunds", Key: "draft-one"},
				{Story: "Refunds", Key: "draft-two"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := generateWithTable(t, files, tc.stories, testEvaluator.Generate)
			require.NoError(t, err)
			assert.Empty(t, got.Included)
			assert.Equal(t, tc.wantExcluded, got.Excluded)
			assert.Contains(t, string(got.Files[quickstartPath]), sentence)
			withoutGuide := func(files map[string][]byte) map[string][]byte {
				out := maps.Clone(files)
				delete(out, quickstartPath)
				return out
			}
			assert.Equal(t, withoutGuide(plain), withoutGuide(got.Files))
		})
	}
}

// TestGenerateWithAStoryTableRejectsFlowCollisionsAndSuiteCountErrors names
// both flows of a collision before generating, a flow that collides with a
// scenario written by hand, and a design with no suite or two, whether or not
// the table has a row.
func TestGenerateWithAStoryTableRejectsFlowCollisionsAndSuiteCountErrors(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	singleSuiteDesign := `package design
import (
	. "goa.design/goa-ai/eval/dsl"
	. "goa.design/goa/v3/dsl"
)
var _ = Service("orders", func() {
	Method("get_order", func() {
		Payload(String)
		Result(String)
		HTTP(func() { GET("/orders/{id}") })
	})
})
var _ = Suite("orders_acceptance", func() {
	Description("Acceptance suite.")
	Timeout("30s")
	Scenario("prices_tea", func() {
		Description("Existing manual scenario.")
	})
})
`
	twoSuitesDesign := singleSuiteDesign + `
var _ = Suite("second_suite", func() {
	Description("Second suite.")
	Timeout("30s")
	Scenario("other_scenario", func() {
		Description("Other scenario.")
	})
})
`
	singleSuiteFiles := testmodule.Snapshot(t, "", singleSuiteDesign)
	// The design keeps importing the evaluation DSL, as a test module's does,
	// so its module requires Goa-AI, which the table imports.
	zeroSuitesFiles := testmodule.Snapshot(t, "",
		singleSuiteDesign[:strings.Index(singleSuiteDesign, "var _ = Suite(")]+"var _ = Suite\n")
	twoSuitesFiles := testmodule.Snapshot(t, "", twoSuitesDesign)

	cases := []struct {
		name    string
		files   map[string]string
		stories []StorySummary
		wantErr []string
	}{
		{
			name:  "two Stories sharing a finished flow key",
			files: singleSuiteFiles,
			stories: []StorySummary{
				{
					Name:  "Refunds",
					Flows: []StoryFlow{{Key: "refund-over-limit", Title: "First", Complete: true}},
				},
				{
					Name:  "Disputes",
					Flows: []StoryFlow{{Key: "refund-over-limit", Title: "Second", Complete: true}},
				},
			},
			wantErr: []string{
				`"refund-over-limit" in story "Refunds"`,
				`"refund-over-limit" in story "Disputes"`,
				`scenario "refund_over_limit"`,
			},
		},
		{
			name:  "a-b and a_b map to the same scenario",
			files: singleSuiteFiles,
			stories: []StorySummary{
				{
					Name: "Refunds",
					Flows: []StoryFlow{
						{Key: "a-b", Title: "Hyphen flow", Complete: true},
						{Key: "a_b", Title: "Underscore flow", Complete: true},
					},
				},
			},
			wantErr: []string{
				`"a-b" in story "Refunds"`,
				`"a_b" in story "Refunds"`,
				`scenario "a_b"`,
			},
		},
		{
			name:  "flow colliding with a manually declared scenario",
			files: singleSuiteFiles,
			stories: []StorySummary{
				{
					Name:  "Refunds",
					Flows: []StoryFlow{{Key: "prices-tea", Title: "Collides with manual prices_tea", Complete: true}},
				},
			},
			wantErr: []string{
				`scenario name "prices_tea" duplicates scenario "prices_tea"`,
				`both generate hook method "PricesTea"`,
			},
		},
		{
			name:  "zero suites declared when a finished flow is present",
			files: zeroSuitesFiles,
			stories: []StorySummary{
				{
					Name:  "Refunds",
					Flows: []StoryFlow{{Key: "refund-over-limit", Title: "Needs a suite", Complete: true}},
				},
			},
			wantErr: []string{
				"Story table (design/story_tests.go): the test module must declare exactly one evaluation suite, but its design declares 0",
				"keep exactly one Suite(...) in design/",
			},
		},
		{
			name:    "zero suites declared with no finished flow",
			files:   zeroSuitesFiles,
			stories: nil,
			wantErr: []string{"the test module must declare exactly one evaluation suite, but its design declares 0"},
		},
		{
			name:  "two suites declared when a finished flow is present",
			files: twoSuitesFiles,
			stories: []StorySummary{
				{
					Name:  "Refunds",
					Flows: []StoryFlow{{Key: "refund-over-limit", Title: "Needs one suite", Complete: true}},
				},
			},
			wantErr: []string{
				"Story table (design/story_tests.go): the test module must declare exactly one evaluation suite, but its design declares 2",
				"keep exactly one Suite(...) in design/",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := generateWithTable(t, tc.files, tc.stories, testEvaluator.Generate)
			require.Error(t, err)
			for _, w := range tc.wantErr {
				assert.ErrorContains(t, err, w)
			}
		})
	}
}

// TestGenerateWithAStoryTableQuotesSpecialTitlesAndBlankTitles generates
// scenarios whose descriptions hold quotes, a backtick, backslashes and a line
// break, or the flow's key for a blank title, and builds the program.
func TestGenerateWithAStoryTableQuotesSpecialTitlesAndBlankTitles(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	starter := starterEvalModule(t)
	fullTree := starter.fullTree
	specialTitle := "Line 1: \"quoted\" `backtick` \\backslash\\\nLine 2"
	stories := []StorySummary{
		{
			Name: "Refunds",
			Flows: []StoryFlow{
				{
					Key:      "tricky-title",
					Title:    specialTitle,
					Complete: true,
				},
				{
					Key:      "blank-title-flow",
					Title:    "",
					Complete: true,
				},
			},
		},
	}

	gen, err := starter.generateWithTable(t, stories)
	require.NoError(t, err)
	suiteGo := string(gen.Files["gen/evals/shop_acceptance/suite.go"])
	assert.Contains(t, suiteGo, `Description: "Line 1: \"quoted\" `+"`"+`backtick`+"`"+` \\backslash\\\nLine 2"`)
	assert.Contains(t, suiteGo, `Description: "blank-title-flow"`)

	fullTree["acceptance/acceptance.go"] += `
func (h *Hooks) TrickyTitle(ctx context.Context) (eval.Result, error) {
	return eval.Result{}, nil
}

func (h *Hooks) BlankTitleFlow(ctx context.Context) (eval.Result, error) {
	return eval.Result{}, nil
}
`
	modDir := starter.stage(t, fullTree, gen.Files)
	bin, buildOut, buildErr := buildEvalCommand(t, modDir)
	require.NoError(t, buildErr, "compile generated suite with special characters:\n%s", buildOut)
	assert.Equal(t, []string{
		"prices_tea",
		"unknown_item",
		"tricky_title",
		"blank_title_flow",
	}, scenarioIDs(describeEvalSuite(t, bin)))
}

func TestEvaluateAndGeneratePreserveGoaOnlyTargetWithGoModOnlyGoaAIChecksum(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	// Build a tidy module that requires goa-ai, then strip goa-ai's zip
	// checksum line from go.sum while keeping its /go.mod checksum line and a
	// design that imports only Goa.
	withGoaAI := testmodule.Snapshot(t, "", strings.Replace(minimalDesign, "package design\n", "package design\nimport _ \"goa.design/goa-ai/dsl\"\n", 1))
	goaAIVer := testmodule.HighbayVersion(t, harnessGoaAIModule)
	zipPrefix := harnessGoaAIModule + " " + goaAIVer + " h1:"
	goModPrefix := harnessGoaAIModule + " " + goaAIVer + "/go.mod h1:"

	var keptLines []string
	hasGoModSum := false
	for _, line := range strings.Split(withGoaAI["go.sum"], "\n") {
		if strings.HasPrefix(line, zipPrefix) {
			continue
		}
		if strings.HasPrefix(line, goModPrefix) {
			hasGoModSum = true
		}
		keptLines = append(keptLines, line)
	}
	require.True(t, hasGoModSum, "expected /go.mod checksum line for %s %s", harnessGoaAIModule, goaAIVer)

	files := map[string]string{
		"go.mod":           withGoaAI["go.mod"],
		"go.sum":           strings.Join(keptLines, "\n"),
		"design/design.go": minimalDesign,
	}
	require.NotContains(t, files["go.sum"], zipPrefix)

	res, err := testEvaluator.Evaluate(t.Context(), files)
	require.NoError(t, err)
	assert.Contains(t, res.Declarations, "Service:orders/Method:get_order")

	genFiles, err := testEvaluator.Generate(t.Context(), files)
	require.NoError(t, err)
	assert.Contains(t, genFiles, "gen/orders/service.go")

}

// tableGeneration is what generateWithTable returns: the generated files and
// the Story's finished and unfinished flows.
type tableGeneration struct {
	// Files is Generate's output for the module with its Story table.
	Files map[string][]byte
	// Included lists the scenarios the table requires.
	Included []StoryScenario
	// Excluded lists the unfinished flows the table leaves out.
	Excluded []StoryDraft
}

// generateWithTable renders the Story table into the evaluator snapshot before
// passing it to the generation entrypoint for that module layout.
func generateWithTable(
	t *testing.T, files map[string]string, stories []StorySummary,
	generate func(context.Context, map[string]string) (map[string][]byte, error),
) (tableGeneration, error) {
	t.Helper()
	module := fstest.MapFS{}
	for p, content := range files {
		module[p] = &fstest.MapFile{Data: []byte(content)}
	}
	table, included, err := StoryTests(module, stories)
	if err != nil {
		return tableGeneration{}, err
	}
	_, excluded, err := StoryScenarios(stories)
	require.NoError(t, err)
	withTable := maps.Clone(files)
	withTable[StoryTestsPath] = string(table)
	generated, err := generate(t.Context(), withTable)
	if err != nil {
		return tableGeneration{}, err
	}
	return tableGeneration{Files: generated, Included: included, Excluded: excluded}, nil
}

// starterEvalModule returns the shared baseline and a private mutable copy of
// the evaluator's authored files. The first requester owns setup diagnostics.
func starterEvalModule(t *testing.T) starterEvalFixture {
	t.Helper()
	starterEvalOnce.Do(func() {
		starterEvalOwner = t.Name()
		fixture := prepareStarterEvalModule(t)
		preparedStarter = &fixture
	})
	require.NotNil(t, preparedStarter, "starter preparation failed in %s; see its diagnostics", starterEvalOwner)
	fixture := *preparedStarter
	fixture.fullTree = maps.Clone(fixture.fullTree)
	return fixture
}

// prepareStarterEvalModule renders the worked example's authored system and
// evaluator. It generates the parent's contracts before tidying the evaluator's
// runtime imports.
func prepareStarterEvalModule(t *testing.T) starterEvalFixture {
	t.Helper()
	repoRoot, err := filepath.Abs("../..")
	require.NoError(t, err)
	rawMod, err := os.ReadFile(filepath.Join(repoRoot, "go.mod"))
	require.NoError(t, err)
	mod, err := modfile.Parse("go.mod", rawMod, nil)
	require.NoError(t, err)
	replacer := strings.NewReplacer(
		"[[.Module]]", starterModule, "[[.Name]]", "shop", "[[.Pkg]]", "shop",
		"[[.GoVersion]]", mod.Go.Version,
		"[[.GoaVersion]]", testmodule.HighbayVersion(t, harnessGoaModule),
		"[[.GoaAIVersion]]", testmodule.HighbayVersion(t, harnessGoaAIModule),
		"[[.ModelVersion]]", testmodule.HighbayVersion(t, harnessModelModule),
		"[[.StoryVersion]]", testmodule.HighbayVersion(t, harnessStoryModule),
	)
	templates := os.DirFS(filepath.Join(repoRoot, "internal/scaffold/templates/example"))
	authored := renderStarterFixture(t, templates, "candidate", replacer, func(name string) bool {
		return name == "go.mod" || IsAuthoredDesignPath(name)
	})
	parent := testmodule.Tidy(t, authored)
	delete(authored, "go.mod")
	manifests := map[string]string{"go.mod": parent["go.mod"], "go.sum": parent["go.sum"]}
	system, err := testEvaluator.EvaluateSystem(t.Context(), authored, manifests)
	require.NoError(t, err)
	require.Empty(t, system.Diagnostics)
	closure := make(map[string]string)
	for name, content := range authored {
		if IsContractClosurePath(name) {
			closure[name] = content
		}
	}
	base := ContractFilesClosure{Files: closure, Manifests: manifests, DesignDeps: system.DesignDeps}
	goSources := maps.Clone(closure)
	maps.Copy(goSources, manifests)
	contracts, err := testEvaluator.Generate(t.Context(), goSources)
	require.NoError(t, err)
	// The eval package compiles the base's Go contracts, without building
	// the candidate commands or importing implementation packages.
	for name, content := range contracts {
		if strings.HasPrefix(name, "gen/") && strings.HasSuffix(name, ".go") {
			parent[name] = string(content)
		}
	}
	parentDir := t.TempDir()
	require.NoError(t, stageSnapshot(parentDir, parent))

	fullTree := renderStarterFixture(t, templates, "eval", replacer, func(name string) bool {
		return name == "go.mod" || strings.HasSuffix(name, ".go")
	})
	evalDir := filepath.Join(parentDir, TestModuleDir)
	require.NoError(t, stageSnapshot(evalDir, map[string]string{
		"go.mod": fullTree["go.mod"], "design/design.go": fullTree["design/design.go"],
	}))
	tidyC4Fixture(t, evalDir, goEnv())
	input := map[string]string{
		"design/design.go": fullTree["design/design.go"], "acceptance/acceptance.go": fullTree["acceptance/acceptance.go"],
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		raw, err := os.ReadFile(filepath.Join(evalDir, name))
		require.NoError(t, err)
		input[name] = string(raw)
		fullTree[name] = string(raw)
	}
	// Use the starter's real Story for the baseline command. Later tests can
	// compile Story revisions directly against the same parent contract.
	root, err := os.OpenRoot(parentDir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	eval, err := root.OpenRoot(TestModuleDir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, eval.Close()) })
	generated, err := testEvaluator.GenerateSystemSuite(t.Context(), root, eval, input, starterModule)
	require.NoError(t, err)

	runtimeFiles := maps.Clone(fullTree)
	delete(runtimeFiles, "design/design.go")
	delete(runtimeFiles, "go.mod")
	delete(runtimeFiles, "go.sum")
	for name, content := range generated {
		runtimeFiles[name] = string(content)
	}
	require.NoError(t, stageSnapshot(evalDir, runtimeFiles))
	const runtimeModule = "github.com/goadesign/highbay"
	require.NoError(t, os.WriteFile(filepath.Join(evalDir, "go.mod"),
		[]byte(input["go.mod"]+"\nrequire "+runtimeModule+" "+testmodule.StudioHighbayVersion+"\n"), 0o600))
	tidyC4Fixture(t, evalDir, goEnv())
	for _, name := range []string{"go.mod", "go.sum"} {
		raw, err := os.ReadFile(filepath.Join(evalDir, name))
		require.NoError(t, err)
		fullTree[name] = string(raw)
	}
	return starterEvalFixture{parent: parent, base: base, input: input, fullTree: fullTree, generated: generated}
}

// renderStarterFixture reads only the starter templates needed by the tests.
func renderStarterFixture(
	t *testing.T, templates fs.FS, root string, replacer *strings.Replacer, keep func(string) bool,
) map[string]string {
	t.Helper()
	files := make(map[string]string)
	err := fs.WalkDir(templates, root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(name, root+"/"), ".tmpl"), "_name_", "shop")
		if !keep(rel) {
			return nil
		}
		raw, err := fs.ReadFile(templates, name)
		if err == nil {
			files[rel] = replacer.Replace(string(raw))
		}
		return err
	})
	require.NoError(t, err)
	return files
}

// generateWithTable exercises the Studio compiler's agreed-parent path while
// the test supplies revisions to the scenario table.
func (s starterEvalFixture) generateWithTable(t *testing.T, stories []StorySummary) (tableGeneration, error) {
	t.Helper()
	return generateWithTable(t, s.input, stories, func(ctx context.Context, files map[string]string) (map[string][]byte, error) {
		return testEvaluator.GenerateSuite(ctx, s.base, files)
	})
}

// stage writes the prepared system and a test's evaluator into adjacent modules.
func (s starterEvalFixture) stage(t *testing.T, files map[string]string, generated map[string][]byte) string {
	t.Helper()
	parent := t.TempDir()
	require.NoError(t, stageSnapshot(parent, s.parent))
	dir := filepath.Join(parent, TestModuleDir)
	evalFiles := maps.Clone(files)
	for name, content := range generated {
		evalFiles[name] = string(content)
	}
	require.NoError(t, stageSnapshot(dir, evalFiles))
	return dir
}

// buildEvalCommand runs `go build -mod=readonly` on the generated program,
// ./gen/cmd/shop-evals, in dir and returns the output binary path, combined
// compiler output, and build error.
func buildEvalCommand(t *testing.T, dir string) (string, string, error) {
	t.Helper()
	bin := filepath.Join(dir, "shop-evals")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-trimpath", "-buildvcs=false", "-mod=readonly", "-o", bin, "./gen/cmd/shop-evals")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off", "GOTOOLCHAIN=local")
	out, err := cmd.CombinedOutput()
	return bin, string(out), err
}

// describeEvalSuite runs the compiled suite binary with --describe and decodes
// its JSON suite.Declaration output.
func describeEvalSuite(t *testing.T, bin string) suite.Declaration {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, "--describe")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "--describe output:\n%s", out)
	var decl suite.Declaration
	require.NoError(t, json.Unmarshal(out, &decl))
	return decl
}

// scenarioIDs returns the ordered scenario IDs in decl.
func scenarioIDs(decl suite.Declaration) []string {
	ids := make([]string, 0, len(decl.Scenarios))
	for _, sc := range decl.Scenarios {
		ids = append(ids, sc.ID)
	}
	return ids
}
