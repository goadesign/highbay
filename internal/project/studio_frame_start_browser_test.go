//go:build browser && (darwin || linux)

// This file holds what the Studio frame's browser test reports and checks
// about how work starts (studio_start_checks.cjs startChecks): the first
// goal of a project, a new change, an agreed change queued from the
// Workstreams drawer, and the open build once it passed.
// studio_frame_browser_test.go drives the browser.
package project

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// studioFrameStart reports startChecks: the welcome stage (Welcome), the
// new change form (NewChange), Queue build in the drawer (Queue), and the
// drawer's groups once the open build passed (Passed).
type studioFrameStart struct {
	Welcome struct {
		WhileSent         string   `json:"while_sent"`
		ReadonlyWhileSent bool     `json:"readonly_while_sent"`
		Refused           string   `json:"refused"`
		Kept              string   `json:"kept"`
		AfterTaken        string   `json:"after_taken"`
		Handed            []string `json:"handed"`
		Expected          []string `json:"expected"`
		Progress          string   `json:"progress"`
		DetailsOffered    bool     `json:"details_offered"`
	} `json:"welcome"`
	NewChange struct {
		KeptAcrossClose    string   `json:"kept_across_close"`
		WhileSent          string   `json:"while_sent"`
		SendingAfterReopen string   `json:"sending_after_reopen"`
		ReadonlyWhileSent  bool     `json:"readonly_while_sent"`
		SentWhileSending   int      `json:"sent_while_sending"`
		Refused            string   `json:"refused"`
		Kept               string   `json:"kept"`
		FormAfterTaken     bool     `json:"form_after_taken"`
		Handed             []string `json:"handed"`
		Expected           []string `json:"expected"`
		AfterCancel        string   `json:"after_cancel"`
		// RefusalAfterCancel is what the form said once opened again after
		// a refused request was cancelled; FormAfterReopenedTaken whether the
		// form stayed open once a request sent before closing and opening
		// the drawer was taken.
		RefusalAfterCancel     string `json:"refusal_after_cancel"`
		FormAfterReopenedTaken bool   `json:"form_after_reopened_taken"`
	} `json:"new_change"`
	Queue struct {
		Agreed   []string `json:"agreed"`
		Handed   []string `json:"handed"`
		Expected []string `json:"expected"`
	} `json:"queue"`
	Passed struct {
		Groups []string `json:"groups"`
	} `json:"passed"`
	// Errors lists what failed on the page meanwhile.
	Errors []string `json:"errors"`
}

// checkStudioFrameStart checks that the first goal and a new change are
// sent with a visible sending state, that a refusal keeps what the user
// wrote and says why, that a request being written survives closing the
// drawer and Cancel discards it, that an agreed change is queued at the
// end of the queue, and that a passed open build waits to be merged.
func checkStudioFrameStart(t *testing.T, s studioFrameStart) {
	t.Helper()
	assert.Empty(t, s.Errors, "the page reported errors")

	const goal = "Open an incident for each paging alert"
	assert.Equal(t, "Sending to the Architect…", s.Welcome.WhileSent)
	assert.True(t, s.Welcome.ReadonlyWhileSent, "the goal could be edited while it was sent")
	assert.Equal(t, "That did not go through: the Architect is not running", s.Welcome.Refused)
	assert.Equal(t, goal, s.Welcome.Kept, "a refused goal is kept")
	assert.Empty(t, s.Welcome.AfterTaken, "a taken goal is cleared")
	assert.Equal(t, s.Welcome.Expected, s.Welcome.Handed)
	assert.Equal(t, "Adjusting the design: The flow alert_to_rollback names an unknown step.", s.Welcome.Progress)
	assert.True(t, s.Welcome.DetailsOffered, "what the design check found is offered")

	const request = "Page the secondary on-call when nobody acknowledges"
	assert.Equal(t, request, s.NewChange.KeptAcrossClose, "closing the drawer lost the request")
	assert.Equal(t, "Sending to the Architect…", s.NewChange.WhileSent)
	assert.Equal(t, "Sending to the Architect…", s.NewChange.SendingAfterReopen, "the drawer forgot the request under way")
	assert.True(t, s.NewChange.ReadonlyWhileSent, "the request could be edited while it was sent")
	assert.Equal(t, 1, s.NewChange.SentWhileSending, "the request was sent twice")
	assert.Equal(t, "That did not go through: the Architect is busy", s.NewChange.Refused)
	assert.Equal(t, request, s.NewChange.Kept, "a refused request is kept")
	assert.False(t, s.NewChange.FormAfterTaken, "the form stays open once its request was taken")
	assert.Equal(t, s.NewChange.Expected, s.NewChange.Handed)
	assert.Empty(t, s.NewChange.AfterCancel, "Cancel kept the request")
	assert.Empty(t, s.NewChange.RefusalAfterCancel, "Cancel kept the refusal of the request it discarded")
	assert.False(t, s.NewChange.FormAfterReopenedTaken,
		"the form stayed open after its request was taken across closing and opening the drawer")

	assert.Equal(t, []string{"chg-slo-burn"}, s.Queue.Agreed, "the agreed changes offered to queue")
	assert.NotEmpty(t, s.Queue.Expected)
	assert.Equal(t, s.Queue.Expected, s.Queue.Handed)

	assert.Contains(t, s.Passed.Groups, "Passed · ready to merge")
	assert.NotContains(t, s.Passed.Groups, "Being built")
}
