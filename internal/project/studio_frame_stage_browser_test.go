//go:build browser && (darwin || linux)

// This file holds what the Studio frame's browser test reports and checks
// about the stage (studio_view_checks.cjs stageChecks): what the stage
// keeps and passes between its views, and the drawers, sheets and banners
// it opens over them. studio_frame_browser_test.go drives the browser.
package project

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// studioFrameStage reports what the stage keeps and passes between its
// views (studio_view_checks.cjs stageChecks): the user's own answer and
// the walk's moment after a visit to the System view; how many
// elements the diagram beside a walk highlights during it and after it
// stops; whether the System view offers to write the repository's
// arrangement when it is written and when it is not, and how many times
// the page was handed the request; how many proposals a held preview
// still draws once its decision is answered; whether an option whose
// only change has no place on the diagram offers to show it; for a
// change being built, its services and those checked, what the build
// banner says and how many marks the bands and the diagram carry; what
// the Changes drawer listed and handed to the page; what the Try Live
// drawer, the "Needs your decision" panel under the flow (Panel), the
// Proposed Revision banner and the Verification Evidence sheet showed and
// handed; what the panel does when the reply to an answer lands late
// (Reply); how the fixes of the 2C-3 review behave (Review); and what failed
// on the page.
type studioFrameStage struct {
	Review struct {
		StopConfirmKept   bool                 `json:"stop_confirm_kept"`
		RefusedDraft      string               `json:"refused_draft"`
		AwaitingProposal  studioFrameNoteState `json:"awaiting_proposal"`
		AgreedNotes       studioFrameNoteState `json:"agreed_notes"`
		NarrowDrawerShown bool                 `json:"narrow_drawer_shown"`
		// WholeAfterHidden tells whether, on a phone, a diagram whose marks
		// changed while another surface hid it opened whole on return.
		WholeAfterHidden bool `json:"whole_after_hidden"`
		// DrawerAtStageTop tells whether, on a phone, a drawer opened with
		// the view scrolled down lies at the top of the stage, and
		// ScrollKeptOpen and ScrollKeptClosed whether the view stayed
		// where it was while it was open and once it closed.
		DrawerAtStageTop bool `json:"drawer_at_stage_top"`
		ScrollKeptOpen   bool `json:"scroll_kept_open"`
		ScrollKeptClosed bool `json:"scroll_kept_closed"`
	} `json:"review"`
	Kept struct {
		Own                string `json:"own"`
		Position           string `json:"position"`
		AfterAnotherChange struct {
			Own      string `json:"own"`
			Position string `json:"position"`
		} `json:"after_another_change"`
	} `json:"kept"`
	Highlighted struct {
		During int `json:"during"`
		After  int `json:"after"`
	} `json:"highlighted"`
	Layout struct {
		OfferedWhenWritten   bool `json:"offered_when_written"`
		OfferedWhenUnwritten bool `json:"offered_when_unwritten"`
		Handed               int  `json:"handed"`
	} `json:"layout"`
	Released int `json:"released"`
	// Unshowable tells whether an option whose only change has no place on
	// the diagram offers to show it, once its decision was opened in the
	// panel (UnshowableOpened).
	Unshowable       bool `json:"unshowable"`
	UnshowableOpened bool `json:"unshowable_opened"`
	Drawer           struct {
		TookKeyboard bool           `json:"took_keyboard"`
		Groups       map[string]int `json:"groups"`
		Handed       []string       `json:"handed"`
		Closed       bool           `json:"closed"`
		KeyboardBack bool           `json:"keyboard_back"`
	} `json:"drawer"`
	Evidence struct {
		Bar               string   `json:"bar"`
		Verdict           string   `json:"verdict"`
		Scenarios         int      `json:"scenarios"`
		Binaries          int      `json:"binaries"`
		Offered           string   `json:"offered"`
		BarHanded         int      `json:"bar_handed"`
		KeyboardBack      bool     `json:"keyboard_back"`
		UnapprovedBar     string   `json:"unapproved_bar"`
		UnapprovedOffered string   `json:"unapproved_offered"`
		UnapprovedParts   []string `json:"unapproved_parts"`
		// ClosedOnAnotherChange tells whether the open sheet closed when
		// another change came on screen.
		ClosedOnAnotherChange bool     `json:"closed_on_another_change"`
		UnapprovedNotice      string   `json:"unapproved_notice"`
		Handed                []string `json:"handed"`
	} `json:"evidence"`
	Revision struct {
		InForce       []string `json:"in_force"`
		Blocked       []string `json:"blocked"`
		BlockedHanded int      `json:"blocked_handed"`
		Waiting       string   `json:"waiting"`
		// AdoptDescribed is the text the disabled Adopt button is described
		// by, as assistive technology reads it.
		AdoptDescribed string   `json:"adopt_described"`
		BarButton      bool     `json:"bar_button"`
		Badge          string   `json:"badge"`
		BuildBanner    bool     `json:"build_banner"`
		OnErrors       []string `json:"on_errors"`
		Reviewing      []string `json:"reviewing"`
		Handed         []string `json:"handed"`
	} `json:"revision"`
	// Panel is the "Needs your decision" panel under the flow.
	Panel struct {
		// Settled is the panel when a decision settles the review note:
		// whether it starts closed, what its title says, and, opened, what
		// it lists (studioFrameNoteState).
		Settled struct {
			StartsClosed bool   `json:"starts_closed"`
			Title        string `json:"title"`
			studioFrameNoteState
		} `json:"settled"`
		// The rest is the panel when no decision settles two review notes.
		// NoteRows and Others are the notes listed as rows and for the
		// record, with what the fixture expects; Status is what the bar
		// said and Line what the Team rail's review line said.
		studioFrameNoteState
		ExpectedRows   int    `json:"expected_rows"`
		ExpectedOthers int    `json:"expected_others"`
		Status         string `json:"status"`
		Line           string `json:"line"`
		// NotedSteps are the steps marked Review note, ExpectedNoted the
		// targets of the notes awaiting the user. MarkOpens is the item the
		// first note's step mark opened, ExpectedMarkOpens that note's, and
		// MarkKeyboard whether the keyboard went to it.
		NotedSteps        []string `json:"noted_steps"`
		ExpectedNoted     []string `json:"expected_noted"`
		MarkOpens         string   `json:"mark_opens"`
		ExpectedMarkOpens string   `json:"expected_mark_opens"`
		MarkKeyboard      bool     `json:"mark_keyboard"`
		// About is what the note says it is about, ExpectedAbout the
		// summary of the step it targets; NoteBadge is its badge.
		About         string `json:"about"`
		ExpectedAbout string `json:"expected_about"`
		NoteBadge     string `json:"note_badge"`
		// SettleLine is what the note says about settling it, Suggested the
		// reason its dismissal opens with, and ExpectedSuggested the answer
		// of the decision on its step; SettleLineReplaced is that line once
		// the decision's answer was replaced. ReasonHasKeyboard is whether
		// opening the reason moved the keyboard to it, and
		// EscapeKeyboardBack whether Escape gave it back to the button that
		// opened it.
		SettleLine         string `json:"settle_line"`
		SettleLineReplaced string `json:"settle_line_replaced"`
		Suggested          string `json:"suggested"`
		ExpectedSuggested  string `json:"expected_suggested"`
		ReasonHasKeyboard  bool   `json:"reason_has_keyboard"`
		EscapeKeyboardBack bool   `json:"escape_keyboard_back"`
		// Handed is what dismissing the note handed the page, and
		// AfterDismiss the item the panel showed next, with the keyboard on
		// it (AfterDismissKeyboard).
		Handed               []string `json:"handed"`
		ExpectedHanded       []string `json:"expected_handed"`
		AfterDismiss         string   `json:"after_dismiss"`
		ExpectedAfterDismiss string   `json:"expected_after_dismiss"`
		AfterDismissKeyboard bool     `json:"after_dismiss_keyboard"`
		// AfterShownDismiss is the item the panel showed when the page showed
		// the snapshot without the dismissed note before the reply landed,
		// as the views page does.
		AfterShownDismiss string `json:"after_shown_dismiss"`
		// Asked is what pressing Ask the Architect on the note handed the
		// page, AskedLabel what the button then said, AskedKeyboard whether
		// the keyboard stayed on it, ExpectedAskedNote the title of that
		// note, and AskedAgainLabel the button once a new revision arrived
		// with the note still open.
		Asked             []string `json:"asked"`
		AskedLabel        string   `json:"asked_label"`
		AskedKeyboard     bool     `json:"asked_keyboard"`
		ExpectedAskedNote string   `json:"expected_asked_note"`
		AskedAgainLabel   string   `json:"asked_again_label"`
		// ReadyLine is the review line once all is settled, and
		// ReadyLineLeads whether it is a button. DecisionLine is the line
		// while a note waits for the open decision that addresses it, and
		// LineOpens the item pressing it opened, with the keyboard on it
		// (LineKeyboard). PinName is the step mark of that decision as
		// assistive technology names it, PinOpens the item pressing it
		// opened, with the keyboard on it (PinKeyboard).
		ReadyLine        string `json:"ready_line"`
		ReadyLineLeads   bool   `json:"ready_line_leads"`
		DecisionLine     string `json:"decision_line"`
		ExpectedDecision string `json:"expected_decision"`
		LineOpens        string `json:"line_opens"`
		LineKeyboard     bool   `json:"line_keyboard"`
		PinName          string `json:"pin_name"`
		ExpectedPinName  string `json:"expected_pin_name"`
		PinOpens         string `json:"pin_opens"`
		PinKeyboard      bool   `json:"pin_keyboard"`
		// LinkedHanded is what dismissing, from the open decision that
		// addresses it, a review note that blocks the proposal handed the
		// page, LinkedAfterDismiss the item the panel showed then, and
		// LinkedKeyboard whether the keyboard was then on that decision.
		// LinkedDismissedDetail is what that decision says once the note was
		// dismissed, and LinkedDismissedOffers how many dismissals it then
		// offers.
		LinkedHanded          []string `json:"linked_handed"`
		ExpectedLinkedHanded  []string `json:"expected_linked_handed"`
		LinkedAfterDismiss    string   `json:"linked_after_dismiss"`
		LinkedKeyboard        bool     `json:"linked_keyboard"`
		LinkedDismissedDetail string   `json:"linked_dismissed_detail"`
		LinkedDismissedOffers int      `json:"linked_dismissed_offers"`
		// MixedLine is the review line beside a decision that carries a note
		// and a note no decision addresses, MixedOpens the item pressing it
		// opened, and MixedNoteShown whether that item is the note's.
		MixedLine      string `json:"mixed_line"`
		MixedOpens     string `json:"mixed_opens"`
		MixedNoteShown bool   `json:"mixed_note_shown"`
	} `json:"panel"`
	// Reply is what the panel does when the reply to an answer lands late:
	// in the heavy case, with the user moved to the third decision and
	// writing there (MovedShown, MovedWords, MovedKeyboard, and the flow
	// picked before and after), and with the user still on the first
	// (StayedShown, and StayedKeyboard whether the keyboard is on it);
	// ExpectedMoved, ExpectedNext and ExpectedAnswered are the third, the
	// second and the first decisions. HiddenShown is the item shown once back
	// on Flows when the reply landed while the System view showed, and
	// HiddenPhoneShown at 375 while the Team surface showed. Chosen is what
	// a reply that landed after the user chose another flow in the picker
	// (ExpectedChosen) left, and ChosenUnfocused the same with the keyboard
	// then on nothing. Elsewhere is what it left with the keyboard put on a
	// step, and Drawer, at 375 and 1280, with the Changes drawer opened over
	// the panel. With two flows, once another change with the same flows is on
	// screen (OtherSubject): the flow it shows (OtherFlow, ExpectedFlow its
	// first), what its panel shows (OtherView) and the item it shows (""
	// for none).
	Reply struct {
		FlowBefore       string            `json:"flow_before"`
		FlowAfter        string            `json:"flow_after"`
		MovedShown       string            `json:"moved_shown"`
		MovedWords       string            `json:"moved_words"`
		MovedKeyboard    bool              `json:"moved_keyboard"`
		StayedShown      string            `json:"stayed_shown"`
		StayedKeyboard   bool              `json:"stayed_keyboard"`
		ExpectedMoved    string            `json:"expected_moved"`
		ExpectedNext     string            `json:"expected_next"`
		ExpectedAnswered string            `json:"expected_answered"`
		HiddenShown      string            `json:"hidden_shown"`
		HiddenPhoneShown string            `json:"hidden_phone_shown"`
		ExpectedChosen   string            `json:"expected_chosen"`
		Chosen           studioFrameChoice `json:"chosen"`
		ChosenUnfocused  studioFrameChoice `json:"chosen_unfocused"`
		Elsewhere        struct {
			// Keyboard is whether the keyboard is still on the step, and
			// Shown the item the panel shows.
			Keyboard bool   `json:"keyboard"`
			Shown    string `json:"shown"`
		} `json:"elsewhere"`
		Drawer []struct {
			// Where names the window's width; Keyboard is whether the
			// keyboard is still inside the drawer, Open whether the drawer
			// is still open, and Shown the item the panel shows.
			Where    string `json:"where"`
			Keyboard bool   `json:"keyboard"`
			Open     bool   `json:"open"`
			Shown    string `json:"shown"`
		} `json:"drawer"`
		OtherSubject string `json:"other_subject"`
		OtherFlow    string `json:"other_flow"`
		ExpectedFlow string `json:"expected_flow"`
		OtherView    string `json:"other_view"`
		OtherShown   string `json:"other_shown"`
	} `json:"reply"`
	// Pending reports what the Studio showed after changes asked on steps:
	// after a question (AfterQuestion), after a reworded step and pressing
	// the bar's button on another flow (OtherFlow), back on the step's flow
	// (BackOnFlow), with the same design mounted again (SameDesign), with
	// the design that shows the change (Revised) and pressing the button
	// then (AgreedAfterRevision); whether Wait gave the keyboard back to the
	// bar's button; and Adopt on a proposed revision with a pending change,
	// before (Adopt) and after confirming (AdoptedAfter).
	Pending struct {
		AfterQuestion       studioFramePending `json:"after_question"`
		OtherFlow           studioFramePending `json:"other_flow"`
		WaitKeyboardBack    bool               `json:"wait_keyboard_back"`
		BackOnFlow          studioFramePending `json:"back_on_flow"`
		SameDesign          studioFramePending `json:"same_design"`
		Revised             studioFramePending `json:"revised"`
		AgreedAfterRevision studioFramePending `json:"agreed_after_revision"`
		Adopt               struct {
			Confirm string `json:"confirm"`
			Adopted int    `json:"adopted"`
		} `json:"adopt"`
		AdoptedAfter int `json:"adopted_after"`
		// AdoptAfterRevision is the Adopt confirmation once the proposal
		// shows the change ("" when it went away).
		AdoptAfterRevision string `json:"adopt_after_revision"`
		// OnAgreed is what the page said after a step change was asked
		// while the agreed change builds, OnProposal after one was asked on
		// a change not agreed yet.
		OnAgreed   string `json:"on_agreed"`
		OnProposal string `json:"on_proposal"`
	} `json:"pending"`
	// Canvas is what a flow wider than its pane offers beside it: how many
	// controls are drawn over a card (at 1440, and on the day-2 flow at
	// 1280, where Day2Offered is Later steps' aria-disabled); the
	// aria-disabled of Later steps and Earlier steps at first, whether
	// pressing Later steps scrolled the canvas, Earlier steps' after it,
	// Later steps' once pressed until the end and whether the keyboard
	// stayed on it, and the titles a card cut short.
	// ShowStep is a Decision's line about its step: what it says, the step
	// the keyboard is on after Show the step, whether that step then shows
	// in the view clear of anything over it, and the step the fixture's
	// Decision names (key and summary).
	ShowStep struct {
		About        string `json:"about"`
		Focused      string `json:"focused"`
		Clear        bool   `json:"clear"`
		ExpectedKey  string `json:"expected_key"`
		ExpectedName string `json:"expected_name"`
	} `json:"show_step"`
	// Count is the panel with eight review notes no decision addresses
	// beside a decided decision (DecidedRows): what its title and the bar
	// say, and, with the first note open, its place and the way back.
	Count struct {
		Title       string `json:"title"`
		Status      string `json:"status"`
		DecidedRows int    `json:"decided_rows"`
		Position    string `json:"position"`
		Back        string `json:"back"`
	} `json:"count"`
	// Heavy is a design with twelve open decisions, the first eight each
	// addressing a review note: the Team rail's line, the rows marked as
	// carrying a review note by their badge (NotedRows) and by their name
	// (NotedNames), the panel's title and the bar; the place of the item the
	// bar opened (FirstPosition) and of the third, after Next twice
	// (Position), what that one says of its step (About), the steps marked
	// as being decided, whether the marked step is in the canvas's view,
	// whether the keyboard stayed in the panel, and the steps marked once
	// back on the list. ExpectedStep and
	// ExpectedAbout are the third decision's step, key and summary;
	// FirstStep is the first decision's.
	Heavy struct {
		Line              string   `json:"line"`
		NotedRows         int      `json:"noted_rows"`
		NotedNames        int      `json:"noted_names"`
		Title             string   `json:"title"`
		Status            string   `json:"status"`
		FirstPosition     string   `json:"first_position"`
		Position          string   `json:"position"`
		About             string   `json:"about"`
		Deciding          []string `json:"deciding"`
		DecidingInView    bool     `json:"deciding_in_view"`
		KeyboardInPanel   bool     `json:"keyboard_in_panel"`
		DecidingAfterBack int      `json:"deciding_after_back"`
		ExpectedStep      string   `json:"expected_step"`
		ExpectedAbout     string   `json:"expected_about"`
		FirstStep         string   `json:"first_step"`
	} `json:"heavy"`
	// ToggleRoom is, for each place checked (Where), how far the nearest
	// control of the stage lies from the button on the rail's edge (Gap,
	// nil without the button).
	ToggleRoom []struct {
		Where string   `json:"where"`
		Gap   *float64 `json:"gap"`
	} `json:"toggle_room"`
	Canvas struct {
		Covering       int      `json:"covering"`
		Day2Offered    string   `json:"day2_offered"`
		LaterAtFirst   string   `json:"later_at_first"`
		EarlierAtFirst string   `json:"earlier_at_first"`
		Scrolled       bool     `json:"scrolled"`
		EarlierAfter   string   `json:"earlier_after"`
		LaterAtEnd     string   `json:"later_at_end"`
		Keyboard       bool     `json:"keyboard"`
		ClippedTitles  []string `json:"clipped_titles"`
		// WholeLabel is the label of the flow's zoom control once pressed,
		// WholeFits whether every step then fits the pane's width, and
		// WholeCovering the controls then drawn over a card; ActualLabel
		// and ActualPager are its label and whether Later steps is back
		// once pressed again.
		WholeLabel    string `json:"whole_label"`
		WholeFits     bool   `json:"whole_fits"`
		WholeCovering int    `json:"whole_covering"`
		ActualLabel   string `json:"actual_label"`
		ActualPager   bool   `json:"actual_pager"`
	} `json:"canvas"`
	Live struct {
		Banner       string   `json:"banner"`
		Services     int      `json:"services"`
		Handed       []string `json:"handed"`
		KeyboardBack bool     `json:"keyboard_back"`
	} `json:"live"`
	Build struct {
		Services      int      `json:"services"`
		Checked       int      `json:"checked"`
		Banner        string   `json:"banner"`
		BandMarks     int      `json:"band_marks"`
		DiagramBadges int      `json:"diagram_badges"`
		Findings      []string `json:"findings"`
		OlderFindings []string `json:"older_findings"`
	} `json:"build"`
	Errors []string `json:"errors"`
}

// checkStudioFrameStage checks what the browser reported of the stage.
func checkStudioFrameStage(t *testing.T, stage studioFrameStage) {
	assert.Empty(t, stage.Errors, "the page reported errors")
	assert.Equal(t, "Ask the release manager", stage.Kept.Own, "the answer being written after a visit to the diagram")
	assert.True(t, strings.HasPrefix(stage.Kept.Position, "Moment 3 of "), "the walk after a visit to the diagram: %q", stage.Kept.Position)
	// Another change starts its views afresh.
	assert.Empty(t, stage.Kept.AfterAnotherChange.Own, "the answer being written stays with another change")
	assert.Empty(t, stage.Kept.AfterAnotherChange.Position, "the walk stays with another change")
	assert.Positive(t, stage.Highlighted.During, "the diagram beside a walk highlights nothing")
	assert.Zero(t, stage.Highlighted.After, "the diagram stays highlighted after the walk stops")
	assert.False(t, stage.Layout.OfferedWhenWritten, "writing the layout is offered when it is written")
	assert.True(t, stage.Layout.OfferedWhenUnwritten, "writing the layout is not offered when it is not written")
	assert.Equal(t, 1, stage.Layout.Handed, "requests to write the layout handed to the page")
	assert.Zero(t, stage.Released, "a held preview stays once its decision is answered")
	assert.True(t, stage.UnshowableOpened, "the decision of the option that draws nothing did not open")
	assert.False(t, stage.Unshowable, "an option that draws nothing offers to show it on the diagram")
	// The Changes drawer lists each change once in its group and hands
	// the page the queue in its new order, the pause, and the build to
	// stop, named by when it started.
	assert.True(t, stage.Drawer.TookKeyboard, "the Changes drawer does not take the keyboard")
	assert.Equal(t, map[string]int{
		"Being built":                1,
		"Queued to build":            2,
		"Waiting for your agreement": 1,
		"Agreed · not queued":        1,
	}, stage.Drawer.Groups)
	assert.Equal(t, []string{
		"queue:chg-pager-escalation,chg-runbook-links",
		"paused:true",
		"drop:chg-incidents:2026-11-29T22:00:00Z",
	}, stage.Drawer.Handed)
	assert.True(t, stage.Drawer.Closed, "Escape leaves the Changes drawer open")
	assert.True(t, stage.Drawer.KeyboardBack, "the keyboard does not go back to the bar's change switcher")
	// The bar's Merge and Approve & Merge open the evidence of the passed
	// build; the sheet hands the page the request with its fields.
	land := func(kind, digest string) string {
		return kind + `:{"request_revision":"` + strings.Repeat("4", 64) + `","candidate_commit":"` +
			strings.Repeat("b", 40) + `","report_digest":"` + strings.Repeat(digest, 64) + `","target_branch":"main"}`
	}
	assert.Equal(t, "Merge…", stage.Evidence.Bar)
	assert.Equal(t, "Verified: 2 of 2 required scenarios passed in sim.", stage.Evidence.Verdict)
	assert.Equal(t, 2, stage.Evidence.Scenarios, "scenarios in the evidence")
	assert.Equal(t, 3, stage.Evidence.Binaries, "service binaries in the evidence")
	assert.Equal(t, "Merge into main", stage.Evidence.Offered)
	assert.Zero(t, stage.Evidence.BarHanded, "the bar hands the page a merge without its evidence")
	assert.True(t, stage.Evidence.KeyboardBack, "the keyboard does not go back to the bar")
	assert.Equal(t, "Approve & Merge…", stage.Evidence.UnapprovedBar)
	assert.Equal(t, "Approve and merge into main", stage.Evidence.UnapprovedOffered)
	// Before an approval, the sheet shows what the run verified, with the
	// notice of where its tests come from.
	assert.True(t, stage.Evidence.ClosedOnAnotherChange, "the evidence of one change stays open over another")
	assert.Contains(t, stage.Evidence.UnapprovedParts, "What was verified")
	assert.NotContains(t, stage.Evidence.UnapprovedParts, "Approval on record")
	assert.Contains(t, stage.Evidence.UnapprovedNotice, "Verified against independent multi-binary E2E cluster.")
	assert.Equal(t, []string{land("merge", "d"), land("approve-merge", "d")}, stage.Evidence.Handed)
	// A revision proposed while the change is built is reviewed or
	// declined from the revision in force, and adopted, declined or left
	// from the proposal.
	proposed := strings.Repeat("9", 64)
	inForce := strings.Repeat("3", 64)
	assert.Equal(t, []string{"Review the revision", "Decline it"}, stage.Revision.InForce)
	assert.Equal(t, []string{"Adopt it (disabled)", "Decline it", "Back to the build"}, stage.Revision.Blocked)
	assert.Zero(t, stage.Revision.BlockedHanded, "Adopt hands the page a proposal that cannot be agreed")
	// On a proposed revision the bar has no button of its own, its badge says
	// what is on screen, the agreed build's banner is not drawn, and the
	// banner says what stands in the way of adopting it.
	assert.Equal(t, "Before adopting it: Answer the rollback decision", stage.Revision.Waiting)
	assert.Equal(t, stage.Revision.Waiting, stage.Revision.AdoptDescribed, "what the disabled Adopt button is described by")
	assert.False(t, stage.Revision.BarButton, "the bar offers its own action on a proposed revision")
	assert.Equal(t, "Proposed revision", stage.Revision.Badge)
	assert.False(t, stage.Revision.BuildBanner, "the agreed build's banner is drawn over a proposed revision")
	// A proposed revision whose draft does not evaluate can still be left.
	assert.Equal(t, []string{"Adopt it", "Decline it", "Back to the build"}, stage.Revision.OnErrors)
	assert.Equal(t, []string{"Adopt it", "Decline it", "Back to the build"}, stage.Revision.Reviewing)
	assert.Equal(t, []string{
		"review:" + proposed,
		"decline:" + proposed,
		"adopt:" + proposed,
		"review:" + inForce,
	}, stage.Revision.Handed)
	// A review note a decision settles neither waits for the user nor
	// offers a dismissal: the panel starts closed, says all is settled, and
	// lists the note for the record, naming its decision.
	settled := stage.Panel.Settled
	assert.True(t, settled.StartsClosed, "the panel starts open with nothing to decide")
	assert.Equal(t, "▸Decisions and review notes all settled", settled.Title)
	assert.Zero(t, settled.NoteRows, "a settled review note is a row of the panel")
	assert.Zero(t, settled.Dismissable, "a settled review note can be dismissed")
	assert.Contains(t, settled.State, "Settled by the decision: ")
	assert.Equal(t, "Notes that need nothing from you (2)", settled.OthersTitle)
	// A note whose decision is not answered shows inside that decision, and,
	// on a proposal, nowhere else. On an agreed change, the decided decision
	// still shows the note, which is listed for the record as it was saved.
	// The list offers to dismiss a note on neither (the decision does on a
	// proposal; see LinkedHanded below).
	for name, note := range map[string]studioFrameNoteState{
		"on a proposal":       stage.Review.AwaitingProposal,
		"on an agreed change": stage.Review.AgreedNotes,
	} {
		assert.True(t, note.InDecision, "the note does not show inside its decision %s", name)
		assert.Zero(t, note.NoteRows, "the note is a row of its own %s", name)
		assert.Zero(t, note.Dismissable, "the list offers to dismiss the note %s", name)
	}
	assert.Empty(t, stage.Review.AwaitingProposal.State, "the note is listed for the record beside its open decision")
	assert.Equal(t, "Notes that need nothing from you (1)", stage.Review.AwaitingProposal.OthersTitle)
	assert.Contains(t, stage.Review.AgreedNotes.State, "Settled by the decision: ", "a note of an agreed change")
	assert.Equal(t, "Notes that need nothing from you (2)", stage.Review.AgreedNotes.OthersTitle)
	// A confirmation to stop one build is not one to stop another; a
	// refused request keeps the draft; a drawer opened from the Team surface
	// of a small window is shown.
	assert.False(t, stage.Review.StopConfirmKept, "the confirmation to stop a build stays for another build")
	assert.Equal(t, "Answer in one sentence", stage.Review.RefusedDraft, "the prompt draft after a refused request")
	assert.True(t, stage.Review.NarrowDrawerShown, "the Changes drawer opened from the Team surface is hidden")
	assert.True(t, stage.Review.WholeAfterHidden, "a diagram marked while hidden does not open whole on a phone")
	assert.True(t, stage.Review.DrawerAtStageTop, "a drawer opened on a phone scrolled down is not at the top of the stage")
	assert.True(t, stage.Review.ScrollKeptOpen, "opening a drawer on a phone moves the view under it")
	assert.True(t, stage.Review.ScrollKeptClosed, "closing a drawer on a phone moves the view")
	// Notes no decision settles are rows of the panel, each awaiting the
	// user; the bar and the Team rail's review line count them.
	panel := stage.Panel
	require.Positive(t, panel.ExpectedRows, "the fixture has no review note waiting for the user")
	assert.Equal(t, panel.ExpectedRows, panel.NoteRows, "review notes listed as rows")
	assert.Equal(t, panel.ExpectedOthers, panel.Others, "review notes listed for the record")
	assert.Equal(t, fmt.Sprintf("Notes that need nothing from you (%d)", panel.ExpectedOthers), panel.OthersTitle)
	assert.Zero(t, panel.Dismissable, "a dismissal offered in the list")
	notes := "review notes"
	verb := "need"
	if panel.ExpectedRows == 1 {
		notes, verb = "review note", "needs"
	}
	assert.Equal(t, fmt.Sprintf("%d %s to decide →", panel.ExpectedRows, notes), panel.Status,
		"the bar's status while only review notes await the user")
	assert.Equal(t, fmt.Sprintf("Review finished · %d %s %s your decision →", panel.ExpectedRows, notes, verb), panel.Line,
		"the Team rail's review line")
	// The steps the notes are about are marked; a mark opens its note in the
	// panel with the keyboard on it, and the note says what it is about.
	assert.ElementsMatch(t, panel.ExpectedNoted, panel.NotedSteps, "steps marked Review note")
	assert.Equal(t, panel.ExpectedMarkOpens, panel.MarkOpens, "the note a step's mark opens")
	assert.True(t, panel.MarkKeyboard, "the keyboard is not on the note a step's mark opened")
	require.NotEmpty(t, panel.ExpectedAbout, "the fixture's first note targets no step")
	assert.Equal(t, "About the step “"+panel.ExpectedAbout+"”.", panel.About, "what the note is about")
	assert.Equal(t, "Review note", panel.NoteBadge, "the note's badge")
	// The note on a step whose decision is answered says so, and its
	// dismissal opens with that answer; dismissed, the panel moves on to
	// the next note.
	require.NotEmpty(t, panel.ExpectedSuggested, "the unsettled note's step has no answered Decision")
	assert.Contains(t, panel.SettleLine, "You answered the Decision", "a note on a step whose Decision is answered")
	assert.Equal(t, panel.ExpectedSuggested, panel.Suggested, "the reason the dismissal opens with")
	assert.True(t, strings.HasPrefix(panel.SettleLineReplaced, "Dismiss it if it does not apply"),
		"a note whose step's answer was replaced: %q", panel.SettleLineReplaced)
	assert.True(t, panel.ReasonHasKeyboard, "opening the reason to dismiss a note does not move the keyboard to it")
	assert.True(t, panel.EscapeKeyboardBack, "Escape does not give the keyboard back to Dismiss with reason")
	assert.Equal(t, panel.ExpectedHanded, panel.Handed, "dismissals handed to the page")
	assert.Equal(t, panel.ExpectedAfterDismiss, panel.AfterDismiss, "what the panel shows once the note is dismissed")
	assert.True(t, panel.AfterDismissKeyboard, "the keyboard is not on the next note once one is dismissed")
	assert.Equal(t, panel.ExpectedAfterDismiss, panel.AfterShownDismiss,
		"what the panel shows once a dismissal's reply lands after the snapshot without the note")
	if assert.Len(t, panel.Asked, 1, "requests handed to the Architect from a review note") {
		assert.Contains(t, panel.Asked[0], panel.ExpectedAskedNote, "the request names the note")
		assert.Contains(t, panel.Asked[0], `"change_id":"`, "the request names the change")
	}
	assert.Equal(t, "Sent to the Architect", panel.AskedLabel)
	assert.True(t, panel.AskedKeyboard, "sending a review note to the Architect moved the keyboard off its button")
	assert.Equal(t, "Ask the Architect", panel.AskedAgainLabel, "a new revision with the note open does not offer to ask again")
	// The review line says when nothing needs the user; while a note waits
	// for an open decision it leads to that decision, as the decision's mark
	// on its step does, with the keyboard on it.
	assert.Equal(t, "Review finished · nothing needs your decision · 2 notes", panel.ReadyLine)
	assert.False(t, panel.ReadyLineLeads, "the review line leads somewhere with nothing to decide")
	assert.Equal(t, "Review finished · 1 review note is on an open decision →", panel.DecisionLine)
	assert.Equal(t, panel.ExpectedDecision, panel.LineOpens, "what the review line opens")
	assert.True(t, panel.LineKeyboard, "the keyboard is not on the decision the review line opened")
	assert.Equal(t, panel.ExpectedPinName, panel.PinName, "the decision's mark on its step")
	assert.Equal(t, panel.ExpectedDecision, panel.PinOpens, "what the decision's mark opens")
	assert.True(t, panel.PinKeyboard, "the keyboard is not on the decision its mark opened")
	// The decision that addresses a note blocking the proposal dismisses it
	// and stays on screen; once dismissed, the note says so there, and the
	// decision offers no dismissal.
	assert.Equal(t, panel.ExpectedLinkedHanded, panel.LinkedHanded, "dismissals handed from the decision")
	assert.Equal(t, panel.ExpectedDecision, panel.LinkedAfterDismiss, "what the panel shows once the decision's note is dismissed")
	assert.True(t, panel.LinkedKeyboard, "the keyboard left the decision once its note was dismissed")
	assert.Contains(t, panel.LinkedDismissedDetail, "Dismissed: Already handled by the responder procedure.",
		"a dismissed note in its decision")
	assert.Zero(t, panel.LinkedDismissedOffers, "the decision offers to dismiss a dismissed note")
	// The review line opens what it names: the note no decision addresses,
	// not the decision beside it.
	assert.Equal(t, "Review finished · 1 review note needs your decision →", panel.MixedLine)
	assert.Equal(t, "note:finding_02", panel.MixedOpens, "what the review line opens beside a decision with a note")
	assert.True(t, panel.MixedNoteShown, "the note the review line names is not shown")
	// One count of what awaits the user: with eight review notes no
	// decision addresses beside a decided decision, the panel's title, the
	// bar and the place of an open note all count eight, and the way back
	// to the list names no count.
	count := stage.Count
	assert.Equal(t, 1, count.DecidedRows, "the fixture has no decided decision beside the notes")
	assert.Equal(t, "8 review notes", count.Title, "the panel's count")
	assert.Equal(t, "8 review notes to decide →", count.Status, "the bar's count")
	assert.Equal(t, "1 of 8", count.Position, "the place of the first note")
	assert.Equal(t, "← All", count.Back, "the way back to the list")
	// Twelve open decisions, eight carrying a review note: the Team rail
	// says the notes are on open decisions, as many as the rows marked as
	// carrying one, and the title, the bar and the pager count twelve.
	heavy := stage.Heavy
	assert.Equal(t, 8, heavy.NotedRows, "rows marked as carrying a review note")
	assert.Equal(t, heavy.NotedRows, heavy.NotedNames, "rows named as carrying a review note")
	assert.Equal(t, fmt.Sprintf("Review finished · %d review notes are on open decisions →", heavy.NotedRows), heavy.Line,
		"the Team rail's review line")
	assert.Equal(t, "12 decisions", heavy.Title, "the panel's count")
	assert.Equal(t, "12 decisions left →", heavy.Status, "the bar's count")
	assert.Equal(t, "1 of 12", heavy.FirstPosition, "the place of the item the bar opened")
	// After Next twice, the third decision's step, which lay past the
	// canvas's right edge, is in view and the only step marked, while the
	// keyboard stays in the panel; back on the list, no step is marked.
	require.NotEqual(t, heavy.FirstStep, heavy.ExpectedStep, "the third decision is on the first one's step: nothing to bring into view")
	assert.Equal(t, "3 of 12", heavy.Position, "the place of the third item")
	assert.Contains(t, heavy.About, "“"+heavy.ExpectedAbout+"”", "the step the third decision names")
	assert.Equal(t, []string{heavy.ExpectedStep}, heavy.Deciding, "steps marked as being decided")
	assert.True(t, heavy.DecidingInView, "the step being decided is outside the canvas's view")
	assert.True(t, heavy.KeyboardInPanel, "the keyboard left the panel")
	assert.Zero(t, heavy.DecidingAfterBack, "a step stays marked once the panel shows its list")
	// A reply that lands after the user moved on changes nothing they are
	// doing; one that lands while they are still on the item moves on; one
	// for a change no longer on screen changes nothing on the one that is.
	reply := stage.Reply
	assert.Equal(t, reply.ExpectedMoved, reply.MovedShown, "the item shown once a late reply landed")
	assert.Equal(t, "Ask the household before the garage opens", reply.MovedWords, "the words written as a late reply landed")
	assert.True(t, reply.MovedKeyboard, "a late reply moved the keyboard")
	assert.NotEmpty(t, reply.FlowBefore, "no flow picker in the heavy case")
	assert.Equal(t, reply.FlowBefore, reply.FlowAfter, "a late reply changed the flow")
	assert.Equal(t, reply.ExpectedNext, reply.StayedShown, "the item shown once the reply landed with the user still on the answered one")
	assert.True(t, reply.StayedKeyboard, "the keyboard is not on the item shown once the reply landed")
	// Nor does one that lands while the Flows view is off screen, after
	// another flow was chosen, or with the keyboard put elsewhere: the panel
	// still shows the decision answered.
	assert.Equal(t, reply.ExpectedAnswered, reply.HiddenShown, "the item shown once a reply landed while the System view showed")
	assert.Equal(t, reply.ExpectedAnswered, reply.HiddenPhoneShown, "the item shown once a reply landed while the Team surface showed")
	for name, chosen := range map[string]studioFrameChoice{
		"with the keyboard on the picker": reply.Chosen,
		"with the keyboard on nothing":    reply.ChosenUnfocused,
	} {
		assert.Equal(t, reply.ExpectedChosen, chosen.Picked, "a late reply changed the flow chosen, %s", name)
		assert.Equal(t, reply.ExpectedAnswered, chosen.Shown, "the item shown once a reply landed after another flow was chosen, %s", name)
	}
	assert.True(t, reply.Chosen.Keyboard, "a late reply took the keyboard from the flow picker")
	assert.True(t, reply.Elsewhere.Keyboard, "a late reply took the keyboard from a step")
	assert.Equal(t, reply.ExpectedAnswered, reply.Elsewhere.Shown, "the item shown once a reply landed with the keyboard on a step")
	require.Len(t, reply.Drawer, 2, "places a reply landed with the Changes drawer open")
	for _, drawer := range reply.Drawer {
		assert.True(t, drawer.Keyboard, "a late reply took the keyboard from the Changes drawer %s", drawer.Where)
		assert.True(t, drawer.Open, "the Changes drawer closed as a late reply landed %s", drawer.Where)
		assert.Equal(t, reply.ExpectedAnswered, drawer.Shown, "the item shown once a reply landed with the Changes drawer open %s", drawer.Where)
	}
	assert.Equal(t, "chg-other", reply.OtherSubject, "the other change is not on screen")
	assert.Equal(t, reply.ExpectedFlow, reply.OtherFlow, "the flow another change shows once the reply landed")
	assert.Equal(t, "list", reply.OtherView, "what another change's panel shows once the reply landed")
	assert.Empty(t, reply.OtherShown, "the item another change's panel shows once the reply landed")
	// The button on the rail's edge keeps 8px or more from every control
	// of the stage.
	require.Len(t, stage.ToggleRoom, 10, "places the button on the rail's edge was checked")
	for _, place := range stage.ToggleRoom {
		if assert.NotNil(t, place.Gap, "no button on the rail's edge, or no control, at %s", place.Where) {
			assert.GreaterOrEqual(t, *place.Gap, 8.0, "the button on the rail's edge crowds a control at %s", place.Where)
		}
	}
	// A question about a step awaits nothing; a changed step holds agreeing
	// behind a confirmation on every flow until the design shows it, and so
	// does Adopt on a proposed revision.
	pending := stage.Pending
	assert.Zero(t, pending.AfterQuestion.Badges, "a question about a step marks it as awaiting the Architect")
	assert.Empty(t, pending.AfterQuestion.Confirm, "a question about a step asks to confirm agreeing")
	assert.Equal(t, 1, pending.AfterQuestion.Agreed, "agreeing after a question did not go ahead")
	assert.Contains(t, pending.OtherFlow.Confirm, "You asked the Architect to change 1 step", "on another flow")
	assert.Equal(t, "Waiting for the Architect (1 step)", pending.OtherFlow.Status, "the bar's status while a change is pending")
	assert.Equal(t, "✓ Ready", pending.Revised.Status, "the bar's status once the design shows the change")
	assert.Zero(t, pending.OtherFlow.Agreed, "agreeing went ahead before the user confirmed")
	assert.True(t, pending.WaitKeyboardBack, "Wait for the Architect does not give the keyboard back to the bar's button")
	assert.Equal(t, 1, pending.BackOnFlow.Badges, "the step no longer awaits the Architect after switching flows")
	assert.Contains(t, pending.SameDesign.Confirm, "You asked the Architect to change 1 step", "the same design mounted again")
	assert.Zero(t, pending.Revised.Badges, "the step awaits the Architect once the design shows the change")
	assert.Empty(t, pending.Revised.Confirm, "the confirmation stays once the design shows the change")
	assert.Equal(t, 1, pending.AgreedAfterRevision.Agreed, "agreeing once the design shows the change did not go ahead")
	assert.Contains(t, pending.Adopt.Confirm, "Adopting now agrees to the revision as it is", "Adopt with a pending change")
	assert.Zero(t, pending.Adopt.Adopted, "Adopt went ahead before the user confirmed")
	assert.Equal(t, 1, pending.AdoptedAfter, "Adopt did not go ahead once confirmed")
	// While a change the user asked for is not in the design, the status
	// leads and the button is drawn as a secondary one.
	assert.True(t, pending.OtherFlow.Quiet, "the bar's button is drawn as the primary while a change is pending")
	assert.Equal(t, "Agree & Build…", pending.OtherFlow.Label, "the quiet button does not say it asks first")
	assert.Contains(t, pending.OnAgreed, "You asked the Architect to change 1 step", "a step change on an agreed change")
	assert.Contains(t, pending.OnAgreed, "offers you to review and adopt", "where a step change on an agreed change is adopted")
	assert.Contains(t, pending.OnProposal, "Agreeing now agrees to the design as it is, without your change.", "what agreeing does")
	assert.Contains(t, pending.OnAgreed, "merging leaves your change out", "what merging does before it is adopted")
	assert.False(t, pending.AfterQuestion.Quiet, "a question about a step quiets the bar's button")
	assert.False(t, pending.Revised.Quiet, "the bar's button stays quiet once the design shows the change")

	// A flow wider than its pane offers its later steps at its right edge;
	// pressing it scrolls the canvas and offers the earlier ones, keeping
	// the keyboard; no title is cut short.
	assert.Zero(t, stage.Canvas.Covering, "canvas controls cover a card")
	assert.Equal(t, "false", stage.Canvas.Day2Offered, "the day-2 flow at 1280 does not offer its later steps")
	assert.Equal(t, "false", stage.Canvas.LaterAtFirst, "a flow wider than its pane does not offer its later steps")
	assert.Equal(t, "true", stage.Canvas.EarlierAtFirst, "a flow at its start offers earlier steps")
	assert.True(t, stage.Canvas.Scrolled, "Later steps did not scroll the canvas")
	assert.Equal(t, "false", stage.Canvas.EarlierAfter, "the scrolled canvas does not offer its earlier steps")
	assert.Equal(t, "true", stage.Canvas.LaterAtEnd, "the canvas at its end still offers later steps")
	assert.True(t, stage.Canvas.Keyboard, "reaching the end of the canvas moved the keyboard off Later steps")
	assert.Empty(t, stage.Canvas.ClippedTitles, "titles cut short on the canvas")
	assert.Equal(t, "Actual size", stage.Canvas.WholeLabel, "the zoom control once the flow is shown whole")
	assert.True(t, stage.Canvas.WholeFits, "a step lies outside the pane with the flow shown whole")
	assert.Zero(t, stage.Canvas.WholeCovering, "a control drawn over a card with the flow shown whole")
	assert.Equal(t, "Whole flow", stage.Canvas.ActualLabel, "the zoom control back at actual size")
	assert.True(t, stage.Canvas.ActualPager, "Later steps does not come back at actual size")
	// A Decision names its step, and Show the step brings it into view
	// with the keyboard on it.
	require.NotEmpty(t, stage.ShowStep.ExpectedKey, "the first-draft fixture's Decision names no step")
	assert.Equal(t, "About the step “"+stage.ShowStep.ExpectedName+"”. Show the step", stage.ShowStep.About, "a Decision's step")
	assert.Equal(t, stage.ShowStep.ExpectedKey, stage.ShowStep.Focused, "the step the keyboard is on after Show the step")
	assert.True(t, stage.ShowStep.Clear, "the step shown is out of view or under something")
	assert.Empty(t, pending.AdoptAfterRevision, "the Adopt confirmation stays once the proposal shows the change")
	// The Try Live drawer asks the Builder to start a target when none
	// runs; with one running it lists its services and hands the page a
	// stop, a prompt draft for one service and another model.
	assert.Contains(t, stage.Live.Banner, "Verified and approved by")
	assert.Equal(t, 2, stage.Live.Services, "services of the running live target")
	assert.Equal(t, []string{
		"builder::Please start the live target for this build so I can try it.",
		"stop-live",
		"builder:commander:Please try this prompt draft on the live target: Answer in two sentences",
		`model:{"provider":"anthropic","model_name":"claude-sonnet-5-5"}`,
	}, stage.Live.Handed)
	assert.True(t, stage.Live.KeyboardBack, "the keyboard does not go back to Try it live")
	// A change being built marks each service with its slice.
	require.Positive(t, stage.Build.Services, "the building fixture has no slice")
	assert.Contains(t, stage.Build.Banner, fmt.Sprintf("%d of %d services built and checked", stage.Build.Checked, stage.Build.Services))
	assert.Equal(t, stage.Build.Services, stage.Build.BandMarks, "bands of the Flows canvas marked with their slice")
	assert.Equal(t, stage.Build.Services, stage.Build.DiagramBadges, "services of the diagram marked with their slice")
	// The banner lists the findings of the latest check of the Tester's
	// tests, never an older check's.
	assert.Equal(t, []string{"rollback_confirmed asserts nothing"}, stage.Build.Findings)
	assert.Empty(t, stage.Build.OlderFindings, "the banner lists the findings of an older check")
}

// studioFramePending is what the Studio showed about changes asked on
// steps: how many steps said they await the Architect, what the bar's
// status said, the words of the
// confirmation under the bar ("" when none), and how many times agreeing
// was handed to the page so far.
type studioFramePending struct {
	Badges  int    `json:"badges"`
	Status  string `json:"status"`
	Confirm string `json:"confirm"`
	Agreed  int    `json:"agreed"`
	// Quiet is whether the bar's button was drawn as a secondary button,
	// Label what it said.
	Quiet bool   `json:"quiet"`
	Label string `json:"label"`
}

// studioFrameNoteState is what the "Needs your decision" panel shows of a
// fixture's review notes: the title of those listed for the record, how
// many are rows that await the user, how many it lists for the record, how
// many offer a dismissal, what it says of where the note finding_01 stands
// ("" when not listed for the record), and whether the first decision shows
// what the Skeptic found (InDecision, where checked).
type studioFrameNoteState struct {
	// OthersTitle is the title of the notes listed for the record, with
	// their count.
	OthersTitle string `json:"others_title"`
	NoteRows    int    `json:"note_rows"`
	Others      int    `json:"others"`
	Dismissable int    `json:"dismissable"`
	State       string `json:"state"`
	InDecision  bool   `json:"in_decision"`
}

// studioFrameChoice is what a reply that landed after the user chose
// another flow in the flow picker left: the flow picked, whether the
// keyboard is on the picker, and the item the panel shows.
type studioFrameChoice struct {
	Picked   string `json:"picked"`
	Keyboard bool   `json:"keyboard"`
	Shown    string `json:"shown"`
}
