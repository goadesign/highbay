//go:build browser && (darwin || linux)

// This file proves in a real Chromium-family browser what jsdom tests cannot:
// Content-Security-Policy and framing enforcement, real Sec-Fetch-Site wire
// headers, origin-scoped localStorage with zero cookies, responsive workspace
// widths with zero horizontal overflow, keyboard navigation, and the first
// brief's progress from submission to the Architect's first read.
package project

import (
	"bytes"
	"context"
	"encoding/json"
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
)

type (
	// browserInput configures one browser_harness.cjs run.
	browserInput struct {
		DevTools         string   `json:"devtools"`
		CaptureDirectory string   `json:"capture_directory,omitempty"`
		Origin           string   `json:"origin"`
		SameSiteOrigin   string   `json:"same_site_origin,omitempty"`
		CrossSiteOrigin  string   `json:"cross_site_origin,omitempty"`
		Link             string   `json:"link"`
		ChangeIDs        []string `json:"change_ids"`
		OpenChangeID     string   `json:"open_change_id,omitempty"`
		ConfirmBody      string   `json:"confirm_body,omitempty"`
		BriefGuide       string   `json:"brief_guide,omitempty"`
		DiagramExport    bool     `json:"diagram_export,omitempty"`
	}

	// browserFacts mirrors browser_harness.cjs stdout with DisallowUnknownFields.
	browserFacts struct {
		Browser struct {
			Product   string `json:"product"`
			Protocol  string `json:"protocol"`
			UserAgent string `json:"user_agent"`
		} `json:"browser"`
		Views        viewsFacts             `json:"views,omitempty"`
		Framing      framingFacts           `json:"framing,omitempty"`
		OtherPages   []otherPageFacts       `json:"other_pages,omitempty"`
		Selected     selectedChangeFacts    `json:"selected,omitempty"`
		Responsive   []responsiveWidthFacts `json:"responsive,omitempty"`
		Reload       reloadFacts            `json:"reload,omitempty"`
		LinkRecovery linkRecoveryFacts      `json:"link_recovery,omitempty"`
		Brief        *briefBrowserFacts     `json:"brief,omitempty"`
		Diagram      *diagramBrowserFacts   `json:"diagram,omitempty"`
	}

	// briefBrowserFacts records what Chromium observed across the first submission.
	briefBrowserFacts struct {
		Empty bool `json:"empty"`
		Files bool `json:"files"`
		Saved bool `json:"saved"`
		Read  bool `json:"read"`
	}

	// diagramBrowserFacts records the diagram's width and export behavior in Chromium.
	diagramBrowserFacts struct {
		Width    float64 `json:"width"`
		Retained bool    `json:"retained"`
		Exported bool    `json:"exported"`
	}

	// responsiveWidthFacts records horizontal overflow at one viewport width.
	responsiveWidthFacts struct {
		Width               int `json:"width"`
		DocumentScrollWidth int `json:"document_scroll_width"`
		ViewportWidth       int `json:"viewport_width"`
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

	// selectedChangeFacts records whether a saved change opens from the project
	// list and fits inside the workspace without horizontal overflow.
	selectedChangeFacts struct {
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
)

// TestViewsPageInARealBrowser verifies the guided workspace and its session and security policy in Chromium.
func TestViewsPageInARealBrowser(t *testing.T) {
	t.Run("session and security", checkViewsSessionInBrowser)
	t.Run("first brief", checkFirstBriefInBrowser)
	t.Run("diagram export", checkDiagramExportInBrowser)
}

// checkDiagramExportInBrowser uses the actual viewer because the page harness
// cannot measure SVG geometry or export the drawing it produced.
func checkDiagramExportInBrowser(t *testing.T) {
	executable := findBrowser(t)
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	skipWithoutNodeWebSocket(t, node)
	harness, err := filepath.Abs("../../ui/testing/browser_harness.cjs")
	require.NoError(t, err)
	vp := startViewsProject(t, controlplane.Options{})
	addDiagramToBrowserSnapshot(t, vp)
	link, err := vp.link()
	require.NoError(t, err)
	browser := startBrowser(t, executable, t.TempDir())
	facts := driveBrowser(t, node, harness, browserInput{
		DevTools: browser.devtools, Origin: vp.state.Origin(), Link: link, DiagramExport: true,
	})
	require.NotNil(t, facts.Diagram)
	assert.Greater(t, facts.Diagram.Width, 860.0, "the architecture did not use the 960px viewport")
	assert.True(t, facts.Diagram.Retained, "the viewer disappeared or lost its controls after an export failure")
	assert.True(t, facts.Diagram.Exported, "retry did not export the diagram")
	browser.stopAndCheck(t)
}

// addDiagramToBrowserSnapshot adds one authored services view to the real
// snapshot response. Session checks and the embedded browser page run unchanged.
func addDiagramToBrowserSnapshot(t *testing.T, vp *viewsProject) {
	t.Helper()
	const model = `{
	  "name":"Order tracking",
	  "model":{"softwareSystems":[{"id":"orders","name":"Orders","tags":"Element,Software System","containers":[
	    {"id":"intake","name":"Order intake","tags":"Element,Container,Service","relationships":[
	      {"id":"read","sourceId":"intake","destinationId":"stock","description":"Checks stock","tags":"Relationship"}
	    ]},
	    {"id":"stock","name":"Stock service","tags":"Element,Container,Service"}
	  ]}]},
	  "views":{"containerViews":[{"key":"services","softwareSystemId":"orders",
	    "elements":[{"id":"intake"},{"id":"stock"}],"relationships":[{"id":"read"}]}]}
	}`
	modelJSON, err := json.Marshal(model)
	require.NoError(t, err)
	upstream := *vp.handler.Load()
	var routed http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/studio/snapshot" {
			upstream.ServeHTTP(w, r)
			return
		}
		response := httptest.NewRecorder()
		upstream.ServeHTTP(response, r)
		for key, values := range response.Header() {
			w.Header()[key] = values
		}
		if response.Code != http.StatusOK {
			w.WriteHeader(response.Code)
			_, err := response.Body.WriteTo(w)
			assert.NoError(t, err)
			return
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Errorf("read evaluated snapshot response: %v", err)
			http.Error(w, "invalid snapshot response", http.StatusInternalServerError)
			return
		}
		w.Header().Del("Content-Length")
		body["model_json"] = modelJSON
		body["services_views"] = json.RawMessage(`[{"view_key":"services","title":"Services"}]`)
		assert.NoError(t, json.NewEncoder(w).Encode(body))
	})
	vp.handler.Store(&routed)
}

// checkFirstBriefInBrowser follows the first accepted request through the
// normal browser and Architect entry points.
func checkFirstBriefInBrowser(t *testing.T) {
	executable := findBrowser(t)
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	skipWithoutNodeWebSocket(t, node)
	harness, err := filepath.Abs("../../ui/testing/browser_harness.cjs")
	require.NoError(t, err)
	vp := startViewsProject(t, controlplane.Options{})
	link, err := vp.link()
	require.NoError(t, err)
	browser := startBrowser(t, executable, t.TempDir())
	facts := driveBrowser(t, node, harness, browserInput{
		DevTools: browser.devtools, Origin: vp.state.Origin(), Link: link,
		BriefGuide: vp.agent(t, "guide"), CaptureDirectory: os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	require.NotNil(t, facts.Brief)
	assert.True(t, facts.Brief.Empty, "the workspace did not show the empty brief")
	assert.True(t, facts.Brief.Files, "the file selection was not visible")
	assert.True(t, facts.Brief.Saved, "acceptance did not open the saved brief")
	assert.True(t, facts.Brief.Read, "the Architect read did not update the open brief")
	browser.stopAndCheck(t)
}

// checkViewsSessionInBrowser verifies link exchange, Sec-Fetch-Site wire marks,
// zero cookies, CSP enforcement, framing refusal, cross-origin refusal, a
// change opened from Designing without horizontal scroll, responsive widths
// down to 320px, live reload, restart sign-out, and deferred #link= reload.
func checkViewsSessionInBrowser(t *testing.T) {
	executable := findBrowser(t)
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through its DevTools protocol")
	}
	skipWithoutNodeWebSocket(t, node)
	harness, err := filepath.Abs("../../ui/testing/browser_harness.cjs")
	require.NoError(t, err)

	vp := startViewsProject(t, controlplane.Options{})
	origin := vp.state.Origin()
	guide := vp.agent(t, "guide")
	target := proposeChange(t, origin, guide, "refunds")
	confirmBody, err := genhighbay.EncodeConfirmIntentPayload(&genhighbay.ConfirmIntentPayload{
		ChangeID: target.ChangeID, RequestRevision: target.RequestRevision, Answers: map[string]string{}, Examples: target.Examples,
	})
	require.NoError(t, err)
	invoices := proposeChange(t, origin, guide, "invoices")
	shipment := proposeChange(t, origin, guide, "a shipment")
	changeIDs := []string{target.ChangeID, invoices.ChangeID, shipment.ChangeID}
	link, err := vp.link()
	require.NoError(t, err)

	other := startOtherOrigin(t, origin+"/views")
	browser := startBrowser(t, executable, t.TempDir())
	facts := driveBrowser(t, node, harness, browserInput{
		DevTools:         browser.devtools,
		Origin:           origin,
		SameSiteOrigin:   other.sameSite,
		CrossSiteOrigin:  other.crossSite,
		Link:             link,
		ChangeIDs:        changeIDs,
		OpenChangeID:     shipment.ChangeID,
		CaptureDirectory: os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
		ConfirmBody:      string(confirmBody),
	})
	targetAfter := readChange(t, origin, guide, target.ChangeID)

	t.Run("link exchanged once, scrubbed from address, and the changes listed in Designing", func(t *testing.T) {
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
		assert.NotEmpty(t, requestsTo(data, http.MethodGet, "/workspace/overview"))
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

	t.Run("a change opens from Designing with zero horizontal scroll", func(t *testing.T) {
		selected := facts.Selected
		require.True(t, selected.Found)
		assert.LessOrEqual(t, selected.PanesRight, selected.StageRight+1)
		assert.LessOrEqual(t, selected.DocumentScrollWidth, selected.ViewportWidth)
		assert.Empty(t, selected.Violations)
	})

	t.Run("zero horizontal overflow across [1440, 1280, 960, 768, 375, 320]", func(t *testing.T) {
		require.Len(t, facts.Responsive, 6)
		for _, r := range facts.Responsive {
			assert.LessOrEqual(t, r.DocumentScrollWidth, r.ViewportWidth, "horizontal overflow at %dpx", r.Width)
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

func proposeChange(t *testing.T, origin, credential, subject string) *genhighbay.ChangeCardResult {
	t.Helper()
	prompt := "Route " + subject + " to a manager."
	briefJSON, err := json.Marshal(&genhighbay.BeginChangePayload{Brief: prompt})
	require.NoError(t, err)
	begun := testRequest(t, http.DefaultClient, http.MethodPost, origin+"/changes/begin", string(briefJSON), credential, false)
	require.Equal(t, http.StatusCreated, begun.StatusCode)
	briefBody, err := io.ReadAll(begun.Body)
	require.NoError(t, err)
	brief, err := genhighbay.DecodeBegunChange(briefBody)
	require.NoError(t, err)
	require.NoError(t, begun.Body.Close())
	payload := map[string]any{
		"change_id": brief.ChangeID,
		"prompt":    prompt,
		"analysis": map[string]any{
			"summary":     prompt,
			"ambiguities": []any{},
			"examples": []any{map[string]any{
				"scenario": "Refund", "input_summary": "$40", "expected_outcome": "Approved", "verification_kind": "deterministic",
			}},
			"preserved_behaviors": []any{},
		},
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
	require.Equal(t, http.StatusOK, resp.StatusCode, "proposing %s: %s", brief.ChangeID, answer)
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
