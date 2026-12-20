// Package designeval checks that Model relationships retain their resolved
// identities when architecture previews and structural diffs consume them.
package designeval

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"

	genhighbayclient "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEvaluateModelPluginBindings runs the pinned Goa plugin and checks that
// the same authored container owns the service in Studio and generation.
func TestEvaluateModelPluginBindings(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles the target and its Model plugin")
	}
	const modelPath = "diagram/architecture/model.go"
	files := testmodule.Tidy(t, map[string]string{
		"go.mod": fmt.Sprintf(`module example.com/store

go 1.27

require (
	goa.design/goa-ai %s
	goa.design/goa/v3 %s
	goa.design/model %s
	goa.design/plugins/v3 %s
	github.com/kr/text %s
)
`, testmodule.HighbayVersion(t, harnessGoaAIModule), testmodule.HighbayVersion(t, harnessGoaModule),
			testmodule.HighbayVersion(t, harnessModelModule),
			testmodule.ModelPluginVersion, testmodule.KRTextVersion),
		"design/design.go": `package design

import (
	_ "example.com/store/services/orders/design"
	. "goa.design/goa/v3/dsl"
	plugin "goa.design/plugins/v3/model/dsl"
)

var _ = API("store", func() {
	plugin.Model("example.com/store/diagram/architecture", "Store")
})

var _ = Service("orders", func() {
	plugin.ModelContainer("Order API")
})
`,
		"services/orders/design/design.go": `package design

import (
	ai "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

var _ = Service("orders", func() {
	ai.Agent("order_summary", "Summarizes orders", func() {})

	Method("get_order", func() {
		Result(String)
		HTTP(func() {
			GET("/orders")
			Response(StatusOK)
		})
	})
})
`,
		modelPath: `package architecture

import . "goa.design/model/dsl"

var _ = Design("Architecture", func() {
	SoftwareSystem("Store", func() {
		Container("Order API", func() { Key("orders_http") })
		Container("Order Worker", func() { Key("orders_worker") })
	})
	SoftwareSystem("Regional Store", func() {
		Container("Order API", func() { Key("regional_orders") })
	})
})
`,
	})
	manifests := map[string]string{"go.mod": files["go.mod"], "go.sum": files["go.sum"]}
	authored := maps.Clone(files)
	delete(authored, "go.mod")
	delete(authored, "go.sum")
	// The progress observer sees each stage once, in order.
	var steps []SystemStep
	evaluated, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{
		Authored: authored, Manifests: manifests,
		Progress: func(step SystemStep) { steps = append(steps, step) },
	})
	require.NoError(t, err)
	assert.Equal(t, []SystemStep{SystemStepCompiling, SystemStepGenerating}, steps)
	assert.Equal(t, map[string]string{"orders": "orders_http"}, evaluated.Bindings.ServiceContainers)
	assert.Contains(t, evaluated.Declarations, "Service:orders/Agent:order_summary")
	assert.True(t, evaluated.Bindings.Operations[contractOperationKey("call", "orders_http", "get_order")])
	assert.Contains(t, evaluated.DesignDeps["goa.design/plugins/v3"], testmodule.ModelPluginVersion+"#")

	generated, err := testEvaluator.Generate(t.Context(), ModuleSnapshot{Files: files})
	require.NoError(t, err)
	require.Contains(t, generated, "diagram/design.json")
	assert.JSONEq(t, evaluated.ModelJSON, string(generated["diagram/design.json"]))

	// The package named by Model is part of the agreement's authored inputs.
	edited := testmodule.Replace(t, authored, modelPath, `Key("orders_http")`, `Key("orders_read")`)
	refreshed, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: edited, Manifests: manifests})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"orders": "orders_read"}, refreshed.Bindings.ServiceContainers)

	t.Run("binding conflicts preserve the other owners", func(t *testing.T) {
		conflicting := testmodule.Replace(t, authored, modelPath,
			`import . "goa.design/model/dsl"`, `import (
	inventory "example.com/store/services/inventory/design"
	. "goa.design/model/dsl"
)`)
		conflicting[modelPath] = strings.Replace(conflicting[modelPath],
			`Container("Order Worker", func() { Key("orders_worker") })`,
			`Container("Inventory API")
		Container(inventory.Inventory, "Native Inventory", func() { Key("inventory_native") })
		Container("Shared API")`, 1)
		conflicting["services/inventory/design/design.go"] = `package design

import . "goa.design/goa/v3/dsl"

var Inventory = Service("inventory", func() {
	Method("count", func() { Result(Int) })
})
`
		conflicting["design/model_bindings.go"] = `package design

import (
	_ "example.com/store/services/inventory/design"
	. "goa.design/goa/v3/dsl"
	plugin "goa.design/plugins/v3/model/dsl"
)

var _ = Service("inventory", func() { plugin.ModelContainer("Inventory API") })

var _ = Service("billing", func() {
	plugin.ModelContainer("Shared API")
	Method("charge", func() { Result(String) })
})

var _ = Service("shipping", func() {
	plugin.ModelContainer("Shared API")
	Method("quote", func() { Result(String) })
})

var _ = Service("allocation", func() {
	plugin.ModelContainer("Native Inventory")
	Method("reserve", func() { Result(String) })
})
`
		result, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: conflicting, Manifests: manifests})
		require.NoError(t, err)
		assert.Equal(t, OutcomeSucceededWithDiagnostics, result.Outcome)
		assert.Equal(t, map[string]string{
			"orders": "orders_http", "inventory": "inventory_native",
		}, result.Bindings.ServiceContainers)
		assertPluginDiagnostics(t, result, map[string]string{
			"inventory":  "assigns that service to a different container",
			"allocation": `already belongs to "inventory"`,
			"shipping":   "to multiple services",
			"billing":    "to multiple services",
		})
	})

	t.Run("package outside diagram preserves service evaluation", func(t *testing.T) {
		outside := testmodule.Replace(t, authored, "design/design.go",
			"example.com/store/diagram/architecture", "example.com/store/design/architecture")
		outside["design/architecture/model.go"] = outside[modelPath]
		delete(outside, modelPath)
		result, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: outside, Manifests: manifests})
		require.NoError(t, err)
		assert.Equal(t, OutcomeSucceededWithDiagnostics, result.Outcome)
		assert.Contains(t, result.Declarations, "Service:orders/Method:get_order")
		assertPluginDiagnostics(t, result, map[string]string{
			"diagram": `names package "example.com/store/design/architecture"`,
		})
	})

	t.Run("plugin validation failure reaches the caller", func(t *testing.T) {
		rejected := testmodule.Replace(t, authored, "design/design.go",
			`ModelContainer("Order API")`, `ModelContainer("Unwritten API")`)
		result, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: rejected, Manifests: manifests})
		require.Error(t, err)
		assert.Nil(t, result)
		assert.Contains(t, GenerationDiagnostic(err), "service orders has no corresponding container in the model")
	})
}

// assertPluginDiagnostics checks the specific service or diagram diagnostic
// returned to Studio. With no FlowKey, it blocks Agreement.
func assertPluginDiagnostics(t *testing.T, result *SystemEvaluation, expected map[string]string) {
	t.Helper()
	actual := make(map[string]string)
	for _, diagnostic := range result.Diagnostics {
		if diagnostic.TargetKey != nil && strings.Contains(diagnostic.Message, "Goa Model plugin") {
			assert.Equal(t, "unresolved_key", diagnostic.Code)
			assert.Nil(t, diagnostic.FlowKey)
			actual[*diagnostic.TargetKey] = diagnostic.Message
		}
	}
	assert.Len(t, actual, len(expected))
	for key, message := range expected {
		assert.Contains(t, actual[key], message, "%s", key)
	}
}

// TestModelRelationshipsUseResolvedScopedIdentities exercises the real evaluator
// with same-named containers and an outgoing component relationship.
func TestModelRelationshipsUseResolvedScopedIdentities(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	var previous Result
	for _, destination := range []string{"First/API", "Second/API"} {
		t.Run(destination, func(t *testing.T) {
			source := fmt.Sprintf(`package design

import m "goa.design/model/dsl"

var _ = m.Design("Architecture", "Scoped relationships", func() {
	m.SoftwareSystem("First", "First system", func() {
		m.Container("API", "First API", "Go", func() {
			m.Component("Handler", "Request handler", "Go", func() {
				m.Uses("Second/API", "Calls API", "gRPC")
			})
		})
	})
	m.SoftwareSystem("Second", "Second system", func() {
		m.Container("API", "Second API", "Go")
	})
	m.Person("Operator", "Operator", func() {
		m.Uses(%q, "Calls API", "HTTPS")
	})
})
`, destination)
			result, err := testEvaluator.Evaluate(context.Background(), ModuleSnapshot{Files: testmodule.Snapshot(t, "", source)})
			require.NoError(t, err)
			require.Len(t, result.Containers, 6)
			require.Len(t, result.Edges, 2)
			identities := make(map[string]bool, len(result.Containers))
			apiCount := 0
			componentID := ""
			for _, node := range result.Containers {
				require.NoError(t, genhighbayclient.ValidateC4ContainerResponseBody(&genhighbayclient.C4ContainerResponseBody{
					ID:          &node.ID,
					Name:        &node.Name,
					Kind:        &node.Kind,
					Description: &node.Description,
				}))
				assert.NotEmpty(t, node.ID)
				assert.False(t, identities[node.ID], "duplicate node identity")
				identities[node.ID] = true
				if node.Name == "API" {
					apiCount++
				}
				if node.Kind == "component" {
					componentID = node.ID
				}
			}
			assert.Equal(t, 2, apiCount)
			require.NotEmpty(t, componentID)
			componentHasEdge := false
			for _, edge := range result.Edges {
				assert.True(t, identities[edge.FromID], "source %q missing", edge.FromID)
				assert.True(t, identities[edge.ToID], "destination %q missing", edge.ToID)
				componentHasEdge = componentHasEdge || edge.FromID == componentID
			}
			assert.True(t, componentHasEdge)
			if previous.Declarations != nil {
				assert.NotEqual(t, previous.Declarations["Model:Person:Operator"], result.Declarations["Model:Person:Operator"])
			}
			previous = result
		})
	}
}
