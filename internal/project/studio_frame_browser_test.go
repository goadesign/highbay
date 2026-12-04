//go:build browser && (darwin || linux)

// This file checks the Studio frame in a real Chromium-family browser, on a
// test page that is not part of the views page. For each of the eight
// lifecycle fixtures at each of the five window sizes the Studio is designed
// for, it checks what only a browser can tell: that parsing a snapshot and
// drawing the frame takes under 200ms, that the frame can be used without a
// pointer, that it fills the window and
// nothing overflows sideways or is cut, that the bar is 48px high where the
// stage and the rail are side by side, and that Split gives each view at
// least 600px, collapsing the rail when that is what it takes, and stacks
// the views when the user reopens the rail.
package project

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type (
	// studioFrameInput configures one studio_frame_harness.cjs run.
	studioFrameInput struct {
		// DevTools is the browser's DevTools WebSocket address.
		DevTools string `json:"devtools"`
		// OutDir is where the harness builds the test page.
		OutDir string `json:"out_dir"`
		// CaptureDirectory, when set, receives one screenshot per case.
		CaptureDirectory string `json:"capture_directory,omitempty"`
		// ColorScheme is the color scheme the page is drawn in, "light"
		// or "dark"; light when empty.
		ColorScheme string `json:"color_scheme,omitempty"`
	}

	// studioFrameFacts mirrors studio_frame_harness.cjs stdout.
	studioFrameFacts struct {
		Cases []studioFrameCase `json:"cases"`
		// Changes is what the frame did when the design changed while it
		// was on screen.
		Changes studioFrameChanges `json:"changes"`
		// Stage is what the stage kept and passed between its views.
		Stage studioFrameStage `json:"stage"`
		// Builds is what the Studio offered for agreed changes that nothing
		// builds or whose build cannot go on by itself.
		Builds studioFrameBuilds `json:"builds"`
		// Card is the Change Card's details, which the bar's change switcher
		// opens, and the notice of questions of the earlier card format.
		Card studioFrameCard `json:"card"`
		// Start is how the Studio starts work: the first goal, a new change,
		// queuing an agreed change, and the open build once it passed.
		Start studioFrameStart `json:"start"`
		// Evidence is the runs of the Verification Evidence sheet.
		Evidence studioFrameEvidence `json:"evidence"`
		// Drafts is the words the user writes: a question about a service,
		// and the warning before leaving with words not sent.
		Drafts studioFrameDrafts `json:"drafts"`
	}

	// studioFrameChanges reports the frame against a design that changes
	// under it: each part mounts one design, uses the frame, then mounts
	// another over it, as the page does with each snapshot of the server.
	studioFrameChanges struct {
		// WalkBefore is a walk at its fourth moment, of WalkMoments that the
		// fixture records. WalkShorter is the same walk once its example has
		// two moments, with WalkShorterExpectedNow the steps of the second;
		// and WalkWithoutExample once the flow has no example left.
		WalkBefore             studioFrameWalkState `json:"walk_before"`
		WalkMoments            int                  `json:"walk_moments"`
		WalkShorter            studioFrameWalkState `json:"walk_shorter"`
		WalkShorterExpectedNow []string             `json:"walk_shorter_expected_now"`
		WalkWithoutExample     studioFrameWalkState `json:"walk_without_example"`
		// TabStopsAfterDelete counts the steps the Tab key stops on once
		// the step the keyboard was on is deleted; TabStopsAfterGain once
		// a flow without steps gains its steps.
		TabStopsAfterDelete int `json:"tab_stops_after_delete"`
		TabStopsAfterGain   int `json:"tab_stops_after_gain"`
		// FlowBeforeDecisions is the title of the flow first shown of two.
		// AfterDecisions is the flow shown, and whether the keyboard is
		// on an open decision, after pressing the count of decisions left
		// when the open decision belongs to the second flow.
		FlowBeforeDecisions string `json:"flow_before_decisions"`
		AfterDecisions      struct {
			Flow           string `json:"flow"`
			OnOpenDecision bool   `json:"on_open_decision"`
		} `json:"after_decisions"`
		// DraftAnswer is what a decision shows for an answer the server
		// holds as not confirmed yet; AnswerReplacedByEdit for one that an
		// edit to the design replaced; AnswerReplacedByDecision for one
		// that a later, confirmed decision replaced.
		DraftAnswer              studioFrameHeldAnswer `json:"draft_answer"`
		AnswerReplacedByEdit     studioFrameHeldAnswer `json:"answer_replaced_by_edit"`
		AnswerReplacedByDecision studioFrameHeldAnswer `json:"answer_replaced_by_decision"`
		// Errors lists what failed on the page meanwhile.
		Errors []string `json:"errors"`
	}

	// studioFrameWalkState is where a walk stands on screen: what its
	// position says, whether Next is disabled, the steps marked as
	// happening, whether the flow says it has no example, and how many
	// steps carry a mark of the walk.
	studioFrameWalkState struct {
		Position     string   `json:"position"`
		NextDisabled bool     `json:"next_disabled"`
		Now          []string `json:"now"`
		SaysNone     bool     `json:"says_none"`
		WalkedSteps  int      `json:"walked_steps"`
	}

	// studioFrameHeldAnswer is what a decision shows for the answer the
	// server holds: the answer it should show, the answer it shows while
	// the decision is not settled, the option its form has chosen, whether
	// it offers its form and whether Answer can be pressed as it stands,
	// everything it says, the answer it shows once settled, whether it
	// counts as open, and whether the bar still counts decisions left.
	studioFrameHeldAnswer struct {
		Expected      string `json:"expected"`
		Held          string `json:"held"`
		Checked       string `json:"checked"`
		Form          bool   `json:"form"`
		CanAnswer     bool   `json:"can_answer"`
		Says          string `json:"says"`
		SettledAnswer string `json:"settled_answer"`
		Open          bool   `json:"open"`
		DecisionsLeft bool   `json:"decisions_left"`
	}

	// studioFrameCase is what the browser drew for one fixture at one
	// window size.
	studioFrameCase struct {
		Fixture string `json:"fixture"`
		Width   int    `json:"width"`
		Height  int    `json:"height"`
		// ParseMS and MountMS are the time spent checking the fixture
		// against the contract and drawing the frame, on a freshly loaded
		// page of a browser that has drawn every fixture once before.
		ParseMS float64 `json:"parse_ms"`
		MountMS float64 `json:"mount_ms"`
		// Lifecycle and Surfaces are what the frame says it shows.
		Lifecycle string `json:"lifecycle"`
		Surfaces  string `json:"surfaces"`
		// BarHeight is the height of the Studio bar; BarOverflowX is how
		// far its content exceeds it sideways.
		BarHeight    float64 `json:"bar_height"`
		BarOverflowX float64 `json:"bar_overflow_x"`
		// StudioHeight and ViewportHeight tell whether the frame fills
		// the window; OverflowX is how far the page exceeds it sideways.
		StudioHeight   float64 `json:"studio_height"`
		ViewportHeight float64 `json:"viewport_height"`
		OverflowX      float64 `json:"overflow_x"`
		// PrimaryButtons counts the primary buttons on screen.
		PrimaryButtons int `json:"primary_buttons"`
		// PrimaryCut and ViewsCut are how far the primary button and the
		// view tabs reach past what shows them.
		PrimaryCut float64 `json:"primary_cut"`
		ViewsCut   float64 `json:"views_cut"`
		// HasSplit tells whether the Split toggle is offered.
		HasSplit bool `json:"has_split"`
		// FlowDrawn is "true" when the steps of the flow are drawn as a
		// canvas, "false" when they are a plain list, and empty when no
		// flow is on screen. FlowSteps counts the steps in the list, and
		// ExpectedSteps those of the fixture's first flow.
		// OverlappingSteps counts the pairs of steps drawn over each other.
		// StepTabStops counts the steps the Tab key stops on.
		FlowDrawn        string `json:"flow_drawn"`
		FlowSteps        int    `json:"flow_steps"`
		ExpectedSteps    int    `json:"expected_steps"`
		OverlappingSteps int    `json:"overlapping_steps"`
		StepTabStops     int    `json:"step_tab_stops"`
		// Marks counts the marks of the steps drawn on the canvas (needs
		// approval, outcome, decision), and CutMarks names those that are
		// cut, as "step:mark".
		Marks    int      `json:"marks"`
		CutMarks []string `json:"cut_marks"`
		// CuesCut names the steps on the canvas whose line of who does it
		// and what it does through the contracts is cut short.
		CuesCut []string `json:"cues_cut"`
		// NoticesScroll tells whether the notices above the view scroll away
		// with it, nil when the view has nothing to scroll or nothing is
		// noticed above it.
		NoticesScroll *bool `json:"notices_scroll"`
		// FlowsLayout is how the Flows view lays out the flow and the panel
		// of what awaits the user: "docked" or "inline". CanvasBelowStage
		// and CanvasBelowPane are how far below the top of the stage and of
		// the Flows pane the canvas starts, nil without a canvas.
		// PanelHeadInWindow tells whether the title of the "Needs your
		// decision" panel is inside the window, nil without the panel;
		// JumpInWindow whether the line that leads to the panel is, nil
		// when it is not drawn.
		FlowsLayout       string   `json:"flows_layout"`
		CanvasBelowStage  *float64 `json:"canvas_below_stage"`
		CanvasBelowPane   *float64 `json:"canvas_below_pane"`
		PanelHeadInWindow *bool    `json:"panel_head_in_window"`
		JumpInWindow      *bool    `json:"jump_in_window"`
		// Errors lists what failed on the page.
		Errors []string `json:"errors"`
		// Keyboard is where the keyboard ended up when the frame was used
		// without a pointer.
		Keyboard studioFrameKeyboard `json:"keyboard"`
		// Answer is what answering the first open decision did, and
		// ExpectedAnswer what the page should have been handed ("" when
		// no decision awaits the user), ExpectedAnswerItem the row of that
		// decision in the panel under the flow.
		Answer             studioFrameAnswer `json:"answer"`
		ExpectedAnswer     string            `json:"expected_answer"`
		ExpectedAnswerItem string            `json:"expected_answer_item"`
		// Gesture is what asking to reword the first step did, and
		// ExpectedGesture what the page should have been handed ("" when
		// no step is on screen).
		Gesture         studioFrameGesture `json:"gesture"`
		ExpectedGesture string             `json:"expected_gesture"`
		// System is what the System (C4) view drew and did, and
		// ExpectedSystem the view and the number of elements the fixture's
		// model gives it. Both are absent on the welcome screen and at the
		// window sizes where the view is not checked.
		System         *studioFrameSystem         `json:"system,omitempty"`
		ExpectedSystem *studioFrameExpectedSystem `json:"expected_system,omitempty"`
		// Preview is what previewing an option's changes on the diagram
		// did, and ExpectedPreview the option the fixture offers. Preview is
		// absent where System is, or when no option offers changes.
		Preview         *studioFramePreview         `json:"preview,omitempty"`
		ExpectedPreview *studioFrameExpectedPreview `json:"expected_preview,omitempty"`
		// Doc is what the Design Doc view showed and did, and ExpectedDoc
		// what the fixture gives it. Both are absent where System is.
		Doc         *studioFrameDoc         `json:"doc,omitempty"`
		ExpectedDoc *studioFrameExpectedDoc `json:"expected_doc,omitempty"`
		// Walk is what "Step through" did, and ExpectedWalk what the
		// fixture's first walk holds.
		Walk         studioFrameWalk         `json:"walk"`
		ExpectedWalk studioFrameExpectedWalk `json:"expected_walk"`
		// AfterSplit is the stage once Split was pressed, when offered.
		AfterSplit *studioFrameSplit `json:"after_split,omitempty"`
	}

	// studioFrameAnswer reports answering a decision, opened from its row in
	// the panel under the flow, while the page keeps the answer, then
	// refuses it, then takes it at the second press: whether a decision was
	// offered, whether the Answer button waited for a choice, what the page
	// was handed, what the decision says while the answer is sent and
	// whether its form is hidden meanwhile, what it says once refused and
	// whether it kept the choice and lets the user press again, how many
	// answers the page was handed in all, and whether the decision still
	// says it is sending, or still shows the refusal, once the page took the
	// answer. AfterAnswer is the item the panel then shows ("" for its
	// list), and KeyboardAfterAnswer the row or item the keyboard is on.
	studioFrameAnswer struct {
		Offered                 bool   `json:"offered"`
		WaitedForChoice         bool   `json:"waited_for_choice"`
		Action                  string `json:"action"`
		Says                    string `json:"says"`
		FormHiddenWhileSending  bool   `json:"form_hidden_while_sending"`
		SaysRefusal             string `json:"says_refusal"`
		KeepsChoiceAfterRefusal bool   `json:"keeps_choice_after_refusal"`
		AnswersHanded           int    `json:"answers_handed"`
		StillSending            bool   `json:"still_sending"`
		RefusalCleared          bool   `json:"refusal_cleared"`
		AfterAnswer             string `json:"after_answer"`
		KeyboardAfterAnswer     string `json:"keyboard_after_answer"`
	}

	// studioFrameGesture reports a change asked on a step: whether it was
	// offered, whether the panel took the keyboard and started from the
	// step's wording, what the page was handed, whether the step then says
	// it awaits the Architect, and whether the panel closed and the
	// keyboard came back to the step. CutMarks names the marks that are
	// cut once the step awaits the Architect. The page then refuses the
	// change: SaysRefusal is what the flow says, and PendingAfterRefusal
	// whether the step still says it awaits the Architect.
	studioFrameGesture struct {
		Offered                  bool     `json:"offered"`
		PanelTakesKeyboard       bool     `json:"panel_takes_keyboard"`
		StartsFromCurrentWording bool     `json:"starts_from_current_wording"`
		Action                   string   `json:"action"`
		SaysPending              bool     `json:"says_pending"`
		KeyboardReturns          bool     `json:"keyboard_returns"`
		PanelClosed              bool     `json:"panel_closed"`
		CutMarks                 []string `json:"cut_marks"`
		SaysRefusal              string   `json:"says_refusal"`
		PendingAfterRefusal      bool     `json:"pending_after_refusal"`
		// Press is what pressing the bar's button did while the step
		// awaited the Architect.
		Press studioFrameGesturePress `json:"press"`
	}

	// studioFrameGesturePress reports the bar's button pressed while a
	// change asked on a step awaits the Architect: whether it could be
	// pressed and its label, the confirmation the bar then asked (its words
	// and whether it took the keyboard), how often the action went ahead
	// before and after the user confirmed, and whether the confirmation
	// closed.
	studioFrameGesturePress struct {
		Pressable            bool   `json:"pressable"`
		Label                string `json:"label"`
		Confirm              string `json:"confirm"`
		ConfirmTakesKeyboard bool   `json:"confirm_takes_keyboard"`
		WentAheadAtOnce      int    `json:"went_ahead_at_once"`
		WentAheadAfter       int    `json:"went_ahead_after"`
		ConfirmClosed        bool   `json:"confirm_closed"`
	}

	// studioFrameSystem reports the System (C4) view: how many elements
	// the diagram drew, how many arrangements the page was handed once the
	// layout was reset and once an element was then dragged, whether
	// exporting the reset layout handed it the diagram (Problem is what the
	// view said when it could not), and whether the list of services is
	// offered under the diagram.
	//
	// It also reports the sheet that says what the design holds for a
	// selection, opened both ways. ClickedKey and ClickedTitle are what the
	// sheet showed after a click on an element of the diagram, and
	// ClosedByEscape whether Escape on the diagram closed it. ListKey and
	// ListTitle are what it showed when opened from the first service of
	// the list, ListKeyboardOnSheet whether the keyboard moved to the
	// sheet, and ListKeyboardReturned whether Escape on the sheet closed it
	// and gave the keyboard back to that service of the list.
	studioFrameSystem struct {
		Nodes int `json:"nodes"`
		// Narrow tells whether the viewer was narrower than 600px when it
		// first drew the view, WholeAtFirst whether every element was then
		// inside it.
		Narrow               bool   `json:"narrow"`
		WholeAtFirst         bool   `json:"whole_at_first"`
		SavedAfterReset      int    `json:"saved_after_reset"`
		SavedAfterDrag       int    `json:"saved_after_drag"`
		Exported             bool   `json:"exported"`
		Problem              string `json:"problem"`
		ListOffered          bool   `json:"list_offered"`
		ClickedKey           string `json:"clicked_key"`
		ClickedTitle         string `json:"clicked_title"`
		ClosedByEscape       bool   `json:"closed_by_escape"`
		ListKey              string `json:"list_key"`
		ListTitle            string `json:"list_title"`
		ListKeyboardOnSheet  bool   `json:"list_keyboard_on_sheet"`
		ListKeyboardReturned bool   `json:"list_keyboard_returned"`
		// OverflowY is how far the document extends past the window vertically
		// once the diagram is drawn, and ScrollY is how far the window itself
		// scrolled.
		OverflowY float64 `json:"overflow_y"`
		ScrollY   float64 `json:"scroll_y"`
	}

	// studioFrameExpectedSystem is what a fixture gives the System (C4)
	// view: the view it shows first, the number of elements that view
	// holds and their keys, and the first service of the list under the
	// diagram. The view is empty when the fixture has no model.
	studioFrameExpectedSystem struct {
		View string `json:"view"`
		// Marked tells whether the fixture's change marks an element the
		// view draws.
		Marked       bool     `json:"marked"`
		Nodes        int      `json:"nodes"`
		ElementKeys  []string `json:"element_keys"`
		FirstService struct {
			// Key names the service on the diagram; it is empty when the
			// fixture has no service.
			Key   string `json:"key"`
			Title string `json:"title"`
		} `json:"first_service"`
	}

	// studioFramePreview reports the preview of an option's changes on the
	// system's diagram. Offered tells whether the option offers "Show on
	// the diagram". Pressing it: SystemShown tells whether the System view
	// came forward, Held is how many proposals the diagram drew and Says
	// what the view said; AfterStop is how many are left after "Stop
	// showing". With Split on, HeldAfterLeaving is how many proposals a held
	// preview kept once the keyboard moved onto the option and away, Focused
	// is how many the diagram drew while the keyboard was on the option
	// after the preview was stopped, and AfterBlur how many were left once
	// it moved away; all three are -1 where Split is not offered.
	studioFramePreview struct {
		Offered          bool   `json:"offered"`
		SystemShown      bool   `json:"system_shown"`
		Held             int    `json:"held"`
		Says             string `json:"says"`
		AfterStop        int    `json:"after_stop"`
		HeldAfterLeaving int    `json:"held_after_leaving"`
		Focused          int    `json:"focused"`
		AfterBlur        int    `json:"after_blur"`
	}

	// studioFrameExpectedPreview is the option a fixture offers for the
	// preview check, "" when none, how many proposals its changes add, and
	// whether the design has a diagram to show them on.
	studioFrameExpectedPreview struct {
		Option    string `json:"option"`
		Proposals int    `json:"proposals"`
		Diagram   bool   `json:"diagram"`
	}

	// studioFrameDoc reports the Design Doc view: the file it shows first,
	// whether it draws it as a document and with how many real headings,
	// how many references are buttons, and whether it says there is no
	// document. It then reports where the view led: the flow shown after a
	// reference to a flow, what the sheet of the diagram showed and whether
	// it held the keyboard after a reference to a service, the file shown
	// after "Read in the design doc" on a method of the sheet, and the
	// source file opened from the picker with the length of its text. Fits
	// is whether the view first shown fits its pane, with nothing to
	// scroll sideways.
	studioFrameDoc struct {
		Path             string `json:"path"`
		Fits             bool   `json:"fits"`
		Document         bool   `json:"document"`
		Headings         int    `json:"headings"`
		Refs             int    `json:"refs"`
		SaysNone         bool   `json:"says_none"`
		Flow             string `json:"flow"`
		SheetKey         string `json:"sheet_key"`
		SheetHasKeyboard bool   `json:"sheet_has_keyboard"`
		MethodDoc        string `json:"method_doc"`
		SourcePath       string `json:"source_path"`
		SourceLength     int    `json:"source_length"`
	}

	// studioFrameExpectedDoc is what a fixture gives the Design Doc view:
	// the first file it can open ("" when none) and whether it is a
	// document; for that document, the number of references the server
	// lists, the first service a reference names (by its key on the diagram
	// and as written) and the title of the first flow one names; the first
	// source file; and the first method a document mentions, with the key
	// of its service and that document.
	studioFrameExpectedDoc struct {
		First         string `json:"first"`
		IsDocument    bool   `json:"is_document"`
		Refs          int    `json:"refs"`
		ServiceKey    string `json:"service_key"`
		ServiceTarget string `json:"service_target"`
		FlowTitle     string `json:"flow_title"`
		Source        string `json:"source"`
		Method        struct {
			ServiceKey string `json:"service_key"`
			Doc        string `json:"doc"`
		} `json:"method"`
	}

	// studioFrameWalk reports a walk of the flow on screen: whether it was
	// offered, the steps marked as happening at its first two moments,
	// what it says at the first, how many moments it has, whether the step
	// happening was brought into view, and whether stopping cleared the
	// marks.
	studioFrameWalk struct {
		Offered bool     `json:"offered"`
		First   []string `json:"first"`
		Second  []string `json:"second"`
		Says    string   `json:"says"`
		Moments int      `json:"moments"`
		// MovesOnOneRow tells whether Back, the moment and its slider
		// (where shown), Next and Stop sit on one row in that order, and
		// PickerAbove whether the example's picker sits on the row above
		// them (nil when the flow has one example and no picker).
		MovesOnOneRow   bool  `json:"moves_on_one_row"`
		PickerAbove     *bool `json:"picker_above"`
		HappeningInView bool  `json:"happening_in_view"`
		// ControlsInView tells whether Back, Next, Stop and the example's
		// picker are in view at the last moment, NoSideways whether the
		// view then does not scroll sideways, and LastClear whether the
		// step happening shows clear of the controls; FirstClear whether
		// the first step does once the walk is back at its first moment.
		ControlsInView bool `json:"controls_in_view"`
		NoSideways     bool `json:"no_sideways"`
		LastClear      bool `json:"last_clear"`
		FirstClear     bool `json:"first_clear"`
		Stopped        bool `json:"stopped"`
	}

	// studioFrameExpectedWalk is the first walk of a fixture's first flow:
	// the steps of its first two moments, what its first step shows, and
	// how many moments it has.
	studioFrameExpectedWalk struct {
		First   []string `json:"first"`
		Second  []string `json:"second"`
		Moments int      `json:"moments"`
		Value   string   `json:"value"`
	}

	// studioFrameKeyboard reports what using the frame without a pointer
	// did. A field is absent when the frame does not offer what it checks.
	studioFrameKeyboard struct {
		// PaneTakesFocus tells whether a view pane, which scrolls, can
		// take the keyboard.
		PaneTakesFocus *bool `json:"pane_takes_focus,omitempty"`
		// ArrowMovesStep tells whether the right arrow on the first step
		// of a flow moved the keyboard to a step that follows it.
		ArrowMovesStep *bool `json:"arrow_moves_step,omitempty"`
		// ArrowOnControlStays tells whether an arrow pressed on the
		// button inside a step left the keyboard on that button.
		ArrowOnControlStays *bool `json:"arrow_on_control_stays,omitempty"`
		// FirstStepClearOfNames tells whether the first step shows clear
		// of the names that stay at the left edge of the canvas once the
		// keyboard moves to it while it lay half under them.
		// CanvasScrolls tells whether the canvas could be scrolled to
		// put it there: a canvas that fits its pane does not scroll.
		FirstStepClearOfNames *bool `json:"first_step_clear_of_names,omitempty"`
		CanvasScrolls         *bool `json:"canvas_scrolls,omitempty"`
		// ArrowMovesTab tells whether the right arrow on a view tab
		// showed the next view and moved the keyboard to its tab.
		ArrowMovesTab *bool `json:"arrow_moves_tab,omitempty"`
		// DecisionsLinkFocusesOpenItem tells whether pressing the count
		// of decisions left moved the keyboard into the "Needs your
		// decision" panel, on the open item it shows, which is on screen;
		// DecisionsLinkPageScrollY is how far that scrolled the window.
		DecisionsLinkFocusesOpenItem *bool    `json:"decisions_link_focuses_open_item,omitempty"`
		DecisionsLinkPageScrollY     *float64 `json:"decisions_link_page_scroll_y,omitempty"`
		// RailToggleWhole tells whether the button on the rail's edge shows
		// whole across the line between the stage and the rail, with
		// nothing over it and over neither the rail's title nor its
		// agents' initials, with the rail open and collapsed.
		// RailToggleCloses and RailToggleOpens tell whether pressing it
		// collapsed the rail, then opened it, keeping the keyboard and
		// saying whether the rail is open.
		RailToggleWhole  *bool `json:"rail_toggle_whole,omitempty"`
		RailToggleCloses *bool `json:"rail_toggle_closes,omitempty"`
		RailToggleOpens  *bool `json:"rail_toggle_opens,omitempty"`
		// RailReopenKeepsFocus tells whether reopening the collapsed
		// rail from its strip left the keyboard on the button on the
		// rail's edge.
		RailReopenKeepsFocus *bool `json:"rail_reopen_keeps_focus,omitempty"`
	}

	// studioFrameSplit is how the stage divides with Split on.
	studioFrameSplit struct {
		Split         string  `json:"split"`
		Rail          string  `json:"rail"`
		Panes         int     `json:"panes"`
		NarrowestPane float64 `json:"narrowest_pane"`
		ShortestPane  float64 `json:"shortest_pane"`
		// DiagramNodes counts the elements the diagram beside the flow
		// draws once Split is on, and DiagramWhole tells whether every one
		// shows inside its viewer. OverflowY and ScrollY report whether
		// mounting the diagram grew or scrolled the root document.
		DiagramNodes int     `json:"diagram_nodes"`
		DiagramWhole bool    `json:"diagram_whole"`
		OverflowY    float64 `json:"overflow_y"`
		ScrollY      float64 `json:"scroll_y"`
		// WithRailReopened is the stage once the user reopened a rail
		// that Split had collapsed.
		WithRailReopened *studioFrameSplit `json:"with_rail_reopened,omitempty"`
	}
)

const (
	// studioFrameCaptureEnv names the folder that receives one screenshot
	// per fixture and window size, for people who review how the frame
	// looks.
	studioFrameCaptureEnv = "HIGHBAY_TEST_STUDIO_CAPTURE_DIR"

	// studioFrameSchemeEnv chooses the color scheme of the run, "light" or
	// "dark", for people who review the captures of both. Light when unset.
	studioFrameSchemeEnv = "HIGHBAY_TEST_STUDIO_COLOR_SCHEME"
)

// landsOrAgrees holds the labels of the bar's button that agree to the
// design or land its build: the actions that ask to be confirmed while a
// change asked of the Architect is not in the design yet.
var landsOrAgrees = map[string]bool{
	"Agree & Build":        true,
	"Agree without review": true,
	"Approve & Merge…":     true,
	"Merge…":               true,
}

// TestStudioFrameInARealBrowser draws the Studio frame for every lifecycle
// fixture at every supported window size and checks time, size and layout.
func TestStudioFrameInARealBrowser(t *testing.T) {
	executable := findBrowser(t)
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through its DevTools protocol")
	}
	skipWithoutNodeWebSocket(t, node)
	harness, err := filepath.Abs("../../ui/checkpoint/testing/studio_frame_harness.cjs")
	require.NoError(t, err)
	// The harness builds the test page with the page's own tools.
	if _, err := os.Stat("../../ui/checkpoint/node_modules/esbuild"); err != nil {
		missingPageTool(t, "the page's build tools are not installed: run `npm ci --prefix ui/checkpoint`")
	}

	browser := startBrowser(t, executable, t.TempDir())
	facts := driveStudioFrame(t, node, harness, studioFrameInput{
		DevTools:         browser.devtools,
		OutDir:           t.TempDir(),
		CaptureDirectory: os.Getenv(studioFrameCaptureEnv),
		ColorScheme:      os.Getenv(studioFrameSchemeEnv),
	})

	// want is, per fixture, where the frame says the work stands, how many
	// primary buttons it shows (one before agreement, on the welcome
	// screen, and for the merge still to do; none while building), and
	// whether something awaits the user's decision. The last entry is the
	// harness's own moment: a review note that needs a decision and points
	// to none.
	want := map[string]struct {
		lifecycle string
		primary   int
		decisions bool
	}{
		"1_empty_welcome":                {"welcome", 1, false},
		"2_first_frame_story":            {"first_frame", 1, true},
		"3_eval_failed_stale":            {"evaluation_failed", 1, false},
		"4_open_decisions_skeptic":       {"open_decisions", 1, true},
		"5_writing_service_specs":        {"writing_specs", 1, false},
		"6_ready_to_agree":               {"ready", 1, false},
		"7_building_slices":              {"building", 0, false},
		"8_verified_day2_diff":           {"verified", 1, false},
		"6_review_note_without_decision": {"open_decisions", 1, true},
	}
	require.Len(t, facts.Cases, 8*5+2, "eight fixtures at five window sizes, and the review note at two")
	// noticesScrolled counts the cases on one surface at a time whose
	// notices could be scrolled away, so that the check below is not empty.
	noticesScrolled := 0
	// pickersChecked counts the walks whose example's picker was checked, so
	// that the check of where it sits is not empty.
	pickersChecked := 0
	for _, c := range facts.Cases {
		t.Run(fmt.Sprintf("%s at %dx%d", c.Fixture, c.Width, c.Height), func(t *testing.T) {
			expected, known := want[c.Fixture]
			require.True(t, known, "an unexpected fixture")
			assert.Empty(t, c.Errors, "the page reported errors")
			assert.Equal(t, expected.lifecycle, c.Lifecycle)
			assert.Equal(t, expected.primary, c.PrimaryButtons, "primary buttons on screen")
			assert.Positive(t, c.MountMS, "the harness measured no drawing time for this case")
			assert.Less(t, c.ParseMS+c.MountMS, 200.0, "parsing took %.1fms and drawing %.1fms", c.ParseMS, c.MountMS)
			assert.InDelta(t, c.ViewportHeight, c.StudioHeight, 0.5, "the frame fills the window")
			assert.LessOrEqual(t, c.OverflowX, 0.0, "the page scrolls sideways")
			assert.LessOrEqual(t, c.BarOverflowX, 0.0, "the bar's content does not fit")
			assert.LessOrEqual(t, c.PrimaryCut, 0.0, "the primary button is cut")
			assert.LessOrEqual(t, c.ViewsCut, 0.0, "the view tabs are cut")

			// Without a pointer: a pane takes the keyboard, the arrows
			// move between views, and the count of decisions left leads
			// to an open item on screen.
			if expected.lifecycle != "welcome" {
				// The flow is one list of steps, drawn as a canvas where
				// the pane has 600px for it, with no step over another.
				assert.Equal(t, c.ExpectedSteps, c.FlowSteps, "steps in the list")
				if c.Width >= 600 {
					assert.Equal(t, "true", c.FlowDrawn, "the flow is not drawn as a canvas")
				} else {
					assert.Equal(t, "false", c.FlowDrawn, "the flow is drawn as a canvas on a phone")
				}
				assert.Zero(t, c.OverlappingSteps, "steps drawn over each other")
				assert.Empty(t, c.CuesCut, "steps whose calls and events are cut short on the canvas")
				// With one surface at a time, the notices scroll away with
				// the view rather than stay over it.
				if c.Surfaces != "all" && c.NoticesScroll != nil {
					noticesScrolled++
					assert.True(t, *c.NoticesScroll, "the notices stay over the view on one surface at a time")
				}
				// The flow comes first. Beside the rail, the canvas starts
				// under the flow's head, and the panel of what awaits the
				// user keeps its title in the window under the flow. The
				// verified day-2 fixture's build banner above the views
				// (about 150px, outside the Flows view) puts its canvas
				// further from the top of the stage. With one surface at a
				// time, the line that leads to the panel is in the first
				// window whenever something awaits the user.
				if c.Width >= 1080 && c.ExpectedSteps > 0 {
					assert.Equal(t, "docked", c.FlowsLayout, "the Flows view's layout beside the rail")
					if assert.NotNil(t, c.CanvasBelowPane, "no canvas") {
						assert.LessOrEqual(t, *c.CanvasBelowPane, 140.0, "the canvas starts far below the top of the Flows pane")
					}
					if c.Fixture != "8_verified_day2_diff" && assert.NotNil(t, c.CanvasBelowStage, "no canvas") {
						assert.LessOrEqual(t, *c.CanvasBelowStage, 220.0, "the canvas starts far below the top of the stage")
					}
					if assert.NotNil(t, c.PanelHeadInWindow, "no panel of what awaits the user") {
						assert.True(t, *c.PanelHeadInWindow, "the title of the panel of what awaits the user is out of the window")
					}
				}
				if c.Width < 1080 && expected.decisions && assert.NotNil(t, c.JumpInWindow, "no line leads to the panel") {
					assert.True(t, *c.JumpInWindow, "the line that leads to the panel is out of the first window")
				}
				// The Tab key stops on one step; the arrows move from there.
				if c.ExpectedSteps > 0 {
					assert.Equal(t, 1, c.StepTabStops, "steps the Tab key stops on")
				}
				if c.ExpectedSteps > 1 && assert.NotNil(t, c.Keyboard.ArrowMovesStep) {
					assert.True(t, *c.Keyboard.ArrowMovesStep, "the right arrow does not move along the flow")
				}
				if c.ExpectedSteps > 0 && assert.NotNil(t, c.Keyboard.ArrowOnControlStays) {
					assert.True(t, *c.Keyboard.ArrowOnControlStays, "an arrow on a step's button moves the keyboard away")
				}
				// On the canvas every mark of a step shows whole, and a
				// step the keyboard comes back to is not under the names
				// at the left edge.
				if c.FlowDrawn == "true" && c.ExpectedSteps > 1 {
					assert.Positive(t, c.Marks, "the fixture's steps carry no mark to check")
					assert.Empty(t, c.CutMarks, "marks cut on the canvas")
					if assert.NotNil(t, c.Keyboard.FirstStepClearOfNames) && assert.NotNil(t, c.Keyboard.CanvasScrolls) {
						assert.True(t, *c.Keyboard.CanvasScrolls, "the canvas of the fixture's flow fits its pane: nothing to check")
						assert.True(t, *c.Keyboard.FirstStepClearOfNames, "the first step shows under the names at the left")
					}
				}
				// A decision that awaits the user is answered in place: the
				// button waits for a choice, the page is handed the option
				// chosen, and the decision says the answer is on its way.
				if c.ExpectedAnswer != "" {
					assert.True(t, c.Answer.Offered, "the open decision offers no answer")
					assert.True(t, c.Answer.WaitedForChoice, "Answer can be pressed before a choice")
					assert.Equal(t, c.ExpectedAnswer, c.Answer.Action, "what the page was handed")
					assert.Contains(t, c.Answer.Says, "Sending your answer")
					assert.True(t, c.Answer.FormHiddenWhileSending, "the form stays while the answer is sent")
					// Refused, the decision says why, keeps the choice and
					// lets the user press again; taken, it says neither.
					assert.Contains(t, c.Answer.SaysRefusal, "the design moved on")
					assert.True(t, c.Answer.KeepsChoiceAfterRefusal, "a refused answer loses the choice or locks the form")
					assert.Equal(t, 2, c.Answer.AnswersHanded, "answers handed to the page")
					assert.False(t, c.Answer.StillSending, "the decision still says it is sending")
					assert.True(t, c.Answer.RefusalCleared, "the refusal stays once the answer is taken")
					// Taken, the panel moves on; with nothing else open it
					// shows its list, the keyboard on the answered row.
					assert.Empty(t, c.Answer.AfterAnswer, "the panel stays on the answered decision")
					assert.Equal(t, c.ExpectedAnswerItem, c.Answer.KeyboardAfterAnswer, "where the keyboard is once the answer is taken")
				} else {
					assert.False(t, c.Answer.Offered, "an answer is offered where no decision is open")
				}
				// A step offers to change it: the panel takes the keyboard,
				// the page is handed the instruction for the Architect, the
				// step says it awaits the Architect, and the keyboard
				// comes back to it.
				if c.ExpectedGesture != "" {
					assert.True(t, c.Gesture.Offered, "the step offers no change")
					assert.True(t, c.Gesture.PanelTakesKeyboard, "the change panel does not take the keyboard")
					assert.True(t, c.Gesture.StartsFromCurrentWording, "rewording starts from an empty field")
					assert.Equal(t, c.ExpectedGesture, c.Gesture.Action, "what the page was handed")
					assert.True(t, c.Gesture.SaysPending, "the step does not say it awaits the Architect")
					assert.True(t, c.Gesture.PanelClosed, "the change panel stays open after sending")
					assert.True(t, c.Gesture.KeyboardReturns, "the keyboard does not come back to the step")
					assert.Empty(t, c.Gesture.CutMarks, "marks cut once the step awaits the Architect")
					// Refused, the flow says why and the step no longer
					// awaits the Architect.
					assert.Contains(t, c.Gesture.SaysRefusal, "the Architect is not in the team")
					assert.False(t, c.Gesture.PendingAfterRefusal, "a refused change leaves the step awaiting the Architect")
					// While the change awaits the Architect, agreeing or
					// landing first asks the user to confirm, naming the
					// step, and goes ahead only once confirmed.
					press := c.Gesture.Press
					if c.Fixture == "6_ready_to_agree" || c.Fixture == "8_verified_day2_diff" {
						require.True(t, press.Pressable, "the bar's button cannot be pressed")
					}
					if press.Pressable && landsOrAgrees[press.Label] {
						assert.Contains(t, press.Confirm, "You asked the Architect to change 1 step", "the bar's confirmation")
						assert.True(t, press.ConfirmTakesKeyboard, "the confirmation does not take the keyboard")
						assert.Zero(t, press.WentAheadAtOnce, "the action went ahead before the user confirmed")
						assert.Equal(t, 1, press.WentAheadAfter, "the action did not go ahead once confirmed")
						assert.True(t, press.ConfirmClosed, "the confirmation stays open")
					}
				} else {
					assert.False(t, c.Gesture.Offered, "a change is offered without a step")
				}
				// The System (C4) view draws every element of the model's
				// view, hands the page each new arrangement and the
				// exported diagram, and offers the services as a list.
				// It is checked at one wide and one narrow window.
				if c.Width != 1440 && c.Width != 375 {
					assert.Nil(t, c.System)
				} else if assert.NotNil(t, c.System) && assert.NotNil(t, c.ExpectedSystem) {
					assert.Equal(t, c.ExpectedSystem.Nodes, c.System.Nodes, "elements drawn in the diagram")
					assert.LessOrEqual(t, c.System.OverflowY, 0.0, "drawing the diagram overflows the page vertically")
					assert.Zero(t, c.System.ScrollY, "drawing the diagram scrolls the window")
					// A view the change marks, or one on a narrow viewer,
					// is first shown whole.
					if c.ExpectedSystem.Nodes > 0 && (c.ExpectedSystem.Marked || c.System.Narrow) {
						assert.True(t, c.System.WholeAtFirst, "elements outside the viewer when it first drew the view")
					}
					if c.ExpectedSystem.Nodes > 0 {
						assert.Equal(t, 1, c.System.SavedAfterReset, "arrangements handed to the page by Reset layout")
						assert.Greater(t, c.System.SavedAfterDrag, c.System.SavedAfterReset,
							"dragging an element hands the page no arrangement")
						assert.True(t, c.System.Exported, "exporting hands the page no diagram: %s", c.System.Problem)
						assert.True(t, c.System.ListOffered, "the services are not offered as a list")
						// A click on an element opens the sheet on that
						// element, and Escape on the diagram closes it.
						assert.Contains(t, c.ExpectedSystem.ElementKeys, c.System.ClickedKey, "what the sheet shows after a click")
						assert.NotEmpty(t, c.System.ClickedTitle, "the sheet opened by a click has no title")
						assert.True(t, c.System.ClosedByEscape, "Escape on the diagram leaves the sheet open")
					}
					// A service of the list opens the sheet on that service
					// and moves the keyboard to it; Escape gives it back.
					if c.ExpectedSystem.Nodes > 0 && c.ExpectedSystem.FirstService.Key != "" {
						assert.Equal(t, c.ExpectedSystem.FirstService.Key, c.System.ListKey, "what the sheet shows from the list")
						assert.Equal(t, c.ExpectedSystem.FirstService.Title, c.System.ListTitle)
						assert.True(t, c.System.ListKeyboardOnSheet, "the keyboard did not move to the sheet opened from the list")
						assert.True(t, c.System.ListKeyboardReturned, "Escape on the sheet did not give the keyboard back to the list")
					}
				}
				// An option of a decision previews its changes on the
				// diagram: held by "Show on the diagram" until stopped, and
				// with Split on, while the keyboard is on the option.
				// Without a diagram, nothing is offered.
				if c.ExpectedPreview != nil && c.ExpectedPreview.Option != "" && !c.ExpectedPreview.Diagram &&
					assert.NotNil(t, c.Preview) {
					assert.False(t, c.Preview.Offered, "an option offers to show its changes without a diagram")
				}
				if c.ExpectedPreview != nil && c.ExpectedPreview.Option != "" && c.ExpectedPreview.Diagram &&
					assert.NotNil(t, c.Preview) {
					want, got := c.ExpectedPreview, c.Preview
					assert.True(t, got.Offered, "the option does not offer to show its changes")
					assert.True(t, got.SystemShown, "showing an option on the diagram does not show the diagram")
					assert.GreaterOrEqual(t, got.Held, max(1, want.Proposals), "proposals drawn for the option")
					assert.Contains(t, got.Says, want.Option, "the view does not say which option it shows")
					assert.Zero(t, got.AfterStop, "proposals left after Stop showing")
					if c.HasSplit {
						assert.GreaterOrEqual(t, got.HeldAfterLeaving, max(1, want.Proposals), "a held preview cleared when the keyboard left the option")
						assert.GreaterOrEqual(t, got.Focused, max(1, want.Proposals), "proposals drawn while the keyboard is on the option")
						assert.Zero(t, got.AfterBlur, "proposals left once the keyboard leaves the option")
					}
				}
				// The Design Doc view opens on the first document, drawn
				// with headings and with its references as buttons. A
				// reference to a flow shows the flow; one to a service
				// opens its sheet on the diagram with the keyboard on it;
				// a method of the sheet leads back to the document that
				// mentions it; a source file opens with its text.
				if c.Width != 1440 && c.Width != 375 {
					assert.Nil(t, c.Doc)
				} else if assert.NotNil(t, c.Doc) && assert.NotNil(t, c.ExpectedDoc) {
					want, got := c.ExpectedDoc, c.Doc
					assert.Equal(t, want.First, got.Path, "the file shown first")
					assert.Equal(t, want.First == "", got.SaysNone, "saying there is no document")
					assert.True(t, got.Fits, "the Design Doc runs past the side of its pane")
					if want.IsDocument {
						assert.True(t, got.Document, "the document is not drawn as one")
						assert.Positive(t, got.Headings, "the document has no real heading")
					}
					if want.FlowTitle != "" {
						assert.Positive(t, got.Refs, "no reference is a button")
						assert.Contains(t, got.Flow, want.FlowTitle, "the flow a reference leads to")
					}
					if want.ServiceKey != "" {
						assert.Equal(t, want.ServiceKey, got.SheetKey, "the service a reference leads to")
						assert.True(t, got.SheetHasKeyboard, "the sheet opened from a document does not take the keyboard")
					}
					if want.Method.Doc != "" {
						assert.Equal(t, want.Method.Doc, got.MethodDoc, "the document a method of the sheet leads to")
					}
					if want.Source != "" {
						assert.Equal(t, want.Source, got.SourcePath, "the source file opened")
						assert.Positive(t, got.SourceLength, "the source file shows no text")
					}
				}
				// Stepping through marks the steps of each moment as the
				// fixture records them, says what the first one shows,
				// keeps the step happening in view, and clears on stop.
				if c.ExpectedWalk.Moments > 0 {
					assert.True(t, c.Walk.Offered, "Step through is not offered")
					assert.Equal(t, c.ExpectedWalk.Moments, c.Walk.Moments, "moments of the walk")
					assert.ElementsMatch(t, c.ExpectedWalk.First, c.Walk.First, "steps happening at the first moment")
					assert.ElementsMatch(t, c.ExpectedWalk.Second, c.Walk.Second, "steps happening at the second moment")
					// Every recorded walk starts on an example, whose first
					// step shows what is sent in.
					assert.NotEmpty(t, c.ExpectedWalk.Value, "the walk's first step shows nothing to check")
					assert.Contains(t, c.Walk.Says, c.ExpectedWalk.Value, "what the first step shows")
					// Back, the moment, Next and Stop share one row; the
					// example's picker has the row above them.
					assert.True(t, c.Walk.MovesOnOneRow, "Back, the moment, Next and Stop are not on one row in that order")
					if c.Walk.PickerAbove != nil {
						pickersChecked++
						assert.True(t, *c.Walk.PickerAbove, "the example's picker is not on the row above the walk's moves")
					}
					assert.True(t, c.Walk.HappeningInView, "the step happening is out of view")
					assert.True(t, c.Walk.ControlsInView, "Next and Back out of view at the walk's last moment")
					assert.True(t, c.Walk.LastClear, "the step happening at the last moment is out of view or under the controls")
					assert.True(t, c.Walk.NoSideways, "the view scrolls sideways while walking")
					assert.True(t, c.Walk.FirstClear, "the first step, walked back to, is out of view or under the controls")
					assert.True(t, c.Walk.Stopped, "stopping leaves steps marked")
				} else {
					assert.False(t, c.Walk.Offered, "Step through is offered without a walk")
				}
				if assert.NotNil(t, c.Keyboard.PaneTakesFocus) {
					assert.True(t, *c.Keyboard.PaneTakesFocus, "a view pane cannot take the keyboard")
				}
				if assert.NotNil(t, c.Keyboard.ArrowMovesTab) {
					assert.True(t, *c.Keyboard.ArrowMovesTab, "the right arrow does not move to the next view")
				}
			}
			if expected.decisions {
				if assert.NotNil(t, c.Keyboard.DecisionsLinkFocusesOpenItem, "no count of decisions left is offered") {
					assert.True(t, *c.Keyboard.DecisionsLinkFocusesOpenItem,
						"the count of decisions left does not lead, in the panel, to an open item on screen")
				}
				if assert.NotNil(t, c.Keyboard.DecisionsLinkPageScrollY) {
					assert.Zero(t, *c.Keyboard.DecisionsLinkPageScrollY,
						"the count of decisions left scrolls the window instead of the pane")
				}
			} else {
				assert.Nil(t, c.Keyboard.DecisionsLinkFocusesOpenItem, "a count of decisions left is offered")
			}

			if c.Width < 1080 {
				assert.Equal(t, "single", c.Surfaces)
				assert.False(t, c.HasSplit, "Split is offered where one surface shows at a time")
				return
			}
			assert.Equal(t, "all", c.Surfaces)
			assert.InDelta(t, 48, c.BarHeight, 0.5, "the bar is 48px high")
			// The button on the rail's edge hides the rail to its strip and
			// shows it again, keeping the keyboard, and shows whole either
			// way; the strip opens the rail with the keyboard on it.
			if assert.NotNil(t, c.Keyboard.RailToggleWhole, "no button on the rail's edge") {
				assert.True(t, *c.Keyboard.RailToggleWhole, "the button on the rail's edge is cut, covered or covers the rail")
			}
			if assert.NotNil(t, c.Keyboard.RailToggleCloses) {
				assert.True(t, *c.Keyboard.RailToggleCloses, "the button on the rail's edge does not collapse the rail and keep the keyboard")
			}
			if assert.NotNil(t, c.Keyboard.RailToggleOpens) {
				assert.True(t, *c.Keyboard.RailToggleOpens, "the button on the rail's edge does not open the rail and keep the keyboard")
			}
			if assert.NotNil(t, c.Keyboard.RailReopenKeepsFocus) {
				assert.True(t, *c.Keyboard.RailReopenKeepsFocus, "reopening the rail from its strip drops the keyboard")
			}
			if c.Lifecycle == "welcome" {
				assert.False(t, c.HasSplit, "Split is offered before there is a design")
				return
			}
			require.NotNil(t, c.AfterSplit, "Split is not offered")
			// Split shows two views side by side, 600px each or more. The
			// rail takes 31% of the window up to 520px, so only the 1720px
			// window has room with the rail open; narrower ones collapse
			// the rail, and stack the views if the user reopens it.
			assert.Equal(t, 2, c.AfterSplit.Panes)
			assert.Equal(t, "side", c.AfterSplit.Split)
			assert.GreaterOrEqual(t, c.AfterSplit.NarrowestPane, 600.0, "each view side by side")
			assert.LessOrEqual(t, c.AfterSplit.OverflowY, 0.0, "Split overflows the page vertically")
			assert.Zero(t, c.AfterSplit.ScrollY, "Split scrolls the window")
			// Beside the flow, the diagram is an overview: shown whole.
			if c.AfterSplit.DiagramNodes > 0 {
				assert.True(t, c.AfterSplit.DiagramWhole, "the diagram beside the flow is not shown whole")
			}
			if c.Width >= 1720 {
				assert.Equal(t, "open", c.AfterSplit.Rail)
				assert.Nil(t, c.AfterSplit.WithRailReopened)
				return
			}
			assert.Equal(t, "collapsed", c.AfterSplit.Rail)
			if assert.NotNil(t, c.AfterSplit.WithRailReopened, "the rail was not reopened") {
				assert.Equal(t, "stacked", c.AfterSplit.WithRailReopened.Split)
				assert.Greater(t, c.AfterSplit.WithRailReopened.ShortestPane, 100.0, "each stacked view")
			}
		})
	}

	assert.Positive(t, noticesScrolled, "no case on one surface at a time had notices to scroll away")
	assert.Positive(t, pickersChecked, "no walk offered an example's picker to check")

	// The stage keeps what the user started in a view while they visit
	// another, and passes the walk, the preview and the repository's
	// arrangement between them.
	t.Run("what the stage keeps and passes between views", func(t *testing.T) {
		checkStudioFrameStage(t, facts.Stage)
	})

	// An agreed change that nothing builds, or whose build cannot go on by
	// itself, offers what gets its build going.
	t.Run("what gets an agreed change's build going", func(t *testing.T) {
		checkStudioFrameBuilds(t, facts.Builds)
	})

	// The Change Card's own words open from the bar's change switcher, and
	// its questions of the earlier format keep the change from being
	// agreed, saying why above the design.
	t.Run("the Change Card's details and questions", func(t *testing.T) {
		checkStudioFrameCard(t, facts.Card)
	})

	// Work starts from the welcome stage and the Changes drawer, and a
	// refused request keeps what the user wrote.
	t.Run("how work starts", func(t *testing.T) {
		checkStudioFrameStart(t, facts.Start)
	})

	// The evidence sheet shows any run of the change, keeps approving bound
	// to the passed one, and reads the evidence again on request.
	t.Run("the runs of the evidence sheet", func(t *testing.T) {
		checkStudioFrameEvidence(t, facts.Evidence)
	})

	// What the user writes reaches the Architect or is kept, and the page
	// warns before leaving while it is not sent.
	t.Run("words the user writes", func(t *testing.T) {
		checkStudioFrameDrafts(t, facts.Drafts)
	})

	// The page mounts each snapshot of the server over the last one: what
	// the frame remembers must hold against a design that changed.
	t.Run("a design that changes under the frame", func(t *testing.T) {
		changes := facts.Changes
		assert.Empty(t, changes.Errors, "the page reported errors")

		// A walk at its fourth moment stands at the last moment of an
		// example that got shorter, and ends when the flow has none left.
		require.GreaterOrEqual(t, changes.WalkMoments, 4, "the fixture's walk is too short to stand at its fourth moment")
		assert.Equal(t, fmt.Sprintf("Moment 4 of %d", changes.WalkMoments), changes.WalkBefore.Position)
		assert.Equal(t, "Moment 2 of 2", changes.WalkShorter.Position)
		assert.True(t, changes.WalkShorter.NextDisabled, "Next goes past the end of the shorter walk")
		assert.Equal(t, changes.WalkShorterExpectedNow, changes.WalkShorter.Now, "steps happening at the last moment")
		assert.True(t, changes.WalkWithoutExample.SaysNone, "the flow does not say it has no example left")
		assert.Zero(t, changes.WalkWithoutExample.WalkedSteps, "steps still marked by a walk that ended")

		// The Tab key keeps one step to stop on.
		assert.Equal(t, 1, changes.TabStopsAfterDelete, "tab stops once the step the keyboard was on is deleted")
		assert.Equal(t, 1, changes.TabStopsAfterGain, "tab stops once a flow without steps gains its steps")

		// The count of decisions left leads to the open decision in the
		// panel, with its flow shown, in whichever flow it is.
		assert.NotContains(t, changes.FlowBeforeDecisions, "Second flow")
		assert.Contains(t, changes.AfterDecisions.Flow, "Second flow", "the flow of the open decision is not shown")
		assert.True(t, changes.AfterDecisions.OnOpenDecision, "the keyboard is not on the open decision")

		// A decision shows the answer the server holds. Not confirmed yet,
		// its form starts from that answer.
		assert.Equal(t, changes.DraftAnswer.Expected, changes.DraftAnswer.Held)
		assert.Equal(t, changes.DraftAnswer.Expected, changes.DraftAnswer.Checked, "the option the form starts from")
		assert.True(t, changes.DraftAnswer.Form, "an answer not confirmed yet cannot be changed")

		// Replaced by an edit to the design, the server wants the answer
		// again: the decision counts as open, offers its form on the old
		// answer, and takes it as it stands. It names the edit in plain
		// words.
		edited := changes.AnswerReplacedByEdit
		assert.True(t, edited.Open, "a replaced answer that must be given again does not count as open")
		assert.True(t, edited.DecisionsLeft, "the bar counts no decision left")
		assert.True(t, edited.Form, "a replaced answer cannot be given again")
		assert.Equal(t, edited.Expected, edited.Checked, "the option the form starts from")
		assert.True(t, edited.CanAnswer, "the old answer cannot be confirmed as it stands")
		assert.Contains(t, edited.Says, "a later edit to the design")
		assert.NotContains(t, edited.Says, "intervening_edit")

		// Replaced by a later decision that is confirmed, the decision is
		// settled: it shows its answer and what replaced it, and nothing
		// awaits the user.
		settled := changes.AnswerReplacedByDecision
		assert.False(t, settled.Open, "a decision replaced by a settled one counts as open")
		assert.False(t, settled.DecisionsLeft, "the bar still counts a decision left")
		assert.False(t, settled.Form, "a settled decision shows its form unasked")
		assert.Equal(t, settled.Expected, settled.SettledAnswer)
		assert.Contains(t, settled.Says, "How old may a canary be to roll back by itself?")
	})
}

// driveStudioFrame runs the harness on input and returns what it observed.
func driveStudioFrame(t *testing.T, node, harness string, input studioFrameInput) studioFrameFacts {
	t.Helper()
	raw, err := json.Marshal(input)
	require.NoError(t, err)
	inputPath := filepath.Join(t.TempDir(), "input.json")
	require.NoError(t, os.WriteFile(inputPath, raw, 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, harness, inputPath)
	cmd.Env = append(os.Environ(), "CI=true")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, "the Studio frame harness failed:\n%s\nobserved so far: %s", stderr.String(), out)
	var facts studioFrameFacts
	decoder := json.NewDecoder(bytes.NewReader(out))
	decoder.DisallowUnknownFields()
	require.NoError(t, decoder.Decode(&facts), "the Studio frame harness's observations: %s", out)
	return facts
}
