// This file tests StudioChange Before and After summaries across recursive
// JSON Schema constructs (OneOf, MapOf, inline objects, Format, $ref/$defs,
// rawjson), method security and renamed MCP tool declarations, step actor and
// confirmation gates, decision option deltas, service Pulse bindings, consumer
// LookupArgsSchema bindings, >600-rune diff windowing, and >400-line Markdown
// specifications.
package controlplane

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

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
	) *designeval.SystemEvaluation {
		methodDecl := fmt.Sprintf(
			`{"name":"query","payload":{"schema":{"$ref":"#/definitions/QueryPayload","definitions":{"QueryPayload":{"type":"object","properties":{"limit":{"type":"integer","minimum":%d,"maximum":100}},"required":["limit"]}}}},"result":{"schema":{"type":"null"}}}`,
			methodMin,
		)
		typeDecl := fmt.Sprintf(
			`{"name":"AlertEvent","schema":{"schema":{"$ref":"#/definitions/AlertEvent","definitions":{"AlertEvent":{"type":"object","properties":{"slug":{"type":"string","maxLength":%d0}},"required":["slug"]}}}}}`,
			eventMaxLen,
		)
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
			Flows: []*genhighbay.StudioFlow{{
				Key:      "f1",
				Title:    "Flow 1",
				Story:    "Incident response",
				Complete: true,
				Steps: []*genhighbay.StudioFlowStep{{
					Key:                  "s1",
					Kind:                 "reaction",
					Summary:              "Mitigate service",
					RequiresConfirmation: confirmStep,
					After:                []string{},
					Calls:                []*genhighbay.StudioFlowCall{},
					Publishes:            []*genhighbay.StudioFlowStreamEvent{},
					Dispatches:           []*genhighbay.StudioFlowPoolJob{},
					Processes:            []*genhighbay.StudioFlowPoolJob{},
				}},
				Branches: []*genhighbay.StudioFlowBranch{},
				Decisions: []*genhighbay.StudioDecision{{
					Key:     "d1",
					FlowKey: "f1",
					Prompt:  "How should mitigation run?",
					Options: []*genhighbay.StudioDecisionOption{{
						Label:   "Option A",
						Summary: &optSummary,
						Deltas:  []*genhighbay.StudioProposedDelta{},
					}},
				}},
				Examples: []*genhighbay.StudioFlowExample{{
					Key:              "ex1",
					Title:            "Scenario 1",
					Input:            "POST /alerts",
					StepValues:       map[string]string{"s1": stepVal},
					Expect:           "202 Accepted",
					VerificationKind: "deterministic",
				}},
			}},
			ServiceContracts: []*genhighbay.StudioServiceContract{{
				ServiceKey:   "alpha",
				ContainerKey: &alphaKey,
				Title:        "Alpha",
				Transports:   []string{"http"},
				Methods: []*genhighbay.StudioMethod{{
					Name:        "query",
					Kind:        "http",
					ExposureKey: "http/query", Payload: &genhighbay.StudioContractValue{Type: "object", Fields: []*genhighbay.StudioContractField{{Name: payloadSummary, Value: &genhighbay.StudioContractValue{Type: "string"}}}}, Errors: []*genhighbay.StudioContractError{},
					DocSymbol: "@method:alpha.query",
				}},
				AgentTools: []*genhighbay.ToolContract{{
					ID:          "alpha.agent/tools.spans",
					Toolset:     "tools",
					Name:        "spans",
					Work:        genhighbay.NewToolWorkUnspecified(&genhighbay.UnspecifiedToolWork{}),
					Description: "Read spans",
					ArgsSchema:  `{"type":"object","properties":{"tenant":{"type":"string"},"q":{"type":"string"}}}`,
					InputBinding: &genhighbay.ToolInputBinding{
						ArgsSchema:     `{"type":"object","properties":{"q":{"type":"string","minLength":1}},"required":["q"]}`,
						InjectedFields: []string{"tenant"},
					},
					ReturnSchema: returnSchema,
				}},
				Publishes: []*genhighbay.StudioFlowStreamEvent{{StreamKey: "alerts", Topic: "opened"}},
			}},
			PulseStreams: []*genhighbay.StudioPulseStream{{
				Key:    "alerts",
				MaxLen: 500,
				Topics: map[string]*genhighbay.StudioPulsePayload{"opened": {TypeName: "AlertEvent"}},
			}},
		}
	}

	before := makeEval(1, "", false, optSummaryV1, "queued=1", 4)
	beforeDocs := studioDesignDocsFromAuthored(map[string]string{
		"docs/design/insert.md": "# Insert\n\nExisting paragraph.\n",
		"docs/design/delete.md": "# Delete\n\nKeep line.\nObsolete line.\n",
		"docs/design/long.md":   "# Long\n\nShort baseline.\n",
	}, nil)
	after := makeEval(5, "status_code", true, optSummaryV2, "queued=2", 8)
	afterDocs := studioDesignDocsFromAuthored(map[string]string{
		"docs/design/insert.md": "# Insert\n\nExisting paragraph.\nAppended Day-2 invariant.\n",
		"docs/design/delete.md": "# Delete\n\nKeep line.\n",
		"docs/design/long.md":   "# Long\n\n" + longEmojiLine + "\n",
	}, nil)

	byID := indexChangeItemsForSummaryTest(computeStudioChanges(before, after, beforeDocs, afterDocs))

	assert.Equal(t, "payload: limit* (integer, min=1, max=100)", derefStr(byID["method:alpha/query"].Before))
	assert.Equal(t, "payload: limit* (integer, min=5, max=100)", derefStr(byID["method:alpha/query"].After))
	assert.Nil(t, byID["service:/alpha"].Before, "parent service rollup omits duplicate before/after when own top-level summary is unchanged")
	assert.Nil(t, byID["service:/alpha"].After)

	assert.Contains(t, derefStr(byID["tool:alpha/alpha.agent/tools.spans"].Before), "SpanItem{id* (string)}")
	assert.Contains(t, derefStr(byID["tool:alpha/alpha.agent/tools.spans"].After), "status_code (integer)")

	assert.Equal(t, "reaction: Mitigate service", derefStr(byID["step:f1/s1"].Before))
	assert.Equal(t, "reaction: Mitigate service · requires confirmation", derefStr(byID["step:f1/s1"].After))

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

// TestComputeStudioChangesBeforeAfterAdversarialSchemasTrustAndWindowing
// verifies OneOf (tagged & untagged without Go map[...] debug syntax), MapOf,
// inline nested objects, Format constraints, rawjson schemas, method Security
// scopes and renamed MCP tool declarations, step confirmation removal + ActorKey
// edits, decision option delta detail/transport edits, tool LookupArgsSchema
// edits, service Pulse subscription edits, >600-rune tail diff windowing, and
// >400-line Markdown duplicate-line and section-reorder diffs.
func TestComputeStudioChangesBeforeAfterAdversarialSchemasTrustAndWindowing(t *testing.T) {
	t.Parallel()

	alphaKey := "alpha"
	actorV1 := "responder"
	actorV2 := "sre_lead"
	deltaDstV1 := "correlator"
	deltaDstV2 := "intake"
	transportHTTP := "http"
	transportGRPC := "grpc"
	lookupV1 := `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","properties":{"incident_slug":{"type":"string","format":"hostname"}},"required":["incident_slug"]}`
	lookupV2 := `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","properties":{"incident_slug":{"type":"string","format":"uuid"}},"required":["incident_slug"]}`

	// Untagged OneOf + MapOf + inline object + rawjson payload schemas.
	untaggedOneOfV1 := `{"$schema":"https://json-schema.org/draft/2020-12/schema","oneOf":[{"$ref":"#/$defs/WebhookTarget"},{"$ref":"#/$defs/RawTarget"}],"$defs":{"WebhookTarget":{"type":"object","properties":{"labels":{"type":"object","additionalProperties":{"type":"string"}},"filter":{"type":"object","properties":{"env":{"type":"string"}}}},"required":["labels"]},"RawTarget":{"$schema":"https://json-schema.org/draft/2020-12/schema","description":"raw JSON event"}}}`
	untaggedOneOfV2 := `{"$schema":"https://json-schema.org/draft/2020-12/schema","oneOf":[{"$ref":"#/$defs/WebhookTarget"},{"$ref":"#/$defs/RawTarget"},{"type":"string","format":"uri"}],"$defs":{"WebhookTarget":{"type":"object","properties":{"labels":{"type":"object","additionalProperties":{"type":"integer"}},"filter":{"type":"object","properties":{"env":{"type":"string"},"region":{"type":"string"}}}},"required":["labels"]},"RawTarget":{"$schema":"https://json-schema.org/draft/2020-12/schema","description":"raw JSON event"}}}`

	// >600-rune shared prefix on a single Markdown paragraph edited past rune 650.
	longPrefix := strings.Repeat("Shared architectural prose sentence for Day-2 review. ", 13) // 702 runes
	longDocBefore := "# Overview\n\n" + longPrefix + "Initial retention window is 24h.\n"
	longDocAfter := "# Overview\n\n" + longPrefix + "Updated retention window is 72h.\n"

	// >400-line Markdown specification where a duplicate line ("---") is inserted
	// and two middle headings are reordered while sharing >200 prefix/suffix lines.
	var baseLargeLines, editedLargeLines []string
	baseLargeLines = append(baseLargeLines, "# Large Spec", "---")
	editedLargeLines = append(editedLargeLines, "# Large Spec", "---")
	for i := range 220 {
		line := fmt.Sprintf("Common prefix invariant %03d.", i)
		baseLargeLines = append(baseLargeLines, line)
		editedLargeLines = append(editedLargeLines, line)
	}
	baseLargeLines = append(baseLargeLines, "## Section Alpha", "## Section Beta")
	editedLargeLines = append(editedLargeLines, "## Section Beta", "---", "## Section Alpha")
	for i := range 220 {
		line := fmt.Sprintf("Common suffix invariant %03d.", i)
		baseLargeLines = append(baseLargeLines, line)
		editedLargeLines = append(editedLargeLines, line)
	}

	payloadSummary := "target"
	before := &designeval.SystemEvaluation{
		Declarations: map[string]string{
			"Service:alpha":                     `{"name":"alpha"}`,
			"MCPMethodTarget:alpha/search_logs": "raw_search",
			"Service:alpha/Method:raw_search":   `{"name":"raw_search","payload":{"schema":` + untaggedOneOfV1 + `},"result":{"schema":{"type":"null"}},"security":[{"schemes":["jwt"],"scopes":["logs:read"]}]}`,
		},
		Flows: []*genhighbay.StudioFlow{{
			Key:      "f1",
			Title:    "Flow 1",
			Story:    "Incident response",
			Complete: true,
			Steps: []*genhighbay.StudioFlowStep{
				{
					Key:      "t1",
					Kind:     "trigger",
					ActorKey: &actorV1,
					Summary:  "Open incident",
					After:    []string{},
				},
				{
					Key:                  "r1",
					Kind:                 "reaction",
					Summary:              "Execute rollback v1",
					RequiresConfirmation: true,
					After:                []string{"t1"},
				},
			},
			Branches: []*genhighbay.StudioFlowBranch{},
			Decisions: []*genhighbay.StudioDecision{{
				Key:     "d_move",
				FlowKey: "f1",
				Prompt:  "Where should correlation state live?",
				Options: []*genhighbay.StudioDecisionOption{{
					Label: "Move correlation area",
					Deltas: []*genhighbay.StudioProposedDelta{
						{Op: "moves_area", Target: "correlation", Detail: &deltaDstV1},
						{Op: "changes_call", Target: "commander", Detail: &deltaDstV1, Transport: &transportHTTP},
					},
				}},
			}},
			Examples: []*genhighbay.StudioFlowExample{},
		}},
		ServiceContracts: []*genhighbay.StudioServiceContract{{
			ServiceKey:   "alpha",
			ContainerKey: &alphaKey,
			Title:        "Alpha",
			Transports:   []string{"mcp", "pulse"},
			Methods: []*genhighbay.StudioMethod{{
				Name:        "search_logs",
				Kind:        "mcp_tool",
				ExposureKey: "mcp_tool/search_logs", Payload: &genhighbay.StudioContractValue{Type: "object", Fields: []*genhighbay.StudioContractField{{Name: payloadSummary, Value: &genhighbay.StudioContractValue{Type: "string"}}}}, Errors: []*genhighbay.StudioContractError{},
				DocSymbol: "@method:alpha.search_logs",
			}},
			AgentTools: []*genhighbay.ToolContract{{
				ID:          "alpha.agent/tools.lookup_incident",
				Toolset:     "tools",
				Name:        "lookup_incident",
				Work:        genhighbay.NewToolWorkUnspecified(&genhighbay.UnspecifiedToolWork{}),
				Description: "Lookup incident",
				ArgsSchema:  `{"type":"object","properties":{"incident_id":{"type":"string"}}}`,
				InputBinding: &genhighbay.ToolInputBinding{
					ArgsSchema:       `{"type":"object","properties":{}}`,
					LookupArgsSchema: &lookupV1,
					InjectedFields:   []string{"incident_id"},
				},
			}},
			Publishes:  []*genhighbay.StudioFlowStreamEvent{{StreamKey: "events", Topic: "opened"}},
			Subscribes: []*genhighbay.StudioFlowStreamEvent{},
		}},
	}
	beforeDocs := studioDesignDocsFromAuthored(map[string]string{
		"docs/design/long_tail.md": longDocBefore,
		"docs/design/large.md":     strings.Join(baseLargeLines, "\n") + "\n",
	}, nil)

	after := &designeval.SystemEvaluation{
		Declarations: map[string]string{
			"Service:alpha":                     `{"name":"alpha"}`,
			"MCPMethodTarget:alpha/search_logs": "raw_search",
			"Service:alpha/Method:raw_search":   `{"name":"raw_search","payload":{"schema":` + untaggedOneOfV2 + `},"result":{"schema":{"type":"null"}},"security":[{"schemes":["jwt"],"scopes":["logs:read","logs:admin"]}]}`,
		},
		Flows: []*genhighbay.StudioFlow{{
			Key:      "f1",
			Title:    "Flow 1",
			Story:    "Incident response",
			Complete: true,
			Steps: []*genhighbay.StudioFlowStep{
				{
					Key:      "t1",
					Kind:     "trigger",
					ActorKey: &actorV2,
					Summary:  "Open incident",
					After:    []string{},
				},
				{
					Key:                  "r1",
					Kind:                 "reaction",
					Summary:              "Execute rollback v2",
					RequiresConfirmation: false,
					After:                []string{"t1"},
				},
			},
			Branches: []*genhighbay.StudioFlowBranch{},
			Decisions: []*genhighbay.StudioDecision{{
				Key:     "d_move",
				FlowKey: "f1",
				Prompt:  "Where should correlation state live?",
				Options: []*genhighbay.StudioDecisionOption{{
					Label: "Move correlation area",
					Deltas: []*genhighbay.StudioProposedDelta{
						{Op: "moves_area", Target: "correlation", Detail: &deltaDstV2},
						{Op: "changes_call", Target: "commander", Detail: &deltaDstV2, Transport: &transportGRPC},
					},
				}},
			}},
			Examples: []*genhighbay.StudioFlowExample{},
		}},
		ServiceContracts: []*genhighbay.StudioServiceContract{{
			ServiceKey:   "alpha",
			ContainerKey: &alphaKey,
			Title:        "Alpha",
			Transports:   []string{"mcp", "pulse"},
			Methods: []*genhighbay.StudioMethod{{
				Name:        "search_logs",
				Kind:        "mcp_tool",
				ExposureKey: "mcp_tool/search_logs", Payload: &genhighbay.StudioContractValue{Type: "object", Fields: []*genhighbay.StudioContractField{{Name: payloadSummary, Value: &genhighbay.StudioContractValue{Type: "string"}}}}, Errors: []*genhighbay.StudioContractError{},
				DocSymbol: "@method:alpha.search_logs",
			}},
			AgentTools: []*genhighbay.ToolContract{{
				ID:          "alpha.agent/tools.lookup_incident",
				Toolset:     "tools",
				Name:        "lookup_incident",
				Work:        genhighbay.NewToolWorkUnspecified(&genhighbay.UnspecifiedToolWork{}),
				Description: "Lookup incident",
				ArgsSchema:  `{"type":"object","properties":{"incident_id":{"type":"string"}}}`,
				InputBinding: &genhighbay.ToolInputBinding{
					ArgsSchema:       `{"type":"object","properties":{}}`,
					LookupArgsSchema: &lookupV2,
					InjectedFields:   []string{"incident_id"},
				},
			}},
			Publishes:  []*genhighbay.StudioFlowStreamEvent{{StreamKey: "events", Topic: "opened"}},
			Subscribes: []*genhighbay.StudioFlowStreamEvent{{StreamKey: "events", Topic: "mitigated"}},
		}},
	}
	afterDocs := studioDesignDocsFromAuthored(map[string]string{
		"docs/design/long_tail.md": longDocAfter,
		"docs/design/large.md":     strings.Join(editedLargeLines, "\n") + "\n",
	}, nil)

	byID := indexChangeItemsForSummaryTest(computeStudioChanges(before, after, beforeDocs, afterDocs))

	// 1. Renamed MCP tool + untagged OneOf + MapOf + inline nested object + rawjson + Security scopes:
	// must resolve MCPMethodTarget, format cleanly, and never emit Go "map[...]" syntax.
	methodItem := byID["method:alpha/search_logs"]
	require.NotNil(t, methodItem)
	assert.NotContains(t, derefStr(methodItem.Before), "map[")
	assert.NotContains(t, derefStr(methodItem.After), "map[")
	assert.Contains(t, derefStr(methodItem.Before), "auth: jwt [logs:read]")
	assert.Contains(t, derefStr(methodItem.After), "auth: jwt [logs:read, logs:admin]")
	assert.Contains(t, derefStr(methodItem.Before), "map<string, string>")
	assert.Contains(t, derefStr(methodItem.After), "map<string, integer>")
	assert.Contains(t, derefStr(methodItem.After), "region (string)")
	assert.Contains(t, derefStr(methodItem.Before), "json (raw JSON event)")
	assert.Contains(t, derefStr(methodItem.After), "format=uri")

	// 2. Step ActorKey change and confirmation removal alongside summary edit.
	assert.Contains(t, derefStr(byID["step:f1/t1"].Before), "trigger (responder)")
	assert.Contains(t, derefStr(byID["step:f1/t1"].After), "trigger (sre_lead)")
	assert.Contains(t, derefStr(byID["step:f1/r1"].Before), "requires confirmation")
	assert.NotContains(t, derefStr(byID["step:f1/r1"].After), "requires confirmation")

	// 3. Decision option delta target/transport details.
	assert.Contains(t, derefStr(byID["decision:f1/d_move"].Before), "moves_area:correlation->correlator")
	assert.Contains(t, derefStr(byID["decision:f1/d_move"].Before), "[http]")
	assert.Contains(t, derefStr(byID["decision:f1/d_move"].After), "moves_area:correlation->intake")
	assert.Contains(t, derefStr(byID["decision:f1/d_move"].After), "[grpc]")

	// 4. Tool consumer LookupArgsSchema + Format edit.
	assert.Contains(t, derefStr(byID["tool:alpha/alpha.agent/tools.lookup_incident"].Before), "lookup: incident_slug* (string, format=hostname)")
	assert.Contains(t, derefStr(byID["tool:alpha/alpha.agent/tools.lookup_incident"].After), "lookup: incident_slug* (string, format=uuid)")

	// 5. Service Pulse subscription edit when "pulse" transport already existed.
	assert.NotContains(t, derefStr(byID["service:/alpha"].Before), "subscribes events.mitigated")
	assert.Contains(t, derefStr(byID["service:/alpha"].After), "subscribes events.mitigated")

	// 6. >600-rune shared prefix edit past rune 650 must window around the edit site so Before != After.
	longItem := byID["doc:/docs/design/long_tail.md"]
	require.NotNil(t, longItem)
	require.NotNil(t, longItem.Before)
	require.NotNil(t, longItem.After)
	assert.NotEqual(t, *longItem.Before, *longItem.After)
	assert.Contains(t, *longItem.Before, "24h")
	assert.Contains(t, *longItem.After, "72h")
	assert.LessOrEqual(t, utf8.RuneCountInString(*longItem.Before), maxStudioChangeSummaryRunes)
	assert.LessOrEqual(t, utf8.RuneCountInString(*longItem.After), maxStudioChangeSummaryRunes)

	// 7. >400-line Markdown specification with duplicate "---" insertion and section reordering.
	largeItem := byID["doc:/docs/design/large.md"]
	require.NotNil(t, largeItem)
	assert.NotEmpty(t, derefStr(largeItem.Before)+derefStr(largeItem.After))
	assert.NotEqual(t, derefStr(largeItem.Before), derefStr(largeItem.After))
}

// indexChangeItemsForSummaryTest maps "kind:parentKey/key" -> *StudioChange.
func indexChangeItemsForSummaryTest(changes []*genhighbay.StudioChange) map[string]*genhighbay.StudioChange {
	out := make(map[string]*genhighbay.StudioChange, len(changes))
	for _, item := range changes {
		out[item.Kind+":"+derefStr(item.ParentKey)+"/"+item.Key] = item
	}
	return out
}
