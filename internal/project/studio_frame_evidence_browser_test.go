//go:build browser && (darwin || linux)

// This file holds what the Studio frame's browser test reports and checks
// about the runs of the Verification Evidence sheet
// (studio_evidence_checks.cjs evidenceChecks). studio_frame_browser_test.go
// drives the browser.
package project

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// studioFrameEvidence reports evidenceChecks: a change with a passed and a
// later failed run (Runs), a passed build whose review is not loaded
// (Recheck), and the sheet of a subject that comes back (Closed).
type studioFrameEvidence struct {
	Runs struct {
		Offered     bool     `json:"offered"`
		Listed      int      `json:"listed"`
		Verdict     string   `json:"verdict"`
		Bound       string   `json:"bound"`
		BoundRule   string   `json:"bound_rule"`
		LandOffered bool     `json:"land_offered"`
		Handed      []string `json:"handed"`
		Expected    []string `json:"expected"`
	} `json:"runs"`
	Recheck struct {
		Offered bool     `json:"offered"`
		Handed  []string `json:"handed"`
	} `json:"recheck"`
	Closed struct {
		OpenAtFirst     bool `json:"open_at_first"`
		OpenAfterReturn bool `json:"open_after_return"`
	} `json:"closed"`
	// Errors lists what failed on the page meanwhile.
	Errors []string `json:"errors"`
}

// checkStudioFrameEvidence checks that the evidence sheet is offered from
// the build banner, shows a chosen run while approving stays bound to the
// passed build's run, hands the Architect a failed run by its counts, reads
// the evidence again when that may change what it offers, and does not
// open again for a subject that comes back.
func checkStudioFrameEvidence(t *testing.T, e studioFrameEvidence) {
	t.Helper()
	assert.Empty(t, e.Errors, "the page reported errors")

	assert.True(t, e.Runs.Offered, "the build banner offers the evidence")
	assert.Equal(t, 2, e.Runs.Listed)
	assert.Contains(t, e.Runs.Verdict, "Verification failed: 1 of 2 required scenarios passed")
	assert.True(t, strings.HasPrefix(e.Runs.Bound, "Merging applies to the passed build's run"), e.Runs.Bound)
	assert.Equal(t, "none", e.Runs.BoundRule, "the line saying what merging applies to is set off like a change's before and after")
	assert.True(t, e.Runs.LandOffered, "the passed build can still be merged")
	assert.NotEmpty(t, e.Runs.Expected)
	assert.Equal(t, e.Runs.Expected, e.Runs.Handed)

	assert.True(t, e.Recheck.Offered, "Check again is not offered")
	assert.Equal(t, []string{"refresh-evidence"}, e.Recheck.Handed)

	assert.True(t, e.Closed.OpenAtFirst)
	assert.False(t, e.Closed.OpenAfterReturn, "the sheet opened again for the subject that came back")
}
