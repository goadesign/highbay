//go:build browser && (darwin || linux)

// This file proves in a real Chromium-family browser what jsdom tests cannot:
// Content-Security-Policy and framing enforcement, real Sec-Fetch-Site wire
// headers, origin-scoped localStorage with zero cookies, responsive 3-surface
// Studio geometry across [1440, 1280, 960, 768, 375, 320] with zero horizontal
// overflow, vertical Story step wrapping, first-question-in-initial-viewport,
// >= 60% Architect message log height, and live WebSocket terminal attachment
// with Ctrl+Shift+Escape focus escape.
package project

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/testmodule"
)

type (
	// browserInput configures one browser_harness.cjs run.
	browserInput struct {
		DevTools         string           `json:"devtools"`
		StudioLayout     bool             `json:"studio_layout,omitempty"`
		TerminalWS       bool             `json:"terminal_ws,omitempty"`
		Onboarding       *onboardingInput `json:"onboarding,omitempty"`
		CaptureDirectory string           `json:"capture_directory,omitempty"`
		Origin           string           `json:"origin"`
		SameSiteOrigin   string           `json:"same_site_origin,omitempty"`
		CrossSiteOrigin  string           `json:"cross_site_origin,omitempty"`
		Link             string           `json:"link"`
		ChangeIDs        []string         `json:"change_ids"`
		StoryChangeID    string           `json:"story_change_id,omitempty"`
		ConfirmBody      string           `json:"confirm_body,omitempty"`
	}

	// onboardingInput binds the first proposal to the isolated test project.
	onboardingInput struct {
		Guide    string          `json:"guide"`
		Proposal json.RawMessage `json:"proposal"`
	}

	// browserFacts mirrors browser_harness.cjs stdout with DisallowUnknownFields.
	browserFacts struct {
		Browser struct {
			Product   string `json:"product"`
			Protocol  string `json:"protocol"`
			UserAgent string `json:"user_agent"`
		} `json:"browser"`
		Views        viewsFacts              `json:"views,omitempty"`
		Framing      framingFacts            `json:"framing,omitempty"`
		OtherPages   []otherPageFacts        `json:"other_pages,omitempty"`
		Story        storyFacts              `json:"story,omitempty"`
		Responsive   []responsiveWidthFacts  `json:"responsive,omitempty"`
		Reload       reloadFacts             `json:"reload,omitempty"`
		LinkRecovery linkRecoveryFacts       `json:"link_recovery,omitempty"`
		Studio       *studioLayoutAssertions `json:"studio,omitempty"`
	}

	// studioLayoutAssertions records real-browser 3-surface Studio geometry and terminal facts.
	studioLayoutAssertions struct {
		Desktop struct {
			ViewportWidth                    int     `json:"viewport_width"`
			ViewportHeight                   int     `json:"viewport_height"`
			DocumentScrollWidth              int     `json:"document_scroll_width"`
			QuestionVisibleInInitialViewport bool    `json:"question_visible_in_initial_viewport"`
			QuestionBottom                   int     `json:"question_bottom"`
			RailHeight                       int     `json:"rail_height"`
			FeedHeight                       int     `json:"feed_height"`
			FeedShare                        float64 `json:"feed_share"`
			PrimaryButtonCount               int     `json:"primary_button_count"`
			// ComposerRight and RailRight are the right edges of the
			// conversation's composer and of the rail that holds it;
			// TerminalBesideName is whether the Architect's Terminal button
			// sits on the line of its name in the Team rail.
			// RailWidened is whether the keyboard widened the rail, and
			// CollapsedRailWidth the rail's width once collapsed after that
			// from the button on its edge. RailToggleFound is whether the
			// browser finds that button at both of its sides, over the
			// conversation's own edge that drags the rail's width.
			RailWidened        bool `json:"rail_widened"`
			CollapsedRailWidth int  `json:"collapsed_rail_width"`
			RailToggleFound    bool `json:"rail_toggle_found"`
			ComposerRight      int  `json:"composer_right"`
			RailRight          int  `json:"rail_right"`
			TerminalBesideName bool `json:"terminal_beside_name"`
		} `json:"desktop"`
		Phone struct {
			DocumentScrollWidth  int  `json:"document_scroll_width"`
			ViewportWidth        int  `json:"viewport_width"`
			MinTabHeight         int  `json:"min_tab_height"`
			ArchitectTabSwitched bool `json:"architect_tab_switched"`
			// MenuInFirstRow is whether the page's menu sits in the bar's
			// first row, right of the project's name; MenuPopoverInside
			// whether its popover opens inside the screen.
			MenuInFirstRow    bool `json:"menu_in_first_row"`
			MenuPopoverInside bool `json:"menu_popover_inside"`
			// WorkstreamsWidth is the width of the change switcher in the
			// bar's breadcrumb.
			WorkstreamsWidth int `json:"workstreams_width"`
			// WelcomeWithoutPrimary is whether the welcome's bar had no
			// button; WelcomeMenuFlushRight whether the menu then kept the
			// bar's right edge.
			WelcomeWithoutPrimary bool `json:"welcome_without_primary"`
			WelcomeMenuFlushRight bool `json:"welcome_menu_flush_right"`
		} `json:"phone"`
		Composer *struct {
			AttachmentPillRendered bool `json:"attachment_pill_rendered"`
			LeakedSecretInDOM      bool `json:"leaked_secret_in_dom"`
			PreservedSoftWrapDraft bool `json:"preserved_soft_wrap_draft"`
			CaretMovedUpInWrap     bool `json:"caret_moved_up_in_wrap"`
			RecalledOnFirstLine    bool `json:"recalled_on_first_line"`
		} `json:"composer,omitempty"`
		Terminal *struct {
			Connected      bool `json:"connected"`
			RenderedOutput bool `json:"rendered_output"`
			FitsViewport   bool `json:"fits_viewport"`
			HasResizeSash  bool `json:"has_resize_sash"`
			// NarrowHidesResize is whether the drawer's resize handle hides
			// at 1000px, narrower than the drawer needs for it.
			NarrowHidesResize bool   `json:"narrow_hides_resize"`
			HasInterrupt      bool   `json:"has_interrupt"`
			HasRestart        bool   `json:"has_restart"`
			HasStop           bool   `json:"has_stop"`
			ToggledClosed     bool   `json:"toggled_closed"`
			EscapedFocusID    string `json:"escaped_focus_id"`
		} `json:"terminal,omitempty"`
	}

	// responsiveWidthFacts records horizontal overflow and whether the Studio's
	// surface tabs (Design, Chat & team, Terminals) show at one width.
	responsiveWidthFacts struct {
		Width               int  `json:"width"`
		DocumentScrollWidth int  `json:"document_scroll_width"`
		ViewportWidth       int  `json:"viewport_width"`
		MobileTabsVisible   bool `json:"mobile_tabs_visible"`
	}

	// linkRecoveryFacts covers native reloads and deferred same-tab link recovery.
	linkRecoveryFacts struct {
		CleanReload      bool              `json:"clean_reload"`
		CleanRequests    []observedRequest `json:"clean_requests"`
		Deferred         bool              `json:"deferred"`
		DraftPreserved   bool              `json:"draft_preserved"`
		NoEarlyExchange  bool              `json:"no_early_exchange"`
		ResolvedReload   bool              `json:"resolved_reload"`
		ResolvedRequests []observedRequest `json:"resolved_requests"`
		UsedLinkReported bool              `json:"used_link_reported"`
	}

	// viewsFacts records initial load, network headers, storage, and CSP probes.
	viewsFacts struct {
		ChangeIDs          []string          `json:"change_ids"`
		ChangeListTimedOut bool              `json:"change_list_timed_out"`
		Href               string            `json:"href"`
		HistoryURLs        []string          `json:"history_urls"`
		CurrentHistoryURL  string            `json:"current_history_url"`
		TargetURL          string            `json:"target_url"`
		RequestsSettled    bool              `json:"requests_settled"`
		Requests           []observedRequest `json:"requests"`
		Storage            struct {
			LocalStorage   int    `json:"local_storage"`
			SessionStorage int    `json:"session_storage"`
			Cookie         string `json:"cookie"`
			IndexedDB      int    `json:"indexed_db"`
			BrowserCookies int    `json:"browser_cookies"`
		} `json:"storage"`
		LoadViolations         []violation       `json:"load_violations"`
		InjectedScriptRan      bool              `json:"injected_script_ran"`
		InjectedViolations     []violation       `json:"injected_violations"`
		ForeignFetch           string            `json:"foreign_fetch"`
		ForeignFetchViolations []violation       `json:"foreign_fetch_violations"`
		ForeignFetchRequests   []observedRequest `json:"foreign_fetch_requests"`
		SessionSeen            bool              `json:"session_seen"`
		Console                []string          `json:"console"`
	}

	// observedRequest is one network request recorded by DevTools with redacted credentials.
	observedRequest struct {
		ID          string            `json:"id"`
		Method      string            `json:"method"`
		URL         string            `json:"url"`
		Type        string            `json:"type"`
		PageHeaders map[string]string `json:"page_headers"`
		SentHeaders map[string]string `json:"sent_headers"`
		Status      int               `json:"status"`
		Failure     string            `json:"failure"`
	}

	// violation is one enforced CSP report.
	violation struct {
		EffectiveDirective string `json:"effective_directive"`
		ViolatedDirective  string `json:"violated_directive"`
		BlockedURI         string `json:"blocked_uri"`
		Disposition        string `json:"disposition"`
		SourceFile         string `json:"source_file"`
	}

	// framingFacts records what Chromium did when another origin framed /views.
	framingFacts struct {
		Frames    []observedFrame `json:"frames"`
		Navigated []observedFrame `json:"navigated"`
		Contexts  []struct {
			Origin    string `json:"origin"`
			FrameID   string `json:"frame_id"`
			IsDefault bool   `json:"is_default"`
		} `json:"contexts"`
		Requests []observedRequest `json:"requests"`
		Console  []string          `json:"console"`
	}

	// observedFrame describes one DevTools frame and its isolated-world inspection.
	observedFrame struct {
		ID             string `json:"id"`
		ParentID       string `json:"parent_id"`
		URL            string `json:"url"`
		SecurityOrigin string `json:"security_origin"`
		UnreachableURL string `json:"unreachable_url"`
		View           *struct {
			Href         string `json:"href"`
			Origin       string `json:"origin"`
			HasViewsRoot bool   `json:"has_views_root"`
			Text         string `json:"text"`
			Error        string `json:"error"`
		} `json:"view"`
	}

	// otherPageFacts records cross-origin and same-site fetch attempts.
	otherPageFacts struct {
		Origin                    string            `json:"origin"`
		WithoutCredentials        string            `json:"without_credentials"`
		WithSession               string            `json:"with_session"`
		ConfirmWithoutCredentials string            `json:"confirm_without_credentials"`
		ConfirmWithSession        string            `json:"confirm_with_session"`
		RequestsSettled           bool              `json:"requests_settled"`
		Requests                  []observedRequest `json:"requests"`
		Console                   []string          `json:"console"`
	}

	// storyFacts records the Studio opened on the story's change from the
	// Workstreams drawer: whether it opened, and whether its views stay
	// inside the stage without horizontal scroll. How the Flows view lays out
	// a long flow is TestStudioFrameInARealBrowser's to check, on the Studio
	// fixtures; this project's design is a Story of the earlier format, which
	// the Studio shows no flow for.
	storyFacts struct {
		Found               bool        `json:"found"`
		PanesRight          float64     `json:"panes_right"`
		StageRight          float64     `json:"stage_right"`
		DocumentScrollWidth int         `json:"document_scroll_width"`
		ViewportWidth       int         `json:"viewport_width"`
		Violations          []violation `json:"violations"`
	}

	// reloadFacts records live reload, sibling tab sharing, port isolation, and restart sign-out.
	reloadFacts struct {
		StayedSignedIn    bool              `json:"stayed_signed_in"`
		SiblingSignedIn   bool              `json:"sibling_signed_in"`
		OtherPortStorage  int               `json:"other_port_storage"`
		LiveRequests      []observedRequest `json:"live_requests"`
		SignedOutText     string            `json:"signed_out_text"`
		SignedOutTimedOut bool              `json:"signed_out_timed_out"`
		PostRestartStore  int               `json:"post_restart_storage"`
		Href              string            `json:"href"`
		PageRequests      []observedRequest `json:"page_requests"`
		DataRequestStatus json.RawMessage   `json:"data_request_status"`
		DataRequest       []observedRequest `json:"data_request"`
	}

	// otherOrigin serves framing and cross-origin probe pages.
	otherOrigin struct {
		server    *httptest.Server
		sameSite  string
		crossSite string
		probes    atomic.Int64
	}

	// storyRefresh decodes refresh_story / get_story_refresh responses.
	storyRefresh struct {
		State      string `json:"state"`
		OpID       string `json:"op_id"`
		Diagnostic string `json:"diagnostic"`
	}
)

const longStoryFlow = "audited-refund"

// TestViewsPageInARealBrowser verifies security, session lifecycle, responsive
// Studio geometry, and live WebSocket terminal attachment in Chromium.
func TestViewsPageInARealBrowser(t *testing.T) {
	t.Run("project session, security policy, and responsive Studio", checkViewsSessionInBrowser)
	t.Run("first-run onboarding, viewport geometry, and live terminal WebSocket", checkOnboardingAndStudioInBrowser)
}

// checkViewsSessionInBrowser verifies link exchange, Sec-Fetch-Site wire marks,
// zero cookies, CSP enforcement, framing refusal, cross-origin refusal, a
// change opened from Workstreams without horizontal scroll, responsive widths
// down to 320px, live reload, restart sign-out, and deferred #link= reload.
func checkViewsSessionInBrowser(t *testing.T) {
	executable := findBrowser(t)
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through its DevTools protocol")
	}
	skipWithoutNodeWebSocket(t, node)
	harness, err := filepath.Abs("../../ui/checkpoint/testing/browser_harness.cjs")
	require.NoError(t, err)

	vp := startViewsProject(t, controlplane.Options{WorkspaceDir: longStoryWorkspace(t)})
	origin := vp.state.Origin()
	guide := vp.agent(t, "guide")
	storyOp := evaluateStory(t, origin, guide)
	target := proposeChange(t, origin, guide, "chg-refunds", storyOp)
	confirmBody, err := genhighbay.EncodeConfirmIntentPayload(&genhighbay.ConfirmIntentPayload{
		ChangeID: target.ChangeID, RequestRevision: target.RequestRevision, Answers: map[string]string{}, Examples: target.Examples,
	})
	require.NoError(t, err)
	proposeChange(t, origin, guide, "chg-invoices", storyOp)
	proposeChange(t, origin, guide, "chg-story", storyOp)
	changeIDs := []string{"chg-refunds", "chg-invoices", "chg-story"}
	link, err := vp.link()
	require.NoError(t, err)

	other := startOtherOrigin(t, origin+"/views")
	browser := startBrowser(t, executable, t.TempDir())
	facts := driveBrowser(t, node, harness, browserInput{
		DevTools:        browser.devtools,
		Origin:          origin,
		SameSiteOrigin:  other.sameSite,
		CrossSiteOrigin: other.crossSite,
		Link:            link,
		ChangeIDs:       changeIDs,
		StoryChangeID:   "chg-story",
		ConfirmBody:     string(confirmBody),
	})
	targetAfter := readChange(t, origin, guide, target.ChangeID)

	t.Run("link exchanged once, scrubbed from address, and the changes listed in Workstreams", func(t *testing.T) {
		assert.False(t, facts.Views.ChangeListTimedOut)
		assert.ElementsMatch(t, changeIDs, facts.Views.ChangeIDs)
		exchanges := requestsTo(facts.Views.Requests, http.MethodPost, "/project/browser-session")
		if assert.Len(t, exchanges, 1) {
			assert.Equal(t, http.StatusCreated, exchanges[0].Status)
		}
		assert.Equal(t, origin+"/views", facts.Views.Href)
		assert.Equal(t, origin+"/views", facts.Views.CurrentHistoryURL)
		assert.Equal(t, origin+"/views", facts.Views.TargetURL)
		for _, address := range append([]string{facts.Views.Href, facts.Views.TargetURL}, facts.Views.HistoryURLs...) {
			assert.NotContains(t, address, link)
		}
	})

	t.Run("browser sent same-origin marks and server accepted", func(t *testing.T) {
		assert.True(t, facts.Views.RequestsSettled)
		data := pageFetches(facts.Views.Requests)
		assert.NotEmpty(t, requestsTo(data, http.MethodGet, "/changes"))
		assert.NotEmpty(t, requestsTo(data, http.MethodGet, "/change-updates"))
		for _, r := range data {
			if !assert.NotNil(t, r.SentHeaders, "%s %s", r.Method, r.URL) {
				continue
			}
			assert.Equal(t, "same-origin", r.SentHeaders["sec-fetch-site"])
			assert.Equal(t, vp.state.Address(), r.SentHeaders["host"])
			if pathOf(r.URL) == "/project/browser-session" && r.Method == http.MethodPost {
				assert.NotContains(t, r.SentHeaders, "authorization")
			} else {
				assert.Equal(t, "Bearer <redacted>", r.SentHeaders["authorization"])
			}
			if r.Method != http.MethodGet {
				assert.Equal(t, origin, r.SentHeaders["origin"])
			}
		}
	})

	t.Run("origin-scoped localStorage session with zero cookies", func(t *testing.T) {
		storage := facts.Views.Storage
		assert.Equal(t, 1, storage.LocalStorage)
		assert.Zero(t, storage.SessionStorage)
		assert.Empty(t, storage.Cookie)
		assert.Zero(t, storage.IndexedDB)
		assert.Zero(t, storage.BrowserCookies)
	})

	t.Run("CSP blocks inline script injection and foreign fetches with zero load violations", func(t *testing.T) {
		assert.Empty(t, facts.Views.LoadViolations)
		assert.False(t, facts.Views.InjectedScriptRan)
		assert.True(t, hasViolation(facts.Views.InjectedViolations, "script-src-elem", "inline"))
		assert.True(t, strings.HasPrefix(facts.Views.ForeignFetch, "refused: TypeError"))
		assert.True(t, hasViolation(facts.Views.ForeignFetchViolations, "connect-src", other.sameSite+"/csp-probe"))
		assert.Zero(t, other.probes.Load())
	})

	t.Run("framing is refused", func(t *testing.T) {
		framed := requestsTo(facts.Framing.Requests, http.MethodGet, "/views")
		if assert.Len(t, framed, 1) {
			assert.Equal(t, "iframe", framed[0].SentHeaders["sec-fetch-dest"])
		}
		for _, frame := range facts.Framing.Frames {
			assert.NotEqual(t, origin, frame.SecurityOrigin)
			if frame.ParentID != "" && assert.NotNil(t, frame.View) {
				assert.False(t, frame.View.HasViewsRoot)
			}
		}
		assert.True(t, containsText(facts.Framing.Console, "frame-ancestors"))
	})

	t.Run("other origins cannot read or confirm changes", func(t *testing.T) {
		assert.True(t, facts.Views.SessionSeen)
		require.Len(t, facts.OtherPages, 2)
		for _, page := range facts.OtherPages {
			assert.True(t, page.RequestsSettled)
			assert.Equal(t, "answered: opaque 0", page.WithoutCredentials)
			assert.True(t, strings.HasPrefix(page.WithSession, "refused: TypeError"))
			assert.Equal(t, "answered: opaque 0", page.ConfirmWithoutCredentials)
			assert.True(t, strings.HasPrefix(page.ConfirmWithSession, "refused: TypeError"))
		}
		assert.Equal(t, controlplane.StatusNeedsConfirmation, targetAfter.Status)
		assert.Nil(t, targetAfter.ConfirmedBy)
	})

	t.Run("the story's change opens from Workstreams with zero horizontal scroll", func(t *testing.T) {
		story := facts.Story
		require.True(t, story.Found)
		assert.LessOrEqual(t, story.PanesRight, story.StageRight+1)
		assert.LessOrEqual(t, story.DocumentScrollWidth, story.ViewportWidth)
		assert.Empty(t, story.Violations)
	})

	t.Run("zero horizontal overflow across [1440, 1280, 960, 768, 375, 320]", func(t *testing.T) {
		require.Len(t, facts.Responsive, 6)
		for _, r := range facts.Responsive {
			assert.LessOrEqual(t, r.DocumentScrollWidth, r.ViewportWidth, "horizontal overflow at %dpx", r.Width)
			assert.Equal(t, r.Width < 1080, r.MobileTabsVisible, "mobile surface switcher visibility at %dpx", r.Width)
		}
	})

	t.Run("live reload, sibling tab sharing, port isolation, and restart sign-out", func(t *testing.T) {
		assert.True(t, facts.Reload.StayedSignedIn)
		assert.True(t, facts.Reload.SiblingSignedIn)
		assert.Zero(t, facts.Reload.OtherPortStorage)
		assert.False(t, facts.Reload.SignedOutTimedOut)
		assert.Contains(t, facts.Reload.SignedOutText, "highbay")
		assert.Contains(t, facts.Reload.SignedOutText, "/highbay")
		assert.Zero(t, facts.Reload.PostRestartStore)
		assert.JSONEq(t, strconv.Itoa(http.StatusUnauthorized), string(facts.Reload.DataRequestStatus))
	})

	t.Run("deferred same-tab links preserve edits until resolved", func(t *testing.T) {
		got := facts.LinkRecovery
		assert.True(t, got.CleanReload)
		assert.True(t, got.Deferred)
		assert.True(t, got.DraftPreserved)
		assert.True(t, got.NoEarlyExchange)
		assert.True(t, got.ResolvedReload)
		assert.True(t, got.UsedLinkReported)
	})

	t.Run("browser ended cleanly", func(t *testing.T) {
		assert.Contains(t, facts.Browser.UserAgent, "HeadlessChrome")
		browser.stopAndCheck(t)
	})
}

// checkOnboardingAndStudioInBrowser verifies the Studio's welcome, 1280x820
// desktop geometry (the first question to settle in the initial viewport,
// >= 60% Architect chat log height, single primary button), 375x800 phone
// surface tabs and touch targets, light/dark screenshots, and the live
// WebSocket terminal stream opened from the Team rail with Ctrl+Shift+Escape
// focus escape.
func checkOnboardingAndStudioInBrowser(t *testing.T) {
	executable := findBrowser(t)
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through its DevTools protocol")
	}
	skipWithoutNodeWebSocket(t, node)
	harness, err := filepath.Abs("../../ui/checkpoint/testing/browser_harness.cjs")
	require.NoError(t, err)

	capture := os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR")
	if capture == "" {
		capture = t.TempDir()
	}
	require.NoError(t, os.MkdirAll(capture, 0o700))

	state := testState(t)
	fakes, dependencies := fixtureTeam(t.Context())
	server, err := NewServer(state, func() {}, dependencies)
	require.NoError(t, err)
	cp, err := controlplane.New(controlplane.Options{
		CardsDir:     state.CardsDir(),
		WorkspaceDir: state.Record.Directory,
		Team:         &controlplane.TeamBinding{Owner: state.Record.Owner, Service: server},
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })

	app := http.NewServeMux()
	app.Handle("GET /views", controlplane.ViewsPage())
	app.Handle("/", controlplane.NewHTTPHandler(cp, server.Authenticate))
	listener, err := net.Listen("tcp", state.Address())
	require.NoError(t, err)
	httpSrv := &http.Server{Handler: server.Handler(app)}
	go func() { _ = httpSrv.Serve(listener) }()
	t.Cleanup(func() { _ = httpSrv.Close() })

	// Register Architect with a live terminal backed by fakes.core.stream so the
	// browser attaches over the real generated WebSocket and renders PTY output.
	agentRec, err := registerTestAgent(server, "guide", "guide", state.Record.Directory)
	require.NoError(t, err)
	credBytes, err := os.ReadFile(agentRec.CredentialFile)
	require.NoError(t, err)
	guideCred := string(credBytes)

	fakes.core.mu.Lock()
	fakes.core.terminals["t-guide"] = hc.Terminal{
		Address:  "t-guide",
		State:    hc.StateLive,
		Reported: true,
		Status:   &hc.Status{State: "idle"},
		Labels: map[string]string{
			labelProject: state.Record.ID,
			labelRole:    "guide",
			labelManaged: "true",
		},
	}
	fakes.core.mu.Unlock()
	server.team.observed.applyTerminals(hc.Snapshot{
		Terminals: []hc.Terminal{fakes.core.terminals["t-guide"]},
	}, state.Record.ID)
	fakes.core.stream.events <- hc.TerminalOutput{Data: []byte("STUDIO-PTY-READY\r\n")}

	draftOpt := "Use the order subtotal so changes to tax alone cannot move an otherwise identical refund into manager review."
	payload, err := genhighbay.EncodeProposeChangePayload(&genhighbay.ProposeChangePayload{
		ChangeID: "refund-rules",
		Prompt:   "Require manager review for refunds above fifty dollars.",
		Analysis: &genhighbay.CP1Analysis{
			Summary: "Route larger refunds to a manager and leave smaller refunds on the automatic path.",
			Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{
				{
					Question:    "Does the manager-review threshold include tax?",
					DraftOption: &draftOpt,
					Options: []string{
						draftOpt,
						"Use the full amount the customer paid, including tax, to route refunds to the manager when they exceed the threshold.",
					},
				},
				{
					Question: "What happens when the amount is exactly fifty dollars?",
					Options:  []string{"Approve the refund automatically.", "Send the refund to a manager for review."},
				},
			},
			Examples: []*genhighbay.CP1AnalysisExample{{
				Scenario:         "Refund a smaller order",
				InputSummary:     "A customer requests a refund for a $48 order with $4 tax.",
				ExpectedOutcome:  "The order follows the chosen threshold.",
				VerificationKind: "deterministic",
			}},
			PreservedBehaviors: []string{},
		},
	})
	require.NoError(t, err)

	mgmt := controlplane.WithPrincipal(context.Background(), controlplane.Principal{
		ID: state.Record.Owner, CallerID: "management", Kind: controlplane.CallerManagement,
	})
	minted, err := server.BrowserLink(mgmt)
	require.NoError(t, err)
	parsedURL, err := url.Parse(minted.URL)
	require.NoError(t, err)
	link := strings.TrimPrefix(parsedURL.Fragment, "link=")

	browser := startBrowser(t, executable, t.TempDir())
	facts := driveBrowser(t, node, harness, browserInput{
		DevTools:         browser.devtools,
		StudioLayout:     true,
		TerminalWS:       true,
		Origin:           state.Origin(),
		Link:             link,
		ChangeIDs:        []string{},
		CaptureDirectory: capture,
		Onboarding:       &onboardingInput{Guide: guideCred, Proposal: payload},
	})

	require.NotNil(t, facts.Studio)
	assert.LessOrEqual(t, facts.Studio.Desktop.DocumentScrollWidth, facts.Studio.Desktop.ViewportWidth)
	assert.True(t, facts.Studio.Desktop.QuestionVisibleInInitialViewport,
		"first unanswered question must fit inside initial 1280x820 viewport without scrolling (bottom=%d)",
		facts.Studio.Desktop.QuestionBottom)
	assert.GreaterOrEqual(t, facts.Studio.Desktop.FeedShare, 0.60,
		"Architect message log must own >= 60%% of conversation rail height (feed=%d, rail=%d)",
		facts.Studio.Desktop.FeedHeight, facts.Studio.Desktop.RailHeight)
	assert.LessOrEqual(t, facts.Studio.Desktop.PrimaryButtonCount, 1, "at most one primary CTA button per screen")
	assert.True(t, facts.Studio.Desktop.RailWidened, "the keyboard did not widen the rail")
	assert.InDelta(t, 80, facts.Studio.Desktop.CollapsedRailWidth, 1, "a widened rail did not collapse to its strip of agents")
	assert.True(t, facts.Studio.Desktop.RailToggleFound, "the conversation's edge covers the button on the rail's edge")
	assert.Positive(t, facts.Studio.Desktop.ComposerRight, "the conversation's composer was not found")
	assert.LessOrEqual(t, facts.Studio.Desktop.ComposerRight, facts.Studio.Desktop.RailRight,
		"the conversation's composer runs past the right edge of the Studio's rail")
	assert.True(t, facts.Studio.Desktop.TerminalBesideName,
		"the Architect's Terminal button is not on the line of its name in the Team rail")

	assert.LessOrEqual(t, facts.Studio.Phone.DocumentScrollWidth, facts.Studio.Phone.ViewportWidth)
	assert.GreaterOrEqual(t, facts.Studio.Phone.MinTabHeight, 44, "mobile surface tabs must have >= 44px touch targets")
	assert.True(t, facts.Studio.Phone.MenuInFirstRow, "the page's menu left the bar's first row on a phone")
	assert.True(t, facts.Studio.Phone.MenuPopoverInside, "the page's menu opened outside the screen on a phone")
	assert.GreaterOrEqual(t, facts.Studio.Phone.WorkstreamsWidth, 100, "the change switcher was squeezed on a phone")
	assert.True(t, facts.Studio.Phone.WelcomeWithoutPrimary, "the welcome's bar showed a button on a phone")
	assert.True(t, facts.Studio.Phone.WelcomeMenuFlushRight,
		"on a phone bar without a button, the page's menu left the bar's right edge")
	assert.True(t, facts.Studio.Phone.ArchitectTabSwitched, "switching to the Chat & team surface must reveal the conversation")

	if assert.NotNil(t, facts.Studio.Composer) {
		assert.True(t, facts.Studio.Composer.AttachmentPillRendered, "real project.Server attachment did not render as a pill in ConversationRail")
		assert.False(t, facts.Studio.Composer.LeakedSecretInDOM, ".env attachment contents leaked into the browser DOM")
		assert.True(t, facts.Studio.Composer.PreservedSoftWrapDraft, "ArrowUp at the end of a soft-wrapped multi-line draft replaced the draft with prompt history")
		assert.True(t, facts.Studio.Composer.CaretMovedUpInWrap, "ArrowUp at the end of a soft-wrapped multi-line draft did not move the caret to an earlier visual line")
		assert.True(t, facts.Studio.Composer.RecalledOnFirstLine, "ArrowUp on visual line 1 did not recall the prior prompt")
	}
	for _, post := range fakes.chorus.posted() {
		assert.NotContains(t, post.Text, "never-inline-in-chorus", "Chorus message inlined .env secret contents")
	}

	if assert.NotNil(t, facts.Studio.Terminal) {
		assert.True(t, facts.Studio.Terminal.Connected, "WebSocket terminal did not connect")
		assert.True(t, facts.Studio.Terminal.RenderedOutput, "xterm.js did not render PTY output")
		assert.True(t, facts.Studio.Terminal.FitsViewport, "docked terminal overflowed viewport")
		assert.True(t, facts.Studio.Terminal.HasResizeSash, "missing terminal resize separator")
		assert.True(t, facts.Studio.Terminal.NarrowHidesResize, "the terminal drawer kept its resize handle at 1000px")
		assert.False(t, facts.Studio.Terminal.HasInterrupt, "terminal toolbar must not render Interrupt (Ctrl+C)")
		assert.False(t, facts.Studio.Terminal.HasRestart, "terminal toolbar must not render Restart")
		assert.False(t, facts.Studio.Terminal.HasStop, "terminal toolbar must not render Stop")
		assert.True(t, facts.Studio.Terminal.ToggledClosed, "clicking active Studio Bar role chip did not toggle terminal closed")
		assert.Equal(t, "highbay-terminal-close", facts.Studio.Terminal.EscapedFocusID, "Ctrl+Shift+Escape did not move focus out of terminal")
	}

	for _, view := range []string{"welcome", "agree"} {
		for _, variant := range []string{"desktop-light", "desktop-dark", "phone-light", "phone-dark"} {
			assert.FileExists(t, filepath.Join(capture, view+"-"+variant+".png"))
		}
	}
	browser.stopAndCheck(t)
}

func skipWithoutNodeWebSocket(t *testing.T, node string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "--version").Output()
	require.NoError(t, err)
	version := strings.TrimSpace(string(out))
	major, err := strconv.Atoi(strings.SplitN(strings.TrimPrefix(version, "v"), ".", 2)[0])
	require.NoError(t, err, "node --version printed %q", version)
	if major < 22 {
		t.Skipf("the browser harness needs Node 22 or newer for its built-in WebSocket; %s is %s", node, version)
	}
}

func proposeChange(t *testing.T, origin, credential, id, storyOp string) *genhighbay.ChangeCardResult {
	t.Helper()
	payload := map[string]any{
		"change_id": id,
		"prompt":    "Route " + id + " to a manager.",
		"analysis": map[string]any{
			"summary":     "Route " + id + " to a manager.",
			"ambiguities": []any{},
			"examples": []any{map[string]any{
				"scenario": "Refund", "input_summary": "$40", "expected_outcome": "Approved", "verification_kind": "deterministic",
			}},
			"preserved_behaviors": []any{},
		},
	}
	if storyOp != "" {
		payload["story_refresh_op_id"] = storyOp
	}
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, origin+"/changes/propose", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+credential)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode, "proposing %s: %s", id, answer)
	card, err := genhighbay.DecodeChangeCardResult(answer)
	require.NoError(t, err)
	return card
}

func readChange(t *testing.T, origin, credential, id string) *genhighbay.ChangeCardResult {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin+"/changes/"+url.PathEscape(id), nil)
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+credential)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode, "reading %s: %s", id, answer)
	card, err := genhighbay.DecodeChangeCardResult(answer)
	require.NoError(t, err)
	return card
}

func longStoryWorkspace(t *testing.T) string {
	t.Helper()
	steps := ""
	for i := range 8 {
		steps += fmt.Sprintf("\t\tStep(\"check-part-%c\", \"manager\", \"Manager checks part %c of order %s\")\n",
			'a'+i, 'A'+i, strings.Repeat("0123456789", 6))
	}
	design := `package design

import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("Order Refunds", func() {
	Actor("customer", "Customer")
	Actor("manager", "Support Manager")

	Flow("` + longStoryFlow + `", "Refund checked part by part", func() {
		StartsWith("request-refund", "customer", "Customer requests a refund for a split order")
` + steps + `		Outcome("refund-paid", "customer", "Every checked part is refunded")
	})
})
`
	return storyWorkspace(t, testmodule.Tidy(t, map[string]string{
		"go.mod": "module example.com/story-design\n\ngo 1.27.3\n\nrequire (\n" +
			"\tgithub.com/goadesign/highbay/story " + testmodule.HighbayVersion(t, "github.com/goadesign/highbay/story") + "\n" +
			"\tgoa.design/goa/v3 " + testmodule.HighbayVersion(t, "goa.design/goa/v3") + "\n)\n",
		"design/design.go": design,
	}))
}

func evaluateStory(t *testing.T, origin, guide string) string {
	t.Helper()
	started := storyRefreshCall(t, origin, guide, http.MethodPost)
	require.Equal(t, "running", started.State)
	deadline := time.Now().Add(storyRefreshWait)
	for {
		current := storyRefreshCall(t, origin, guide, http.MethodGet)
		require.Equal(t, started.OpID, current.OpID)
		if current.State == "succeeded" || current.State == "failed" {
			require.Equal(t, "succeeded", current.State, "the Story evaluation: %s", current.Diagnostic)
			return current.OpID
		}
		require.True(t, time.Now().Before(deadline),
			"the Story evaluation did not end within %s; last state: %s; diagnostic: %s",
			storyRefreshWait, current.State, current.Diagnostic)
		time.Sleep(250 * time.Millisecond)
	}
}

func storyRefreshCall(t *testing.T, origin, guide, method string) storyRefresh {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, origin+"/workspace/story/refresh", nil)
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+guide)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s /workspace/story/refresh: %s", method, answer)
	var refresh storyRefresh
	require.NoError(t, json.Unmarshal(answer, &refresh))
	return refresh
}

func startOtherOrigin(t *testing.T, framed string) *otherOrigin {
	t.Helper()
	o := &otherOrigin{}
	page := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if _, err := io.WriteString(w, "<!doctype html><html><head><title>other origin</title></head><body>"+body+"</body></html>"); err != nil {
				t.Errorf("serving the other origin's page: %v", err)
			}
		}
	}
	mux := http.NewServeMux()
	mux.Handle("GET /frame", page(`<iframe id="views" src="`+html.EscapeString(framed)+`"></iframe>`))
	mux.Handle("GET /blank", page(""))
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/csp-probe", func(w http.ResponseWriter, _ *http.Request) {
		o.probes.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	o.server = httptest.NewServer(mux)
	t.Cleanup(o.server.Close)
	port := strconv.Itoa(o.server.Listener.Addr().(*net.TCPAddr).Port)
	o.sameSite = "http://127.0.0.1:" + port
	o.crossSite = "http://localhost:" + port
	return o
}

func driveBrowser(t *testing.T, node, harness string, input browserInput) browserFacts {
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
	require.NoError(t, err, "the browser harness failed:\n%s\nobserved so far: %s", stderr.String(), out)
	var facts browserFacts
	decoder := json.NewDecoder(bytes.NewReader(out))
	decoder.DisallowUnknownFields()
	require.NoError(t, decoder.Decode(&facts), "the browser harness's observations: %s", out)
	return facts
}

func requestsTo(rs []observedRequest, method, path string) []observedRequest {
	var out []observedRequest
	for _, r := range rs {
		if r.Method == method && pathOf(r.URL) == path {
			out = append(out, r)
		}
	}
	return out
}

func pageFetches(rs []observedRequest) []observedRequest {
	var out []observedRequest
	for _, r := range rs {
		if r.Type == "Fetch" {
			out = append(out, r)
		}
	}
	return out
}

func pathOf(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return address
	}
	return u.Path
}

func hasViolation(vs []violation, directive, blocked string) bool {
	for _, v := range vs {
		if v.EffectiveDirective == directive && v.BlockedURI == blocked && v.Disposition == "enforce" {
			return true
		}
	}
	return false
}

func containsText(lines []string, text string) bool {
	for _, line := range lines {
		if strings.Contains(line, text) {
			return true
		}
	}
	return false
}
