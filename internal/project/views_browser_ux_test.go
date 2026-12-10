//go:build browser && (darwin || linux)

// This file runs Highbay's four scripted zero-LLM UX scenarios against the real
// project server, control plane, design evaluator, and embedded /views bundle in
// Chromium. Wave 0 asserts scenario completion, CSP cleanliness, zero uncaught
// page errors, and emits structured transition-stability, checklist-continuity,
// calm-time, plumbing, diagram-typography, and input-geometry metrics plus
// optional desktop/phone light/dark filmstrips (HIGHBAY_UX_CAPTURE_DIR).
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
		DraftPreservation *uxDraftPreservation `json:"draft_preservation,omitempty"`
		RecoveryAction    *uxRecoveryAction    `json:"recovery_action,omitempty"`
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

	// uxReplyAction records whether the browser answered the Architect via Needs you.
	uxReplyAction struct {
		Opened string `json:"opened"`
		Sent   bool   `json:"sent"`
	}

	// uxDraftPreservation records whether focus and unsent draft survived a live update.
	uxDraftPreservation struct {
		Exercised      bool `json:"exercised"`
		DraftPreserved bool `json:"draft_preserved"`
		FocusPreserved bool `json:"focus_preserved"`
	}

	// uxRecoveryAction records whether Build required a manual recovery click.
	uxRecoveryAction struct {
		Clicked     bool   `json:"clicked"`
		ButtonLabel string `json:"button_label"`
	}

	// uxValidateAction records navigating to Validate and clicking Approve and merge.
	uxValidateAction struct {
		OpenedVia     string         `json:"opened_via"`
		MergeButton   string         `json:"merge_button"`
		MergedClicked bool           `json:"merged_clicked"`
		Metrics       uxDOMMetrics   `json:"metrics"`
		Captures      []string       `json:"captures"`
	}

	// uxStepReport records one scenario milestone's transition measurements and captures.
	uxStepReport struct {
		StepIndex         int             `json:"step_index"`
		StepName          string          `json:"step_name"`
		Phase             string          `json:"phase"`
		Summary           string          `json:"summary"`
		CLSDelta          float64         `json:"cls_delta"`
		AnchorDeltas      []uxAnchorDelta `json:"anchor_deltas"`
		ChecklistVanished bool            `json:"checklist_vanished"`
		FailureVanished   bool            `json:"failure_vanished"`
		TickedOver1s      bool            `json:"ticked_over_1s"`
		BeforeCapture     string          `json:"before_capture,omitempty"`
		Metrics           uxDOMMetrics    `json:"metrics"`
		Captures          []string        `json:"captures"`
	}

	// uxAnchorDelta measures layout drift on one structural page anchor across a live update.
	uxAnchorDelta struct {
		Anchor       string `json:"anchor"`
		BeforeTop    int    `json:"before_top"`
		AfterTop     int    `json:"after_top"`
		DeltaY       int    `json:"delta_y"`
		BeforeHeight int    `json:"before_height"`
		AfterHeight  int    `json:"after_height"`
		DeltaHeight  int    `json:"delta_height"`
	}

	// uxTabReport records metrics and captures for one explored Design/Validate view.
	uxTabReport struct {
		Tab      string       `json:"tab"`
		Metrics  uxDOMMetrics `json:"metrics"`
		Captures []string     `json:"captures"`
	}

	// uxDOMMetrics holds live browser DOM and geometry observations at one milestone.
	uxDOMMetrics struct {
		URL              string            `json:"url"`
		Title            string            `json:"title"`
		ViewportWidth    int               `json:"viewport_width"`
		ScrollWidth      int               `json:"scroll_width"`
		OverflowPx       int               `json:"overflow_px"`
		CLSTotal         float64           `json:"cls_total"`
		LayoutShiftCount int               `json:"layout_shift_count"`
		ChecklistCount   int               `json:"checklist_count"`
		FailureNotices   []string          `json:"failure_notices"`
		StopwatchMatches []string          `json:"stopwatch_matches"`
		RawHandles       []string          `json:"raw_handles"`
		RawAtTokens      []string          `json:"raw_at_tokens"`
		RawSnakeBranches []string          `json:"raw_snake_branches"`
		ClippedInputs    []uxClippedInput  `json:"clipped_inputs"`
		Diagrams         []uxDiagramMetric `json:"diagrams"`
		OutlineCount     int               `json:"outline_count"`
		OpenDiagramLinks int               `json:"open_diagram_links"`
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
		Width         int     `json:"width"`
		Height        int     `json:"height"`
		TextNodes     int     `json:"text_nodes"`
		MaxFontPx     float64 `json:"max_font_px"`
		BoldTextNodes int     `json:"bold_text_nodes"`
	}
)

// TestUXScenariosInBrowser drives all four scripted zero-LLM UX scenarios
// against a real Highbay project server in Chromium and records transition
// stability, continuity, plumbing, and layout metrics (plus optional filmstrips).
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

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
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

	input := uxHarnessInput{
		DevTools:         browser.DevTools(),
		Origin:           player.Current().Origin,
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

			logScenarioAudit(t, sc)
			if strict {
				assertStrictUXInvariants(t, sc)
			}
		})
	}
}

// logScenarioAudit prints a concise per-scenario summary of layout stability,
// continuity, calm-time, plumbing, and diagram metrics for human and CI review.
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
		rawHandles += len(st.Metrics.RawHandles)
		rawSnakes += len(st.Metrics.RawSnakeBranches)
		clipped += len(st.Metrics.ClippedInputs)
	}
	for _, tab := range sc.DesignTabs {
		rawHandles += len(tab.Metrics.RawHandles)
		rawSnakes += len(tab.Metrics.RawSnakeBranches)
		clipped += len(tab.Metrics.ClippedInputs)
	}
	t.Logf("%s: steps=%d maxCLS=%.4f vanishedChecklists=%d vanishedFailures=%d stopwatches=%d rawHandles=%d rawSnakeBranches=%d clippedInputs=%d wakeEvents=%d",
		sc.Scenario, sc.TotalSteps, maxCLS, vanishedSteps, vanishedFailures, stopwatches, rawHandles, rawSnakes, clipped, len(sc.WakeLog))
}

// assertStrictUXInvariants enforces the Wave 1–3 target UX gates (enabled locally
// via HIGHBAY_UX_STRICT=1 against v0.3.0 to prove every check fails red first,
// and promoted to unconditional assertions in each Wave 1–3 PR).
func assertStrictUXInvariants(t *testing.T, sc uxScenarioReport) {
	t.Helper()
	for _, st := range sc.Steps {
		assert.Equal(t, 0, st.Metrics.OverflowPx, "%s/%s horizontal overflow", sc.Scenario, st.StepName)
		assert.False(t, st.ChecklistVanished, "%s/%s checklist vanished across live update", sc.Scenario, st.StepName)
		assert.False(t, st.FailureVanished, "%s/%s verification failure vanished during repair", sc.Scenario, st.StepName)
		assert.Empty(t, st.Metrics.StopwatchMatches, "%s/%s active stopwatch timers in chrome", sc.Scenario, st.StepName)
		assert.False(t, st.TickedOver1s, "%s/%s status text ticked over 1s", sc.Scenario, st.StepName)
		assert.Empty(t, st.Metrics.RawHandles, "%s/%s leaked raw agent handles", sc.Scenario, st.StepName)
		assert.Empty(t, st.Metrics.RawAtTokens, "%s/%s leaked raw @service/@flow tokens", sc.Scenario, st.StepName)
		assert.Empty(t, st.Metrics.RawSnakeBranches, "%s/%s leaked snake_case branch IDs", sc.Scenario, st.StepName)
		assert.Empty(t, st.Metrics.ClippedInputs, "%s/%s clipped text inputs", sc.Scenario, st.StepName)
		if st.Phase == "transition" {
			assert.LessOrEqual(t, st.CLSDelta, 0.01, "%s/%s layout shift CLS %.4f", sc.Scenario, st.StepName, st.CLSDelta)
			for _, delta := range st.AnchorDeltas {
				assert.LessOrEqual(t, absInt(delta.DeltaY), 4, "%s/%s anchor %s jumped %dpx", sc.Scenario, st.StepName, delta.Anchor, delta.DeltaY)
			}
		}
	}
	if sc.Scenario == "verify-repair-recovery" && sc.RecoveryAction != nil {
		assert.False(t, sc.RecoveryAction.Clicked, "ended managed Builder must auto-resume without manual Start click")
	}
	for _, tab := range sc.DesignTabs {
		assert.Equal(t, 0, tab.Metrics.OverflowPx, "%s/%s horizontal overflow", sc.Scenario, tab.Tab)
		assert.Empty(t, tab.Metrics.RawHandles, "%s/%s raw handles", sc.Scenario, tab.Tab)
		assert.Empty(t, tab.Metrics.RawAtTokens, "%s/%s raw @service/@flow tokens", sc.Scenario, tab.Tab)
		assert.Empty(t, tab.Metrics.RawSnakeBranches, "%s/%s raw snake_case branches", sc.Scenario, tab.Tab)
		assert.Empty(t, tab.Metrics.ClippedInputs, "%s/%s clipped inputs", sc.Scenario, tab.Tab)
		assert.Equal(t, 0, tab.Metrics.OpenDiagramLinks, "%s/%s redundant Open diagram links", sc.Scenario, tab.Tab)
		for _, diag := range tab.Metrics.Diagrams {
			assert.LessOrEqual(t, diag.MaxFontPx, 17.5, "%s/%s diagram font %.1fpx oversized", sc.Scenario, tab.Tab, diag.MaxFontPx)
		}
	}
}

// absInt returns the non-negative magnitude of v.
func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
