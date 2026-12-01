// This file tests StudioChangeItem computation across all 19 domain kinds and
// GetStudioSnapshot baseline selection across repository_head, greenfield Day-1
// proposals, unrefreshed Day-2 drafts, Day-2 proposals, ReviseChange baseline
// updates across advancing repository commits, confirmed Day-2 cards, and
// waiting mid-build Proposed Revisions.
package controlplane

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designversion"
)

// TestComputeStudioChangesCoversAllLayersAndServiceContainerPropagation verifies
// deterministic added/changed/removed classification across C4, Areas, Flows,
// Steps, Branches, Decisions, Examples, Services, Methods, Agents, Tools,
// Clients, Streams, Pools, and Design Docs, including preserving baseline
// titles on removed items and marking a C4 container changed when its bound
// ServiceContract changes without modifying its C4 box metadata.
func TestComputeStudioChangesCoversAllLayersAndServiceContainerPropagation(t *testing.T) {
	t.Parallel()

	alphaKey := "alpha"
	betaKey := "beta"
	stepS1 := "s1"
	baseModel := `{
		"model": {
			"people": [{"id": "p1", "key": "user", "name": "Operator"}],
			"softwareSystems": [{
				"id": "s1",
				"key": "platform",
				"name": "Platform",
				"containers": [
					{
						"id": "c1",
						"key": "alpha",
						"name": "Alpha API",
						"technology": "Go",
						"components": [{"id": "cmp1", "key": "router", "name": "Router"}],
						"relationships": [{"id": "r1", "key": "alpha_to_beta", "sourceId": "c1", "destinationId": "c2", "description": "Calls Beta"}]
					},
					{
						"id": "c2",
						"key": "beta",
						"name": "Beta Worker",
						"technology": "Go"
					}
				]
			}]
		}
	}`
	afterModel := `{
		"model": {
			"people": [{"id": "p1", "key": "user", "name": "Site Operator"}],
			"softwareSystems": [{
				"id": "s1",
				"key": "platform",
				"name": "Platform",
				"containers": [
					{
						"id": "c1",
						"key": "alpha",
						"name": "Alpha API",
						"technology": "Go",
						"relationships": [{"id": "r1", "key": "alpha_to_gamma", "sourceId": "c1", "destinationId": "c3", "description": "Calls Gamma"}]
					},
					{
						"id": "c3",
						"key": "gamma",
						"name": "Gamma Store",
						"technology": "Go"
					}
				]
			}]
		}
	}`

	before := &designeval.SystemEvaluation{
		ModelJSON: baseModel,
		Areas: []*genhighbay.StudioAreaItem{
			{Key: "ingestion", Title: "Ingestion", OwnedState: []string{"alerts"}},
		},
		Flows: []*genhighbay.StudioFlowItem{{
			Key:      "triage",
			Title:    "Triage",
			Complete: true,
			Decisions: []*genhighbay.StudioDecisionItem{
				{Key: "rollback_gate", FlowKey: "triage", StepKey: &stepS1, Prompt: "Require responder confirmation before rollback?", Options: []*genhighbay.StudioDecisionOptionItem{}},
				{Key: "dedup_window", FlowKey: "triage", Prompt: "How long should duplicate alerts merge?", Options: []*genhighbay.StudioDecisionOptionItem{}},
			},
			Steps: []*genhighbay.StudioFlowStepItem{
				{Key: "s1", Kind: "trigger", Summary: "Receive alert", After: []string{}, Calls: []*genhighbay.StudioFlowCallItem{}, Publishes: []*genhighbay.StudioFlowStreamEventItem{}, Dispatches: []*genhighbay.StudioFlowPoolJobItem{}, Processes: []*genhighbay.StudioFlowPoolJobItem{}},
				{Key: "legacy_step", Kind: "happens", Summary: "Legacy enrichment", After: []string{"s1"}, Calls: []*genhighbay.StudioFlowCallItem{}, Publishes: []*genhighbay.StudioFlowStreamEventItem{}, Dispatches: []*genhighbay.StudioFlowPoolJobItem{}, Processes: []*genhighbay.StudioFlowPoolJobItem{}},
			},
			Branches: []*genhighbay.StudioFlowBranchItem{
				{Label: "invalid_payload", StepKeys: []string{"s1"}},
			},
			Examples: []*genhighbay.StudioFlowExampleItem{
				{Key: "ex1", Title: "Baseline alert", Input: "in", StepValues: map[string]string{}, Expect: "ok", VerificationKind: "deterministic"},
			},
		}},
		ServiceContracts: []*genhighbay.StudioServiceContractItem{
			{
				ServiceKey:   "alpha",
				ContainerKey: &alphaKey,
				Title:        "Alpha API",
				Transports:   []string{"http"},
				AreaKeys:     []string{"ingestion"},
				OwnedState:   []string{"alerts"},
				Methods: []*genhighbay.StudioMethodSummaryItem{
					{Name: "ingest", Kind: "http", Errors: []string{}, DocSymbol: "@method:alpha.ingest"},
				},
				Agents: []*genhighbay.AgentPolicyItem{
					{AgentID: "alpha.triage_agent", MaxExecutionSeconds: 60},
				},
				AgentTools: []*genhighbay.ToolContractItem{
					{ID: "alpha.triage_agent/tools.lookup", Toolset: "tools", Name: "lookup", Description: "Lookup"},
				},
				Clients: []*genhighbay.StudioClientPackageItem{
					{CallerService: "alpha", PackageName: "beta", TargetKey: "beta", Kind: "grpc", Operations: []string{"run"}, DocSymbol: "@client:alpha.beta"},
				},
				Publishes:  []*genhighbay.StudioFlowStreamEventItem{},
				Subscribes: []*genhighbay.StudioFlowStreamEventItem{},
				Dispatches: []*genhighbay.StudioFlowPoolJobItem{},
				Processes:  []*genhighbay.StudioFlowPoolJobItem{},
			},
			{
				ServiceKey:   "beta",
				ContainerKey: &betaKey,
				Title:        "Beta Worker",
				Transports:   []string{"grpc"},
				AreaKeys:     []string{},
				OwnedState:   []string{},
				Methods:      []*genhighbay.StudioMethodSummaryItem{},
				Agents:       []*genhighbay.AgentPolicyItem{},
				AgentTools:   []*genhighbay.ToolContractItem{},
				Clients:      []*genhighbay.StudioClientPackageItem{},
				Publishes:    []*genhighbay.StudioFlowStreamEventItem{},
				Subscribes:   []*genhighbay.StudioFlowStreamEventItem{},
				Dispatches:   []*genhighbay.StudioFlowPoolJobItem{},
				Processes:    []*genhighbay.StudioFlowPoolJobItem{},
			},
		},
		PulseStreams: []*genhighbay.StudioPulseStreamItem{
			{Key: "events", MaxLen: 1000, Topics: map[string]string{"opened": "OpenedEvent"}},
		},
		PulsePools: []*genhighbay.StudioPulsePoolItem{
			{Key: "workers", MaxQueuedJobs: 64, Jobs: map[string]string{"process": "Job"}},
		},
		StudioDocs: &genhighbay.StudioDesignDocsItem{
			MarkdownFiles: map[string]string{
				"docs/design/index.md": "# System v1\n",
				"docs/design/beta.md":  "# Beta\n",
			},
		},
	}

	updatedDesc := "Updated"
	after := &designeval.SystemEvaluation{
		ModelJSON: afterModel,
		Areas: []*genhighbay.StudioAreaItem{
			{Key: "ingestion", Title: "Ingestion", OwnedState: []string{"alerts", "dedup_keys"}},
		},
		Flows: []*genhighbay.StudioFlowItem{{
			Key:      "triage",
			Title:    "Triage",
			Complete: true,
			Decisions: []*genhighbay.StudioDecisionItem{
				{Key: "dedup_window", FlowKey: "triage", Prompt: "How many minutes should duplicate alerts merge?", Options: []*genhighbay.StudioDecisionOptionItem{}},
				{Key: "escalation_policy", FlowKey: "triage", Prompt: "When should paging escalate to secondary on-call?", Options: []*genhighbay.StudioDecisionOptionItem{}},
			},
			Steps: []*genhighbay.StudioFlowStepItem{
				{Key: "s1", Kind: "trigger", Summary: "Receive deduplicated alert", After: []string{}, Calls: []*genhighbay.StudioFlowCallItem{}, Publishes: []*genhighbay.StudioFlowStreamEventItem{}, Dispatches: []*genhighbay.StudioFlowPoolJobItem{}, Processes: []*genhighbay.StudioFlowPoolJobItem{}},
			},
			Branches: []*genhighbay.StudioFlowBranchItem{},
			Examples: []*genhighbay.StudioFlowExampleItem{
				{Key: "ex1", Title: "Baseline alert", Input: "in", StepValues: map[string]string{}, Expect: "ok", VerificationKind: "deterministic"},
				{Key: "ex2", Title: "Duplicate spike", Input: "dup", StepValues: map[string]string{}, Expect: "deduped", VerificationKind: "deterministic"},
			},
		}},
		ServiceContracts: []*genhighbay.StudioServiceContractItem{
			{
				ServiceKey:   "alpha",
				ContainerKey: &alphaKey,
				Title:        "Alpha API",
				Transports:   []string{"http"},
				AreaKeys:     []string{"ingestion"},
				OwnedState:   []string{"alerts", "dedup_keys"},
				Methods: []*genhighbay.StudioMethodSummaryItem{
					{Name: "ingest", Kind: "http", Description: &updatedDesc, Errors: []string{}, DocSymbol: "@method:alpha.ingest"},
					{Name: "ack", Kind: "http", Errors: []string{}, DocSymbol: "@method:alpha.ack"},
				},
				Agents: []*genhighbay.AgentPolicyItem{
					{AgentID: "alpha.triage_agent", MaxExecutionSeconds: 120},
				},
				AgentTools: []*genhighbay.ToolContractItem{},
				Clients: []*genhighbay.StudioClientPackageItem{
					{CallerService: "alpha", PackageName: "gamma", TargetKey: "gamma", Kind: "grpc", Operations: []string{"put"}, DocSymbol: "@client:alpha.gamma"},
				},
				Publishes:  []*genhighbay.StudioFlowStreamEventItem{},
				Subscribes: []*genhighbay.StudioFlowStreamEventItem{},
				Dispatches: []*genhighbay.StudioFlowPoolJobItem{},
				Processes:  []*genhighbay.StudioFlowPoolJobItem{},
			},
		},
		PulseStreams: []*genhighbay.StudioPulseStreamItem{
			{Key: "events", MaxLen: 2000, Topics: map[string]string{"opened": "OpenedEvent"}},
		},
		PulsePools: []*genhighbay.StudioPulsePoolItem{},
		StudioDocs: &genhighbay.StudioDesignDocsItem{
			MarkdownFiles: map[string]string{
				"docs/design/index.md": "# System v2\n",
				"docs/design/gamma.md": "# Gamma\n",
			},
		},
	}

	changes := computeStudioChanges(before, after, nil, nil)
	got := make(map[string]string, len(changes))
	titles := make(map[string]string, len(changes))
	itemsByID := make(map[string]*genhighbay.StudioChangeItem, len(changes))
	for _, item := range changes {
		id := item.Kind + ":" + derefStr(item.ParentKey) + "/" + item.Key
		got[id] = item.Change
		titles[id] = item.Title
		itemsByID[id] = item
	}

	assert.Equal(t, "changed", got["person:/user"])
	assert.Equal(t, "Operator", derefStr(itemsByID["person:/user"].Before))
	assert.Equal(t, "Site Operator", derefStr(itemsByID["person:/user"].After))
	assert.Equal(t, "changed", got["container:platform/alpha"], "service contract edits must mark bound C4 container changed")
	assert.Nil(t, itemsByID["container:platform/alpha"].Before, "unchanged C4 container metadata must not emit raw hashes")
	assert.Nil(t, itemsByID["container:platform/alpha"].After)
	assert.Equal(t, "removed", got["container:platform/beta"])
	assert.Equal(t, "Beta Worker", titles["container:platform/beta"], "removed items preserve baseline title")
	assert.Equal(t, "Go", derefStr(itemsByID["container:platform/beta"].Before))
	assert.Nil(t, itemsByID["container:platform/beta"].After)
	assert.Equal(t, "added", got["container:platform/gamma"])
	assert.Nil(t, itemsByID["container:platform/gamma"].Before)
	assert.Equal(t, "Go", derefStr(itemsByID["container:platform/gamma"].After))
	assert.Equal(t, "removed", got["component:alpha/router"])
	assert.Equal(t, "removed", got["relationship:/alpha_to_beta"])
	assert.Equal(t, "added", got["relationship:/alpha_to_gamma"])
	assert.Equal(t, "changed", got["area:/ingestion"])
	assert.Equal(t, "state: alerts", derefStr(itemsByID["area:/ingestion"].Before))
	assert.Equal(t, "state: alerts, dedup_keys", derefStr(itemsByID["area:/ingestion"].After))
	assert.Equal(t, "changed", got["flow:/triage"])
	assert.Equal(t, "changed", got["step:triage/s1"])
	assert.Equal(t, "trigger: Receive alert", derefStr(itemsByID["step:triage/s1"].Before))
	assert.Equal(t, "trigger: Receive deduplicated alert", derefStr(itemsByID["step:triage/s1"].After))
	assert.Equal(t, "removed", got["step:triage/legacy_step"])
	assert.Equal(t, "Legacy enrichment", titles["step:triage/legacy_step"])
	assert.Equal(t, "removed", got["branch:triage/invalid_payload"])
	assert.Equal(t, "removed", got["decision:triage/rollback_gate"])
	assert.Equal(t, "Require responder confirmation before rollback?", titles["decision:triage/rollback_gate"], "removed decisions preserve baseline Prompt")
	assert.Equal(t, "changed", got["decision:triage/dedup_window"])
	assert.Equal(t, "How long should duplicate alerts merge?", derefStr(itemsByID["decision:triage/dedup_window"].Before))
	assert.Equal(t, "How many minutes should duplicate alerts merge?", derefStr(itemsByID["decision:triage/dedup_window"].After))
	assert.Equal(t, "added", got["decision:triage/escalation_policy"])
	assert.Equal(t, "added", got["example:triage/ex2"])
	assert.Nil(t, itemsByID["example:triage/ex2"].Before)
	assert.Equal(t, "dup -> deduped", derefStr(itemsByID["example:triage/ex2"].After))
	assert.Equal(t, "changed", got["service:/alpha"])
	assert.Equal(t, "removed", got["service:/beta"])
	assert.Equal(t, "changed", got["method:alpha/ingest"])
	assert.Equal(t, "http ()", derefStr(itemsByID["method:alpha/ingest"].Before))
	assert.Equal(t, "http () — Updated", derefStr(itemsByID["method:alpha/ingest"].After))
	assert.Equal(t, "added", got["method:alpha/ack"])
	assert.Equal(t, "changed", got["agent:alpha/alpha.triage_agent"])
	assert.Contains(t, derefStr(itemsByID["agent:alpha/alpha.triage_agent"].Before), "max 60s")
	assert.Contains(t, derefStr(itemsByID["agent:alpha/alpha.triage_agent"].After), "max 120s")
	assert.Equal(t, "removed", got["tool:alpha/alpha.triage_agent/tools.lookup"])
	assert.Equal(t, "toolset: tools · Lookup", derefStr(itemsByID["tool:alpha/alpha.triage_agent/tools.lookup"].Before))
	assert.Nil(t, itemsByID["tool:alpha/alpha.triage_agent/tools.lookup"].After)
	assert.Equal(t, "removed", got["client:alpha/beta"])
	assert.Equal(t, "added", got["client:alpha/gamma"])
	assert.Equal(t, "changed", got["stream:/events"])
	assert.Equal(t, "max 1000 events · topics: opened (OpenedEvent)", derefStr(itemsByID["stream:/events"].Before))
	assert.Equal(t, "max 2000 events · topics: opened (OpenedEvent)", derefStr(itemsByID["stream:/events"].After))
	assert.Equal(t, "removed", got["pool:/workers"])
	assert.Equal(t, "changed", got["doc:/docs/design/index.md"])
	assert.Equal(t, "# System v1", derefStr(itemsByID["doc:/docs/design/index.md"].Before))
	assert.Equal(t, "# System v2", derefStr(itemsByID["doc:/docs/design/index.md"].After))
	assert.Equal(t, "removed", got["doc:/docs/design/beta.md"])
	assert.Equal(t, "Beta", derefStr(itemsByID["doc:/docs/design/beta.md"].Before))
	assert.Nil(t, itemsByID["doc:/docs/design/beta.md"].After)
	assert.Equal(t, "added", got["doc:/docs/design/gamma.md"])
	assert.Nil(t, itemsByID["doc:/docs/design/gamma.md"].Before)
	assert.Equal(t, "Gamma", derefStr(itemsByID["doc:/docs/design/gamma.md"].After))
}

// TestComputeStudioChangesBeforeAfterDetailsAndMarkdownExcerpts verifies
// secondary detail summaries (Goa schemaDecl $ref/definitions constraints,
// Goa-AI consumer InputBinding and $defs return schemas, step confirmation,
// decision option deltas, and Example step_values), Markdown insertion/deletion
// excerpts, and multi-byte UTF-8 rune truncation.
func TestComputeStudioChangesBeforeAfterDetailsAndMarkdownExcerpts(t *testing.T) {
	t.Parallel()

	alphaKey := "alpha"
	optSummaryV1 := "Keep synchronous check"
	optSummaryV2 := "Dispatch async job with confirmation"
	longEmojiLine := strings.Repeat("🔥αβγ ", 160)

	makeEval := func(
		methodMin int,
		returnExtraField string,
		confirmStep bool,
		optSummary string,
		stepVal string,
		eventMaxLen int,
		docs map[string]string,
	) *designeval.SystemEvaluation {
		methodDecl := `{"name":"query","payload":{"schema":{"$ref":"#/definitions/QueryPayload","definitions":{"QueryPayload":{"type":"object","properties":{"limit":{"type":"integer","minimum":` +
			string(rune('0'+methodMin)) + `,"maximum":100}},"required":["limit"]}}}},"result":{"schema":{"type":"null"}}}`
		typeDecl := `{"name":"AlertEvent","schema":{"schema":{"$ref":"#/definitions/AlertEvent","definitions":{"AlertEvent":{"type":"object","properties":{"slug":{"type":"string","maxLength":` +
			string(rune('0'+eventMaxLen)) + `0}},"required":["slug"]}}}}}`
		returnProps := `"id":{"type":"string"}`
		if returnExtraField != "" {
			returnProps += `,"` + returnExtraField + `":{"type":"integer"}`
		}
		returnSchema := `{"$defs":{"SpanItem":{"type":"object","properties":{` + returnProps + `},"required":["id"]}},"type":"object","properties":{"items":{"type":"array","items":{"$ref":"#/$defs/SpanItem"}}},"required":["items"]}`
		payloadSummary := "limit"
		return &designeval.SystemEvaluation{
			Declarations: map[string]string{
				"Service:alpha":              `{"name":"alpha"}`,
				"Service:alpha/Method:query": methodDecl,
				"Type:AlertEvent":            typeDecl,
			},
			Flows: []*genhighbay.StudioFlowItem{{
				Key:      "f1",
				Title:    "Flow 1",
				Complete: true,
				Steps: []*genhighbay.StudioFlowStepItem{{
					Key:                  "s1",
					Kind:                 "reaction",
					Summary:              "Mitigate service",
					RequiresConfirmation: confirmStep,
					After:                []string{},
					Calls:                []*genhighbay.StudioFlowCallItem{},
					Publishes:            []*genhighbay.StudioFlowStreamEventItem{},
					Dispatches:           []*genhighbay.StudioFlowPoolJobItem{},
					Processes:            []*genhighbay.StudioFlowPoolJobItem{},
				}},
				Branches: []*genhighbay.StudioFlowBranchItem{},
				Decisions: []*genhighbay.StudioDecisionItem{{
					Key:     "d1",
					FlowKey: "f1",
					Prompt:  "How should mitigation run?",
					Options: []*genhighbay.StudioDecisionOptionItem{{
						Label:   "Option A",
						Summary: &optSummary,
						Deltas:  []*genhighbay.StudioProposedDeltaItem{},
					}},
				}},
				Examples: []*genhighbay.StudioFlowExampleItem{{
					Key:              "ex1",
					Title:            "Scenario 1",
					Input:            "POST /alerts",
					StepValues:       map[string]string{"s1": stepVal},
					Expect:           "202 Accepted",
					VerificationKind: "deterministic",
				}},
			}},
			ServiceContracts: []*genhighbay.StudioServiceContractItem{{
				ServiceKey:   "alpha",
				ContainerKey: &alphaKey,
				Title:        "Alpha",
				Transports:   []string{"http"},
				Methods: []*genhighbay.StudioMethodSummaryItem{{
					Name:           "query",
					Kind:           "http",
					PayloadSummary: &payloadSummary,
					Errors:         []string{},
					DocSymbol:      "@method:alpha.query",
				}},
				AgentTools: []*genhighbay.ToolContractItem{{
					ID:          "alpha.agent/tools.spans",
					Toolset:     "tools",
					Name:        "spans",
					Description: "Read spans",
					ArgsSchema:  `{"type":"object","properties":{"tenant":{"type":"string"},"q":{"type":"string"}}}`,
					InputBinding: &genhighbay.ToolInputBindingItem{
						ArgsSchema:     `{"type":"object","properties":{"q":{"type":"string","minLength":1}},"required":["q"]}`,
						InjectedFields: []string{"tenant"},
					},
					ReturnSchema: returnSchema,
				}},
				Publishes: []*genhighbay.StudioFlowStreamEventItem{{StreamKey: "alerts", Topic: "opened"}},
			}},
			PulseStreams: []*genhighbay.StudioPulseStreamItem{{
				Key:    "alerts",
				MaxLen: 500,
				Topics: map[string]string{"opened": "AlertEvent"},
			}},
			StudioDocs: &genhighbay.StudioDesignDocsItem{MarkdownFiles: docs},
		}
	}

	before := makeEval(1, "", false, optSummaryV1, "queued=1", 4, map[string]string{
		"docs/design/insert.md": "# Insert\n\nExisting paragraph.\n",
		"docs/design/delete.md": "# Delete\n\nKeep line.\nObsolete line.\n",
		"docs/design/long.md":   "# Long\n\nShort baseline.\n",
	})
	after := makeEval(5, "status_code", true, optSummaryV2, "queued=2", 8, map[string]string{
		"docs/design/insert.md": "# Insert\n\nExisting paragraph.\nAppended Day-2 invariant.\n",
		"docs/design/delete.md": "# Delete\n\nKeep line.\n",
		"docs/design/long.md":   "# Long\n\n" + longEmojiLine + "\n",
	})

	byID := make(map[string]*genhighbay.StudioChangeItem)
	for _, item := range computeStudioChanges(before, after, nil, nil) {
		byID[item.Kind+":"+derefStr(item.ParentKey)+"/"+item.Key] = item
	}

	assert.Equal(t, "payload: limit* (integer, min=1, max=100)", derefStr(byID["method:alpha/query"].Before))
	assert.Equal(t, "payload: limit* (integer, min=5, max=100)", derefStr(byID["method:alpha/query"].After))
	assert.Nil(t, byID["service:/alpha"].Before, "parent service rollup omits duplicate before/after when own top-level summary is unchanged")
	assert.Nil(t, byID["service:/alpha"].After)

	assert.Contains(t, derefStr(byID["tool:alpha/alpha.agent/tools.spans"].Before), "SpanItem{id* (string)}")
	assert.Contains(t, derefStr(byID["tool:alpha/alpha.agent/tools.spans"].After), "status_code (integer)")

	assert.Empty(t, derefStr(byID["step:f1/s1"].Before))
	assert.Equal(t, "requires confirmation", derefStr(byID["step:f1/s1"].After))

	assert.Contains(t, derefStr(byID["decision:f1/d1"].Before), optSummaryV1)
	assert.Contains(t, derefStr(byID["decision:f1/d1"].After), optSummaryV2)

	assert.Equal(t, "s1=queued=1", derefStr(byID["example:f1/ex1"].Before))
	assert.Equal(t, "s1=queued=2", derefStr(byID["example:f1/ex1"].After))

	assert.Equal(t, "opened: slug* (string, maxLength=40)", derefStr(byID["stream:/alerts"].Before))
	assert.Equal(t, "opened: slug* (string, maxLength=80)", derefStr(byID["stream:/alerts"].After))

	assert.Nil(t, byID["doc:/docs/design/insert.md"].Before, "pure Markdown insertion leaves Before nil")
	assert.Equal(t, "Appended Day-2 invariant.", derefStr(byID["doc:/docs/design/insert.md"].After))

	assert.Equal(t, "Obsolete line.", derefStr(byID["doc:/docs/design/delete.md"].Before))
	assert.Nil(t, byID["doc:/docs/design/delete.md"].After, "pure Markdown deletion leaves After nil")

	longAfter := derefStr(byID["doc:/docs/design/long.md"].After)
	assert.True(t, utf8.ValidString(longAfter), "truncated summary must remain valid UTF-8")
	assert.Equal(t, maxStudioChangeSummaryRunes, utf8.RuneCountInString(longAfter))
	assert.True(t, strings.HasSuffix(longAfter, "…"))
}

// TestComputeStudioChangesDetectsCompilerDeclarationMultiTransportAndLocationChanges
// verifies that field-type/validation changes in compiler Declarations,
// multi-transport method exposures, non-Goa C4 container Structural fingerprints,
// C4 External Location toggles, and structural-only Flow hashes are classified accurately.
func TestComputeStudioChangesDetectsCompilerDeclarationMultiTransportAndLocationChanges(t *testing.T) {
	t.Parallel()

	alphaKey := "alpha"
	httpDescV1 := "Query spans over HTTP v1"
	httpDescV2 := "Query spans over HTTP v2"
	mcpDesc := "Read spans over MCP"
	modelV1 := `{
		"model": {
			"people": [{"id": "p1", "key": "responder", "name": "Responder", "location": "Internal"}],
			"softwareSystems": [
				{"id": "ext1", "key": "pager", "name": "Pager", "location": "Internal"},
				{
					"id": "s1",
					"key": "sys",
					"name": "System",
					"containers": [
						{"id": "c1", "key": "alpha", "name": "Alpha", "technology": "Go"},
						{"id": "c2", "key": "ledger_db", "name": "Ledger Store", "technology": "PostgreSQL"}
					]
				}
			]
		}
	}`
	modelV2 := strings.Replace(
		strings.Replace(modelV1, `"id": "p1", "key": "responder", "name": "Responder", "location": "Internal"`, `"id": "p1", "key": "responder", "name": "Responder", "location": "External"`, 1),
		`"id": "ext1", "key": "pager", "name": "Pager", "location": "Internal"`,
		`"id": "ext1", "key": "pager", "name": "Pager", "location": "External"`,
		1,
	)

	makeEval := func(
		model string,
		httpDesc string,
		methodDecl, eventDecl, jobDecl, dbSnapFP string,
		extraExample *genhighbay.StudioFlowExampleItem,
		extraDecision *genhighbay.StudioDecisionItem,
	) *designeval.SystemEvaluation {
		exs := []*genhighbay.StudioFlowExampleItem{
			{Key: "ex1", Title: "Base", Input: "x", StepValues: map[string]string{}, Expect: "y", VerificationKind: "deterministic"},
		}
		if extraExample != nil {
			exs = append(exs, extraExample)
		}
		var decs []*genhighbay.StudioDecisionItem
		if extraDecision != nil {
			decs = append(decs, extraDecision)
		}
		return &designeval.SystemEvaluation{
			ModelJSON: model,
			Declarations: map[string]string{
				"Service:alpha":                   `{"name":"alpha"}`,
				"Service:alpha/Method:read_spans": methodDecl,
				"Type:OpenedEvent":                eventDecl,
				"Type:RolloutJob":                 jobDecl,
			},
			Structural: designeval.StructuralSnapshot{
				Containers: map[string]designeval.ContainerSnap{
					"ledger_db": {Fingerprint: dbSnapFP},
				},
			},
			Flows: []*genhighbay.StudioFlowItem{{
				Key:       "triage",
				Title:     "Triage",
				Complete:  true,
				Steps:     []*genhighbay.StudioFlowStepItem{{Key: "s1", Kind: "trigger", Summary: "Start", After: []string{}}},
				Branches:  []*genhighbay.StudioFlowBranchItem{},
				Decisions: decs,
				Examples:  exs,
			}},
			ServiceContracts: []*genhighbay.StudioServiceContractItem{{
				ServiceKey:   "alpha",
				ContainerKey: &alphaKey,
				Title:        "Alpha",
				Transports:   []string{"http", "mcp"},
				Methods: []*genhighbay.StudioMethodSummaryItem{
					{Name: "read_spans", Kind: "http", Description: &httpDesc, Errors: []string{}, DocSymbol: "@method:alpha.read_spans"},
					{Name: "read_spans", Kind: "mcp_tool", Description: &mcpDesc, Errors: []string{}, DocSymbol: "@method:alpha.read_spans"},
				},
				Publishes: []*genhighbay.StudioFlowStreamEventItem{
					{StreamKey: "events", Topic: "opened"},
				},
				Dispatches: []*genhighbay.StudioFlowPoolJobItem{
					{PoolKey: "jobs", JobType: "rollout"},
				},
			}},
			PulseStreams: []*genhighbay.StudioPulseStreamItem{
				{Key: "events", MaxLen: 100, Topics: map[string]string{"opened": "OpenedEvent"}},
			},
			PulsePools: []*genhighbay.StudioPulsePoolItem{
				{Key: "jobs", MaxQueuedJobs: 10, Jobs: map[string]string{"rollout": "RolloutJob"}},
			},
		}
	}

	base := makeEval(modelV1, httpDescV1, `{"payload":{"limit":"int"}}`, `{"fields":["id"]}`, `{"fields":["id"]}`, "fp-db-1", nil, nil)

	t.Run("method declaration schema change marks method service and C4 container changed", func(t *testing.T) {
		after := makeEval(modelV1, httpDescV1, `{"payload":{"limit":"string","minLength":1}}`, `{"fields":["id"]}`, `{"fields":["id"]}`, "fp-db-1", nil, nil)
		got := indexChangesForTest(computeStudioChanges(base, after, nil, nil))
		assert.Equal(t, "changed", got["method:alpha/read_spans"])
		assert.Equal(t, "changed", got["service:/alpha"])
		assert.Equal(t, "changed", got["container:sys/alpha"])
	})

	t.Run("multi-transport non-final method exposure edit marks method changed", func(t *testing.T) {
		after := makeEval(modelV1, httpDescV2, `{"payload":{"limit":"int"}}`, `{"fields":["id"]}`, `{"fields":["id"]}`, "fp-db-1", nil, nil)
		got := indexChangesForTest(computeStudioChanges(base, after, nil, nil))
		assert.Equal(t, "changed", got["method:alpha/read_spans"])
		assert.Equal(t, "changed", got["service:/alpha"])
		assert.Equal(t, "changed", got["container:sys/alpha"])
	})

	t.Run("stream and pool payload Type declaration edits mark stream pool service and container changed", func(t *testing.T) {
		after := makeEval(modelV1, httpDescV1, `{"payload":{"limit":"int"}}`, `{"fields":["id","release_tag"]}`, `{"fields":["id","attempt"]}`, "fp-db-1", nil, nil)
		got := indexChangesForTest(computeStudioChanges(base, after, nil, nil))
		assert.Equal(t, "changed", got["stream:/events"])
		assert.Equal(t, "changed", got["pool:/jobs"])
		assert.Equal(t, "changed", got["service:/alpha"])
		assert.Equal(t, "changed", got["container:sys/alpha"])
	})

	t.Run("non-Goa C4 container Structural.Containers fingerprint edit marks container changed", func(t *testing.T) {
		after := makeEval(modelV1, httpDescV1, `{"payload":{"limit":"int"}}`, `{"fields":["id"]}`, `{"fields":["id"]}`, "fp-db-2", nil, nil)
		got := indexChangesForTest(computeStudioChanges(base, after, nil, nil))
		assert.Equal(t, "changed", got["container:sys/ledger_db"])
	})

	t.Run("ServiceGenerated transport digest edit marks service and bound C4 container changed", func(t *testing.T) {
		beforeGen := makeEval(modelV1, httpDescV1, `{"payload":{"limit":"int"}}`, `{"fields":["id"]}`, `{"fields":["id"]}`, "fp-db-1", nil, nil)
		beforeGen.Declarations["ServiceGenerated:alpha"] = "digest-route-v1"
		beforeGen.Declarations["ServiceGenerated:alpha_other"] = "digest-sibling-v1"

		afterGen := makeEval(modelV1, httpDescV1, `{"payload":{"limit":"int"}}`, `{"fields":["id"]}`, `{"fields":["id"]}`, "fp-db-1", nil, nil)
		afterGen.Declarations["ServiceGenerated:alpha"] = "digest-route-v2"
		afterGen.Declarations["ServiceGenerated:alpha_other"] = "digest-sibling-v1"

		got := indexChangesForTest(computeStudioChanges(beforeGen, afterGen, nil, nil))
		assert.Equal(t, "changed", got["service:/alpha"])
		assert.Equal(t, "changed", got["container:sys/alpha"])

		// Mixed stored pre-ServiceGenerated evaluation vs fresh evaluation must not mark unchanged services.
		assert.Empty(t, computeStudioChanges(base, afterGen, nil, nil))
		assert.Empty(t, computeStudioChanges(beforeGen, base, nil, nil))
	})

	t.Run("Person and SoftwareSystem Location External toggle marks both changed", func(t *testing.T) {
		after := makeEval(modelV2, httpDescV1, `{"payload":{"limit":"int"}}`, `{"fields":["id"]}`, `{"fields":["id"]}`, "fp-db-1", nil, nil)
		got := indexChangesForTest(computeStudioChanges(base, after, nil, nil))
		assert.Equal(t, "changed", got["person:/responder"])
		assert.Equal(t, "changed", got["software_system:/pager"])
	})

	t.Run("Example-only and Decision-only edits do not mark enclosing flow changed", func(t *testing.T) {
		after := makeEval(
			modelV1,
			httpDescV1,
			`{"payload":{"limit":"int"}}`,
			`{"fields":["id"]}`,
			`{"fields":["id"]}`,
			"fp-db-1",
			&genhighbay.StudioFlowExampleItem{Key: "ex2", Title: "Page 2", Input: "in2", StepValues: map[string]string{}, Expect: "ok2", VerificationKind: "deterministic"},
			&genhighbay.StudioDecisionItem{Key: "gate", FlowKey: "triage", Prompt: "Gate rollback?", Options: []*genhighbay.StudioDecisionOptionItem{}},
		)
		got := indexChangesForTest(computeStudioChanges(base, after, nil, nil))
		assert.Equal(t, "added", got["example:triage/ex2"])
		assert.Equal(t, "added", got["decision:triage/gate"])
		assert.Empty(t, got["flow:/triage"], "Example/Decision-only changes must leave flow structure unmarked")
	})
}

// TestStudioSnapshotChangesAcrossLifecycle verifies ComparedWith, BaseCommit,
// and Changes across repository_head, Day-1 greenfield proposals, unrefreshed
// Day-2 drafts, Day-2 proposals, ReviseChange baseline acquisition and commit
// advancement, confirmed Day-2 Change Cards, and waiting mid-build Proposed Revisions.
func TestStudioSnapshotChangesAcrossLifecycle(t *testing.T) {
	t.Parallel()

	// 1. Greenfield repository with no prior system design -> compared_with == "none".
	repo1, _, cp1 := newStudioBuildHarness(t)
	userCtx := asCaller(studioOwner, CallerUser)
	guideCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "guide-1", Kind: CallerGuide})
	head1 := productionBuildGit(t, repo1, "rev-parse", "HEAD")
	twoFiles, twoEval, twoDeps, goMod := studioTwoServiceDesign(t)
	greenfield := confirmStudioChange(t, cp1, "chg-day1", head1, twoFiles, goMod, twoDeps, twoEval)
	snapDay1, err := cp1.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &greenfield.ChangeID,
	})
	require.NoError(t, err)
	assert.Equal(t, "none", snapDay1.ComparedWith)
	assert.Nil(t, snapDay1.BaseCommit)
	assert.Empty(t, snapDay1.Changes)

	// 2. Commit the 2-service design to repository HEAD so the next card is a Day-2 change.
	writeAndCommitStudioTree(t, repo1, twoFiles, goMod, "Commit Day-1 two-service baseline")
	day2Base := productionBuildGit(t, repo1, "rev-parse", "HEAD")

	// repository_head itself has compared_with == "none".
	headSnap, err := cp1.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	assert.Equal(t, "none", headSnap.ComparedWith)
	assert.Nil(t, headSnap.BaseCommit)
	assert.Empty(t, headSnap.Changes)

	// 3. Day-2 Change Card editing docs/design/index.md and an Example without
	// changing Flow structure: verify confirmed card preserves baseline and
	// does NOT mark flow changed.
	day2Files := maps.Clone(twoFiles)
	day2Files["docs/design/index.md"] = day2Files["docs/design/index.md"] + "\nDay-2 observability note.\n"
	day2Stories := strings.Replace(
		day2Files["design/stories/flows.go"],
		`Expect("Alpha recorded item")`,
		`Expect("Alpha recorded item with audit note")`,
		1,
	)
	require.NotEqual(t, day2Files["design/stories/flows.go"], day2Stories)
	day2Files["design/stories/flows.go"] = day2Stories
	goSumBytes, err := os.ReadFile(filepath.Join(repo1, "go.sum"))
	require.NoError(t, err)
	day2Eval, err := cp1.evaluator.EvaluateSystem(t.Context(), day2Files, map[string]string{
		"go.mod": goMod,
		"go.sum": string(goSumBytes),
	})
	require.NoError(t, err)

	day2Confirmed := confirmStudioChange(t, cp1, "chg-day2", day2Base, day2Files, goMod, twoDeps, day2Eval)
	snapConfirmed, err := cp1.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &day2Confirmed.ChangeID,
	})
	require.NoError(t, err)
	assert.Equal(t, "confirmed", snapConfirmed.SubjectKind)
	assert.Equal(t, "base_commit", snapConfirmed.ComparedWith)
	require.NotNil(t, snapConfirmed.BaseCommit)
	assert.Equal(t, day2Base, *snapConfirmed.BaseCommit)
	gotConfirmed := indexChangesForTest(snapConfirmed.Changes)
	assert.Equal(t, "changed", gotConfirmed["doc:/docs/design/index.md"])
	assert.Equal(t, "changed", gotConfirmed["example:ping_flow/basic_ping"])
	assert.Empty(t, gotConfirmed["flow:/ping_flow"], "Example-only edits must not mark flow changed")

	// 4. Unrefreshed Day-2 draft (systemEval == nil while baselineEval != nil) and
	// missing/invalid baseCommit must both report compared_with == "none".
	cp1.mu.Lock()
	unEvalRec, ok, loadErr := cp1.cards.load(day2Confirmed.ChangeID)
	cp1.mu.Unlock()
	require.NoError(t, loadErr)
	require.True(t, ok)
	unEvalTarget := storedRevision{card: unEvalRec.card}
	unEvalSnap := buildStudioSnapshotFromEval(
		"proposal", nil, storyRefreshStateNone, false, nil, "{}", false,
		skepticStatusDidNotRun, nil, nil, nil,
	)
	cp1.mu.RLock()
	unEvalCompared, unEvalCommit, unEvalBase, unEvalSrc, baseSelErr := cp1.studioComparisonBaseline(unEvalRec, unEvalTarget, false)
	cp1.mu.RUnlock()
	require.NoError(t, baseSelErr)
	require.NoError(t, populateStudioSnapshotChanges(unEvalSnap, unEvalTarget, unEvalCompared, unEvalCommit, unEvalBase, unEvalSrc))
	assert.Equal(t, "none", unEvalSnap.ComparedWith)
	assert.Empty(t, unEvalSnap.Changes)

	missingCommitRec := storedChangeCard{
		card:                 unEvalRec.card,
		baselineDesignSource: unEvalRec.baselineDesignSource,
		baselineEval:         unEvalRec.baselineEval,
	}
	missingCommitTarget := storedRevision{
		card:       unEvalRec.card,
		systemEval: day2Eval,
	}
	missingCommitSnap := buildStudioSnapshotFromEval(
		"proposal", day2Eval, day2Eval.Outcome, false, nil, "{}", false,
		skepticStatusDidNotRun, nil, nil, nil,
	)
	cp1.mu.RLock()
	mcCompared, mcCommit, mcBase, mcSrc, mcSelErr := cp1.studioComparisonBaseline(missingCommitRec, missingCommitTarget, false)
	cp1.mu.RUnlock()
	require.NoError(t, mcSelErr)
	assert.NotNil(t, mcBase, "missing commit SHA must still preserve baselineEval for Agreement")
	require.NoError(t, populateStudioSnapshotChanges(missingCommitSnap, missingCommitTarget, mcCompared, mcCommit, mcBase, mcSrc))
	assert.Equal(t, "none", missingCommitSnap.ComparedWith)
	assert.Nil(t, missingCommitSnap.BaseCommit)
	assert.Empty(t, missingCommitSnap.Changes)

	// 5. Waiting mid-build Proposed Revision above a confirmed card compares
	// against the confirmed revision in force ("confirmed_revision").
	propFiles := maps.Clone(day2Files)
	propFiles["docs/design/alpha.md"] = propFiles["docs/design/alpha.md"] + "\nMid-build Proposed Revision note.\n"
	propSrc, err := designSourceFromModuleSnapshot(propFiles)
	require.NoError(t, err)
	propDocs := studioDesignDocsFromAuthored(propFiles)
	propEval := *day2Eval
	propEval.StudioDocs = propDocs
	propCard := *unEvalRec.card
	propCard.Status = StatusNeedsConfirmation
	propCard.ConfirmedBy = nil
	propCard.Answers = nil
	propRev, err := computeCanonicalRevisionWithDeps(&propCard, unEvalRec.owner, propSrc, twoDeps)
	require.NoError(t, err)
	propCard.RequestRevision = propRev
	unEvalRec.proposed = &storedRevision{
		card:         &propCard,
		designSource: propSrc,
		designDeps:   maps.Clone(twoDeps),
		systemEval:   &propEval,
	}
	cp1.mu.Lock()
	saveErr := cp1.cards.save(unEvalRec)
	cp1.mu.Unlock()
	require.NoError(t, saveErr)

	snapProposed, err := cp1.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &day2Confirmed.ChangeID,
	})
	require.NoError(t, err)
	assert.Equal(t, "proposal", snapProposed.SubjectKind)
	assert.Equal(t, "confirmed_revision", snapProposed.ComparedWith)
	assert.Nil(t, snapProposed.BaseCommit)
	require.Len(t, snapProposed.Changes, 1)
	assert.Equal(t, "doc", snapProposed.Changes[0].Kind)
	assert.Equal(t, "docs/design/alpha.md", snapProposed.Changes[0].Key)
	assert.Equal(t, "changed", snapProposed.Changes[0].Change)

	// 6. Unconfirmed card proposed with systemEval == nil acquires Day-2 baseline
	// on its first 4-layer ReviseChange, and re-evaluates baseline when
	// madeFrom.Start.ProjectCommit advances to a newer commit C2.
	emptyOpID := strings.Repeat("e", 32)
	seedEmptyStoryRefreshOp(t, cp1, emptyOpID)
	unconfirmed, err := cp1.ProposeChange(guideCtx, &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-rev-day2",
		Prompt:           "Draft Day-2 change",
		StoryRefreshOpID: &emptyOpID,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)

	opAtC1 := seedEvaluatedStoryRefreshOp(t, cp1, "rev-c1", day2Base, day2Files, goMod, twoDeps, day2Eval)
	revAtC1, err := cp1.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         unconfirmed.ChangeID,
		RequestRevision:  unconfirmed.RequestRevision,
		Prompt:           "Draft Day-2 change at C1",
		RevisionNote:     "Attach C1 4-layer refresh",
		StoryRefreshOpID: &opAtC1,
		Analysis:         studioCP1RevisionAnalysis(unconfirmed.Examples),
	})
	require.NoError(t, err)

	snapAtC1, err := cp1.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &unconfirmed.ChangeID,
	})
	require.NoError(t, err)
	assert.Equal(t, "base_commit", snapAtC1.ComparedWith)
	require.NotNil(t, snapAtC1.BaseCommit)
	assert.Equal(t, day2Base, *snapAtC1.BaseCommit)
	assert.Equal(t, "changed", indexChangesForTest(snapAtC1.Changes)["doc:/docs/design/index.md"])

	// Advance repository HEAD to C2 (committing day2Files) and revise the
	// unconfirmed card against C2 modifying only docs/design/beta.md.
	writeAndCommitStudioTree(t, repo1, day2Files, goMod, "Commit Day-2 C1 changes as C2")
	commitC2 := productionBuildGit(t, repo1, "rev-parse", "HEAD")
	require.NotEqual(t, day2Base, commitC2)

	c2DraftFiles := maps.Clone(day2Files)
	c2DraftFiles["docs/design/beta.md"] = c2DraftFiles["docs/design/beta.md"] + "\nC2 follow-up beta note.\n"
	c2DraftEval := *day2Eval
	c2DraftEval.StudioDocs = studioDesignDocsFromAuthored(c2DraftFiles)
	opAtC2 := seedEvaluatedStoryRefreshOp(t, cp1, "rev-c2", commitC2, c2DraftFiles, goMod, twoDeps, &c2DraftEval)
	_, err = cp1.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         unconfirmed.ChangeID,
		RequestRevision:  revAtC1.RequestRevision,
		Prompt:           "Draft Day-2 change rebased onto C2",
		RevisionNote:     "Refresh from C2",
		StoryRefreshOpID: &opAtC2,
		Analysis:         studioCP1RevisionAnalysis(revAtC1.Examples),
	})
	require.NoError(t, err)

	snapAtC2, err := cp1.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &unconfirmed.ChangeID,
	})
	require.NoError(t, err)
	assert.Equal(t, "base_commit", snapAtC2.ComparedWith)
	require.NotNil(t, snapAtC2.BaseCommit)
	assert.Equal(t, commitC2, *snapAtC2.BaseCommit, "base_commit must match re-evaluated C2 baseline")
	gotAtC2 := indexChangesForTest(snapAtC2.Changes)
	assert.Equal(t, map[string]string{"doc:/docs/design/beta.md": "changed"}, gotAtC2,
		"changes must be computed against C2 rather than stale C1 baseline")
}

// indexChangesForTest maps "kind:parentKey/key" -> change for concise assertions.
func indexChangesForTest(changes []*genhighbay.StudioChangeItem) map[string]string {
	out := make(map[string]string, len(changes))
	for _, item := range changes {
		out[item.Kind+":"+derefStr(item.ParentKey)+"/"+item.Key] = item.Change
	}
	return out
}

// writeAndCommitStudioTree writes authored files and goMod into repo and creates a commit.
func writeAndCommitStudioTree(t *testing.T, repo string, authored map[string]string, goMod, msg string) {
	t.Helper()
	for rel, content := range authored {
		full := filepath.Join(repo, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte(goMod), 0o600))
	productionBuildGit(t, repo, "add", ".")
	productionBuildGit(t, repo, "commit", "-m", msg)
}

// seedEmptyStoryRefreshOp registers a StoryRefreshOp with systemEval == nil.
func seedEmptyStoryRefreshOp(t *testing.T, cp *ControlPlane, opID string) {
	t.Helper()
	wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
	key := storyRefreshKey{
		owner:        studioOwner,
		workspaceDir: wsDir,
		workspaceDev: wsDev,
		workspaceIno: wsIno,
	}
	cp.storyRefreshMu.Lock()
	if cp.storyRefreshes == nil {
		cp.storyRefreshes = make(map[storyRefreshKey]*storyRefreshOp)
	}
	cp.storyRefreshes[key] = &storyRefreshOp{
		id:           opID,
		state:        storyRefreshStateSucceeded,
		evalOutcome:  designeval.OutcomeSucceeded,
		designSource: "package design\n",
	}
	cp.storyRefreshMu.Unlock()
}

// seedEvaluatedStoryRefreshOp records madeFrom at baseCommit and registers a
// StoryRefreshOp carrying sysEval without calling ProposeChange or ConfirmIntent.
func seedEvaluatedStoryRefreshOp(
	t *testing.T,
	cp *ControlPlane,
	tag, baseCommit string,
	authored map[string]string,
	goMod string,
	designDeps map[string]string,
	sysEval *designeval.SystemEvaluation,
) string {
	t.Helper()
	encoded, err := designSourceFromModuleSnapshot(authored)
	require.NoError(t, err)
	sum := sha256.Sum256([]byte(encoded))
	digest := hex.EncodeToString(sum[:])

	wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
	_, committed, err := committedDraftDesign(t.Context(), wsDir)
	require.NoError(t, err)

	canonicalCommitted := make(map[string]string, len(committed))
	for file, text := range committed {
		canonical, cErr := designversion.Canonical(file, text)
		require.NoError(t, cErr)
		canonicalCommitted[file] = canonical
	}

	cp.mu.Lock()
	prov, provExists, provErr := cp.cards.loadMadeFrom()
	if provErr == nil && (!provExists || prov.Start.ProjectCommit != baseCommit || len(prov.Entries) == 0) {
		prov.Write++
		original := make(map[string]string, len(canonicalCommitted))
		entries := make(map[string][]madeFromVersion, len(canonicalCommitted))
		for file, canonical := range canonicalCommitted {
			ver, sErr := cp.cards.saveDesignVersionForPath(file, canonical)
			if sErr != nil {
				provErr = sErr
				break
			}
			original[file] = ver
			entries[file] = []madeFromVersion{{Version: ver, Entered: prov.Write}}
		}
		if provErr == nil {
			prov.Start = madeFromStart{
				Write:          prov.Write,
				ProjectCommit:  baseCommit,
				FolderVersions: original,
				Dropped:        prov.Start.Dropped,
			}
			prov.Entries = entries
			prov.Taken = nil
			prov.Pending = nil
			provErr = cp.cards.saveMadeFrom(prov)
		}
	}
	var snapMadeFrom *madeFromSnapshot
	if provErr == nil {
		snapMadeFrom = cloneMadeFromSnapshot(&madeFromSnapshot{
			Start:   prov.Start,
			Entries: prov.Entries,
		})
	}
	cp.mu.Unlock()
	require.NoError(t, provErr)

	opID := strings.ReplaceAll(tag, "-", "")
	if len(opID) < 32 {
		opID = (opID + strings.Repeat("b", 32))[:32]
	} else {
		opID = opID[:32]
	}
	key := storyRefreshKey{
		owner:        studioOwner,
		workspaceDir: wsDir,
		workspaceDev: wsDev,
		workspaceIno: wsIno,
	}
	cp.storyRefreshMu.Lock()
	if cp.storyRefreshes == nil {
		cp.storyRefreshes = make(map[storyRefreshKey]*storyRefreshOp)
	}
	cp.storyRefreshes[key] = &storyRefreshOp{
		id:             opID,
		state:          storyRefreshStateSucceeded,
		evalOutcome:    sysEval.Outcome,
		snapshotDigest: digest,
		stories:        sysEval.Stories,
		architecture:   &savedArchitecture{DesignDigest: digest, SystemName: "Studio Build System"},
		systemEval:     sysEval,
		designSource:   encoded,
		designDeps:     maps.Clone(designDeps),
		goMod:          goMod,
		madeFrom:       snapMadeFrom,
	}
	cp.storyRefreshMu.Unlock()
	return opID
}
