//go:build browser && (darwin || linux)

// This file holds what the Studio frame's browser test reports and checks
// about the words the user writes (studio_draft_checks.cjs draftChecks): a
// question about a service of the system's diagram, and the warning before
// leaving the page while words are not sent. studio_frame_browser_test.go
// drives the browser.
package project

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// studioFrameDrafts reports draftChecks: the question about a service
// (Question), whether leaving the page asks first at each moment (Unsent),
// and the question about a relationship picked on the diagram
// (Relationship).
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
		StepWritten           bool `json:"step_written"`
		LiveDraftWritten      bool `json:"live_draft_written"`
		LiveDraftKept         bool `json:"live_draft_kept"`
		LiveDraftStillWarns   bool `json:"live_draft_still_warns"`
	} `json:"unsent"`
	// Relationship is a question about a relationship picked on the diagram.
	Relationship struct {
		AskedAbout string   `json:"asked_about"`
		Key        string   `json:"key"`
		Handed     []string `json:"handed"`
	} `json:"relationship"`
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
	assert.True(t, u.StepWritten, "a change asked on a step")
	assert.True(t, u.LiveDraftWritten, "a prompt draft for the Builder in Try it live")
	assert.True(t, u.LiveDraftKept, "the prompt draft left the screen when the live target stopped")
	assert.True(t, u.LiveDraftStillWarns, "a prompt draft kept after the live target stopped")

	r := d.Relationship
	assert.Contains(t, r.AskedAbout, "Ask the Architect about the relationship")
	if assert.NotEmpty(t, r.Key, "no relationship was picked on the diagram") && assert.Len(t, r.Handed, 1) {
		prefix := "gesture:ask_architect:relationship:" + r.Key + ":About the relationship "
		assert.True(t, strings.HasPrefix(r.Handed[0], prefix), r.Handed[0])
		assert.True(t, strings.HasSuffix(r.Handed[0], ": Why is this call synchronous?"), r.Handed[0])
	}
}
