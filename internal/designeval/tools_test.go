// These checks exercise tool cards through the actual compiler catalog and the
// same evaluator that serves architecture previews.
package designeval

import (
	"encoding/json"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestToolCardsPreserveCompiledInputChoices verifies that compilation shows all
// declared choices without guessing which binder the application will install.
func TestToolCardsPreserveCompiledInputChoices(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	files := testmodule.Snapshot(t, "", `package design
import (
 . "goa.design/goa-ai/dsl"
 . "goa.design/goa/v3/dsl"
)
var scope = Type("Scope", func() { Attribute("label", String); Required("label") })
var records = Toolset("records", func() {
 for _, name := range []string{"read_orders", "readOrders"} {
  Tool(name, "Read selected records", func() {
   Args(func() {
    Attribute("scope", scope); Attribute("orderID", String); Attribute("render", Boolean)
    Required("scope", "orderID")
   })
   Return(func() { Attribute("items", ArrayOf(String)); Required("items") })
   UIOnly("render")
   BoundedResult()
   if name == "readOrders" { RequiresUI() }
  })
 }
})
var _ = Service("reader", func() {
 Agent("bound", "Supplies a scope", func() {
  Use(records, func() { BindField("scope") })
 })
 Agent("lookup", "Resolves a scope key", func() {
  Use(records, func() { BindField("scope", func() { Lookup(String, "Scope key", func() { MinLength(2) }) }) })
 })
})`)
	result, err := testEvaluator.Evaluate(t.Context(), ModuleSnapshot{Files: files})
	require.NoError(t, err)
	require.Len(t, result.Tools, 4)
	seen := make(map[string]bool)
	for _, card := range result.Tools {
		assert.False(t, seen[card.ID])
		seen[card.ID] = true
		assert.Equal(t, "reader.records", card.Toolset)
		assert.Contains(t, []string{"read_orders", "readOrders"}, card.Name)
		assert.Empty(t, card.InjectedFields)
		require.NotNil(t, card.InputBinding)
		assert.Equal(t, []string{"scope"}, card.InputBinding.InjectedFields)
		assert.True(t, card.BoundedResult)
		var ordinary, provider, response map[string]json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(card.InputBinding.ArgsSchema), &ordinary))
		require.NoError(t, json.Unmarshal([]byte(card.ArgsSchema), &provider))
		require.NoError(t, json.Unmarshal([]byte(card.ReturnSchema), &response))
		assert.NotContains(t, string(ordinary["properties"]), `"scope"`)
		assert.Contains(t, string(ordinary["properties"]), `"order_id"`)
		assert.NotContains(t, string(ordinary["properties"]), `"orderID"`)
		assert.Contains(t, string(provider["properties"]), `"scope"`)
		assert.Contains(t, string(response["required"]), `"returned"`)
		assert.Contains(t, string(response["required"]), `"truncated"`)
		if card.ID == "reader.lookup/records."+card.Name {
			require.NotNil(t, card.InputBinding.LookupArgsSchema)
			assert.Contains(t, *card.InputBinding.LookupArgsSchema, `"minLength": 2`)
		} else {
			assert.Equal(t, "reader.bound/records."+card.Name, card.ID)
			assert.Nil(t, card.InputBinding.LookupArgsSchema)
		}
		if card.Name == "readOrders" {
			assert.True(t, card.RequiresUI)
			assert.Nil(t, card.TextOnlyArgsSchema)
			assert.Nil(t, card.InputBinding.TextOnlyArgsSchema)
			assert.Nil(t, card.InputBinding.LookupTextOnlyArgsSchema)
		} else {
			assert.False(t, card.RequiresUI)
			require.NotNil(t, card.TextOnlyArgsSchema)
			assert.NotContains(t, *card.TextOnlyArgsSchema, `"render"`)
			assert.Contains(t, *card.TextOnlyArgsSchema, `"scope"`)
			require.NotNil(t, card.InputBinding.TextOnlyArgsSchema)
			assert.NotContains(t, *card.InputBinding.TextOnlyArgsSchema, `"scope"`)
			assert.NotContains(t, *card.InputBinding.TextOnlyArgsSchema, `"render"`)
		}
		encoded, err := genhighbay.EncodeToolContract(card)
		require.NoError(t, err)
		assert.NotEmpty(t, encoded)
	}
}

// TestToolCardsReportSelectedWork verifies the route that Goa-AI actually
// selects, including when every agent-owning service also declares a method.
func TestToolCardsReportSelectedWork(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the target's Go compiler")
	}
	files := testmodule.Snapshot(t, "", `package design
import (
 . "goa.design/goa-ai/dsl"
 . "goa.design/goa/v3/dsl"
)
var shared = Toolset("shared", func() { Tool("investigate", "Investigate the issue") })
var single = Toolset("single", func() { Tool("review", "Review the draft") })
var direct = Toolset("direct", func() {
 Tool("find", "Find a record", func() { BindTo("provider", "find") })
 Tool("summarize", "Summarize a record")
})
var internal = Toolset("inside", FromMCP("provider", "records"))
var outside = Toolset("external", FromExternalMCP("outside", "records"), func() {
 Tool("remote", "Read an outside record", func() { Args(func() { Attribute("id", String) }) })
})
var _ = Service("provider", func() {
 MCP("records", "1.0.0")
 JSONRPC(func() { POST("/records") })
 Method("find", func() {
  Payload(func() { Attribute("id", String) })
  Result(func() { Attribute("record", String) })
  Tool("find_record", "Read a record")
 })
 Agent("first", "First investigator", func() { Export(shared) })
})
var _ = Service("outside", func() { Method("status", func() {}) })
var _ = Service("research", func() {
 Method("status", func() {})
 Agent("reviewer", "Selected investigator", func() { Export(shared); Export(single) })
})
var _ = Service("reader", func() {
 Method("read", func() {})
 Agent("worker", "Reads records", func() {
  Use(AgentToolset("research", "reviewer", "shared"))
  Use(single)
  Use(direct)
  Use(internal)
  Use(outside)
 })
})`)
	result, err := testEvaluator.Evaluate(t.Context(), ModuleSnapshot{Files: files})
	require.NoError(t, err)
	byName := make(map[string]genhighbay.ToolWork)
	for _, tool := range result.Tools {
		if strings.HasPrefix(tool.ID, "reader.worker/") {
			byName[tool.Name] = tool.Work
		}
	}
	require.Len(t, byName, 6)
	for _, name := range []string{"investigate", "review"} {
		work, ok := byName[name].AsAgent()
		require.True(t, ok, name)
		assert.Equal(t, "research.reviewer", work.AgentID)
	}
	work, ok := byName["find"].AsMethod()
	require.True(t, ok)
	assert.Equal(t, &genhighbay.MethodToolWork{ServiceKey: "provider", Method: "find"}, work)
	mcp, ok := byName["find_record"].AsMcp()
	require.True(t, ok)
	assert.Equal(t, "provider", mcp.ServiceKey)
	external, ok := byName["remote"].AsOutsideDesign()
	require.True(t, ok)
	assert.Equal(t, new("outside"), external.Provider)
	assert.Equal(t, genhighbay.ToolWorkKindUnspecified, byName["summarize"].Kind())
}
