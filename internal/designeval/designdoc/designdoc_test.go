package designdoc_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/designeval/designdoc"
)

// TestDesignDocumentsUsePortableLinkTargets distinguishes paths used as
// destinations from paths the author names in prose or code.
func TestDesignDocumentsUsePortableLinkTargets(t *testing.T) {
	t.Parallel()
	const document = "docs/design/boundary/report.md"
	for name, content := range map[string]string{
		"absolute target":   "[Contract](/local/contracts/arrivals.yaml)",
		"home target":       "[Contract](~/contracts/arrivals.yaml)",
		"file autolink":     "<file:///local/contracts/arrivals.yaml>",
		"absolute image":    "![Sequence](/local/sequence.svg)",
		"drive target":      `[Contract](C:\contracts\arrivals.yaml)`,
		"escapes repo":      "[Contract](../../../../other/contracts/arrivals.yaml)",
		"escaped separator": "[Contract](%2Flocal/contracts/arrivals.yaml)",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			docs := designdoc.Parse(map[string]string{document: content})
			err := docs.ValidatePortableLinks()
			require.ErrorContains(t, err, document+" links to a local file")
			assert.NotContains(t, err.Error(), content)
		})
	}
	docs := designdoc.Parse(map[string]string{document: "The API accepts `/v1/arrivals`. " +
		"The backup service copies `/home/<user>`. See [contract](../../reference/arrivals.md) " +
		"and [example](https://example.com/v1/arrivals)."})
	assert.NoError(t, docs.ValidatePortableLinks())
}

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
	assert.Len(t, parsed.ServiceDocs, 3)
	assert.Contains(t, parsed.DecisionDocs, "settlement-boundary")

	inv := designdoc.SymbolInventory{
		Services: setOf("gateway", "orders", "refunds"),
		Methods:  setOf("gateway.place_order", "orders.create_order", "refunds.issue_refund"),
		Events:   setOf("order_events.order.placed", "refund_jobs.issue_refund"),
		Clients:  setOf("gateway.orders"),
		Flows:    setOf("place-order", "refund-order"),
	}

	diags := designdoc.Validate(parsed, inv)
	assert.Empty(t, diags, "bold **@service:orders**, ./docs/... normalization, and quoted fences must validate cleanly")
}

// TestOverviewCanSpecifyTheIndexService covers a service whose required
// specification path is also the system overview.
func TestOverviewCanSpecifyTheIndexService(t *testing.T) {
	const overview = "docs/design/index.md"
	const gateway = "docs/design/gateway.md"
	inventory := designdoc.SymbolInventory{Services: setOf("index", "gateway")}
	t.Run("explicit service reference", func(t *testing.T) {
		parsed := designdoc.Parse(map[string]string{
			gateway:  "# Gateway\n\nThe @service:gateway routes searches.\n",
			overview: "# Search system\n\nThe @service:index creates searchable records.\n",
		})
		assert.True(t, parsed.HasModularIndex)
		assert.Equal(t, map[string]string{"index": overview, "gateway": gateway}, parsed.ServiceDocs)
		assert.Empty(t, designdoc.Validate(parsed, inventory))
	})
	t.Run("overview only", func(t *testing.T) {
		parsed := designdoc.Parse(map[string]string{
			gateway:  "# Gateway\n\nThe @service:gateway routes searches.\n",
			overview: "# Search system\n\n<!-- @service:index -->\n",
		})
		assert.True(t, parsed.HasModularIndex)
		assert.Equal(t, map[string]string{"gateway": gateway}, parsed.ServiceDocs)
		diagnostics := designdoc.Validate(parsed, inventory)
		require.Len(t, diagnostics, 1)
		assert.Equal(t, designdoc.CodeMissingServiceDoc, diagnostics[0].Code)
		assert.Equal(t, overview, diagnostics[0].File)
		assert.Contains(t, diagnostics[0].Message, "must include @service:index")
	})
}

func TestParseSkipsFencedHTMLCommentsAndLinkDestinations(t *testing.T) {
	files := map[string]string{
		"docs/design/index.md": `# Incident Platform Design

See [this URL](https://example.com/path?q=@service:fictional_url "title @service:fictional_title") and [ref link][ext].
Angle autolink <https://example.com/?q=@service:fictional_autolink> and bare URL https://example.com/?q=@service:fictional_gfm_url are ignored.
Inline HTML comment <!-- @service:fictional_inline_comment --> is ignored.

[ext]: https://example.com/?q=@service:fictional_ref_dest

| Service | Operation |
| --- | --- |
| @service:intake | ` + "`@method:intake.ingest_alert`" + ` |

Underscore emphasis around snake_case _@event:incident_events.alert_opened_ resolves cleanly.
`,
		"docs/design/intake.md": "# Intake\n\n" +
			"```html\n<!-- example snippet with unclosed HTML comment\n<div>@service:fictional_in_html_fence</div>\n```\n\n" +
			"Binds @service:intake after the fenced HTML snippet.\n",
	}

	parsed := designdoc.Parse(files)
	inv := designdoc.SymbolInventory{
		Services: setOf("intake"),
		Methods:  setOf("intake.ingest_alert"),
		Events:   setOf("incident_events.alert_opened"),
	}

	diags := designdoc.Validate(parsed, inv)
	assert.Empty(t, diags, "unclosed <!-- inside fenced HTML and @service:... inside link/autolink URLs must not corrupt or false-match anchors")

	// Verify exact 1-based line tracking when a real prose anchor is unresolved.
	broken := map[string]string{
		"docs/design/index.md":  "# Index\n\nOverview.\n",
		"docs/design/intake.md": "# Intake\n\n```html\n<!-- unclosed\n```\n\nBinds @service:intake and calls @method:intake.missing_op.\n",
	}
	brokenDiags := designdoc.Validate(designdoc.Parse(broken), inv)
	require.Len(t, brokenDiags, 1)
	assert.Equal(t, "docs/design/intake.md", brokenDiags[0].File)
	assert.Equal(t, 7, brokenDiags[0].Line)
	assert.Equal(t, "@method:intake.missing_op", brokenDiags[0].TargetKey)
}

func TestParseDenseUnmatchedAtSigns(t *testing.T) {
	dense := "# Notes\n\n" + strings.Repeat("@ ", 16*1024) + "@service:intake\n"
	parsed := designdoc.Parse(map[string]string{"docs/design/intake.md": dense})
	require.Len(t, parsed.Refs, 1)
	assert.Equal(t, designdoc.SymbolService, parsed.Refs[0].Kind)
	assert.Equal(t, "intake", parsed.Refs[0].Target)
}

func BenchmarkParseDenseUnmatchedAtSigns(b *testing.B) {
	dense := map[string]string{
		"docs/design/intake.md": "# Notes\n\n" + strings.Repeat("@ ", 16*1024) + "@service:intake\n",
	}
	b.ReportAllocs()
	for b.Loop() {
		parsed := designdoc.Parse(dense)
		if len(parsed.Refs) != 1 {
			b.Fatalf("unexpected refs: %+v", parsed.Refs)
		}
	}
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

	diags := designdoc.Validate(parsed, inv)
	require.Len(t, diags, 4)

	assert.Equal(t, "docs/design/index.md", diags[0].File)
	assert.Equal(t, designdoc.CodeMissingServiceDoc, diags[0].Code)
	assert.Equal(t, "docs/design/orders.md", diags[1].File)
	assert.Equal(t, designdoc.CodeMissingServiceDoc, diags[1].Code, "orders.md lacked @service:orders")
	assert.Equal(t, "@method:orders.unknown_rpc", diags[2].TargetKey)
	assert.Equal(t, "docs/design/refunds.md", diags[3].File)
}

// TestFlatDesignDocDoesNotSatisfyModularChecks verifies that a former flat
// design document is outside the authored document inventory.
func TestFlatDesignDocDoesNotSatisfyModularChecks(t *testing.T) {
	parsed := designdoc.Parse(map[string]string{
		"docs/design.md": "# Orders\n\nCovers @service:orders.\n",
	})
	assert.Empty(t, parsed.Files)
	assert.Empty(t, parsed.Refs)
	diagnostics := designdoc.Validate(parsed, designdoc.SymbolInventory{Services: setOf("orders")})
	require.Len(t, diagnostics, 2)
	assert.Equal(t, designdoc.CodeMissingServiceDoc, diagnostics[0].Code)
	assert.Equal(t, "docs/design/index.md", diagnostics[0].File)
	assert.Equal(t, designdoc.CodeMissingServiceDoc, diagnostics[1].Code)
	assert.Equal(t, "docs/design/orders.md", diagnostics[1].File)
}

func setOf(items ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(items))
	for _, it := range items {
		m[it] = struct{}{}
	}
	return m
}
