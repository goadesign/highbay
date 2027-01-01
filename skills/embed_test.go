// This file tests the embedded /highbay agent skill.
package skills

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestSkillAsksSystemChoicesAsDecisions verifies that the /highbay skill
// routes the user's open questions by whether the project has a system
// design: Decisions in the Story when it does, Change Card ambiguities only
// when it does not, as the Golden Path says.
func TestSkillAsksSystemChoicesAsDecisions(t *testing.T) {
	t.Parallel()

	md := string(HighbaySkillMD)
	assert.Contains(t, md, "choices in `Decision` and send `analysis.ambiguities: []`.")
	assert.NotContains(t, md, "into the\n  analysis's `ambiguities` with concrete options")
	assert.NotContains(t, md, "integration choice in `ambiguities`")
	// Only Change Card questions use pending_answers and edit by saved ID.
	assert.Contains(t, md, "In `get_change`, read `pending_answers` on `card.proposed_revision`")
	assert.Contains(t, md, "`question_edits`, name its saved question by ID and include the exact answer")
	assert.Contains(t, md, "in `options` and as `draft_option`.")
	// The skill settles Decision answers the way the Golden Path does.
	assert.NotContains(t, md, "only for exploratory ideas")
	assert.NotContains(t, md, "satisfies the declared `Option` delta")
	assert.NotContains(t, md, "4-layer")
	assert.Contains(t, md, "When you have no action to take, follow the current waiting instructions from Chorus.")
	assert.NotContains(t, md, "follow the waiting instructions in its first message")
	assert.NotContains(t, md, "chorus watch")
}

// TestSkillKeepsProductWritingPlain checks the guidance delivered in the
// embedded skill for customer-facing text and Skeptic notes.
func TestSkillKeepsProductWritingPlain(t *testing.T) {
	t.Parallel()

	md := string(HighbaySkillMD)
	assert.Contains(t, md, "Use `summary` for the short proposal headline")
	assert.Contains(t, md, "Use bullets for separate points in design docs and chat.")
	assert.Contains(t, md, "Read `highbay://golden-path` before drafting.")
	assert.Contains(t, md, "terms such as Story, pin, Change Card, and request revision out of")
	assert.Contains(t, md, "Ask the person's questions on the Highbay page.")
	assert.Contains(t, md, "Give each note a short title that names the consequence.")
	for _, obsolete := range []string{"Decision Pins", "pin open choices", "2–4 plain sentences"} {
		assert.NotContains(t, md, obsolete)
	}
}
