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
	assert.Contains(t, md, "The person chooses or types each answer on the views page.")
	assert.Contains(t, md, "Only the person confirms the card on that page (`confirm_intent`), including when there are no questions.")
	assert.Contains(t, md, "If the draft does not implement a Change Card answer, `get_change` lists it in `pending_answers` on `card.proposed_revision`")
	assert.Contains(t, md, "The guide uses `question_edits` in `revise_change` to edit the saved question by ID")
	assert.Contains(t, md, "include the exact answer in `options`, and set `draft_option` to that answer")
	assert.Contains(t, md, "Use only capabilities the person or existing contracts establish.")
	assert.Contains(t, md, "record the dependency where the flow needs it, who can enable it, and what happens without it.")
	assert.Contains(t, md, "without injecting unconfirmed capabilities or environment assumptions")
	assert.Contains(t, md, "Keep private source identities, machine-local paths, and exact read times out of the design files.")
	assert.NotContains(t, md, "and confirm the revised card")
}

// TestPlaybookAsksSystemChoicesAsDecisions verifies that the playbook every
// role reads sends system design choices to Decisions at the affected step and
// keeps Change Card ambiguities for projects without a system design, so the guide is
// never told to ask the same question two ways.
func TestPlaybookAsksSystemChoicesAsDecisions(t *testing.T) {
	t.Parallel()

	md := ResourceMarkdown()
	assert.Contains(t, md, "Put material choices for the person in a `Decision` at the affected flow or step.")
	assert.Contains(t, md, "Send `analysis.ambiguities: []` for a system design.")
	assert.Contains(t, md, "The ambiguity rules that follow apply to a project without a system design.")
	// A one-service system is still a system design.
	assert.NotContains(t, md, "which capabilities are in scope in `ambiguities`")
	assert.NotContains(t, md, "single-service project's Change Card")
	// A draft with diagram/ or services/ is a system design before it has a
	// Story, so no instruction may define one by design/stories/ alone.
	assert.NotContains(t, md, "without a system design (no `design/stories/`)")
	// The person authorizes the commitment, and the server checks the
	// chosen mechanism. Exploratory answers need a finalized option.
	assert.Contains(t, md, "write a `Commitment(\"...\")` that says exactly what the person authorizes")
	assert.Contains(t, md, "Highbay verifies declared changes on the revised design")
	assert.NotContains(t, md, "so it makes exactly those changes")
	assert.Contains(t, md, "prepare a finalized option with its commitment for them to confirm")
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
	assert.Contains(t, md, "Write `summary` as one short sentence")
	assert.Contains(t, md, "Use bullets for separate points in design docs and chat.")
	assert.Contains(t, md, "Draft the design for each change from what the user provided before asking for design decisions.")
	assert.Contains(t, md, "only when the user's request is about their API or CLI")
	assert.Contains(t, md, "Use them only in tool calls or when the user asks how Highbay works.")
	assert.Contains(t, md, "Keep Highbay runner flags and repository file paths out of Change Card fields.")
	assert.Contains(t, md, "@symbol")
	assert.Contains(t, md, "ArchitectView")
	assert.Contains(t, md, "Keep Highbay's workflow terms out of product prose.")
	assert.Contains(t, md, "Give a review note a short title that names the consequence.")
	assert.Contains(t, md, "Leave implementation and connection choices to the agents.")
	assert.Contains(t, md, "Leave its source or connection to the agents when the options have the same effect for the person.")
	assert.Contains(t, md, "implementation questions the agents can answer")
	for _, obsolete := range []string{"pinned to the flow or step", "Decision pins", "2–4 plain sentences"} {
		assert.NotContains(t, md, obsolete)
	}
}
