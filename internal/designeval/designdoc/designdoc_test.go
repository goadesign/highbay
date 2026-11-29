package designdoc_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/designeval/designdoc"
)

func TestParseAndValidateModularDesignDocs(t *testing.T) {
	files := map[string]string{
		"docs/design/index.md": `# Orders Platform Design

Overview covering @flow:place-order and *@flow:refund-order* across **@service:gateway**, _@service:orders_, and [@service:refunds](#refunds).
Contact support@service:ignore.example.com (email must not match).
Escaped \@service:literal_escaped is ignored.
<!-- @service:commented_out -->

` + "```go\n// @service:nonexistent_inside_fenced_code_block\n```\n\n" +
			"> Quoted example:\n> ```go\n> // @service:fictional_inside_quoted_fence\n> ```\n\n" +
			"- List item fence:\n  ~~~go\n  // @method:fictional.list_fence\n  ~~~\n",
		"./docs/design/gateway.md":                     "# Gateway\n\nBinds **@service:gateway** (`@method:gateway.place_order`) calling `@client:gateway.orders`.\n",
		"./docs/design/orders.md":                      "# Orders\n\nBinds **@service:orders** (`@method:orders.create_order`), publishing `@event:order_events.order.placed` and dispatching `@event:refund_jobs.issue_refund`.\n",
		"docs/design/refunds.md":                       "# Refunds\n\nBinds @service:refunds (`@method:refunds.issue_refund`).\n",
		"docs/design/decisions/settlement-boundary.md": "# Settlement Boundary\n\nSettled for @service:refunds.\n",
	}

	parsed := designdoc.Parse(files)
	assert.True(t, parsed.HasModularIndex)
	assert.False(t, parsed.HasLegacyDoc)
	assert.Len(t, parsed.ServiceDocs, 3)
	assert.Contains(t, parsed.DecisionDocs, "settlement-boundary")

	inv := designdoc.SymbolInventory{
		Services: setOf("gateway", "orders", "refunds"),
		Methods:  setOf("gateway.place_order", "orders.create_order", "refunds.issue_refund"),
		Events:   setOf("order_events.order.placed", "refund_jobs.issue_refund"),
		Clients:  setOf("gateway.orders"),
		Flows:    setOf("place-order", "refund-order"),
	}

	diags := designdoc.Validate(parsed, inv, false)
	assert.Empty(t, diags, "bold **@service:orders**, ./docs/... normalization, and quoted fences must validate cleanly")
}

func TestValidateReportsMissingServiceDocsAndBrokenAnchors(t *testing.T) {
	files := map[string]string{
		"docs/design/orders.md": "# Orders\n\nMentions @method:orders.unknown_rpc without binding service anchor.\n",
	}
	parsed := designdoc.Parse(files)
	inv := designdoc.SymbolInventory{
		Services: setOf("orders", "refunds"),
		Methods:  setOf("orders.place_order"),
	}

	diags := designdoc.Validate(parsed, inv, false)
	require.Len(t, diags, 4)

	assert.Equal(t, "docs/design/index.md", diags[0].File)
	assert.Equal(t, designdoc.CodeMissingServiceDoc, diags[0].Code)
	assert.Equal(t, "docs/design/orders.md", diags[1].File)
	assert.Equal(t, designdoc.CodeMissingServiceDoc, diags[1].Code, "orders.md lacked @service:orders")
	assert.Equal(t, "@method:orders.unknown_rpc", diags[2].TargetKey)
	assert.Equal(t, "docs/design/refunds.md", diags[3].File)
}

func TestValidateTemporaryLegacySingleDocBridge(t *testing.T) {
	files := map[string]string{
		"docs/design.md": "# Legacy Orders Service\n\nCovers @flow:place-order.\n",
	}
	parsed := designdoc.Parse(files)
	inv := designdoc.SymbolInventory{
		Services: setOf("orders"),
		Flows:    setOf("place-order"),
	}

	assert.Empty(t, designdoc.Validate(parsed, inv, true))

	invBroken := designdoc.SymbolInventory{
		Services: setOf("orders"),
		Flows:    setOf(),
	}
	diags := designdoc.Validate(parsed, invBroken, true)
	require.Len(t, diags, 1)
	assert.Equal(t, designdoc.CodeMissingDocAnchor, diags[0].Code)
	assert.Equal(t, "@flow:place-order", diags[0].TargetKey)
}

func setOf(items ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(items))
	for _, it := range items {
		m[it] = struct{}{}
	}
	return m
}
