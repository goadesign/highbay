//go:build browser && (darwin || linux)

// This file holds what the Studio frame's browser test reports and checks
// about the words the user writes (studio_draft_checks.cjs draftChecks): a
// question about a service of the system's diagram, and the warning before
// leaving the page while words are not sent. studio_frame_browser_test.go
// drives the browser.
package project

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// studioFrameDrafts reports draftChecks: the question about a service
// (Question) and whether leaving the page asks first at each moment
// (Unsent).
type studioFrameDrafts struct {
	Question struct {
		WhileSent  string   `json:"while_sent"`
		Refused    string   `json:"refused"`
		Kept       string   `json:"kept"`
		Sent       string   `json:"sent"`
		AfterTaken string   `json:"after_taken"`
		Handed     []string `json:"handed"`
		Expected   []string `json:"expected"`
	} `json:"question"`
	Unsent struct {
		NothingWritten        bool `json:"nothing_written"`
		QuestionWritten       bool `json:"question_written"`
		QuestionSent          bool `json:"question_sent"`
		GoalWritten           bool `json:"goal_written"`
		GoalCleared           bool `json:"goal_cleared"`
		NewChangeWritten      bool `json:"new_change_written"`
		NewChangeDrawerClosed bool `json:"new_change_drawer_closed"`
		NewChangeCancelled    bool `json:"new_change_cancelled"`
		AnswerWritten         bool `json:"answer_written"`
	} `json:"unsent"`
	// Errors lists what failed on the page meanwhile.
	Errors []string `json:"errors"`
}

// checkStudioFrameDrafts checks that a question about a service reaches the
// Architect named by its key, is kept when refused, and that leaving the
// page asks first exactly while words are written and not sent.
func checkStudioFrameDrafts(t *testing.T, d studioFrameDrafts) {
	t.Helper()
	assert.Empty(t, d.Errors, "the page reported errors")

	const question = "Why does this service own the incident timeline?"
	assert.Equal(t, "Sending to the Architect…", d.Question.WhileSent)
	assert.Equal(t, "That did not go through: the Architect is busy", d.Question.Refused)
	assert.Equal(t, question, d.Question.Kept, "a refused question is kept")
	assert.Equal(t, "Sent. The Architect answers in the conversation.", d.Question.Sent)
	assert.Empty(t, d.Question.AfterTaken, "a taken question is cleared")
	assert.NotEmpty(t, d.Question.Expected, "no service sheet opened")
	assert.Equal(t, d.Question.Expected, d.Question.Handed)

	u := d.Unsent
	assert.False(t, u.NothingWritten, "the page asks before leaving with nothing written")
	assert.True(t, u.QuestionWritten, "a written question")
	assert.False(t, u.QuestionSent, "a sent question")
	assert.True(t, u.GoalWritten, "a written goal")
	assert.False(t, u.GoalCleared, "a cleared goal")
	assert.True(t, u.NewChangeWritten, "a written new change")
	assert.True(t, u.NewChangeDrawerClosed, "a new change kept with the drawer closed")
	assert.False(t, u.NewChangeCancelled, "a cancelled new change")
	assert.True(t, u.AnswerWritten, "an answer in the user's own words")
}
