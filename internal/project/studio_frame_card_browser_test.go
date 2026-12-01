//go:build browser && (darwin || linux)

// This file holds what the Studio frame's browser test reports and checks
// about the overview of the Change Card above the views
// (studio_card_checks.cjs cardChecks). studio_frame_browser_test.go drives
// the browser.
package project

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
		// AskOffered is whether the overview offered to hand the questions
		// to the Architect, Asked what pressing it handed the page.
		AskOffered bool     `json:"ask_offered"`
		Asked      []string `json:"asked"`
		// AskKeyboard is whether the keyboard stayed on the button after
		// pressing it, AskSaid what the page then announced.
		AskKeyboard bool   `json:"ask_keyboard"`
		AskSaid     string `json:"ask_said"`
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
	// Day2 is what a day-2 change, compared with its base commit, shows it
	// changes: the overview's summary line, the line saying what it was
	// compared with, the changes listed and how many the snapshot holds,
	// the mark on the flow's title and the marks the diagram draws; and the
	// summary of a change compared with nothing (FirstSummary).
	Day2 struct {
		Summary      string   `json:"summary"`
		OpenAtFirst  bool     `json:"open_at_first"`
		ComparedWith string   `json:"compared_with"`
		Lines        int      `json:"lines"`
		FlowMark     string   `json:"flow_mark"`
		DocOptions   []string `json:"doc_options"`
		Untouched    bool     `json:"untouched"`
		// UntouchedLines counts the changes Flows lists when the change
		// leaves the flows; DocOpen is the document the Design Doc opens
		// on; IssueNotice is what a draft's design issue says above the
		// views.
		UntouchedLines int    `json:"untouched_lines"`
		UntouchedText  string `json:"untouched_text"`
		// NothingSummary is the overview's line for a compared change that
		// changes nothing.
		NothingSummary string `json:"nothing_summary"`
		DocOpen        string `json:"doc_open"`
		IssueNotice    string `json:"issue_notice"`
		ShownKey       string `json:"shown_key"`
		DiagramMarks   int    `json:"diagram_marks"`
		FirstSummary   string `json:"first_summary"`
		// Details is what each line of the overview's list says under it:
		// what the item said before and says after the change, the labels
		// of the two, the one text of an added or removed item, and the
		// runs marked as taken out and put in.
		Details []struct {
			Line        string   `json:"line"`
			Before      string   `json:"before"`
			After       string   `json:"after"`
			BeforeLabel string   `json:"before_label"`
			AfterLabel  string   `json:"after_label"`
			Single      string   `json:"single"`
			TakenOut    []string `json:"taken_out"`
			PutIn       []string `json:"put_in"`
		} `json:"details"`
		Expected struct {
			Lines      int      `json:"lines"`
			Base       string   `json:"base"`
			Counts     string   `json:"counts"`
			FlowMark   string   `json:"flow_mark"`
			DocOptions []string `json:"doc_options"`
			Untouched  bool     `json:"untouched"`
			DocOpen    string   `json:"doc_open"`
			Changes    int      `json:"changes"`
			ShownKey   string   `json:"shown_key"`
			// Details are the listed changes as the fixture reports them,
			// in the order the overview lists them.
			Details []struct {
				Change string `json:"change"`
				Title  string `json:"title"`
				Before string `json:"before"`
				After  string `json:"after"`
			} `json:"details"`
		} `json:"expected"`
	} `json:"day2"`
	// Marks is what each view draws for a change to the flow, a step and a
	// service's contract, some removed.
	Marks struct {
		FlowMark     string `json:"flow_mark"`
		StepMarks    int    `json:"step_marks"`
		FlowRemoved  string `json:"flow_removed"`
		Untouched    int    `json:"untouched"`
		OutlineMark  string `json:"outline_mark"`
		MethodMark   string `json:"method_mark"`
		SheetRemoved string `json:"sheet_removed"`
		// SystemRemoved is the System view's line of what the change
		// removed from the system; ListRemoved counts such lines in
		// Services as a list below it.
		SystemRemoved string `json:"system_removed"`
		ListRemoved   int    `json:"list_removed"`
		// ShownKey and ShownView are what Show what changed on the diagram
		// selected and the view it turned to for a change only the
		// landscape draws; PickedView the view after the user picked the
		// containers, and ShownAgainView the view once asked again from
		// Flows.
		ShownKey       string `json:"shown_key"`
		ShownView      string `json:"shown_view"`
		PickedView     string `json:"picked_view"`
		ShownAgainView string `json:"shown_again_view"`
	} `json:"marks"`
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
	assert.Contains(t, c.Asked.Reason, "1 question to turn into Decisions")
	assert.Empty(t, c.Asked.Handed, "a waiting button hands nothing")
	assert.True(t, c.Asked.AskOffered, "the overview does not offer to ask the Architect")
	if assert.Len(t, c.Asked.Asked, 1, "requests handed to the Architect") {
		assert.Contains(t, c.Asked.Asked[0], "Page the on-call lead?", "the request names the question")
		assert.Contains(t, c.Asked.Asked[0], `"change_id":"`, "the request names the change")
	}
	assert.True(t, c.Asked.AskKeyboard, "sending the questions moved the keyboard off the button")
	assert.Equal(t, "Sent to the Architect.", c.Asked.AskSaid)

	assert.Equal(t, "true", c.Proposal.AdoptDisabled)
	assert.Contains(t, c.Proposal.Wait, "1 question into Decisions you can answer here")
	assert.True(t, c.Proposal.OverviewOpen, "the reviewed proposal's overview opens on its question")
	assert.Equal(t, 1, c.Proposal.Questions)

	assert.False(t, c.Agreed.OverviewOpen, "an agreed card has no question left to settle")
	assert.Zero(t, c.Agreed.Questions)
	assert.True(t, c.Agreed.OverviewOpenOnReview, "reviewing the proposal kept the agreed revision's closed overview")

	// A day-2 change says on its overview line how much it changes, lists
	// each change against its base commit, and marks the flow and the
	// diagram; a change compared with nothing says no count.
	require.NotEmpty(t, c.Day2.Expected.Counts, "the day-2 fixture changes nothing")
	assert.Contains(t, c.Day2.Summary, " changes to the design ("+c.Day2.Expected.Counts+")", "the overview's summary line")
	assert.False(t, c.Day2.OpenAtFirst, "the overview opens by itself and takes the views' room")
	assert.Equal(t, "Compared with commit "+c.Day2.Expected.Base+".", c.Day2.ComparedWith)
	assert.Equal(t, c.Day2.Expected.Lines, c.Day2.Lines, "changes listed")
	require.Len(t, c.Day2.Details, len(c.Day2.Expected.Details), "the lines the overview lists")
	shownBoth, shownMethod := false, false
	for i, want := range c.Day2.Expected.Details {
		got := c.Day2.Details[i]
		require.Contains(t, got.Line, want.Title, "the overview's line %d", i)
		switch {
		case want.Before != "" && want.After != "":
			shownBoth = true
			assert.Equal(t, want.Before, got.Before, "what %q said before", want.Title)
			assert.Equal(t, want.After, got.After, "what %q says after", want.Title)
			assert.Equal(t, "Before", got.BeforeLabel, "the label of what %q said before", want.Title)
			assert.Equal(t, "After", got.AfterLabel, "the label of what %q says after", want.Title)
		case want.Change != "changed":
			assert.Equal(t, want.Before+want.After, got.Single, "what the %s %q says", want.Change, want.Title)
		case want.After != "":
			assert.Equal(t, want.After, got.After, "what the change puts in %q", want.Title)
			assert.Equal(t, "Adds", got.AfterLabel, "the label of what the change puts in %q", want.Title)
		case want.Before != "":
			assert.Equal(t, want.Before, got.Before, "what the change takes out of %q", want.Title)
			assert.Equal(t, "Takes out", got.BeforeLabel, "the label of what the change takes out of %q", want.Title)
		default:
			assert.Empty(t, got.Before+got.After+got.Single, "%q, of which the server says nothing more", want.Title)
		}
		// The method gains an input: nothing of what it said is taken out,
		// and only the new input is marked as put in.
		if strings.Contains(got.Line, "Method: read_error_spans") {
			shownMethod = true
			assert.Empty(t, got.TakenOut, "words of read_error_spans marked as taken out")
			assert.Equal(t, []string{", release_tag"}, got.PutIn, "words of read_error_spans marked as put in")
		}
	}
	assert.True(t, shownBoth, "the day-2 fixture changes nothing with a before and an after")
	assert.True(t, shownMethod, "the day-2 fixture does not change the method read_error_spans")
	assert.Less(t, c.Day2.Expected.Lines, c.Day2.Expected.Changes, "the day-2 fixture changes no service with its container")
	assert.Equal(t, c.Day2.Expected.FlowMark, c.Day2.FlowMark, "the flow's mark")
	assert.NotEmpty(t, c.Day2.Expected.DocOptions, "the day-2 fixture changes no document")
	assert.ElementsMatch(t, c.Day2.Expected.DocOptions, c.Day2.DocOptions, "documents marked in the Design Doc's picker")
	require.True(t, c.Day2.Expected.Untouched, "the day-2 fixture changes its flows")
	assert.True(t, c.Day2.Untouched, "Flows does not say the change leaves the flows as they were")
	assert.Equal(t, c.Day2.Expected.Lines, c.Day2.UntouchedLines, "changes Flows lists when the change leaves the flows")
	assert.Contains(t, c.Day2.UntouchedText, "This change leaves the steps of the flows as they were.", "the notice of a change that leaves the flows")
	require.NotEmpty(t, c.Day2.Expected.DocOpen, "the day-2 fixture changes no document")
	assert.Equal(t, c.Day2.Expected.DocOpen, c.Day2.DocOpen, "the document the Design Doc opens on")
	assert.Equal(t, "1 issue the Architect must fix before you can agree", c.Day2.IssueNotice)
	assert.Equal(t, c.Day2.Expected.ShownKey, c.Day2.ShownKey, "what Show what changed on the diagram selects")
	assert.Positive(t, c.Day2.DiagramMarks, "marks the diagram draws")
	assert.NotContains(t, c.Day2.FirstSummary, "·", "a change compared with nothing counts changes")
	assert.Contains(t, c.Day2.NothingSummary, " · nothing changed", "a compared change that changes nothing")
	assert.NotContains(t, c.Day2.NothingSummary, "0 changes", "a compared change that changes nothing")

	// Each view marks what the change changes there, and lists what it
	// removed, which is no longer drawn.
	assert.Equal(t, "Changed", c.Marks.FlowMark, "the flow's mark")
	assert.Equal(t, 1, c.Marks.StepMarks, "steps marked")
	assert.Contains(t, c.Marks.FlowRemoved, "Step: Old step", "what the change removed from the flow")
	assert.Zero(t, c.Marks.Untouched, "Flows says a change to the flow leaves the flows as they were")
	assert.Equal(t, "Changed", c.Marks.OutlineMark, "the service's mark in Services as a list")
	assert.Equal(t, "Changed", c.Marks.MethodMark, "the method's mark on the sheet")
	assert.Contains(t, c.Marks.SheetRemoved, "Method: old_method", "what the change removed from the service")
	assert.Contains(t, c.Marks.SystemRemoved, "Container: Pager", "what the change removed from the system")
	assert.Contains(t, c.Marks.SystemRemoved, "Relationship: Calls the pager", "what the change removed from the system")
	assert.Zero(t, c.Marks.ListRemoved, "Services as a list repeats what the System view lists")
	assert.Equal(t, "incident_platform", c.Marks.ShownKey, "what Show what changed on the diagram selects")
	assert.Equal(t, "landscape", c.Marks.ShownView, "the view Show what changed on the diagram turned to")
	assert.Equal(t, "containers", c.Marks.PickedView, "the view the user picked with the sheet open")
	assert.Equal(t, "landscape", c.Marks.ShownAgainView, "Show what changed on the diagram asked again")
}
