// Package designeval tests the evaluation of portable Story declarations
// alongside Goa designs and in Story-only modules.
package designeval

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/testmodule"
)

func TestEvaluateProgramSpecializesStoryLoading(t *testing.T) {
	withoutStory := evaluateProgram(designLoad{modules: map[string]bool{
		harnessGoaModule: true,
	}}, false)
	require.Len(t, withoutStory, 1)
	assert.Contains(t, withoutStory, "main.go")
	assert.NotContains(t, withoutStory, "story.go")
	assert.NotContains(t, withoutStory["main.go"], harnessStoryModule)
	assert.NotContains(t, withoutStory["main.go"], "storySummaries")
	assert.NotContains(t, withoutStory["main.go"], "storySummary")
	assert.NotContains(t, withoutStory["main.go"], "hadGoaAPI")

	withStory := evaluateProgram(designLoad{modules: map[string]bool{
		harnessGoaModule:   true,
		harnessStoryModule: true,
	}}, false)
	require.Len(t, withStory, 2)
	assert.Contains(t, withStory["main.go"], "Stories       []storySummary")
	assert.Contains(t, withStory["main.go"], "hadGoaAPI := goaexpr.Root.API != nil || len(goaexpr.Root.Services) > 0")
	assert.Contains(t, withStory["main.go"], "out.Stories = storySummaries()")
	assert.Contains(t, withStory["main.go"], "if (hadGoaAPI || len(out.Stories) == 0) && api != nil")
	assert.Contains(t, withStory["story.go"], `storyexpr "github.com/goadesign/highbay/story/expr"`)
	assert.True(t, strings.HasPrefix(withStory["story.go"], "package main\n"), "story_reader.go becomes the program's story.go")
	assert.Contains(t, withStory["story.go"], "func storySummaries(")
}

func TestEvaluateObservesStoryOnlyAndCombinedDesigns(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	ctx := t.Context()
	refundSource, err := os.ReadFile(filepath.Join("testdata", "refund_story.go.txt"))
	require.NoError(t, err)
	refundData, err := os.ReadFile(filepath.Join("testdata", "refund_story.json"))
	require.NoError(t, err)
	var refunds []StorySummary
	require.NoError(t, json.Unmarshal(refundData, &refunds))

	t.Run("story_only_with_helper_package_and_unfinished_drafts", func(t *testing.T) {
		files := storySnapshot(t, preCompleteSourcesGoa, map[string]string{
			"design/z_refunds.go": string(refundSource),
			"storyhelpers/actors.go": `package storyhelpers

import . "github.com/goadesign/highbay/story/dsl"

const (
	WarehouseWorker   = "warehouse-worker"
	InsuranceAgent    = "insurance-agent"
	ComplianceOfficer = "compliance-officer"
)

func DeclareReturnActors() {
	Actor(WarehouseWorker, "Warehouse Worker", func() {
		Description("Inspects returned parcels")
	})
	Actor(InsuranceAgent, "Insurance Agent", func() {
		Description("Reviews damaged-parcel claims")
	})
	Actor(ComplianceOfficer, "Compliance Officer", func() {
		Description("Audits high-value write-offs")
	})
}
`,
			"design/stories.go": `package design

import (
	"example.com/story-design/storyhelpers"
	. "github.com/goadesign/highbay/story/dsl"
)

var _ = Story("Warehouse Returns", func() {
	Description("Handles damaged returns and carrier claims")
	storyhelpers.DeclareReturnActors()

	Flow("damaged-claim-approved", "Damaged parcel claim is approved", func() {
		Description("Complete path from damaged parcel intake to payout")
		Trigger("parcel-received", storyhelpers.WarehouseWorker, "Logs a damaged return parcel", func() {
			Description("Photos and barcode attached")
		})
		Happens("claim-submitted", "The insurance agent approves the damaged parcel claim", func() {
			After("parcel-received")
		})
		Happens("refund-authorized", "The warehouse marks the return ready for payout", func() {
			After("claim-submitted")
			AsOutcome()
		})
	})

	Flow("missing-start-draft", "Draft flow without a starting step", func() {
		Happens("audit-logged", "The compliance officer records an audit note")
		Happens("audit-filed", "The compliance officer archives the audit record", func() {
			After("audit-logged")
			AsOutcome()
		})
	})

	Flow("missing-outcome-draft", "Draft flow without an outcome", func() {
		Trigger("claim-opened", storyhelpers.InsuranceAgent, "Opens a manual review")
	})

	Flow("write-off-review", "Write-off with a flow-level decision", func() {
		Trigger("high-value-return", storyhelpers.WarehouseWorker, "Flags a return over the write-off limit")
		Happens("write-off-recorded", "The compliance officer records the write-off decision", func() {
			After("high-value-return")
			AsOutcome()
		})
		Decision("write-off-threshold", "Which threshold requires compliance sign-off?", func() {
			Description("Applies to damaged warehouse stock")
			DraftOption("$500")
			DraftOption("$1,000")
		})
	})

	Flow("carrier-dispute-review", "Carrier dispute with a step-level decision", func() {
		Trigger("carrier-dispute", storyhelpers.WarehouseWorker, "Opens a carrier damage dispute", func() {
			Decision("carrier-evidence", "Is a signed carrier manifest required?", func() {
				DraftOption("Signed manifest")
				DraftOption("Carrier tracking record")
			})
		})
		Happens("dispute-sent", "The insurance agent sends the dispute packet to the carrier", func() {
			After("carrier-dispute")
			AsOutcome()
		})
	})
})

var _ = Story("Carrier Settlements", func() {
	Description("Monthly carrier reconciliation")
	Actor(storyhelpers.InsuranceAgent, "Insurance Agent")

	Flow("monthly-close", "Monthly settlement closes cleanly", func() {
		Trigger("statement-imported", storyhelpers.InsuranceAgent, "Imports the monthly carrier statement")
		Happens("ledger-balanced", "The insurance agent confirms the carrier ledger balances", func() {
			After("statement-imported")
			AsOutcome()
		})
	})
})
`,
		})

		res, err := testEvaluator.Evaluate(ctx, ModuleSnapshot{Files: files})
		require.NoError(t, err)
		assert.Empty(t, res.SystemName, "Story-only design must not fabricate a Goa system name")
		assert.Empty(t, res.Containers, "Story-only design declares no architecture containers")
		assert.Empty(t, res.Edges)
		assert.NotContains(t, res.Declarations, "API:API")

		want := []StorySummary{
			{
				Name:        "Warehouse Returns",
				Description: "Handles damaged returns and carrier claims",
				Actors: []StoryActor{
					{
						Key:         "warehouse-worker",
						Title:       "Warehouse Worker",
						Description: "Inspects returned parcels",
					},
					{
						Key:         "insurance-agent",
						Title:       "Insurance Agent",
						Description: "Reviews damaged-parcel claims",
					},
					{
						Key:         "compliance-officer",
						Title:       "Compliance Officer",
						Description: "Audits high-value write-offs",
					},
				},
				Flows: []StoryFlow{
					{
						Key:         "damaged-claim-approved",
						Title:       "Damaged parcel claim is approved",
						Description: "Complete path from damaged parcel intake to payout",
						Complete:    true,
						Steps: []StoryStep{
							{
								Key:         "parcel-received",
								ActorKey:    "warehouse-worker",
								Summary:     "Logs a damaged return parcel",
								Description: "Photos and barcode attached",
								Kind:        "start",
							},
							{
								Key:     "claim-submitted",
								Summary: "The insurance agent approves the damaged parcel claim",
								Kind:    "step",
							},
							{
								Key:     "refund-authorized",
								Summary: "The warehouse marks the return ready for payout",
								Kind:    "outcome",
							},
						},
					},
					{
						Key:      "missing-start-draft",
						Title:    "Draft flow without a starting step",
						Complete: false,
						Steps: []StoryStep{
							{
								Key:     "audit-logged",
								Summary: "The compliance officer records an audit note",
								Kind:    "step",
							},
							{
								Key:     "audit-filed",
								Summary: "The compliance officer archives the audit record",
								Kind:    "outcome",
							},
						},
					},
					{
						Key:      "missing-outcome-draft",
						Title:    "Draft flow without an outcome",
						Complete: false,
						Steps: []StoryStep{
							{
								Key:      "claim-opened",
								ActorKey: "insurance-agent",
								Summary:  "Opens a manual review",
								Kind:     "start",
							},
						},
					},
					{
						Key:      "write-off-review",
						Title:    "Write-off with a flow-level decision",
						Complete: true,
						Steps: []StoryStep{
							{
								Key:      "high-value-return",
								ActorKey: "warehouse-worker",
								Summary:  "Flags a return over the write-off limit",
								Kind:     "start",
							},
							{
								Key:     "write-off-recorded",
								Summary: "The compliance officer records the write-off decision",
								Kind:    "outcome",
							},
						},
					},
					{
						Key:      "carrier-dispute-review",
						Title:    "Carrier dispute with a step-level decision",
						Complete: true,
						Steps: []StoryStep{
							{
								Key:      "carrier-dispute",
								ActorKey: "warehouse-worker",
								Summary:  "Opens a carrier damage dispute",
								Kind:     "start",
							},
							{
								Key:     "dispute-sent",
								Summary: "The insurance agent sends the dispute packet to the carrier",
								Kind:    "outcome",
							},
						},
					},
				},
			},
			{
				Name:        "Carrier Settlements",
				Description: "Monthly carrier reconciliation",
				Actors: []StoryActor{
					{
						Key:   "insurance-agent",
						Title: "Insurance Agent",
					},
				},
				Flows: []StoryFlow{
					{
						Key:      "monthly-close",
						Title:    "Monthly settlement closes cleanly",
						Complete: true,
						Steps: []StoryStep{
							{
								Key:      "statement-imported",
								ActorKey: "insurance-agent",
								Summary:  "Imports the monthly carrier statement",
								Kind:     "start",
							},
							{
								Key:     "ledger-balanced",
								Summary: "The insurance agent confirms the carrier ledger balances",
								Kind:    "outcome",
							},
						},
					},
				},
			},
		}
		// The consumer fixture shares its exact source and complete expected
		// summaries with this existing real evaluation, without another build.
		want = append(want, refunds...)
		assert.Equal(t, want, res.Stories)
	})

	t.Run("combined_story_and_goa_service", func(t *testing.T) {
		files := storySnapshot(t, completeSourcesGoa, map[string]string{
			"design/design.go":    minimalDesign,
			"design/z_refunds.go": string(refundSource),
			"design/story.go": `package design

import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("Order Lookup", func() {
	Actor("customer-support", "Customer Support")
	Flow("lookup-order", "Support looks up an order", func() {
		Trigger("request-order", "customer-support", "Enters the order identifier")
		Happens("order-shown", "Support sees the matching order details", func() {
			After("request-order")
			AsOutcome()
		})
	})
})
`,
		})

		res, err := testEvaluator.Evaluate(ctx, ModuleSnapshot{Files: files})
		require.NoError(t, err)
		assert.Equal(t, "orders", res.SystemName)
		assert.Contains(t, res.Declarations, "API:orders")
		assert.Contains(t, res.Declarations, "Service:orders/Method:get_order")
		require.Len(t, res.Stories, 1+len(refunds))
		assert.Equal(t, "Order Lookup", res.Stories[0].Name)
		require.Len(t, res.Stories[0].Flows, 1)
		assert.True(t, res.Stories[0].Flows[0].Complete)
		assert.Equal(t, refunds, res.Stories[1:], "the consumer fixture matches the complete-source Goa profile too")

		generated, err := testEvaluator.Generate(ctx, ModuleSnapshot{Files: files})
		require.NoError(t, err)
		assert.Contains(t, generated, "gen/orders/service.go")
	})

	t.Run("architecture_only_without_story_preserves_model_and_goa_outputs", func(t *testing.T) {
		goaFiles := testmodule.Snapshot(t, preCompleteSourcesGoa, minimalDesign)
		goaRes, err := testEvaluator.Evaluate(ctx, ModuleSnapshot{Files: goaFiles})
		require.NoError(t, err)
		assert.Equal(t, "orders", goaRes.SystemName)
		assert.Contains(t, goaRes.Declarations, "API:orders")
		assert.Contains(t, goaRes.Declarations, "Service:orders/Method:get_order")
		assert.Empty(t, goaRes.Stories)

		target, err := validateSnapshot(goaFiles)
		require.NoError(t, err)
		evalMod, err := evaluatorGoMod()
		require.NoError(t, err)
		tc, err := resolveToolchainEnv(ctx)
		require.NoError(t, err)
		buildDir := filepath.Join(t.TempDir(), "build")
		logDir := filepath.Join(t.TempDir(), "logs")
		require.NoError(t, os.MkdirAll(buildDir, 0o750))
		require.NoError(t, os.MkdirAll(logDir, 0o750))
		require.NoError(t, stageSnapshot(filepath.Join(buildDir, "target"), goaFiles))
		gocmd := goCommand{bin: filepath.Join(tc.goroot, "bin", "go")}
		input := harnessTarget{module: target, moduleDir: "target"}
		prepared, err := prepareHarnessModule(ctx, gocmd, buildDir, logDir, input, evalMod,
			func(loaded designLoad) map[string]string { return evaluateProgram(loaded, false) }, false)
		require.NoError(t, err)
		assert.Equal(t, preCompleteSourcesGoa, prepared.goa.Version)
		_, storyErr := os.Stat(filepath.Join(buildDir, "story.go"))
		assert.ErrorIs(t, storyErr, os.ErrNotExist)
		harnessGoMod, err := os.ReadFile(filepath.Join(buildDir, "go.mod"))
		require.NoError(t, err)
		assert.NotContains(t, string(harnessGoMod), harnessStoryModule)
		harnessModules, err := gocmd.listModules(ctx, buildDir, filepath.Join(logDir, "verify-modules.log"), "-mod=readonly")
		require.NoError(t, err)
		assert.NotContains(t, harnessModules, harnessStoryModule)

		modelSource := `package design

import m "goa.design/model/dsl"

var _ = m.Design("Architecture", "Model-only system", func() {
	m.SoftwareSystem("Fulfillment", "Order fulfillment system", func() {
		m.Container("Worker", "Processes fulfillment jobs", "Go")
	})
})
`
		modelRes, err := testEvaluator.Evaluate(ctx, ModuleSnapshot{Files: testmodule.Snapshot(t, "", modelSource)})
		require.NoError(t, err)
		assert.Equal(t, "API", modelRes.SystemName)
		assert.Contains(t, modelRes.Declarations, "API:API")
		assert.Contains(t, modelRes.Declarations, "Model:System:Fulfillment")
		assert.Contains(t, modelRes.Declarations, "Model:System:Fulfillment/Container:Worker")
		assert.Len(t, modelRes.Containers, 2)
		assert.Empty(t, modelRes.Stories)
	})
}

func TestEvaluateRejectsInvalidStoryDeclarations(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	ctx := t.Context()

	cases := []struct {
		name    string
		design  string
		wantErr string
	}{
		{
			name: "undeclared_actor_in_step",
			design: `package design

import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("Returns", func() {
	Actor("warehouse-worker", "Warehouse Worker")
	Flow("return-parcel", "Return a parcel", func() {
		Trigger("logged", "ghost-actor", "Logs a parcel")
	})
})
`,
			wantErr: `actor "ghost-actor" is not declared in Story "Returns"`,
		},
		{
			name: "duplicate_step_key_in_flow",
			design: `package design

import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("Returns", func() {
	Actor("warehouse-worker", "Warehouse Worker")
	Flow("return-parcel", "Return a parcel", func() {
		Trigger("logged", "warehouse-worker", "Logs a parcel")
		Happens("logged", "Finishes logging", func() {
			After("logged")
			AsOutcome()
		})
	})
})
`,
			wantErr: `duplicate key "logged"`,
		},
		{
			name: "multiple_starts_in_flow",
			design: `package design

import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("Returns", func() {
	Actor("warehouse-worker", "Warehouse Worker")
	Flow("return-parcel", "Return a parcel", func() {
		Trigger("first-start", "warehouse-worker", "Logs a parcel")
		Trigger("second-start", "warehouse-worker", "Logs another parcel")
	})
})
`,
			wantErr: `flow "return-parcel" has more than one starting step`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := storySnapshot(t, preCompleteSourcesGoa, map[string]string{
				"design/stories.go": tc.design,
			})
			_, err := testEvaluator.Evaluate(ctx, ModuleSnapshot{Files: files})
			require.Error(t, err)
			assert.ErrorContains(t, err, tc.wantErr)
		})
	}
}

// storySnapshot builds a tidy module snapshot requiring github.com/goadesign/highbay/story
// and goa.design/goa/v3 at goaVersion without requiring goa-ai or model unless
// the provided files import them.
func storySnapshot(t *testing.T, goaVersion string, files map[string]string) map[string]string {
	t.Helper()
	out := maps.Clone(files)
	out["go.mod"] = "module example.com/story-design\n\ngo 1.27.3\n\nrequire (\n" +
		"\t" + harnessStoryModule + " " + testmodule.HighbayVersion(t, harnessStoryModule) + "\n" +
		"\t" + harnessGoaModule + " " + goaVersion + "\n)\n"
	return testmodule.Tidy(t, out)
}
