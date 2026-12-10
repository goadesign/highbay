//go:build browser && (darwin || linux)

// This file runs Highbay's four scripted zero-LLM UX scenarios against the real
// project server, control plane, design evaluator, and embedded /views bundle in
// Chromium. It enforces scenario completion, real live-update rendering (via
// wait_for_changes digest synchronization), zero CSP/console/exception errors,
// zero horizontal overflow across desktop and phone, preserved focus and unsent
// drafts across live updates, layout stability, Build checklist continuity, and
// Design Studio reading invariants. Remaining strict checks (HIGHBAY_UX_STRICT=1)
// gate the final pre-release identity check.
package project_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/project"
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
		Scenario          string               `json:"scenario"`
		Origin            string               `json:"origin"`
		TotalSteps        int                  `json:"total_steps"`
		WakeLog           []uxWakeObservation  `json:"wake_log"`
		ReplyAction       *uxReplyAction       `json:"reply_action,omitempty"`
		ReplacementReply  *uxReplyAction       `json:"replacement_reply,omitempty"`
		LookalikeSender   string               `json:"lookalike_sender,omitempty"`
		DraftPreservation *uxDraftPreservation `json:"draft_preservation,omitempty"`
		ValidateAction    *uxValidateAction    `json:"validate_action,omitempty"`
		Steps             []uxStepReport       `json:"steps"`
		DesignTabs        []uxTabReport        `json:"design_tabs"`
		ConsoleErrors     []string             `json:"console_errors"`
		Exceptions        []string             `json:"exceptions"`
		CSPViolations     []json.RawMessage    `json:"csp_violations"`
	}

	// uxWakeObservation mirrors teamfixture.Observation returned by /__ux/state.
	uxWakeObservation struct {
		Kind      string `json:"kind"`
		Recipient string `json:"recipient"`
		Seq       int    `json:"seq,omitempty"`
	}

	// uxReplyAction records the displayed sender and whether the browser sent a reply.
	uxReplyAction struct {
		Opened string `json:"opened"`
		Sender string `json:"sender"`
		Sent   bool   `json:"sent"`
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
		StepIndex         int                     `json:"step_index"`
		StepName          string                  `json:"step_name"`
		Phase             string                  `json:"phase"`
		Summary           string                  `json:"summary"`
		WorkspaceVersion  string                  `json:"workspace_version"`
		RouteChanged      bool                    `json:"route_changed"`
		CLSDelta          float64                 `json:"cls_delta"`
		AnchorDeltas      []uxAnchorDelta         `json:"anchor_deltas"`
		ChecklistVanished bool                    `json:"checklist_vanished"`
		VanishedWorkers   []uxVanishedWorker      `json:"vanished_workers"`
		FailureVanished   bool                    `json:"failure_vanished"`
		TickedOver1s      bool                    `json:"ticked_over_1s"`
		BeforeCapture     string                  `json:"before_capture,omitempty"`
		AfterCapture      string                  `json:"after_capture,omitempty"`
		Metrics           uxDOMMetrics            `json:"metrics"`
		ViewportMetrics   map[string]uxDOMMetrics `json:"viewport_metrics"`
		Captures          []string                `json:"captures"`
	}

	// uxAnchorDelta measures layout drift or disappearance on one structural page anchor.
	uxAnchorDelta struct {
		Anchor       string `json:"anchor"`
		Disappeared  bool   `json:"disappeared"`
		BeforeTop    int    `json:"before_top"`
		AfterTop     int    `json:"after_top"`
		DeltaY       int    `json:"delta_y"`
		BeforeLeft   int    `json:"before_left"`
		AfterLeft    int    `json:"after_left"`
		DeltaX       int    `json:"delta_x"`
		BeforeHeight int    `json:"before_height"`
		AfterHeight  int    `json:"after_height"`
		DeltaHeight  int    `json:"delta_height"`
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

	// uxDOMMetrics holds live browser DOM and geometry observations at one viewport.
	uxDOMMetrics struct {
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

	// uxDiagramMetric summarizes one embedded diagram SVG's rendered screen typography.
	uxDiagramMetric struct {
		Width            int     `json:"width"`
		Height           int     `json:"height"`
		TextNodes        int     `json:"text_nodes"`
		MaxFontPx        float64 `json:"max_font_px"`
		MinPrimaryFontPx float64 `json:"min_primary_font_px"`
		VisibleOnCanvas  bool    `json:"visible_on_canvas"`
		BoldTextNodes    int     `json:"bold_text_nodes"`
	}
)

// TestUXScenariosInBrowser drives all four scripted zero-LLM UX scenarios
// against a real Highbay project server in Chromium and verifies live rendering,
// CSP cleanliness, zero horizontal overflow across viewports, and focus/draft
// preservation across live updates.
func TestUXScenariosInBrowser(t *testing.T) {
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

	previewBin := filepath.Join(t.TempDir(), "uxpreview")
	buildCmd := exec.CommandContext(t.Context(), "go", "build", "-o", previewBin, "./internal/uxplayer/cmd/uxpreview")
	buildCmd.Dir = repoRoot
	buildOut, err := buildCmd.CombinedOutput()
	require.NoError(t, err, "build uxpreview helper:\n%s", buildOut)

	buildCache := os.Getenv("HIGHBAY_UX_BUILD_CACHE")
	if buildCache == "" {
		buildCache = os.Getenv("HIGHBAY_TEST_BUILD_CACHE")
	}
	if buildCache == "" {
		buildCache = filepath.Join(t.TempDir(), "go-cache")
	}
	require.NoError(t, os.MkdirAll(buildCache, 0o700))

	scenarios := []string{
		"build-turn-pause",
		"verify-repair-recovery",
		"identity-wake-spoof",
		"design-scale-reading",
	}
	if only := strings.TrimSpace(os.Getenv("HIGHBAY_UX_SCENARIOS")); only != "" {
		scenarios = strings.Split(only, ",")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	player, err := uxplayer.New(ctx, uxplayer.Config{
		Root:       t.TempDir(),
		Source:     repoRoot,
		BuildCache: buildCache,
		Executable: previewBin,
	}, scenarios[0])
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, player.Close()) })

	browser := project.StartTestBrowser(t, executable, t.TempDir())
	t.Cleanup(func() { browser.StopAndCheck(t) })

	viewports := []uxViewport{
		{Name: "desktop", Width: 1440, Height: 900, Mobile: false},
		{Name: "phone", Width: 390, Height: 844, Mobile: true},
	}
	if os.Getenv("HIGHBAY_UX_VIEWPORTS") == "full" {
		viewports = []uxViewport{
			{Name: "wide", Width: 1920, Height: 1080, Mobile: false},
			{Name: "desktop", Width: 1440, Height: 900, Mobile: false},
			{Name: "laptop", Width: 1280, Height: 820, Mobile: false},
			{Name: "phone", Width: 390, Height: 844, Mobile: true},
		}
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

	strict := os.Getenv("HIGHBAY_UX_STRICT") == "1"
	for _, sc := range report.Scenarios {
		t.Run(sc.Scenario, func(t *testing.T) {
			assert.Empty(t, sc.CSPViolations, "CSP violations in %s", sc.Scenario)
			assert.Empty(t, sc.Exceptions, "uncaught page exceptions in %s", sc.Scenario)
			assert.Empty(t, sc.ConsoleErrors, "console errors in %s", sc.Scenario)
			assert.NotEmpty(t, sc.Steps, "scenario %s must execute milestones", sc.Scenario)

			// Assert invariants that already pass on the current workspace, including
			// Wave 2's invariant 0px horizontal stability on global top-bar controls
			// and the change stage stepper across live updates.
			for _, st := range sc.Steps {
				assert.False(t, st.FailureVanished, "%s/%s verification failure vanished during repair", sc.Scenario, st.StepName)
				assert.Empty(t, st.Metrics.StopwatchMatches, "%s/%s active stopwatch timers in chrome", sc.Scenario, st.StepName)
				assert.False(t, st.TickedOver1s, "%s/%s status text ticked over 1s", sc.Scenario, st.StepName)
				for vpName, m := range st.ViewportMetrics {
					assert.Equal(t, 0, m.OverflowPx, "%s/%s (%s) horizontal overflow", sc.Scenario, st.StepName, vpName)
				}
				if st.Phase == "transition" && !st.RouteChanged {
					if sc.Scenario == "build-turn-pause" || sc.Scenario == "verify-repair-recovery" {
						assert.LessOrEqual(t, st.CLSDelta, 0.01, "%s/%s layout shift CLS %.4f", sc.Scenario, st.StepName, st.CLSDelta)
					}
					for _, delta := range st.AnchorDeltas {
						switch delta.Anchor {
						case "project_name", "agents_toggle", "stage_stepper":
							assert.False(t, delta.Disappeared, "%s/%s global chrome anchor %s disappeared", sc.Scenario, st.StepName, delta.Anchor)
							assert.Equal(t, 0, delta.DeltaX, "%s/%s global chrome anchor %s shifted horizontally %dpx", sc.Scenario, st.StepName, delta.Anchor, delta.DeltaX)
						case "needs_you":
							if !delta.Disappeared {
								assert.Equal(t, 0, delta.DeltaX, "%s/%s global chrome anchor %s shifted horizontally %dpx", sc.Scenario, st.StepName, delta.Anchor, delta.DeltaX)
							}
						case "stage_heading", "build_pipeline", "build_services", "acceptance_tests", "verification_card", "first_worker_card":
							if sc.Scenario == "build-turn-pause" || sc.Scenario == "verify-repair-recovery" {
								assert.False(t, delta.Disappeared, "%s/%s anchor %s disappeared", sc.Scenario, st.StepName, delta.Anchor)
								assert.LessOrEqual(t, absInt(delta.DeltaY), 4, "%s/%s anchor %s jumped vertically %dpx", sc.Scenario, st.StepName, delta.Anchor, delta.DeltaY)
							}
						}
					}
				}
			}
			for _, tab := range sc.DesignTabs {
				for vpName, m := range tab.ViewportMetrics {
					assert.Equal(t, 0, m.OverflowPx, "%s/%s (%s) horizontal overflow", sc.Scenario, tab.Tab, vpName)
				}
			}
			switch sc.Scenario {
			case "build-turn-pause":
				require.NotNil(t, sc.DraftPreservation)
				assert.True(t, sc.DraftPreservation.Exercised, "draft preservation probe must run")
				assert.True(t, sc.DraftPreservation.DraftPreserved, "unsent draft must survive a live server update")
				assert.True(t, sc.DraftPreservation.FocusPreserved, "composer focus must survive a live server update")
				between := uxMilestone(t, sc, "workers-between-turns")
				assert.Equal(t, 6, between.Metrics.ChecklistCount, "selected worker checklist stays visible during idle")
				assert.Equal(t, 2, countWorkerRowsWithSteps(between.Metrics.BuildStageRows, "of 6 steps"),
					"both active worker rows retain their 6-step summary during idle")
				assert.False(t, between.ChecklistVanished)
			case "identity-wake-spoof":
				require.NotNil(t, sc.ReplyAction)
				assert.Equal(t, "Architect", sc.ReplyAction.Sender, "the original Architect's channel label")
				assert.True(t, sc.ReplyAction.Sent, "Architect question reply must be sent via the UI")
				require.NotNil(t, sc.ReplacementReply)
				assert.Equal(t, "needs_you", sc.ReplacementReply.Opened)
				assert.Equal(t, "Architect", sc.ReplacementReply.Sender, "the restarted Architect's channel label")
				assert.True(t, sc.ReplacementReply.Sent, "the restarted Architect receives a reply to its own question")
				assert.Regexp(t, `^@[^\s]+$`, sc.LookalikeSender, "an unassigned peer keeps its own channel label")
			case "verify-repair-recovery":
				require.NotNil(t, sc.ValidateAction)
				assert.True(t, sc.ValidateAction.MergedClicked, "Approve and merge must be exercised in Validate")
				require.Len(t, sc.DesignTabs, 7, "the real merge journey also reopens the saved result and Models")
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
				assert.Zero(t, assigned.Metrics.ChecklistCount, "reading repair must not restore the previous checklists")
				assert.Zero(t, countWorkerRowsWithSteps(assigned.Metrics.BuildStageRows, "of 6 steps"),
					"reading repair must not restore previous worker step summaries")
				idle := uxMilestone(t, sc, "repair-workers-idle")
				assert.Equal(t, 6, idle.Metrics.ChecklistCount, "selected repair checklist stays visible during idle")
				assert.Equal(t, 3, countWorkerRowsWithSteps(idle.Metrics.BuildStageRows, "of 6 steps"),
					"all three repair service rows retain their 6-step summary during idle")
				assert.False(t, idle.ChecklistVanished)
			case "design-scale-reading":
				assert.Len(t, sc.DesignTabs, 6, "must visit all five Design Studio tabs plus a multi-service flow")
				assertDesignReadingInvariants(t, sc)
			}

			logScenarioAudit(t, sc)
			if strict {
				assertStrictUXInvariants(t, sc)
			}
		})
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

// logScenarioAudit prints a concise per-scenario summary of layout stability,
// per-worker checklist continuity, calm-time, plumbing, and clipped-input metrics.
func logScenarioAudit(t *testing.T, sc uxScenarioReport) {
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
	t.Logf("%s: steps=%d maxCLS=%.4f vanishedChecklists=%d vanishedFailures=%d stopwatches=%d rawHandles=%d rawSnakeBranches=%d clippedInputs=%d wakeEvents=%d",
		sc.Scenario, sc.TotalSteps, maxCLS, vanishedSteps, vanishedFailures, stopwatches, rawHandles, rawSnakes, clipped, len(sc.WakeLog))
}

// assertDesignReadingInvariants enforces design reading, responsive diagram,
// typography floor/ceiling, unclipped input, and docked Goa source invariants.
func assertDesignReadingInvariants(t *testing.T, sc uxScenarioReport) {
	t.Helper()
	for _, tab := range sc.DesignTabs {
		for vpName, m := range tab.ViewportMetrics {
			assert.Empty(t, m.RawHandles, "%s/%s (%s) raw handles", sc.Scenario, tab.Tab, vpName)
			assert.Empty(t, m.RawAtTokens, "%s/%s (%s) raw @service/@flow tokens", sc.Scenario, tab.Tab, vpName)
			assert.Empty(t, m.RawSnakeBranches, "%s/%s (%s) raw snake_case branches", sc.Scenario, tab.Tab, vpName)
			assert.Empty(t, m.ClippedInputs, "%s/%s (%s) clipped inputs", sc.Scenario, tab.Tab, vpName)
			assert.Equal(t, 0, m.OpenDiagramLinks, "%s/%s (%s) redundant Open diagram links", sc.Scenario, tab.Tab, vpName)
			for _, diag := range m.Diagrams {
				assert.True(t, diag.VisibleOnCanvas, "%s/%s (%s) diagram pushed off canvas", sc.Scenario, tab.Tab, vpName)
				assert.LessOrEqual(t, diag.MaxFontPx, 17.5, "%s/%s (%s) diagram font %.1fpx oversized", sc.Scenario, tab.Tab, vpName, diag.MaxFontPx)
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
			require.NotNil(t, tab.ResizeZoomCheck, "architecture resize/zoom probe must run")
			assert.True(t, tab.ResizeZoomCheck.VisiblePhone, "architecture diagram must remain visible after desktop->phone resize")
			assert.True(t, tab.ResizeZoomCheck.VisibleDesktopAfter, "architecture diagram must remain visible after phone->desktop resize")
			assert.True(t, tab.ResizeZoomCheck.ZoomPreserved, "user zoom scale must survive desktop->phone->desktop resize (%+v)", tab.ResizeZoomCheck)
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

// assertStrictUXInvariants enforces the remaining target UX gates (enabled
// locally via HIGHBAY_UX_STRICT=1 until each fixing PR promotes them).
func assertStrictUXInvariants(t *testing.T, sc uxScenarioReport) {
	t.Helper()
	for _, st := range sc.Steps {
		assert.False(t, st.ChecklistVanished, "%s/%s worker checklist vanished: %+v", sc.Scenario, st.StepName, st.VanishedWorkers)
		assert.False(t, st.FailureVanished, "%s/%s verification failure vanished during repair", sc.Scenario, st.StepName)
		assert.Empty(t, st.Metrics.StopwatchMatches, "%s/%s active stopwatch timers in chrome", sc.Scenario, st.StepName)
		assert.False(t, st.TickedOver1s, "%s/%s status text ticked over 1s", sc.Scenario, st.StepName)
		for vpName, m := range st.ViewportMetrics {
			assert.Empty(t, m.RawHandles, "%s/%s (%s) leaked raw agent handles", sc.Scenario, st.StepName, vpName)
			assert.Empty(t, m.RawAtTokens, "%s/%s (%s) leaked raw @service/@flow tokens", sc.Scenario, st.StepName, vpName)
			assert.Empty(t, m.RawSnakeBranches, "%s/%s (%s) leaked snake_case branch IDs", sc.Scenario, st.StepName, vpName)
			assert.Empty(t, m.ClippedInputs, "%s/%s (%s) clipped text inputs", sc.Scenario, st.StepName, vpName)
		}
		if st.Phase == "transition" && !st.RouteChanged {
			assert.LessOrEqual(t, st.CLSDelta, 0.01, "%s/%s layout shift CLS %.4f", sc.Scenario, st.StepName, st.CLSDelta)
			for _, delta := range st.AnchorDeltas {
				assert.False(t, delta.Disappeared, "%s/%s anchor %s disappeared", sc.Scenario, st.StepName, delta.Anchor)
				assert.LessOrEqual(t, absInt(delta.DeltaY), 4, "%s/%s anchor %s jumped vertically %dpx", sc.Scenario, st.StepName, delta.Anchor, delta.DeltaY)
				assert.LessOrEqual(t, absInt(delta.DeltaX), 4, "%s/%s anchor %s shifted horizontally %dpx", sc.Scenario, st.StepName, delta.Anchor, delta.DeltaX)
			}
		}
	}
	for _, tab := range sc.DesignTabs {
		for vpName, m := range tab.ViewportMetrics {
			assert.Empty(t, m.RawHandles, "%s/%s (%s) raw handles", sc.Scenario, tab.Tab, vpName)
			assert.Empty(t, m.RawAtTokens, "%s/%s (%s) raw @service/@flow tokens", sc.Scenario, tab.Tab, vpName)
			assert.Empty(t, m.RawSnakeBranches, "%s/%s (%s) raw snake_case branches", sc.Scenario, tab.Tab, vpName)
			assert.Empty(t, m.ClippedInputs, "%s/%s (%s) clipped inputs", sc.Scenario, tab.Tab, vpName)
			assert.Equal(t, 0, m.OpenDiagramLinks, "%s/%s (%s) redundant Open diagram links", sc.Scenario, tab.Tab, vpName)
			for _, diag := range m.Diagrams {
				assert.LessOrEqual(t, diag.MaxFontPx, 17.5, "%s/%s (%s) diagram font %.1fpx oversized", sc.Scenario, tab.Tab, vpName, diag.MaxFontPx)
			}
		}
	}
}

// countWorkerRowsWithSteps counts visible Build service or acceptance-test
// tabs whose summary contains needle (for example "of 6 steps").
func countWorkerRowsWithSteps(rows []uxBuildStageRow, needle string) int {
	count := 0
	for _, row := range rows {
		if (row.Stage == "service" || row.Stage == "tests") && strings.Contains(row.Summary, needle) {
			count++
		}
	}
	return count
}

// absInt returns the non-negative magnitude of v.
func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
