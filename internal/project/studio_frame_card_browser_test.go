//go:build browser && (darwin || linux)

// This file holds what the Studio frame's browser test reports and checks
// about the overview of the Change Card above the views
// (studio_card_checks.cjs cardChecks). studio_frame_browser_test.go drives
// the browser.
package project

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// studioFrameCard reports the overview of a card with nothing in the way
// (Ready), of one with a question of the earlier card format (Asked), of an
// agreed card that kept such a question from its agreed revision (Agreed),
// and Adopt on a proposed revision with such a question (Proposal).
type studioFrameCard struct {
	Ready struct {
		OpenAtFirst      bool   `json:"open_at_first"`
		Summary          string `json:"summary"`
		Prompt           string `json:"prompt"`
		Kept             int    `json:"kept"`
		Examples         int    `json:"examples"`
		KeptLineWhenNone bool   `json:"kept_line_when_none"`
		// Expected is what the fixture's card holds.
		Expected struct {
			Summary  string `json:"summary"`
			Prompt   string `json:"prompt"`
			Kept     int    `json:"kept"`
			Examples int    `json:"examples"`
		} `json:"expected"`
	} `json:"ready"`
	Asked struct {
		OpenAtFirst bool     `json:"open_at_first"`
		Questions   int      `json:"questions"`
		Status      string   `json:"status"`
		Disabled    string   `json:"disabled"`
		Reason      string   `json:"reason"`
		Handed      []string `json:"handed"`
	} `json:"asked"`
	Proposal struct {
		AdoptDisabled string `json:"adopt_disabled"`
		Wait          string `json:"wait"`
		OverviewOpen  bool   `json:"overview_open"`
		Questions     int    `json:"questions"`
	} `json:"proposal"`
	// Agreed is an agreed card that kept a question of its agreed revision.
	Agreed struct {
		OverviewOpen         bool `json:"overview_open"`
		Questions            int  `json:"questions"`
		OverviewOpenOnReview bool `json:"overview_open_on_review"`
	} `json:"agreed"`
	// Errors lists what failed on the page meanwhile.
	Errors []string `json:"errors"`
}

// checkStudioFrameCard checks that the card's own words are one line above
// the views, that what it keeps is listed only when there is some, and
// that questions of the earlier card format hold the bar's button and
// Adopt, saying why.
func checkStudioFrameCard(t *testing.T, c studioFrameCard) {
	t.Helper()
	assert.Empty(t, c.Errors, "the page reported errors")

	assert.False(t, c.Ready.OpenAtFirst, "the overview starts as one line")
	assert.Equal(t, c.Ready.Expected.Summary, c.Ready.Summary)
	assert.Equal(t, c.Ready.Expected.Prompt, c.Ready.Prompt)
	assert.Positive(t, c.Ready.Expected.Kept, "the fixture keeps a behavior")
	assert.Equal(t, c.Ready.Expected.Kept, c.Ready.Kept)
	assert.Positive(t, c.Ready.Expected.Examples, "the fixture has an example")
	assert.Equal(t, c.Ready.Expected.Examples, c.Ready.Examples)
	assert.False(t, c.Ready.KeptLineWhenNone, "Keeps working with nothing to keep")

	assert.True(t, c.Asked.OpenAtFirst, "the overview opens on the questions")
	assert.Equal(t, 1, c.Asked.Questions)
	assert.Equal(t, "1 question to turn into Decisions", c.Asked.Status)
	assert.Equal(t, "true", c.Asked.Disabled)
	assert.Contains(t, c.Asked.Reason, "1 question the Studio cannot answer")
	assert.Empty(t, c.Asked.Handed, "a waiting button hands nothing")

	assert.Equal(t, "true", c.Proposal.AdoptDisabled)
	assert.Contains(t, c.Proposal.Wait, "1 question into Decisions you can answer here")
	assert.True(t, c.Proposal.OverviewOpen, "the reviewed proposal's overview opens on its question")
	assert.Equal(t, 1, c.Proposal.Questions)

	assert.False(t, c.Agreed.OverviewOpen, "an agreed card has no question left to settle")
	assert.Zero(t, c.Agreed.Questions)
	assert.True(t, c.Agreed.OverviewOpenOnReview, "reviewing the proposal kept the agreed revision's closed overview")
}
