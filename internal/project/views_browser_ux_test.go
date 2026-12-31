//go:build browser && (darwin || linux)

// This file runs Highbay's scripted zero-LLM UX scenarios against the real
// project server, control plane, design evaluator, and embedded /views bundle in
// Chromium. It enforces scenario completion, real live-update rendering (via
// wait_for_changes digest synchronization), zero CSP/console/exception errors,
// zero horizontal overflow across desktop and phone, preserved focus and unsent
// drafts across live updates, layout stability, Build checklist continuity, and
// Design Studio reading invariants in regular CI.
package project_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/testbrowser"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/internal/uxplayer"
)

type (
	// uxHarnessInput configures one ui/testing/ux_scenario_harness.cjs run.
	uxHarnessInput struct {
		DevTools         string       `json:"devtools"`
		Origin           string       `json:"origin"`
		Scenarios        []string     `json:"scenarios"`
		CaptureDirectory string       `json:"capture_directory,omitempty"`
		Viewports        []uxViewport `json:"viewports,omitempty"`
		Themes           []string     `json:"themes,omitempty"`
	}

	// uxViewport names one Chromium viewport measured by the UX scenario harness.
	uxViewport struct {
		Name   string `json:"name"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
		Mobile bool   `json:"mobile"`
	}

	// uxHarnessReport mirrors the JSON report written by ux_scenario_harness.cjs.
	uxHarnessReport struct {
		Browser struct {
			Product   string `json:"product"`
			Protocol  string `json:"protocol"`
			UserAgent string `json:"user_agent"`
		} `json:"browser"`
		Scenarios []uxScenarioReport `json:"scenarios"`
	}

	// uxScenarioReport captures one scripted scenario's steps, interactions, and metrics.
	uxScenarioReport struct {
		Scenario           string                         `json:"scenario"`
		Origin             string                         `json:"origin"`
		TotalSteps         int                            `json:"total_steps"`
		WorkspaceSetupMS   int64                          `json:"workspace_setup_ms"`
		JourneyMS          int64                          `json:"journey_ms"`
		WakeLog            []uxWakeObservation            `json:"wake_log"`
		DismissCheck       *uxDismissCheck                `json:"dismiss_check,omitempty"`
		PhoneDraftCheck    *uxPhoneDraftCheck             `json:"phone_draft_check,omitempty"`
		HideCheck          *uxHideCheck                   `json:"hide_check,omitempty"`
		QueueScaleCheck    *uxQueueScaleCheck             `json:"queue_scale_check,omitempty"`
		ReplyAction        *uxReplyAction                 `json:"reply_action,omitempty"`
		ReplacementReply   *uxReplyAction                 `json:"replacement_reply,omitempty"`
		LookalikeSender    string                         `json:"lookalike_sender,omitempty"`
		FailedDesignChecks map[string]uxFailedDesignCheck `json:"failed_design_checks,omitempty"`
		DraftPreservation  *uxDraftPreservation           `json:"draft_preservation,omitempty"`
		ValidateAction     *uxValidateAction              `json:"validate_action,omitempty"`
		Steps              []uxStepReport                 `json:"steps"`
		DesignTabs         []uxTabReport                  `json:"design_tabs"`
		ConsoleErrors      []string                       `json:"console_errors"`
		Exceptions         []string                       `json:"exceptions"`
		CSPViolations      []json.RawMessage              `json:"csp_violations"`
	}

	// uxDismissCheck records the browser verification of Option 1 Arrival Toast,
	// real hover-pause & auto-tuck timing, phone bottom-edge geometry, anchored
	// Needs you Tray, Read message channel jump, silent server-owned Dismiss
	// (zero Chorus posts / zero wakes, calm empty tray), and reload persistence.
	uxDismissCheck struct {
		ToastAppeared               bool     `json:"toast_appeared"`
		ToastFormattedBold          bool     `json:"toast_formatted_bold"`
		ToastHasRawAsterisks        bool     `json:"toast_has_raw_asterisks"`
		HoverPausedPast7s           bool     `json:"hover_paused_past_7s"`
		AutoTuckedAfterLeave        bool     `json:"auto_tucked_after_leave"`
		AutoTuckKeptInNeedsYou      bool     `json:"auto_tuck_kept_in_needs_you"`
		AutoTuckWakeDelta           int      `json:"auto_tuck_wake_delta"`
		AutoTuckSentDelta           int      `json:"auto_tuck_sent_delta"`
		PhoneToastAtBottom          bool     `json:"phone_toast_at_bottom"`
		PhoneToastNoHeadingOverlap  bool     `json:"phone_toast_no_heading_overlap"`
		TrayOpened                  bool     `json:"tray_opened"`
		CenterStageIntact           bool     `json:"center_stage_intact"`
		TrayFormattedBold           bool     `json:"tray_formatted_bold"`
		TrayHasRawAsterisks         bool     `json:"tray_has_raw_asterisks"`
		NoShowFullMessage           bool     `json:"no_show_full_message"`
		ReadMessageOpenedChannel    bool     `json:"read_message_opened_channel"`
		ReadMessageWakeDelta        int      `json:"read_message_wake_delta"`
		ReadMessageSentDelta        int      `json:"read_message_sent_delta"`
		TrayAllCaughtUp             bool     `json:"tray_all_caught_up"`
		EmptyTrayNoRedundantSubcopy bool     `json:"empty_tray_no_redundant_subtitle"`
		NeedsYouCleared             bool     `json:"needs_you_cleared"`
		WakeDelta                   int      `json:"wake_delta"`
		SentMessageDelta            int      `json:"sent_message_delta"`
		PersistedAfterReload        bool     `json:"persisted_after_reload"`
		PhoneSEOverflowPx           int      `json:"phone_se_overflow_px"`
		Captures                    []string `json:"captures"`
	}

	// uxPhoneDraftCheck verifies ArrivalToast suppression during focused phone
	// drafting plus falsifiable prefers-reduced-motion transition collapse.
	uxPhoneDraftCheck struct {
		ToastSuppressed            bool     `json:"toast_suppressed"`
		BadgeIncremented           bool     `json:"badge_incremented"`
		FocusPreserved             bool     `json:"focus_preserved"`
		DraftPreserved             bool     `json:"draft_preserved"`
		TypingContinued            bool     `json:"typing_continued"`
		CLSDelta                   float64  `json:"cls_delta"`
		ReducedMotionActiveNonZero bool     `json:"reduced_motion_active_nonzero"`
		ReducedMotionCollapsed     bool     `json:"reduced_motion_collapsed"`
		Captures                   []string `json:"captures"`
	}

	// uxHideCheck records clicking ✕ Hide notification on ArrivalToast.
	uxHideCheck struct {
		HideUnmounted      bool `json:"hide_unmounted"`
		HideKeptInNeedsYou bool `json:"hide_kept_in_needs_you"`
	}

	// uxQueueScaleViewport records 15+ item NeedsYouTray geometry on one viewport.
	uxQueueScaleViewport struct {
		ItemCount           int      `json:"item_count"`
		FitsViewport        bool     `json:"fits_viewport"`
		BodyScrollable      bool     `json:"body_scrollable"`
		HeadPinnedVisible   bool     `json:"head_pinned_visible"`
		FooterPinnedVisible bool     `json:"footer_pinned_visible"`
		OverflowPx          int      `json:"overflow_px"`
		ClippedInputs       int      `json:"clipped_inputs"`
		RawHandles          []string `json:"raw_handles"`
	}

	// uxQueueScaleCheck records 15+ item NeedsYouTray measurements across viewports.
	uxQueueScaleCheck struct {
		Viewports map[string]uxQueueScaleViewport `json:"viewports"`
		Captures  []string                        `json:"captures"`
	}

	// uxFailedDesignCheck records DOM honesty checks on each Design Studio tab
	// when a committed Goa design fails evaluation.
	uxFailedDesignCheck struct {
		HasDesignChecks        bool `json:"has_design_checks"`
		HasEvalFailedCopy      bool `json:"has_eval_failed_copy"`
		HasDiagnostic          bool `json:"has_diagnostic"`
		HasRawDiagnostic       bool `json:"has_raw_diagnostic"`
		HasQuickLinks          bool `json:"has_quick_links"`
		HasDeadFlowsChrome     bool `json:"has_dead_flows_chrome"`
		HasDeadArchPlaceholder bool `json:"has_dead_arch_placeholder"`
		HasSourceCode          bool `json:"has_source_code"`
		HasDocProse            bool `json:"has_doc_prose"`
	}

	// uxWakeObservation mirrors teamfixture.Observation returned by /__ux/state.
	uxWakeObservation struct {
		Kind      string `json:"kind"`
		Recipient string `json:"recipient"`
		Seq       int    `json:"seq,omitempty"`
	}

	// uxReplyAction records the displayed sender, reply_to pre-binding, composer
	// focus, and whether the browser sent a reply.
	uxReplyAction struct {
		Opened          string `json:"opened"`
		Sender          string `json:"sender"`
		Sent            bool   `json:"sent"`
		ReplyPrebound   bool   `json:"reply_prebound"`
		ComposerFocused bool   `json:"composer_focused"`
		RequestCount    int    `json:"request_count,omitempty"`
	}

	// uxDraftPreservation records whether focus and unsent draft survived a live update.
	uxDraftPreservation struct {
		Exercised      bool `json:"exercised"`
		DraftPreserved bool `json:"draft_preserved"`
		FocusPreserved bool `json:"focus_preserved"`
	}

	// uxValidateAction records navigating to Validate and clicking Approve and merge.
	uxValidateAction struct {
		OpenedVia       string                  `json:"opened_via"`
		MergeButton     string                  `json:"merge_button"`
		MergedClicked   bool                    `json:"merged_clicked"`
		Metrics         uxDOMMetrics            `json:"metrics"`
		ViewportMetrics map[string]uxDOMMetrics `json:"viewport_metrics"`
		Captures        []string                `json:"captures"`
	}

	// uxVanishedWorker identifies an unsettled worker whose checklist shrank or vanished.
	uxVanishedWorker struct {
		Worker      string `json:"worker"`
		BeforeCount int    `json:"before_count"`
		AfterCount  int    `json:"after_count"`
	}

	// uxStepReport records one scenario milestone's transition measurements and captures.
	uxStepReport struct {
		StepIndex           int                `json:"step_index"`
		StepName            string             `json:"step_name"`
		Phase               string             `json:"phase"`
		Summary             string             `json:"summary"`
		WorkspaceVersion    string             `json:"workspace_version"`
		RouteChanged        bool               `json:"route_changed"`
		CLSDelta            float64            `json:"cls_delta"`
		StageCLSDelta       float64            `json:"stage_cls_delta"`
		StageScrollDelta    int                `json:"stage_scroll_delta"`
		BodyScrollDelta     int                `json:"body_scroll_delta"`
		DocumentScrollDelta int                `json:"document_scroll_delta"`
		AnchorDeltas        []uxAnchorDelta    `json:"anchor_deltas"`
		ChecklistVanished   bool               `json:"checklist_vanished"`
		VanishedWorkers     []uxVanishedWorker `json:"vanished_workers"`
		FailureVanished     bool               `json:"failure_vanished"`
		TickedOver1s        bool               `json:"ticked_over_1s"`
		// ActivityOpenBefore/After record whether the person's Activity panel
		// open was reserved at the transition snapshots; a change means the
		// person (or the harness acting for them) toggled it between snapshots.
		ActivityOpenBefore  bool                    `json:"activity_open_before"`
		ActivityOpenAfter   bool                    `json:"activity_open_after"`
		ViewportWidthBefore int                     `json:"viewport_width_before"`
		PanelTogglesBefore  int                     `json:"panel_toggles_before"`
		PanelTogglesAfter   int                     `json:"panel_toggles_after"`
		JourneyBefore       bool                    `json:"journey_before"`
		MainClassBefore     string                  `json:"main_class_before"`
		WalkReadyBefore     bool                    `json:"walk_ready_before"`
		ScrollDiagBefore    string                  `json:"scroll_diag_before"`
		BeforeCapture       string                  `json:"before_capture,omitempty"`
		AfterCapture        string                  `json:"after_capture,omitempty"`
		Metrics             uxDOMMetrics            `json:"metrics"`
		ViewportMetrics     map[string]uxDOMMetrics `json:"viewport_metrics"`
		Captures            []string                `json:"captures"`
	}

	// uxAnchorDelta measures layout drift or disappearance on one structural page anchor.
	uxAnchorDelta struct {
		Anchor      string `json:"anchor"`
		Disappeared bool   `json:"disappeared"`
		BeforeTop   int    `json:"before_top"`
		AfterTop    int    `json:"after_top"`
		DeltaY      int    `json:"delta_y"`
		BeforeLeft  int    `json:"before_left"`
		AfterLeft   int    `json:"after_left"`
		DeltaX      int    `json:"delta_x"`
		// ExpectedDeltaX is the request header's motion during an explicit side-dock toggle.
		ExpectedDeltaX *float64 `json:"expected_delta_x,omitempty"`
		BeforeHeight   int      `json:"before_height"`
		AfterHeight    int      `json:"after_height"`
		DeltaHeight    int      `json:"delta_height"`
	}

	// uxTabReport records metrics and captures for one explored Design/Validate/Project view.
	uxTabReport struct {
		Tab             string                  `json:"tab"`
		Metrics         uxDOMMetrics            `json:"metrics"`
		ViewportMetrics map[string]uxDOMMetrics `json:"viewport_metrics"`
		Captures        []string                `json:"captures"`
		SourceRailCheck *uxSourceRailCheck      `json:"source_rail_check,omitempty"`
		ResizeZoomCheck *uxResizeZoomCheck      `json:"resize_zoom_check,omitempty"`
		StoryHeadings   []string                `json:"story_headings,omitempty"`
		OutlineLevels   []string                `json:"outline_levels,omitempty"`
	}

	// uxSourceRailCheck records desktop Goa source docked rail and default file state.
	uxSourceRailCheck struct {
		RailVisible  bool   `json:"rail_visible"`
		DefaultFile  string `json:"default_file"`
		FileCount    int    `json:"file_count"`
		OutlineCount int    `json:"outline_count"`
	}

	// uxBoundaryContrast measures dark-mode WCAG contrast for C4 group boundary labels.
	uxBoundaryContrast struct {
		Text  string  `json:"text"`
		FG    string  `json:"fg"`
		BG    string  `json:"bg"`
		Ratio float64 `json:"ratio"`
	}

	// uxScrollReachProbe records scroll range and edge reachability on a zoomed or phone diagram.
	uxScrollReachProbe struct {
		StageW        int    `json:"stageW,omitempty"`
		StageH        int    `json:"stageH,omitempty"`
		DrawW         int    `json:"drawW,omitempty"`
		DrawH         int    `json:"drawH,omitempty"`
		StageCx       int    `json:"stageCx,omitempty"`
		DrawCx        int    `json:"drawCx,omitempty"`
		DriftX        int    `json:"driftX,omitempty"`
		ScrollRangeX  int    `json:"scrollRangeX"`
		ScrollRangeY  int    `json:"scrollRangeY"`
		ReachesLeft   bool   `json:"reachesLeft,omitempty"`
		ReachesRight  bool   `json:"reachesRight"`
		ReachesTop    bool   `json:"reachesTop,omitempty"`
		ReachesBottom bool   `json:"reachesBottom"`
		DataScrollX   string `json:"dataScrollX,omitempty"`
		DataScrollY   string `json:"dataScrollY,omitempty"`
		ScrollCSS     string `json:"scrollCSS,omitempty"`
		ViewerW       string `json:"viewerW,omitempty"`
		ViewerBox     string `json:"viewerBox,omitempty"`
		SVGAttr       string `json:"svgAttr,omitempty"`
	}

	// uxResizeZoomCheck verifies desktop -> phone -> desktop resize keeps diagrams
	// visible on canvas while preserving a user-selected zoom level, plus scroll
	// reachability, zoom centering, and dark-mode boundary contrast.
	uxResizeZoomCheck struct {
		ScaleDesktopZoomed  float64             `json:"scale_desktop_zoomed"`
		ScalePhone          float64             `json:"scale_phone"`
		ScaleDesktopAfter   float64             `json:"scale_desktop_after"`
		VisiblePhone        bool                `json:"visible_phone"`
		VisibleDesktopAfter bool                `json:"visible_desktop_after"`
		ZoomPreserved       bool                `json:"zoom_preserved"`
		DesktopReadingFont  float64             `json:"desktop_reading_font_px"`
		PhoneReadingFont    float64             `json:"phone_reading_font_px"`
		FitShowsWhole       bool                `json:"fit_shows_whole"`
		BoundaryContrast    *uxBoundaryContrast `json:"boundary_contrast,omitempty"`
		DesktopZoomProbe    *uxScrollReachProbe `json:"desktop_zoom_probe,omitempty"`
		PhoneScrollProbe    *uxScrollReachProbe `json:"phone_scroll_probe,omitempty"`
	}

	// uxAnchorRect records one visible structural anchor's box and trimmed label.
	uxAnchorRect struct {
		Top    int    `json:"top"`
		Left   int    `json:"left"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
		Text   string `json:"text"`
	}

	// uxPanelRect is the open Activity panel's rectangle at one measure.
	uxPanelRect struct {
		Left   int `json:"left"`
		Right  int `json:"right"`
		Top    int `json:"top"`
		Bottom int `json:"bottom"`
	}

	// uxDOMMetrics holds live browser DOM and geometry observations at one viewport.
	uxDOMMetrics struct {
		DeliveryStatus   string                  `json:"delivery_status"`
		URL              string                  `json:"url"`
		Route            string                  `json:"route"`
		Title            string                  `json:"title"`
		ViewportWidth    int                     `json:"viewport_width"`
		ScrollWidth      int                     `json:"scroll_width"`
		OverflowPx       int                     `json:"overflow_px"`
		CLSTotal         float64                 `json:"cls_total"`
		LayoutShiftCount int                     `json:"layout_shift_count"`
		Anchors          map[string]uxAnchorRect `json:"anchors"`
		ChecklistCount   int                     `json:"checklist_count"`
		ShiftSources     []string                `json:"shift_sources"`
		BuildStageRows   []uxBuildStageRow       `json:"build_stage_rows"`
		RecoveryButton   string                  `json:"recovery_button"`
		FailureNotices   []string                `json:"failure_notices"`
		StopwatchMatches []string                `json:"stopwatch_matches"`
		RawHandles       []string                `json:"raw_handles"`
		RawAtTokens      []string                `json:"raw_at_tokens"`
		RawSnakeBranches []string                `json:"raw_snake_branches"`
		ClippedInputs    []uxClippedInput        `json:"clipped_inputs"`
		Diagrams         []uxDiagramMetric       `json:"diagrams"`
		OutlineCount     int                     `json:"outline_count"`
		OpenDiagramLinks int                     `json:"open_diagram_links"`
		// ActivityViolations accumulates every measure in this page session where
		// the open Activity panel covered the stage column, a primary action, or
		// the focused field, or the column moved while the panel stayed open.
		ActivityViolations []string     `json:"activity_violations"`
		ActivityPanel      *uxPanelRect `json:"activity_panel"`
		// PanelToggles counts Activity panel expansion flips observed in this
		// page session up to this measure.
		PanelToggles      int    `json:"panel_toggles"`
		StageScrollTop    int    `json:"stage_scroll_top"`
		BodyScrollTop     int    `json:"body_scroll_top"`
		DocumentScrollTop int    `json:"document_scroll_top"`
		DockPresent       bool   `json:"dock_present"`
		JourneyPresent    bool   `json:"journey_present"`
		MainOverflowY     string `json:"main_overflow_y"`
		MainClass         string `json:"main_class"`
		WalkReady         bool   `json:"walk_ready"`
		ScrollDiag        string `json:"scroll_diag"`
	}

	// uxBuildStageRow mirrors one visible left-rail row in the List-Detail Build view.
	uxBuildStageRow struct {
		ID       string `json:"id"`
		Stage    string `json:"stage"`
		Status   string `json:"status"`
		Settled  bool   `json:"settled"`
		Selected bool   `json:"selected"`
		Title    string `json:"title"`
		Summary  string `json:"summary"`
	}

	// uxClippedInput identifies a form input clipped by an enclosing container.
	uxClippedInput struct {
		Placeholder string `json:"placeholder"`
		TopClip     bool   `json:"top_clip"`
		BottomClip  bool   `json:"bottom_clip"`
		LeftClip    bool   `json:"left_clip"`
		RightClip   bool   `json:"right_clip"`
	}

	// uxDiagramMetric describes the drawing's frame, details and rendered labels.
	uxDiagramMetric struct {
		Width                int     `json:"width"`
		Height               int     `json:"height"`
		TextNodes            int     `json:"text_nodes"`
		MaxFontPx            float64 `json:"max_font_px"`
		MinPrimaryFontPx     float64 `json:"min_primary_font_px"`
		VisibleOnCanvas      bool    `json:"visible_on_canvas"`
		WholeDrawingOnCanvas bool    `json:"whole_drawing_on_canvas"`
		VisibleEndpointCount int     `json:"visible_endpoint_count"`
		FittingEndpointCount int     `json:"fitting_endpoint_count"`
		FullDetails          bool    `json:"full_details"`
		VisibleReadAction    bool    `json:"visible_read_action"`
		BoldTextNodes        int     `json:"bold_text_nodes"`
	}
)

// uxScenarioGroups assigns the fixture registry to three browser jobs.
// Group sizes reflect the time their journeys took on hosted Linux.
var uxScenarioGroups = map[string][]string{
	"build-and-channel": {
		"build-turn-pause",
		"identity-wake-spoof",
	},
	"verify-and-reopen": {
		"verify-repair-recovery",
		"reopen-architect-delivery",
	},
	"activity-and-design": {
		"build-activity-overflow",
		"build-activity-recovery",
		"design-scale-reading",
		"design-failed-eval",
		"answer-receipt",
	},
}

// TestMain lets the browser test executable serve the same fixture check and
// verification child processes as uxpreview.
func TestMain(m *testing.M) {
	if handled, err := uxplayer.RunFixtureCommand(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	m.Run()
}

// TestUXScenariosInBrowser drives the scripted zero-LLM UX scenarios
// against a real Highbay project server in Chromium and verifies live rendering,
// CSP cleanliness, zero horizontal overflow across viewports, and focus/draft
// preservation across live updates.
func TestUXScenariosInBrowser(t *testing.T) {
	scenarios := uxScenariosForRun(t)
	executable := project.FindTestBrowser(t)
	node, err := exec.LookPath("node")
	if err != nil {
		project.MissingPageTool(t, "node is required to drive the browser through DevTools")
	}
	project.SkipWithoutNodeWebSocket(t, node)

	repoRoot, err := filepath.Abs("../..")
	require.NoError(t, err)
	harness, err := filepath.Abs("../../ui/testing/ux_scenario_harness.cjs")
	require.NoError(t, err)

	self, err := os.Executable()
	require.NoError(t, err)

	buildCache := os.Getenv("HIGHBAY_UX_BUILD_CACHE")
	if buildCache == "" {
		buildCache = testmodule.CompilerCacheSetting()
	}
	if buildCache == "" {
		buildCache = filepath.Join(t.TempDir(), "go-cache")
	}
	require.NoError(t, os.MkdirAll(buildCache, 0o700))

	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	initialWorkspaceStarted := time.Now()
	player, err := uxplayer.New(ctx, uxplayer.Config{
		Root:       t.TempDir(),
		Source:     repoRoot,
		BuildCache: buildCache,
		Executable: self,
	}, scenarios[0])
	require.NoError(t, err)
	initialWorkspaceSetup := time.Since(initialWorkspaceStarted)
	t.Cleanup(func() { assert.NoError(t, player.Close()) })

	browser := testbrowser.Start(t, executable, t.TempDir())
	t.Cleanup(func() { browser.StopAndCheck(t) })

	// Always enforce layout geometry across widescreen, desktop, laptop, phone,
	// and compact phone in regular CI. Desktop stays first (primary transition
	// anchor) and phone stays second (diagram resize/zoom probe).
	viewports := []uxViewport{
		{Name: "desktop", Width: 1440, Height: 900, Mobile: false},
		{Name: "phone", Width: 390, Height: 844, Mobile: true},
		{Name: "wide", Width: 1920, Height: 1080, Mobile: false},
		{Name: "laptop", Width: 1280, Height: 820, Mobile: false},
		{Name: "phone-se", Width: 390, Height: 667, Mobile: true},
	}

	initialState, err := player.Current(ctx)
	require.NoError(t, err)
	input := uxHarnessInput{
		DevTools:         browser.DevTools(),
		Origin:           initialState.Origin,
		Scenarios:        scenarios,
		CaptureDirectory: os.Getenv("HIGHBAY_UX_CAPTURE_DIR"),
		Viewports:        viewports,
		Themes:           []string{"light", "dark"},
	}
	rawInput, err := json.Marshal(input)
	require.NoError(t, err)
	inputPath := filepath.Join(t.TempDir(), "ux_input.json")
	require.NoError(t, os.WriteFile(inputPath, rawInput, 0o600))

	cmd := exec.CommandContext(ctx, node, harness, inputPath)
	cmd.Env = append(os.Environ(), "CI=true")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, "ux_scenario_harness failed:\n%s\nobserved: %s", stderr.String(), out)

	var report uxHarnessReport
	require.NoError(t, json.Unmarshal(out, &report), "decode ux harness report: %s", out)
	require.Len(t, report.Scenarios, len(scenarios))

	for i, sc := range report.Scenarios {
		t.Run(sc.Scenario, func(t *testing.T) {
			assert.Empty(t, sc.CSPViolations, "CSP violations in %s", sc.Scenario)
			assert.Empty(t, sc.Exceptions, "uncaught page exceptions in %s", sc.Scenario)
			assert.Empty(t, sc.ConsoleErrors, "console errors in %s", sc.Scenario)
			assert.NotEmpty(t, sc.Steps, "scenario %s must execute milestones", sc.Scenario)

			// Check each rendered milestone and every same-route live transition.
			for _, st := range sc.Steps {
				assert.False(t, st.ChecklistVanished, "%s/%s worker checklist vanished: %+v", sc.Scenario, st.StepName, st.VanishedWorkers)
				assert.False(t, st.FailureVanished, "%s/%s verification failure vanished during repair", sc.Scenario, st.StepName)
				assert.Empty(t, st.Metrics.StopwatchMatches, "%s/%s active stopwatch timers in chrome", sc.Scenario, st.StepName)
				assert.False(t, st.TickedOver1s, "%s/%s status text ticked over 1s", sc.Scenario, st.StepName)
				assert.Empty(t, st.Metrics.ActivityViolations, "%s/%s open Activity panel covered the stage: %v", sc.Scenario, st.StepName, st.Metrics.ActivityViolations)
				for vpName, m := range st.ViewportMetrics {
					assert.Empty(t, m.ActivityViolations, "%s/%s (%s) open Activity panel covered the stage: %v", sc.Scenario, st.StepName, vpName, m.ActivityViolations)
					assert.Equal(t, 0, m.OverflowPx, "%s/%s (%s) horizontal overflow", sc.Scenario, st.StepName, vpName)
					assert.Empty(t, m.ClippedInputs, "%s/%s (%s) clipped text inputs", sc.Scenario, st.StepName, vpName)
					assert.Empty(t, m.RawAtTokens, "%s/%s (%s) leaked raw @service/@flow tokens", sc.Scenario, st.StepName, vpName)
					assert.Empty(t, m.RawSnakeBranches, "%s/%s (%s) leaked snake_case branch IDs", sc.Scenario, st.StepName, vpName)
					unexpectedHandles := unexpectedRawHandles(sc, st.StepName, m.RawHandles)
					assert.Empty(t, unexpectedHandles, "%s/%s (%s) leaked raw agent handles", sc.Scenario, st.StepName, vpName)
				}
				if st.Phase == "transition" && !st.RouteChanged {
					assertStableWorkspaceTransition(t, sc.Scenario, st)
				}
			}
			for _, tab := range sc.DesignTabs {
				for vpName, m := range tab.ViewportMetrics {
					assert.Empty(t, m.ActivityViolations, "%s/%s (%s) open Activity panel covered the stage: %v", sc.Scenario, tab.Tab, vpName, m.ActivityViolations)
					assert.Equal(t, 0, m.OverflowPx, "%s/%s (%s) horizontal overflow", sc.Scenario, tab.Tab, vpName)
					assert.Empty(t, m.ClippedInputs, "%s/%s (%s) clipped inputs", sc.Scenario, tab.Tab, vpName)
					assert.Empty(t, m.RawHandles, "%s/%s (%s) leaked raw agent handles", sc.Scenario, tab.Tab, vpName)
					assert.Empty(t, m.RawAtTokens, "%s/%s (%s) leaked raw @service/@flow tokens", sc.Scenario, tab.Tab, vpName)
					assert.Empty(t, m.RawSnakeBranches, "%s/%s (%s) leaked snake_case branch IDs", sc.Scenario, tab.Tab, vpName)
					assert.Equal(t, 0, m.OpenDiagramLinks, "%s/%s (%s) redundant Open diagram links", sc.Scenario, tab.Tab, vpName)
					for _, diag := range m.Diagrams {
						assert.LessOrEqual(t, diag.MaxFontPx, 17.5, "%s/%s (%s) diagram font %.1fpx oversized", sc.Scenario, tab.Tab, vpName, diag.MaxFontPx)
					}
				}
			}
			switch sc.Scenario {
			case "build-turn-pause":
				require.NotNil(t, sc.DraftPreservation)
				assert.True(t, sc.DraftPreservation.Exercised, "draft preservation probe must run")
				assert.True(t, sc.DraftPreservation.DraftPreserved, "unsent draft must survive a live server update")
				assert.True(t, sc.DraftPreservation.FocusPreserved, "composer focus must survive a live server update")
				uxMilestone(t, sc, "workers-between-turns")
			case "identity-wake-spoof":
				require.NotNil(t, sc.DismissCheck, "long-notice Option 1 dismiss probe must run")
				assert.True(t, sc.DismissCheck.ToastAppeared, "ArrivalToast must appear for a new person question")
				assert.True(t, sc.DismissCheck.ToastFormattedBold, "ArrivalToast must render inline Markdown bold")
				assert.False(t, sc.DismissCheck.ToastHasRawAsterisks, "ArrivalToast must not leak raw Markdown asterisks")
				assert.True(t, sc.DismissCheck.HoverPausedPast7s, "hovering ArrivalToast must pause auto-tuck past 7 s")
				assert.True(t, sc.DismissCheck.AutoTuckedAfterLeave, "moving pointer off ArrivalToast must auto-tuck cleanly")
				assert.True(t, sc.DismissCheck.AutoTuckKeptInNeedsYou, "auto-tuck must keep the message unread in Needs you")
				assert.Zero(t, sc.DismissCheck.AutoTuckWakeDelta, "auto-tuck must cause zero agent wakes")
				assert.Zero(t, sc.DismissCheck.AutoTuckSentDelta, "auto-tuck must send zero POST /team/messages requests")
				assert.True(t, sc.DismissCheck.PhoneToastAtBottom, "ArrivalToast on phone (<= 680px) must anchor cleanly at the bottom edge")
				assert.True(t, sc.DismissCheck.PhoneToastNoHeadingOverlap, "ArrivalToast on phone must not overlap the Discover heading")
				assert.True(t, sc.DismissCheck.TrayOpened, "anchored NeedsYouTray must open on trigger click")
				assert.True(t, sc.DismissCheck.CenterStageIntact, "anchored NeedsYouTray must preserve active Center Stage underneath")
				assert.True(t, sc.DismissCheck.TrayFormattedBold, "NeedsYouTray must render inline Markdown bold")
				assert.False(t, sc.DismissCheck.TrayHasRawAsterisks, "NeedsYouTray must not leak raw Markdown asterisks")
				assert.True(t, sc.DismissCheck.NoShowFullMessage, "NeedsYouTray must not unfold prose behind Show full message")
				assert.True(t, sc.DismissCheck.ReadMessageOpenedChannel, "Read message must close tray and focus the full message in Project channel")
				assert.Zero(t, sc.DismissCheck.ReadMessageWakeDelta, "Read message must cause zero agent wakes")
				assert.Zero(t, sc.DismissCheck.ReadMessageSentDelta, "Read message must send zero POST /team/messages requests")
				assert.True(t, sc.DismissCheck.TrayAllCaughtUp, "open NeedsYouTray must stay calmly open showing All caught up")
				assert.True(t, sc.DismissCheck.EmptyTrayNoRedundantSubcopy, "connected empty NeedsYouTray must omit redundant subtitle under All caught up")
				assert.True(t, sc.DismissCheck.NeedsYouCleared, "Needs you trigger must clear once dismissed")
				assert.Zero(t, sc.DismissCheck.WakeDelta, "silent Dismiss must cause zero agent wakes")
				assert.Zero(t, sc.DismissCheck.SentMessageDelta, "silent Dismiss must send zero POST /team/messages requests")
				assert.True(t, sc.DismissCheck.PersistedAfterReload, "silent server-owned Dismiss must survive full page reload")
				assert.Zero(t, sc.DismissCheck.PhoneSEOverflowPx, "ArrivalToast and NeedsYouTray must have 0px overflow on 390x667")

				require.NotNil(t, sc.PhoneDraftCheck, "phone focused-draft suppression probe must run")
				assert.True(t, sc.PhoneDraftCheck.ToastSuppressed, "ArrivalToast must stay suppressed while typing in Discover textarea on 390x667")
				assert.True(t, sc.PhoneDraftCheck.BadgeIncremented, "Needs you badge must still increment when toast is suppressed on phone")
				assert.True(t, sc.PhoneDraftCheck.FocusPreserved, "textarea focus must survive a person question arrival on 390x667")
				assert.True(t, sc.PhoneDraftCheck.DraftPreserved, "unsent draft text must survive a person question arrival on 390x667")
				assert.True(t, sc.PhoneDraftCheck.TypingContinued, "focused textarea must continue accepting input on 390x667")
				assert.LessOrEqual(t, sc.PhoneDraftCheck.CLSDelta, 0.01, "phone focused-draft arrival CLS %.4f", sc.PhoneDraftCheck.CLSDelta)
				assert.True(t, sc.PhoneDraftCheck.ReducedMotionActiveNonZero, ".needs-you-trigger must have a >0s transition under prefers-reduced-motion: no-preference")
				assert.True(t, sc.PhoneDraftCheck.ReducedMotionCollapsed, "prefers-reduced-motion: reduce must collapse tokens and .needs-you-trigger transitions to 0s")

				require.NotNil(t, sc.HideCheck, "explicit ArrivalToast Hide button probe must run")
				assert.True(t, sc.HideCheck.HideUnmounted, "Hide must unmount ArrivalToast cleanly")
				assert.True(t, sc.HideCheck.HideKeptInNeedsYou, "Hide must keep item unread in Needs you")

				require.NotNil(t, sc.ReplyAction)
				assert.Equal(t, "arrival_toast", sc.ReplyAction.Opened, "first Architect question reply opens from ArrivalToast")
				assert.Equal(t, "Architect", sc.ReplyAction.Sender, "the question post shows its asker as its author")
				assert.True(t, sc.ReplyAction.ReplyPrebound, "Reply must pre-bind reply_to automatically")
				assert.True(t, sc.ReplyAction.ComposerFocused, "Reply must focus the Activity question and Tab must enter its composer")
				assert.True(t, sc.ReplyAction.Sent, "Architect question reply must be sent via the UI")

				require.NotNil(t, sc.ReplacementReply)
				assert.Equal(t, "needs_you", sc.ReplacementReply.Opened)
				assert.Equal(t, "Architect", sc.ReplacementReply.Sender, "the restarted Architect's question still shows the Architect as its author")
				assert.True(t, sc.ReplacementReply.ReplyPrebound, "NeedsYouTray Reply must pre-bind reply_to automatically")
				assert.True(t, sc.ReplacementReply.ComposerFocused, "NeedsYouTray Reply must focus the Activity question and Tab must enter its composer")
				assert.True(t, sc.ReplacementReply.Sent, "the restarted Architect receives a reply to its own question")
				assert.Regexp(t, `^@[^\s]+$`, sc.LookalikeSender, "an unassigned peer keeps its own channel label")

				require.NotNil(t, sc.QueueScaleCheck, "15+ item NeedsYouTray scale probe must run")
				for _, vpName := range []string{"desktop", "laptop", "phone", "phone-se"} {
					vpCheck, ok := sc.QueueScaleCheck.Viewports[vpName]
					require.True(t, ok, "missing 15+ scale check for viewport %s", vpName)
					assert.GreaterOrEqual(t, vpCheck.ItemCount, 15, "%s NeedsYouTray must render at least 15 waiting items", vpName)
					assert.True(t, vpCheck.FitsViewport, "%s 15+ item NeedsYouTray must fit inside the viewport", vpName)
					assert.True(t, vpCheck.BodyScrollable, "%s 15+ item NeedsYouTray body must scroll independently", vpName)
					assert.True(t, vpCheck.HeadPinnedVisible, "%s 15+ item NeedsYouTray header must stay pinned and visible", vpName)
					assert.True(t, vpCheck.FooterPinnedVisible, "%s 15+ item NeedsYouTray footer must stay pinned and visible", vpName)
					assert.Zero(t, vpCheck.OverflowPx, "%s 15+ item NeedsYouTray horizontal overflow", vpName)
					assert.Zero(t, vpCheck.ClippedInputs, "%s 15+ item NeedsYouTray clipped inputs", vpName)
					assert.Empty(t, vpCheck.RawHandles, "%s 15+ item NeedsYouTray leaked raw handles", vpName)
				}
			case "reopen-architect-delivery":
				require.NotNil(t, sc.ReplyAction)
				assert.Equal(t, "needs_you", sc.ReplyAction.Opened)
				assert.Equal(t, "Architect", sc.ReplyAction.Sender, "the reopened Architect question shows the Architect as its author")
				assert.True(t, sc.ReplyAction.ReplyPrebound)
				assert.True(t, sc.ReplyAction.ComposerFocused)
				assert.True(t, sc.ReplyAction.Sent)
				assert.Equal(t, 1, sc.ReplyAction.RequestCount, "a single explicit reply posts only once")
				starting := uxMilestone(t, sc, "architect-starting")
				read := uxMilestone(t, sc, "reply-read")
				for _, viewport := range viewports {
					assert.Contains(t, starting.ViewportMetrics[viewport.Name].DeliveryStatus, "Starting",
						"%s shows the reply starting a replacement Architect", viewport.Name)
					assert.Contains(t, read.ViewportMetrics[viewport.Name].DeliveryStatus, "Read by Architect",
						"%s shows the replacement Architect read the reply", viewport.Name)
				}
			case "verify-repair-recovery":
				require.NotNil(t, sc.ValidateAction)
				assert.True(t, sc.ValidateAction.MergedClicked, "Approve and merge must be exercised in Validate")
				require.Len(t, sc.DesignTabs, 8, "the merge journey reopens the result, its evidence, and Models")
				uxMilestone(t, sc, "merged-new-brief")
				ended := uxMilestone(t, sc, "builder-ended")
				_, hasNeedsYouEnded := ended.Metrics.Anchors["needs_you"]
				assert.False(t, hasNeedsYouEnded, "Needs you must stay hidden while the Loans Builder has no active assignment")
				testsAccepted := uxMilestone(t, sc, "tests-accepted")
				_, hasNeedsYouTests := testsAccepted.Metrics.Anchors["needs_you"]
				assert.False(t, hasNeedsYouTests, "Needs you must stay hidden before verification reopens the Loans slice")
				failed := uxMilestone(t, sc, "verification-failed")
				needsYouFailed, hasNeedsYouFailed := failed.Metrics.Anchors["needs_you"]
				assert.True(t, hasNeedsYouFailed, "Needs you must appear once failed verification reopens the blocked Loans Builder")
				assert.Contains(t, needsYouFailed.Text, "1", "Needs you must show count 1 when the Loans Builder blocks repair")
				restarted := uxMilestone(t, sc, "repair-awaiting-worker")
				assert.Empty(t, restarted.Metrics.RecoveryButton, "the managed Builder resumes without a click")
				needsYouRepair, hasNeedsYouRepair := restarted.Metrics.Anchors["needs_you"]
				assert.True(t, hasNeedsYouRepair, "Needs you must remain visible while the Loans Builder stays blocked during repair")
				assert.Contains(t, needsYouRepair.Text, "1", "Needs you must show count 1 while the Loans Builder stays blocked")
				assigned := uxMilestone(t, sc, "repair-assignment-read")
				_, hasNeedsYouAssigned := assigned.Metrics.Anchors["needs_you"]
				assert.False(t, hasNeedsYouAssigned, "Needs you must disappear once the Loans Builder continues")
				uxMilestone(t, sc, "repair-workers-idle")
			case "design-scale-reading":
				assert.Len(t, sc.DesignTabs, 6, "must visit all five Design Studio tabs plus a multi-service flow")
				assertDesignReadingInvariants(t, sc)
			case "design-failed-eval":
				assert.Len(t, sc.DesignTabs, 5, "must visit all five Design Studio tabs under failed evaluation")
				require.NotNil(t, sc.FailedDesignChecks)
				for _, tabKey := range []string{"overview", "architecture", "contracts"} {
					check, ok := sc.FailedDesignChecks[tabKey]
					require.True(t, ok, "missing failed-design check for %s", tabKey)
					assert.True(t, check.HasDesignChecks, "%s must render Design checks heading on failed evaluation", tabKey)
					assert.True(t, check.HasEvalFailedCopy, "%s must explain evaluation failure consistently", tabKey)
					assert.True(t, check.HasDiagnostic, "%s must name the failed compilation step", tabKey)
					assert.False(t, check.HasRawDiagnostic, "%s must not print the evaluator's raw compile message", tabKey)
					assert.True(t, check.HasQuickLinks, "%s must offer quick links to Goa source and Design doc", tabKey)
					assert.False(t, check.HasDeadFlowsChrome, "%s must suppress dead FLOWS 0 / Filter flows chrome on failed evaluation", tabKey)
					assert.False(t, check.HasDeadArchPlaceholder, "%s must suppress empty Architecture placeholder on failed evaluation", tabKey)
				}
				assert.True(t, sc.FailedDesignChecks["goa_source"].HasSourceCode, "Goa source must stay readable when evaluation fails")
				assert.True(t, sc.FailedDesignChecks["design_doc"].HasDocProse, "Design doc must stay readable when evaluation fails")
			}

			workspaceSetup := time.Duration(sc.WorkspaceSetupMS) * time.Millisecond
			if i == 0 {
				workspaceSetup += initialWorkspaceSetup
			}
			logScenarioAudit(t, sc, workspaceSetup)
		})
	}
}

// uxScenariosForRun checks that every fixture belongs to exactly one group.
// CI selects a group by name. Local runs can select scenarios or run them all.
func uxScenariosForRun(t *testing.T) []string {
	t.Helper()
	var all []string
	for _, name := range slices.Sorted(maps.Keys(uxScenarioGroups)) {
		all = append(all, uxScenarioGroups[name]...)
	}
	require.ElementsMatch(t, uxplayer.Names(), all, "assign every browser fixture to exactly one scenario group")
	if group := os.Getenv("HIGHBAY_UX_SCENARIO_GROUP"); group != "" {
		scenarios := uxScenarioGroups[group]
		require.NotEmpty(t, scenarios, "unknown or empty browser scenario group %q", group)
		return scenarios
	}
	if only := strings.TrimSpace(os.Getenv("HIGHBAY_UX_SCENARIOS")); only != "" {
		return strings.Split(only, ",")
	}
	return all
}

// assertStableWorkspaceTransition checks anchor movement and layout shift on
// the same route, including the full viewport when the Activity panel resizes.
// When the person toggled the panel inside the window, the stage's sanctioned
// reserve move replaces the shift budgets for that window: with exactly one
// toggle anchors may only move toward the side the reserve vacates (left on
// open, right on close); vertical budgets, chrome anchors, and disappearances
// always apply.
func assertStableWorkspaceTransition(t *testing.T, scenario string, step uxStepReport) {
	t.Helper()
	toggles := step.PanelTogglesAfter - step.PanelTogglesBefore
	if toggles == 0 {
		assert.LessOrEqual(t, step.StageCLSDelta, 0.01, "%s/%s page layout shift %.4f, sources %v", scenario, step.StepName, step.StageCLSDelta, step.Metrics.ShiftSources)
		assert.LessOrEqual(t, step.CLSDelta, 0.1, "%s/%s full viewport layout shift %.4f, sources %v", scenario, step.StepName, step.StageCLSDelta, step.Metrics.ShiftSources)
	}
	for _, delta := range step.AnchorDeltas {
		// Needs you leaves the bar when its last actionable item clears.
		if delta.Anchor == "needs_you" && delta.Disappeared {
			continue
		}
		assert.False(t, delta.Disappeared, "%s/%s anchor %s disappeared", scenario, step.StepName, delta.Anchor)
		assert.LessOrEqual(t, absInt(delta.DeltaY+step.StageScrollDelta+step.DocumentScrollDelta+step.BodyScrollDelta), 4, "%s/%s anchor %s jumped vertically %dpx (top %d->%d, stage scroll %d->%d, document scroll %d->%d, body scroll %d->%d, dock=%v journey=%v overflow=%s main=%q->%q walk=%v->%v scrolldiag=%s->%s)", scenario, step.StepName, delta.Anchor, delta.DeltaY, delta.BeforeTop, delta.AfterTop, step.Metrics.StageScrollTop-step.StageScrollDelta, step.Metrics.StageScrollTop, step.Metrics.DocumentScrollTop-step.DocumentScrollDelta, step.Metrics.DocumentScrollTop, step.Metrics.BodyScrollTop-step.BodyScrollDelta, step.Metrics.BodyScrollTop, step.Metrics.DockPresent, step.Metrics.JourneyPresent, step.Metrics.MainOverflowY, step.MainClassBefore, step.Metrics.MainClass, step.WalkReadyBefore, step.Metrics.WalkReady, step.ScrollDiagBefore, step.Metrics.ScrollDiag)
		if delta.ExpectedDeltaX != nil {
			assert.InDelta(t, *delta.ExpectedDeltaX, delta.DeltaX, 1, "%s/%s request stepper must move with its header", scenario, step.StepName)
			assert.Zero(t, delta.DeltaY, "%s/%s request stepper moved vertically", scenario, step.StepName)
			continue
		}
		horizontalBudget := 4
		switch delta.Anchor {
		case "project_name", "needs_you", "stage_stepper":
			horizontalBudget = 0
		}
		if toggles > 0 && horizontalBudget == 4 {
			// Opening reserves room on the end side, so stage anchors move
			// start-ward only; closing releases it the other way. With several
			// toggles the net direction is meaningless and the geometry probe's
			// no-move-while-open check carries the guarantee instead.
			if toggles == 1 && step.ActivityOpenAfter {
				assert.LessOrEqual(t, delta.DeltaX, horizontalBudget, "%s/%s anchor %s moved end-ward %dpx on panel open", scenario, step.StepName, delta.Anchor, delta.DeltaX)
			} else if toggles == 1 {
				assert.GreaterOrEqual(t, delta.DeltaX, -horizontalBudget, "%s/%s anchor %s moved start-ward %dpx on panel close", scenario, step.StepName, delta.Anchor, delta.DeltaX)
			}
			continue
		}
		assert.LessOrEqual(t, absInt(delta.DeltaX), horizontalBudget, "%s/%s anchor %s shifted horizontally %dpx (left %d->%d, viewport %d->%d, panel %v->%v)", scenario, step.StepName, delta.Anchor, delta.DeltaX, delta.BeforeLeft, delta.AfterLeft, step.ViewportWidthBefore, step.Metrics.ViewportWidth, step.ActivityOpenBefore, step.ActivityOpenAfter)
	}
}

// uxMilestone locates the measured frame at a required scenario transition.
func uxMilestone(t *testing.T, sc uxScenarioReport, name string) uxStepReport {
	t.Helper()
	for _, step := range sc.Steps {
		if step.StepName == name {
			return step
		}
	}
	t.Fatalf("%s did not visit %s", sc.Scenario, name)
	return uxStepReport{}
}

// logScenarioAudit reports browser checks and elapsed time for each scenario.
func logScenarioAudit(t *testing.T, sc uxScenarioReport, workspaceSetup time.Duration) {
	t.Helper()
	var maxCLS float64
	var vanishedSteps, vanishedFailures, stopwatches, rawHandles, rawSnakes, clipped int
	for _, st := range sc.Steps {
		if st.CLSDelta > maxCLS {
			maxCLS = st.CLSDelta
		}
		if st.ChecklistVanished {
			vanishedSteps++
		}
		if st.FailureVanished {
			vanishedFailures++
		}
		stopwatches += len(st.Metrics.StopwatchMatches)
		for _, m := range st.ViewportMetrics {
			rawHandles += len(m.RawHandles)
			rawSnakes += len(m.RawSnakeBranches)
			clipped += len(m.ClippedInputs)
		}
	}
	for _, tab := range sc.DesignTabs {
		for _, m := range tab.ViewportMetrics {
			rawHandles += len(m.RawHandles)
			rawSnakes += len(m.RawSnakeBranches)
			clipped += len(m.ClippedInputs)
		}
	}
	t.Logf("%s: workspaceSetup=%s browserJourney=%s steps=%d maxCLS=%.4f vanishedChecklists=%d vanishedFailures=%d stopwatches=%d rawHandles=%d rawSnakeBranches=%d clippedInputs=%d wakeEvents=%d",
		sc.Scenario, workspaceSetup.Round(time.Millisecond), time.Duration(sc.JourneyMS)*time.Millisecond,
		sc.TotalSteps, maxCLS, vanishedSteps, vanishedFailures, stopwatches, rawHandles, rawSnakes, clipped, len(sc.WakeLog))
}

// assertDesignReadingInvariants enforces design reading, responsive diagram,
// typography floor/ceiling, unclipped input, and docked Goa source invariants.
func assertDesignReadingInvariants(t *testing.T, sc uxScenarioReport) {
	t.Helper()
	tabTop := make(map[string]int)
	for _, tab := range sc.DesignTabs {
		for vpName, m := range tab.ViewportMetrics {
			if tab.Tab != "overview_multi" {
				anchor, present := m.Anchors["design_tabs"]
				if assert.True(t, present, "%s/%s (%s) Design tabs are visible", sc.Scenario, tab.Tab, vpName) {
					if top, found := tabTop[vpName]; found {
						assert.Equal(t, top, anchor.Top, "%s/%s (%s) Design tabs jumped", sc.Scenario, tab.Tab, vpName)
					} else {
						tabTop[vpName] = anchor.Top
					}
				}
			}
			for _, diag := range m.Diagrams {
				assert.True(t, diag.VisibleOnCanvas, "%s/%s (%s) diagram pushed off canvas", sc.Scenario, tab.Tab, vpName)
				if tab.Tab == "architecture" {
					assert.True(t, diag.FullDetails, "architecture (%s) opens with its details visible", vpName)
					assert.Positive(t, diag.VisibleEndpointCount,
						"architecture (%s) opens with a readable call and an intact endpoint, preferring a fitting entry source", vpName)
					assert.GreaterOrEqual(t, diag.VisibleEndpointCount, diag.FittingEndpointCount,
						"architecture (%s) shows both names and types if they fit with an intact endpoint", vpName)
					assert.False(t, diag.VisibleReadAction, "architecture (%s) already opens at reading size", vpName)
				}
				if diag.TextNodes > 0 {
					assert.GreaterOrEqual(t, diag.MinPrimaryFontPx, 12.0, "%s/%s (%s) diagram primary font %.1fpx below 12px readability floor", sc.Scenario, tab.Tab, vpName, diag.MinPrimaryFontPx)
				}
			}
		}
		switch tab.Tab {
		case "overview":
			assert.Equal(t, []string{"Catalog discovery", "Member loans", "Member notifications"}, tab.StoryHeadings,
				"%s/overview must group flows under their enclosing Story headings", sc.Scenario)
			for vpName, m := range tab.ViewportMetrics {
				assert.Empty(t, m.Diagrams, "%s/overview (%s) single-service default flow must omit redundant diagram box", sc.Scenario, vpName)
			}
		case "design_doc":
			assert.Equal(t, []string{"Catalog discovery", "Member loans", "Member notifications"}, tab.StoryHeadings,
				"%s/design_doc flows.md must group flows under their enclosing Story headings", sc.Scenario)
			assert.Equal(t, []string{"top", "sub", "detail"}, tab.OutlineLevels,
				"%s/design_doc flows.md outline must differentiate Story (top), Flow (sub), and Branch/Example (detail) levels", sc.Scenario)
		case "overview_multi":
			for vpName, m := range tab.ViewportMetrics {
				assert.NotEmpty(t, m.Diagrams, "%s/overview_multi (%s) multi-service flow must render its sequence diagram", sc.Scenario, vpName)
			}
		case "architecture":
			for vpName, m := range tab.ViewportMetrics {
				assert.NotEmpty(t, m.Diagrams, "architecture (%s) renders the fitted diagram", vpName)
			}
			require.NotNil(t, tab.ResizeZoomCheck, "architecture resize/zoom probe must run")
			assert.True(t, tab.ResizeZoomCheck.VisiblePhone, "architecture diagram must remain visible after desktop->phone resize")
			assert.True(t, tab.ResizeZoomCheck.VisibleDesktopAfter, "architecture diagram must remain visible after phone->desktop resize")
			assert.True(t, tab.ResizeZoomCheck.ZoomPreserved, "user zoom scale must survive desktop->phone->desktop resize (%+v)", tab.ResizeZoomCheck)
			assert.True(t, tab.ResizeZoomCheck.FitShowsWhole, "Show the whole diagram fits the whole architecture")
			assert.GreaterOrEqual(t, tab.ResizeZoomCheck.DesktopReadingFont, 12.0, "reading zoom makes desktop primary labels readable")
			assert.GreaterOrEqual(t, tab.ResizeZoomCheck.PhoneReadingFont, 12.0, "reading zoom makes phone primary labels readable")
			require.NotNil(t, tab.ResizeZoomCheck.BoundaryContrast, "dark boundary label contrast probe must run")
			assert.GreaterOrEqual(t, tab.ResizeZoomCheck.BoundaryContrast.Ratio, 4.5, "dark boundary label contrast too low (%+v)", tab.ResizeZoomCheck.BoundaryContrast)
			require.NotNil(t, tab.ResizeZoomCheck.DesktopZoomProbe, "desktop multi-step zoom probe must run")
			assert.LessOrEqual(t, absInt(tab.ResizeZoomCheck.DesktopZoomProbe.DriftX), 24, "multi-step desktop zoom drifted off center (%+v)", tab.ResizeZoomCheck.DesktopZoomProbe)
			assert.Greater(t, tab.ResizeZoomCheck.DesktopZoomProbe.ScrollRangeX, 0, "zoomed desktop diagram must have horizontal scroll range (%+v)", tab.ResizeZoomCheck.DesktopZoomProbe)
			assert.Greater(t, tab.ResizeZoomCheck.DesktopZoomProbe.ScrollRangeY, 0, "zoomed desktop diagram must have vertical scroll range (%+v)", tab.ResizeZoomCheck.DesktopZoomProbe)
			assert.True(t, tab.ResizeZoomCheck.DesktopZoomProbe.ReachesLeft, "zoomed desktop diagram cannot scroll to left edge (%+v)", tab.ResizeZoomCheck.DesktopZoomProbe)
			assert.True(t, tab.ResizeZoomCheck.DesktopZoomProbe.ReachesRight, "zoomed desktop diagram cannot scroll to right edge (%+v)", tab.ResizeZoomCheck.DesktopZoomProbe)
			assert.True(t, tab.ResizeZoomCheck.DesktopZoomProbe.ReachesTop, "zoomed desktop diagram cannot scroll to top edge (%+v)", tab.ResizeZoomCheck.DesktopZoomProbe)
			assert.True(t, tab.ResizeZoomCheck.DesktopZoomProbe.ReachesBottom, "zoomed desktop diagram cannot scroll to bottom edge (%+v)", tab.ResizeZoomCheck.DesktopZoomProbe)
			require.NotNil(t, tab.ResizeZoomCheck.PhoneScrollProbe, "phone scroll reachability probe must run")
			assert.Greater(t, tab.ResizeZoomCheck.PhoneScrollProbe.ScrollRangeX, 0, "phone diagram wider than frame must have horizontal scroll range (%+v)", tab.ResizeZoomCheck.PhoneScrollProbe)
			assert.Greater(t, tab.ResizeZoomCheck.PhoneScrollProbe.ScrollRangeY, 0, "phone diagram taller than frame must have vertical scroll range (%+v)", tab.ResizeZoomCheck.PhoneScrollProbe)
			assert.True(t, tab.ResizeZoomCheck.PhoneScrollProbe.ReachesLeft, "phone diagram cannot scroll to left edge (%+v)", tab.ResizeZoomCheck.PhoneScrollProbe)
			assert.True(t, tab.ResizeZoomCheck.PhoneScrollProbe.ReachesRight, "phone diagram cannot scroll to right edge (%+v)", tab.ResizeZoomCheck.PhoneScrollProbe)
			assert.True(t, tab.ResizeZoomCheck.PhoneScrollProbe.ReachesTop, "phone diagram cannot scroll to top edge (%+v)", tab.ResizeZoomCheck.PhoneScrollProbe)
			assert.True(t, tab.ResizeZoomCheck.PhoneScrollProbe.ReachesBottom, "phone diagram cannot scroll to bottom edge (%+v)", tab.ResizeZoomCheck.PhoneScrollProbe)
		case "goa_source":
			require.NotNil(t, tab.SourceRailCheck, "Goa source rail probe must run")
			assert.True(t, tab.SourceRailCheck.RailVisible, "Goa source desktop Files + Outline rail must be visible")
			assert.Equal(t, "services/catalog/design/design.go", tab.SourceRailCheck.DefaultFile, "Goa source must default to the evaluated first service file")
			assert.GreaterOrEqual(t, tab.SourceRailCheck.FileCount, 4, "Goa source rail must list saved Go design files")
			assert.GreaterOrEqual(t, tab.SourceRailCheck.OutlineCount, 2, "Goa source rail must show service and method declarations")
		}
	}
}

// unexpectedRawHandles filters out only the intentional unassigned-peer handle
// rendered on identity-wake-spoof's lookalike-posted milestone so every other
// raw handle leak fails the shared step check.
func unexpectedRawHandles(sc uxScenarioReport, stepName string, handles []string) []string {
	if len(handles) == 0 {
		return nil
	}
	if sc.Scenario != "identity-wake-spoof" || stepName != "lookalike-posted" || sc.LookalikeSender == "" {
		return handles
	}
	var leaked []string
	for _, handle := range handles {
		if !strings.EqualFold(handle, sc.LookalikeSender) {
			leaked = append(leaked, handle)
		}
	}
	return leaked
}

// absInt returns the non-negative magnitude of v.
func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
