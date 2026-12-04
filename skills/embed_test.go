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
	assert.Contains(t, md, "define a `Decision` at the flow or step it affects in `design/stories/`\n  and send `analysis.ambiguities: []`.")
	assert.NotContains(t, md, "into the\n  analysis's `ambiguities` with concrete options")
	assert.NotContains(t, md, "integration choice in `ambiguities`")
	// Only a Change Card ambiguity's answer arrives in pending_answers.
	assert.Contains(t, md, "When the user answers a Change Card ambiguity with another option or their\n  own words")
	assert.NotContains(t, md, "When the user chooses another option or writes their own answer")
	// The skill settles Decision answers the way the Golden Path does.
	assert.NotContains(t, md, "only for exploratory ideas")
	assert.NotContains(t, md, "satisfies the declared `Option` delta")
	assert.NotContains(t, md, "4-layer")
	assert.Contains(t, md, "Keep `chorus watch <handle> -wait 24h </dev/null` armed")
	assert.Contains(t, md, "run_in_background: true")
	assert.Contains(t, md, "write_stdin")
	assert.NotContains(t, md, "Chorus wakes your terminal")
}

// TestSkillKeepsProductWritingPlain checks the guidance delivered in the
// embedded skill for customer-facing text and Skeptic notes.
func TestSkillKeepsProductWritingPlain(t *testing.T) {
	t.Parallel()

	md := string(HighbaySkillMD)
	assert.Contains(t, md, "Keep `summary` to one or two short sentences")
	assert.Contains(t, md, "Use bullets for separate points in design docs and chat.")
	assert.Contains(t, md, "Draft the design for each change from what the user provided before asking")
	assert.Contains(t, md, "terms such as Story, pin, brief, Change Card, and Studio revision out of")
	assert.Contains(t, md, "Ask each open design question on the Highbay page.")
	assert.Contains(t, md, "Give each note a short title that names the consequence.")
	for _, obsolete := range []string{"Decision Pins", "pin open choices", "2–4 plain sentences"} {
		assert.NotContains(t, md, obsolete)
	}
}
