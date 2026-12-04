// Package goldenpath tests the embedded Golden Path playbook and the guidance
// resource that serves it.
package goldenpath

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResourceMarkdownServesThePlaybook verifies that the highbay://golden-path
// resource serves the embedded GOLDEN_PATH.md verbatim.
func TestResourceMarkdownServesThePlaybook(t *testing.T) {
	t.Parallel()

	require.NotEmpty(t, strings.TrimSpace(playbookMarkdown))
	assert.Equal(t, playbookMarkdown, ResourceMarkdown())
}

// TestPlaybookLeavesConfirmationToTheUser verifies that the playbook every
// role reads says the user confirms a Change Card on the views page and that
// an answer the draft does not implement goes back to the guide's
// revise_change, which must offer and implement that exact answer, so no
// agent is told to confirm a card itself.
func TestPlaybookLeavesConfirmationToTheUser(t *testing.T) {
	t.Parallel()

	md := ResourceMarkdown()
	assert.Contains(t, md, "The user answers each ambiguity question on the views page")
	assert.Contains(t, md, "confirms the card with the page's Confirm action (`confirm_intent`), which a card without questions also needs")
	assert.Contains(t, md, "no agent confirms a card")
	assert.Contains(t, md, "the guide calls `revise_change`")
	assert.Contains(t, md, "is listed in `pending_answers` on `get_change`")
	assert.Contains(t, md, "the user's exact answer among its `options`, and that answer as its `draft_option`")
	assert.Contains(t, md, "Never invent or assume capabilities, devices, sensors, client apps, channels, data feeds, or external API features")
	assert.Contains(t, md, "never treat unstated capabilities as product defaults")
	assert.Contains(t, md, "without injecting unconfirmed capabilities or environment assumptions")
	assert.NotContains(t, md, "and confirm the revised card")
}

// TestPlaybookAsksSystemChoicesAsDecisions verifies that the playbook every
// role reads sends system design choices to Decisions at the affected step and
// keeps Change Card ambiguities for projects without a system design, so the guide is
// never told to ask the same question two ways.
func TestPlaybookAsksSystemChoicesAsDecisions(t *testing.T) {
	t.Parallel()

	md := ResourceMarkdown()
	assert.Contains(t, md, "define each open choice as a `Decision` at the flow or step it affects in `design/stories/`. Send `analysis.ambiguities: []`")
	assert.Contains(t, md, "The ambiguity rules that follow apply only to a project without a system design.")
	// Every earlier instruction to ask through ambiguities is scoped the same
	// way: a one-service system is still a system design.
	assert.Contains(t, md, "a `Decision` in a system design, or an entry in `ambiguities` in a project without one")
	assert.NotContains(t, md, "which capabilities are in scope in `ambiguities`")
	assert.NotContains(t, md, "single-service project's Change Card")
	// A draft with diagram/ or services/ is a system design before it has a
	// Story, so no instruction may define one by design/stories/ alone.
	assert.NotContains(t, md, "without a system design (no `design/stories/`)")
	// How an answer is settled is the server's rule: a structural option is
	// checked on the revision that makes its changes; a draft option or the
	// user's own words is declared as an option that changes nothing.
	assert.Contains(t, md, "For an option with structural changes, revise the design to apply the option's promised changes")
	assert.NotContains(t, md, "so it makes exactly those changes")
	assert.Contains(t, md, "For a `DraftOption` or the user's own words, revise the design to implement the answer and declare it as an `Option` with `NoStructuralChange()`")
	assert.NotContains(t, md, "which revises the design so the Decision's options match it")
	assert.NotContains(t, md, "Studio 4-layer systems")
}

// TestPlaybookRegeneratesEveryDesignWithHighbay verifies that the playbook's
// executable regeneration step, which the highbay://golden-path resource
// carries, names highbay gen for every design, including gRPC designs that use
// Highbay's pinned protobuf tools, and no longer sends agents to a separate goa
// command that skips the generated C4 clients and service commands.
func TestPlaybookRegeneratesEveryDesignWithHighbay(t *testing.T) {
	t.Parallel()

	md := ResourceMarkdown()
	assert.Contains(t, md, "highbay gen -dir")
	assert.Contains(t, md, "for gRPC designs, Highbay's pinned protobuf compiler and Go plugins, which `highbay up -protobuf -yes` installs")
	assert.Contains(t, md, "never a separately installed `goa` or `protoc`")
	assert.NotContains(t, md, "go run goa.design/goa/v3/cmd/goa gen")
	assert.NotContains(t, md, "refuses a design with gRPC")
}

// TestPlaybookKeepsProductWritingPlain checks the writing rules agents read
// from the Golden Path before drafting summaries and review notes.
func TestPlaybookKeepsProductWritingPlain(t *testing.T) {
	t.Parallel()

	md := ResourceMarkdown()
	assert.Contains(t, md, "Keep `summary` to one or two short sentences")
	assert.Contains(t, md, "Use bullets for separate points in design docs and chat.")
	assert.Contains(t, md, "Draft the design for each change from what the user provided before asking for design decisions.")
	assert.Contains(t, md, "only when the user's request is about their API or CLI")
	assert.Contains(t, md, "Use them only in tool calls or when the user asks how Highbay works.")
	assert.Contains(t, md, "Keep Highbay runner flags and repository file paths out of Change Card fields.")
	assert.Contains(t, md, "@symbol")
	assert.Contains(t, md, "ArchitectView")
	assert.Contains(t, md, "Keep Highbay's workflow terms out of product prose.")
	assert.Contains(t, md, "Give a review note a short title that names the consequence.")
	for _, obsolete := range []string{"pinned to the flow or step", "Decision pins", "2–4 plain sentences"} {
		assert.NotContains(t, md, obsolete)
	}
}
