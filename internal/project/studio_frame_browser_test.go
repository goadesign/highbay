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
	"strings"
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
	}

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
	// the Workstreams drawer listed and handed to the page; and what failed
	// on the page.
	studioFrameStage struct {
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
		Released   int  `json:"released"`
		Unshowable bool `json:"unshowable"`
		Drawer     struct {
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
			Handed            []string `json:"handed"`
		} `json:"evidence"`
		Revision struct {
			InForce       []string `json:"in_force"`
			Blocked       []string `json:"blocked"`
			BlockedHanded int      `json:"blocked_handed"`
			Reviewing     []string `json:"reviewing"`
			Handed        []string `json:"handed"`
		} `json:"revision"`
		Checks struct {
			Settled struct {
				Awaiting    int    `json:"awaiting"`
				Dismissable int    `json:"dismissable"`
				State       string `json:"state"`
			} `json:"settled"`
			StartsClosed     bool     `json:"starts_closed"`
			Listed           int      `json:"listed"`
			ExpectedListed   int      `json:"expected_listed"`
			Awaiting         int      `json:"awaiting"`
			ExpectedAwaiting int      `json:"expected_awaiting"`
			Handed           []string `json:"handed"`
			ExpectedHanded   []string `json:"expected_handed"`
		} `json:"checks"`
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
		// against the contract and drawing the frame.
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
		// Errors lists what failed on the page.
		Errors []string `json:"errors"`
		// Keyboard is where the keyboard ended up when the frame was used
		// without a pointer.
		Keyboard studioFrameKeyboard `json:"keyboard"`
		// Answer is what answering the first open decision did, and
		// ExpectedAnswer what the page should have been handed ("" when
		// no decision awaits the user).
		Answer         studioFrameAnswer `json:"answer"`
		ExpectedAnswer string            `json:"expected_answer"`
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

	// studioFrameAnswer reports answering a decision while the page keeps
	// the answer, then refuses it, then takes it at the second press:
	// whether a decision was offered, whether the Answer button waited for
	// a choice, what the page was handed, what the decision says while the
	// answer is sent and whether its form is hidden meanwhile, what it says
	// once refused and whether it kept the choice and lets the user press
	// again, how many answers the page was handed in all, and whether the
	// decision still says it is sending, or still shows the refusal, once
	// the page took the answer.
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
		Nodes                int    `json:"nodes"`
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
	}

	// studioFrameExpectedSystem is what a fixture gives the System (C4)
	// view: the view it shows first, the number of elements that view
	// holds and their keys, and the first service of the list under the
	// diagram. The view is empty when the fixture has no model.
	studioFrameExpectedSystem struct {
		View         string   `json:"view"`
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
	// source file opened from the picker with the length of its text.
	studioFrameDoc struct {
		Path             string `json:"path"`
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
		Offered         bool     `json:"offered"`
		First           []string `json:"first"`
		Second          []string `json:"second"`
		Says            string   `json:"says"`
		Moments         int      `json:"moments"`
		HappeningInView bool     `json:"happening_in_view"`
		Stopped         bool     `json:"stopped"`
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
		// of decisions left moved the keyboard to an open item on screen.
		DecisionsLinkFocusesOpenItem *bool `json:"decisions_link_focuses_open_item,omitempty"`
		// RailReopenKeepsFocus tells whether reopening the collapsed
		// rail from its strip left the keyboard on the Team pill.
		RailReopenKeepsFocus *bool `json:"rail_reopen_keeps_focus,omitempty"`
	}

	// studioFrameSplit is how the stage divides with Split on.
	studioFrameSplit struct {
		Split         string  `json:"split"`
		Rail          string  `json:"rail"`
		Panes         int     `json:"panes"`
		NarrowestPane float64 `json:"narrowest_pane"`
		ShortestPane  float64 `json:"shortest_pane"`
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
	for _, c := range facts.Cases {
		t.Run(fmt.Sprintf("%s at %dx%d", c.Fixture, c.Width, c.Height), func(t *testing.T) {
			expected, known := want[c.Fixture]
			require.True(t, known, "an unexpected fixture")
			assert.Empty(t, c.Errors, "the page reported errors")
			assert.Equal(t, expected.lifecycle, c.Lifecycle)
			assert.Equal(t, expected.primary, c.PrimaryButtons, "primary buttons on screen")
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
					assert.True(t, c.Walk.HappeningInView, "the step happening is out of view")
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
						"the count of decisions left does not lead to an open item on screen")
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
			if assert.NotNil(t, c.Keyboard.RailReopenKeepsFocus) {
				assert.True(t, *c.Keyboard.RailReopenKeepsFocus, "reopening the rail drops the keyboard")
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

	// The stage keeps what the user started in a view while they visit
	// another, and passes the walk, the preview and the repository's
	// arrangement between them.
	t.Run("what the stage keeps and passes between views", func(t *testing.T) {
		stage := facts.Stage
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
		assert.False(t, stage.Unshowable, "an option that draws nothing offers to show it on the diagram")
		// The Workstreams drawer lists each change once in its group and hands
		// the page the queue in its new order, the pause, and the build to
		// stop, named by when it started.
		assert.True(t, stage.Drawer.TookKeyboard, "the Workstreams drawer does not take the keyboard")
		assert.Equal(t, map[string]int{
			"Being built":                1,
			"Queued to build":            2,
			"Waiting for your agreement": 1,
			"Agreed":                     1,
		}, stage.Drawer.Groups)
		assert.Equal(t, []string{
			"queue:chg-pager-escalation,chg-runbook-links",
			"paused:true",
			"drop:chg-incidents:2026-11-29T22:00:00Z",
		}, stage.Drawer.Handed)
		assert.True(t, stage.Drawer.Closed, "Escape leaves the Workstreams drawer open")
		assert.True(t, stage.Drawer.KeyboardBack, "the keyboard does not go back to the Workstreams button")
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
		assert.Equal(t, []string{land("merge", "d"), land("approve-merge", "d")}, stage.Evidence.Handed)
		// A revision proposed while the change is built is reviewed or
		// declined from the revision in force, and adopted, declined or left
		// from the proposal.
		proposed := strings.Repeat("9", 64)
		inForce := strings.Repeat("3", 64)
		assert.Equal(t, []string{"Review the revision", "Decline it"}, stage.Revision.InForce)
		assert.Equal(t, []string{"Adopt it (disabled)", "Decline it", "Back to the build"}, stage.Revision.Blocked)
		assert.Zero(t, stage.Revision.BlockedHanded, "Adopt hands the page a proposal that cannot be agreed")
		assert.Equal(t, []string{"Adopt it", "Decline it", "Back to the build"}, stage.Revision.Reviewing)
		assert.Equal(t, []string{
			"review:" + proposed,
			"decline:" + proposed,
			"adopt:" + proposed,
			"review:" + inForce,
		}, stage.Revision.Handed)
		// A review note a decision settles neither waits for the user nor
		// offers a dismissal, and names its decision.
		assert.Zero(t, stage.Checks.Settled.Awaiting, "a settled review note waits for the user")
		assert.Zero(t, stage.Checks.Settled.Dismissable, "a settled review note can be dismissed")
		assert.Contains(t, stage.Checks.Settled.State, "Settled by the decision: ")
		// The Checks drawer starts closed, lists every check, marks the note
		// that waits for the user, and hands the page its dismissal.
		assert.True(t, stage.Checks.StartsClosed, "the Checks drawer starts open")
		assert.Equal(t, stage.Checks.ExpectedListed, stage.Checks.Listed, "checks listed")
		require.Positive(t, stage.Checks.ExpectedAwaiting, "the fixture has no review note waiting for the user")
		assert.Equal(t, stage.Checks.ExpectedAwaiting, stage.Checks.Awaiting, "review notes waiting for the user")
		assert.Equal(t, stage.Checks.ExpectedHanded, stage.Checks.Handed, "dismissals handed to the page")
		// The Try Live drawer asks the Builder to start a target when none
		// runs; with one running it lists its services and hands the page a
		// stop, a prompt draft for one service and another model.
		assert.Contains(t, stage.Live.Banner, "1 of 1 service built and checked")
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

		// The count of decisions left leads to the open decision, in
		// whichever flow it is.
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
