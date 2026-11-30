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
		FlowDrawn        string `json:"flow_drawn"`
		FlowSteps        int    `json:"flow_steps"`
		ExpectedSteps    int    `json:"expected_steps"`
		OverlappingSteps int    `json:"overlapping_steps"`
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
		// Walk is what "Step through" did, and ExpectedWalk what the
		// fixture's first walk holds.
		Walk         studioFrameWalk         `json:"walk"`
		ExpectedWalk studioFrameExpectedWalk `json:"expected_walk"`
		// AfterSplit is the stage once Split was pressed, when offered.
		AfterSplit *studioFrameSplit `json:"after_split,omitempty"`
	}

	// studioFrameAnswer reports answering a decision: whether one was
	// offered, whether the Answer button waited for a choice, what the page
	// was handed, and what the decision then says.
	studioFrameAnswer struct {
		Offered         bool   `json:"offered"`
		WaitedForChoice bool   `json:"waited_for_choice"`
		Action          string `json:"action"`
		Says            string `json:"says"`
	}

	// studioFrameGesture reports a change asked on a step: whether it was
	// offered, whether the panel took the keyboard and started from the
	// step's wording, what the page was handed, whether the step then says
	// it awaits the Architect, and whether the panel closed and the
	// keyboard came back to the step.
	studioFrameGesture struct {
		Offered                  bool   `json:"offered"`
		PanelTakesKeyboard       bool   `json:"panel_takes_keyboard"`
		StartsFromCurrentWording bool   `json:"starts_from_current_wording"`
		Action                   string `json:"action"`
		SaysPending              bool   `json:"says_pending"`
		KeyboardReturns          bool   `json:"keyboard_returns"`
		PanelClosed              bool   `json:"panel_closed"`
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
				if c.ExpectedSteps > 1 && assert.NotNil(t, c.Keyboard.ArrowMovesStep) {
					assert.True(t, *c.Keyboard.ArrowMovesStep, "the right arrow does not move along the flow")
				}
				// A decision that awaits the user is answered in place: the
				// button waits for a choice, the page is handed the option
				// chosen, and the decision says the answer is on its way.
				if c.ExpectedAnswer != "" {
					assert.True(t, c.Answer.Offered, "the open decision offers no answer")
					assert.True(t, c.Answer.WaitedForChoice, "Answer can be pressed before a choice")
					assert.Equal(t, c.ExpectedAnswer, c.Answer.Action, "what the page was handed")
					assert.Contains(t, c.Answer.Says, "Sending your answer")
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
				// Stepping through marks the steps of each moment as the
				// fixture records them, says what the first one shows,
				// keeps the step happening in view, and clears on stop.
				if c.ExpectedWalk.Moments > 0 {
					assert.True(t, c.Walk.Offered, "Step through is not offered")
					assert.Equal(t, c.ExpectedWalk.Moments, c.Walk.Moments, "moments of the walk")
					assert.ElementsMatch(t, c.ExpectedWalk.First, c.Walk.First, "steps happening at the first moment")
					assert.ElementsMatch(t, c.ExpectedWalk.Second, c.Walk.Second, "steps happening at the second moment")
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
