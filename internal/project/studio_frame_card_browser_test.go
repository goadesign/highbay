//go:build browser && (darwin || linux)

// This file holds what the Studio frame's browser test reports and checks
// about the details of the Change Card, which the bar's change switcher
// opens at the top of the Changes drawer, and about the notice of questions
// of the earlier card format above the design (studio_card_checks.cjs
// cardChecks). studio_frame_browser_test.go drives the browser.
package project

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// studioFrameSwitcher is what the bar's change switcher says to assistive
// technology (Label) and on hover (Title).
type studioFrameSwitcher struct {
	Label string `json:"label"`
	Title string `json:"title"`
}

// studioFrameCard reports the details of a card with nothing in the way
// (Ready), the notice of one with a question of the earlier card format
// (Asked), of an agreed card that kept such a question from its agreed
// revision (Agreed), and Adopt on a proposed revision with such a question
// (Proposal).
type studioFrameCard struct {
	Ready struct {
		// DetailsBeforeOpen counts the details shown before the user opened
		// them; DetailsAboveGroups is whether, opened, they come before the
		// drawer's groups of changes.
		DetailsBeforeOpen  int                 `json:"details_before_open"`
		DetailsAboveGroups bool                `json:"details_above_groups"`
		Switcher           studioFrameSwitcher `json:"switcher"`
		Heading            string              `json:"heading"`
		Summary            string              `json:"summary"`
		Prompt             string              `json:"prompt"`
		Kept               int                 `json:"kept"`
		Examples           int                 `json:"examples"`
		KeptLineWhenNone   bool                `json:"kept_line_when_none"`
		// AskedLineWhenSummary is whether a request that says no more than
		// the summary still has its own line.
		AskedLineWhenSummary bool `json:"asked_line_when_summary"`
		// Expected is what the fixture's card holds.
		Expected struct {
			Switcher string `json:"switcher"`
			Summary  string `json:"summary"`
			Prompt   string `json:"prompt"`
			Kept     int    `json:"kept"`
			Examples int    `json:"examples"`
		} `json:"expected"`
	} `json:"ready"`
	Asked struct {
		// NoticeShown is whether the notice above the design says the
		// questions without opening anything, NoticeInView whether its
		// first question is inside the window.
		NoticeShown  bool     `json:"notice_shown"`
		NoticeInView bool     `json:"notice_in_view"`
		Questions    int      `json:"questions"`
		Status       string   `json:"status"`
		Disabled     string   `json:"disabled"`
		Reason       string   `json:"reason"`
		Handed       []string `json:"handed"`
		// AskOffered is whether the notice offered to hand the questions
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
		NoticeShown   bool   `json:"notice_shown"`
		Questions     int    `json:"questions"`
	} `json:"proposal"`
	// Agreed is an agreed card that kept a question of its agreed revision.
	Agreed struct {
		NoticeShown         bool `json:"notice_shown"`
		Questions           int  `json:"questions"`
		NoticeShownOnReview bool `json:"notice_shown_on_review"`
	} `json:"agreed"`
	// Day2 is what a day-2 change, compared with its base commit, shows it
	// changes: the switcher's accessible name, the details' heading and
	// summary, the line saying what they compared with, the changes listed
	// and how many the snapshot holds, the mark on the flow's title, the
	// line Flows says of a change that leaves the flows as they were, and
	// the marks the diagram draws.
	Day2 struct {
		Switcher studioFrameSwitcher `json:"switcher"`
		// SwitcherLabel is the change's short title on the switcher, and
		// SwitcherCount the count of changes shown after it.
		SwitcherLabel string   `json:"switcher_label"`
		SwitcherCount string   `json:"switcher_count"`
		Heading       string   `json:"heading"`
		Summary       string   `json:"summary"`
		ComparedWith  string   `json:"compared_with"`
		Lines         int      `json:"lines"`
		FlowMark      string   `json:"flow_mark"`
		DocOptions    []string `json:"doc_options"`
		Untouched     bool     `json:"untouched"`
		// UntouchedText is the sentence of the line Flows says when the
		// change leaves the flows, UntouchedButtons its buttons, and
		// UntouchedLists the lists it holds. SeeOpensDetails is whether "See
		// the <n> changes" opened the change's details in the Changes
		// drawer, and SeeKeyboardBack whether Escape gave the keyboard back
		// to it. With a request long enough to push it down,
		// ChangesRowFromSwitcher tells whether the details' row of what the
		// change changes was in the window once the drawer opened from the
		// switcher (nil without the row). ChangesRowFromSee is, for each
		// place checked, that row once "See the <n> changes" opened the
		// drawer. DocOpen is the document the Design Doc opens on;
		// IssueNotice is what a draft's design issue says above the views.
		UntouchedText          string   `json:"untouched_text"`
		UntouchedButtons       []string `json:"untouched_buttons"`
		UntouchedLists         int      `json:"untouched_lists"`
		SeeOpensDetails        bool     `json:"see_opens_details"`
		SeeKeyboardBack        bool     `json:"see_keyboard_back"`
		ChangesRowFromSwitcher *bool    `json:"changes_row_from_switcher"`
		ChangesRowFromSee      []struct {
			// Where names the fixture and the window's width.
			Where string `json:"where"`
			// Row tells whether the row's top lay at or below the bottom of
			// the drawer's head (BelowHead), and whether the window drew the
			// row, not the head, at the middle of its words (RowHit); nil
			// without the row.
			Row *struct {
				BelowHead bool `json:"below_head"`
				RowHit    bool `json:"row_hit"`
			} `json:"row"`
		} `json:"changes_row_from_see"`
		// NothingNotes is what the details say of a compared change that
		// changes nothing.
		NothingNotes []string `json:"nothing_notes"`
		DocOpen      string   `json:"doc_open"`
		IssueNotice  string   `json:"issue_notice"`
		ShownKey     string   `json:"shown_key"`
		DiagramMarks int      `json:"diagram_marks"`
		// Details is what each line of the details' list says under it:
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
			Switcher   string   `json:"switcher"`
			Summary    string   `json:"summary"`
			Lines      int      `json:"lines"`
			Base       string   `json:"base"`
			FlowMark   string   `json:"flow_mark"`
			DocOptions []string `json:"doc_options"`
			Untouched  bool     `json:"untouched"`
			DocOpen    string   `json:"doc_open"`
			Changes    int      `json:"changes"`
			ShownKey   string   `json:"shown_key"`
			// Details are the listed changes as the fixture reports them,
			// in the order the details list them.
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

// checkStudioFrameCard checks that the card's own words show only once the
// user opens them from the bar's change switcher, at the top of the Changes
// drawer, named as the user's request for a first design and as this change
// for a later one; that what it keeps is listed only when there is some;
// and that questions of the earlier card format are said above the design
// and hold the bar's button and Adopt, saying why.
func checkStudioFrameCard(t *testing.T, c studioFrameCard) {
	t.Helper()
	assert.Empty(t, c.Errors, "the page reported errors")

	assert.Zero(t, c.Ready.DetailsBeforeOpen, "the change's details show before the user opens them")
	assert.Equal(t, c.Ready.Expected.Switcher, c.Ready.Switcher.Label, "the change switcher's accessible name")
	assert.Equal(t, c.Ready.Expected.Summary, c.Ready.Switcher.Title, "the change switcher's title")
	assert.True(t, c.Ready.DetailsAboveGroups, "the change's details are not at the top of the Changes drawer")
	assert.Equal(t, "Your request", c.Ready.Heading, "the details' heading for a first design")
	assert.Equal(t, c.Ready.Expected.Summary, c.Ready.Summary)
	assert.Equal(t, c.Ready.Expected.Prompt, c.Ready.Prompt)
	assert.Positive(t, c.Ready.Expected.Kept, "the fixture keeps a behavior")
	assert.Equal(t, c.Ready.Expected.Kept, c.Ready.Kept)
	assert.Positive(t, c.Ready.Expected.Examples, "the fixture has an example")
	assert.Equal(t, c.Ready.Expected.Examples, c.Ready.Examples)
	assert.False(t, c.Ready.KeptLineWhenNone, "Keeps working with nothing to keep")
	assert.False(t, c.Ready.AskedLineWhenSummary, "What you asked for repeats the summary")

	assert.True(t, c.Asked.NoticeShown, "no notice above the design says the questions")
	assert.True(t, c.Asked.NoticeInView, "the notice's question is out of the window")
	assert.Equal(t, 1, c.Asked.Questions)
	assert.Equal(t, "1 question to turn into decisions", c.Asked.Status)
	assert.Equal(t, "true", c.Asked.Disabled)
	assert.Contains(t, c.Asked.Reason, "1 question to turn into decisions")
	assert.Contains(t, c.Asked.Reason, "from the notice above the design", "the waiting button's reason says where to ask")
	assert.Empty(t, c.Asked.Handed, "a waiting button hands nothing")
	assert.True(t, c.Asked.AskOffered, "the notice does not offer to ask the Architect")
	if assert.Len(t, c.Asked.Asked, 1, "requests handed to the Architect") {
		assert.Contains(t, c.Asked.Asked[0], "Page the on-call lead?", "the request names the question")
		assert.Contains(t, c.Asked.Asked[0], `"change_id":"`, "the request names the change")
	}
	assert.True(t, c.Asked.AskKeyboard, "sending the questions moved the keyboard off the button")
	assert.Equal(t, "Sent to the Architect.", c.Asked.AskSaid)

	assert.Equal(t, "true", c.Proposal.AdoptDisabled)
	assert.Contains(t, c.Proposal.Wait, "1 question into decisions you can answer here")
	assert.True(t, c.Proposal.NoticeShown, "no notice says the reviewed proposal's question")
	assert.Equal(t, 1, c.Proposal.Questions)

	assert.False(t, c.Agreed.NoticeShown, "an agreed card has no question left to settle")
	assert.Zero(t, c.Agreed.Questions)
	assert.True(t, c.Agreed.NoticeShownOnReview, "reviewing the proposal kept the agreed revision's silence")

	// A day-2 change is named as this change, lists each change against its
	// base commit, and marks the flow and the diagram; a compared change
	// that changes nothing says so.
	assert.Equal(t, c.Day2.Expected.Switcher, c.Day2.Switcher.Label, "the change switcher's accessible name")
	// The switcher shows how many changes the change makes after its
	// title, which gives way first.
	assert.Equal(t, fmt.Sprintf("· %d changes", c.Day2.Expected.Lines), c.Day2.SwitcherCount, "the count after the change's title")
	assert.True(t, strings.HasPrefix(c.Day2.Expected.Summary, strings.TrimSuffix(c.Day2.SwitcherLabel, "…")),
		"the change's title on the switcher: %q", c.Day2.SwitcherLabel)
	assert.Equal(t, "This change", c.Day2.Heading, "the details' heading for a later change")
	assert.Equal(t, c.Day2.Expected.Summary, c.Day2.Summary)
	assert.Equal(t, fmt.Sprintf("%d changes, compared with commit %s.", c.Day2.Expected.Lines, c.Day2.Expected.Base), c.Day2.ComparedWith,
		"the details' count of what the change changes, and against what")
	assert.Equal(t, c.Day2.Expected.Lines, c.Day2.Lines, "changes listed")
	require.Len(t, c.Day2.Details, len(c.Day2.Expected.Details), "the lines the details list")
	shownBoth, shownMethod := false, false
	for i, want := range c.Day2.Expected.Details {
		got := c.Day2.Details[i]
		require.Contains(t, got.Line, want.Title, "the details' line %d", i)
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
	// The change leaves the flows: Flows says so in one line, which lists
	// nothing and leads to the diagram and to the change's details, giving
	// the keyboard back when those close.
	assert.True(t, c.Day2.Untouched, "Flows does not say the change leaves the flows as they were")
	assert.Equal(t, fmt.Sprintf("This change does not alter the flows. It makes %d changes to the design.", c.Day2.Expected.Lines),
		c.Day2.UntouchedText, "the line of a change that leaves the flows")
	assert.Equal(t, []string{fmt.Sprintf("See the %d changes", c.Day2.Expected.Lines), "Show them on the diagram"}, c.Day2.UntouchedButtons,
		"what the line of a change that leaves the flows offers")
	assert.Zero(t, c.Day2.UntouchedLists, "the line of a change that leaves the flows lists the changes")
	assert.True(t, c.Day2.SeeOpensDetails, "See the changes does not open the change's details")
	assert.True(t, c.Day2.SeeKeyboardBack, "closing the change's details does not give the keyboard back to See the changes")
	// See the changes opens the drawer on the row of what the change
	// changes, which a long request otherwise keeps below the window, just
	// below the drawer's head, where it can be read, on a desktop and on a
	// phone, where the head is taller.
	if assert.NotNil(t, c.Day2.ChangesRowFromSwitcher, "the details list no change") {
		assert.False(t, *c.Day2.ChangesRowFromSwitcher, "the long request does not push what the change changes below the window")
	}
	require.Len(t, c.Day2.ChangesRowFromSee, 4, "places See the changes was checked")
	for _, see := range c.Day2.ChangesRowFromSee {
		if assert.NotNil(t, see.Row, "the details list no change, %s", see.Where) {
			assert.True(t, see.Row.BelowHead, "See the changes leaves what the change changes under the drawer's head, %s", see.Where)
			assert.True(t, see.Row.RowHit, "the drawer's head covers what the change changes, %s", see.Where)
		}
	}
	require.NotEmpty(t, c.Day2.Expected.DocOpen, "the day-2 fixture changes no document")
	assert.Equal(t, c.Day2.Expected.DocOpen, c.Day2.DocOpen, "the document the Design Doc opens on")
	assert.Equal(t, "1 issue the Architect must fix before you can agree", c.Day2.IssueNotice)
	assert.Equal(t, c.Day2.Expected.ShownKey, c.Day2.ShownKey, "what Show what changed on the diagram selects")
	assert.Positive(t, c.Day2.DiagramMarks, "marks the diagram draws")
	assert.Equal(t, []string{"Compared with commit " + c.Day2.Expected.Base + ".", "Nothing in the system changes."}, c.Day2.NothingNotes,
		"the details of a compared change that changes nothing")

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
