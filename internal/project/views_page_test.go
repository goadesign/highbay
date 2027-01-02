// This file drives the views page against the real project server: the page
// shell and its policy, the one-use link, the in-memory session, the browser
// marks the page's reads need, external UI digest updates, per-role terminal
// restarts, and what happens when the server restarts.
package project

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayserver "github.com/goadesign/highbay/gen/http/highbay/server"
	genprojectserver "github.com/goadesign/highbay/gen/http/project/server"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
)

type (
	// viewsProject is one running project composed as Highbay's composition root
	// composes it: a control plane and a project server behind the project's
	// saved address, with a test-only restart that replaces both, as starting
	// Highbay again does.
	viewsProject struct {
		// state is the project's private state.
		state *State
		// opts configures every control plane the project starts; CardsDir is
		// the project's.
		opts controlplane.Options
		// cp is the control plane currently answering.
		cp atomic.Pointer[controlplane.ControlPlane]
		// server is the project server currently answering.
		server atomic.Pointer[Server]
		// handler is server's guarded handler.
		handler atomic.Pointer[http.Handler]
	}

	// viewsWorkspacePageFixture overrides team, ticket, restart, and update
	// answers so jsdom tests can verify UI digest probing and per-role restarts.
	viewsWorkspacePageFixture struct {
		controlplane.ObservedService
		mu            sync.Mutex
		version       string
		uiBuild       string
		ticketCounts  map[string]int
		restartedRole []string
		// unreadable makes the workspace answer what an older page cannot
		// accept, and its change wait fail, as after an update.
		unreadable bool
		// waitLost closes the change wait's connection without an answer,
		// as a server that stops listening to switch builds, while every
		// other read still succeeds.
		waitLost bool
		// heldWait delays the answer while the page refreshes on its own.
		heldWait chan struct{}
	}
)

// TestViewsPageSessionLifecycle walks the page's session: the served shell
// and its policy, no link, a link exchanged once and removed from the
// address, origin-scoped localStorage without cookies, a reload staying signed
// in while the server runs, a second use of the link, the browser marks reads
// carry, and a server restart without handoff ending the session while keeping
// typed edits and clearing rejected localStorage.
func TestViewsPageSessionLifecycle(t *testing.T) {
	node := requireViewsPageTools(t)
	vp := startViewsProject(t, controlplane.Options{})
	guide := vp.agent(t, "guide")
	link := func() string {
		minted, err := vp.link()
		require.NoError(t, err)
		return minted
	}

	shell, err := http.Get(vp.state.Origin() + "/views")
	require.NoError(t, err)
	require.NoError(t, shell.Body.Close())
	policy := shell.Header.Get("Content-Security-Policy")
	assert.Equal(t, http.StatusOK, shell.StatusCode)
	assert.Equal(t, "text/html; charset=utf-8", shell.Header.Get("Content-Type"))
	assert.Equal(t, "nosniff", shell.Header.Get("X-Content-Type-Options"))
	for _, directive := range []string{"default-src 'none'", "connect-src 'self'", "frame-ancestors 'none'", "form-action 'none'", "base-uri 'none'"} {
		assert.Contains(t, policy, directive, "the page's policy, as sent by the server")
	}

	input := map[string]any{
		"origin": vp.state.Origin(), "first": link(), "guide": string(guide),
		"readMarks": "highbay." + vp.server.Load().sessionResult("").DraftScope + ".read-marks",
	}
	runViewsPageScript(t, node, input, `
  const expectRecovery = (page, selector) => {
    const text = page.text(selector);
    expect(text.includes("/highbay") && text.includes("$highbay") && text.includes("highbay --print-link"), "session recovery omitted a supported entry point: " + text);
    expect(!/\bhbay\b/.test(text) && !text.includes("Herdr companion") && !text.includes("Open Highbay Window"), "session recovery still contains retired CLI or companion text: " + text);
  };

  // Without a link or stored session the page explains how to open it and asks the server nothing.
  const bare = await openPage(origin);
  await until(() => bare.$("#highbay-signed-out"), "a page without a link did not say how to open it");
  expectRecovery(bare, "#highbay-signed-out");
  expect(!bare.text("#highbay-signed-out-title").includes("with hbay"), "the no-link heading still directs the user to hbay");
  const lifetime = bare.text("#highbay-signed-out .highbay-muted");
  expect(lifetime.toLowerCase().includes("reloading this page") && lifetime.includes("keeps your session active"), "the session-lifetime note omitted reload persistence: " + lifetime);
  await sleep(200);
  expect(bare.requests.length === 0, "a page without a link sent requests: " + JSON.stringify(bare.requests));
  bare.close();
  for (const path of ["/workspace/overview", "/changes", "/change-updates?since=x", "/changes/chg", "/traces"]) {
    const refused = await api(origin, "GET", path);
    expect(refused.status === 401, "a data request without a credential answered " + refused.status + " for " + path);
  }

  // The link becomes an origin-scoped localStorage Bearer session with zero cookies, and leaves the address.
  const page = await openPage(origin, { link: input.first });
  await until(() => page.$("textarea[name=brief]"), "the page did not obtain a session and show the project brief");
  expect(page.win.location.href === origin + "/views" && page.win.location.hash === "", "the link stayed in the address: " + page.win.location.href);
  const exchange = page.sent("POST", "/project/browser-session");
  expect(exchange.length === 1 && exchange[0].body.link === input.first && !exchange[0].headers.Authorization, "the link was not exchanged exactly once");
  const reads = page.requests.filter((r) => r.method === "GET");
  expect(reads.length > 0 && reads.every((r) => !("Origin" in r.headers) && r.headers.Authorization === reads[0].headers.Authorization), "reads did not carry the session without stating the page's address");
  // Beside the session the page keeps only this project's Project channel
  // read positions.
  const storedKeys = Array.from({ length: page.win.localStorage.length }, (_, index) => page.win.localStorage.key(index));
  expect(storedKeys.includes("highbay.session") &&
    storedKeys.every((key) => key === "highbay.session" || key === input.readMarks) &&
    page.win.sessionStorage.length === 0 && page.doc.cookie === "",
    "the session was not stored solely in origin-scoped localStorage beside read positions: " + JSON.stringify(storedKeys));
  const session = reads[0].headers.Authorization;

  // The server refuses the session from another page or from a program.
  const fromOtherPage = await fetch(origin + "/changes", { headers: { Authorization: session, "Sec-Fetch-Site": "same-site", Origin: "http://127.0.0.1:1" } });
  expect(fromOtherPage.status === 403, "a read from another address answered " + fromOtherPage.status);
  const replayed = await api(origin, "GET", "/changes", undefined, session.replace("Bearer ", ""));
  expect(replayed.status === 401, "a replay without the page's mark answered " + replayed.status);

  const field = page.$("textarea[name=brief]");
  page.type(field, "Typed before the restart");

  // Reloading or opening another tab on the same origin stays signed in while the server runs.
  const reloaded = await openPage(origin, { storage: page.win.localStorage });
  await until(() => reloaded.$("textarea[name=brief]"), "a reloaded page did not stay signed in via GET /project/browser-session");
  expect(reloaded.sent("GET", "/project/browser-session").length === 1, "reload did not validate its stored session via GET /project/browser-session");
  reloaded.close();

  // A second use of the same link is refused and reported without erasing the active tab's stored session.
  const reused = await openPage(origin, { link: input.first, storage: page.win.localStorage });
  await until(() => reused.$("#highbay-link-used"), "a used link was not reported");
  expect(reused.text("#highbay-signed-out-title") === "This sign-in link was already used or expired.",
    "the rejected link did not name both possible causes");
  expectRecovery(reused, "#highbay-signed-out");
  expect(reused.win.location.hash === "", "a refused link stayed in the address");
  expect(reused.win.localStorage.getItem("highbay.session") !== null, "a refused link erased an active stored session");
  reused.close();

  // A refused replacement keeps this tab's session, text, and selected file.
  const attachment = page.$("[data-brief-form] input[type=file]");
  const file = new page.win.File(["Open decisions"], "decisions.txt", { type: "text/plain" });
  Object.defineProperty(attachment, "files", { value: [file] });
  attachment.dispatchEvent(new page.win.Event("change", { bubbles: true }));
  await until(() => page.text(".brief-files").includes(file.name), "the draft attachment did not appear");
  page.win.location.hash = "link=" + input.first;
  await until(() => page.sent("POST", "/project/browser-session").some((r, index) => index === 1 && r.status === 422),
    "the used replacement link did not reach the server");
  await until(() => !page.$("#highbay-pending-link"), "the refused replacement did not finish");
  expect(page.$("textarea[name=brief]") === field && field.value === "Typed before the restart" &&
    page.text(".brief-files").includes(file.name), "the refused link removed the open draft or attachment");
  expect(page.win.localStorage.getItem("highbay.session") === session.replace("Bearer ", "") && !page.$("#highbay-signed-out"),
    "the refused link displaced the active browser session");

  // A non-422 link exchange failure renders #highbay-link-failed with the server's message, never #highbay-link-used.
  await fetch(origin + "/__test/fail-next-exchange", { method: "POST" });
  const failedLinkTab = await openPage(origin, { link: "transient-link", storage: page.win.localStorage });
  await until(() => failedLinkTab.$("#highbay-link-failed"), "a 503 link exchange failure did not render #highbay-link-failed");
  expect(!failedLinkTab.$("#highbay-link-used") && failedLinkTab.text("#highbay-link-failed").includes("Session store temporarily unavailable."), "non-422 link failure rendered wrong alert: " + failedLinkTab.text("#highbay-signed-out"));
  expect(failedLinkTab.win.localStorage.getItem("highbay.session") !== null, "a 503 link exchange failure erased an active stored session");
  failedLinkTab.close();

  // A stale tab receiving 401 must not erase a newer session written to localStorage by a sibling tab.
  const staleTab = await openPage(origin, { storage: page.win.localStorage });
  await until(() => staleTab.$("textarea[name=brief]") && staleTab.requests.every((r) => r.path === "/change-updates" || r.status !== undefined), "staleTab did not settle initial session reads");
  page.setHidden(true);
  staleTab.setHidden(true);
  await control(origin, "restart");
  const postRestartLink = await (await fetch(origin + "/__test/link", { method: "POST" })).text();
  const siblingFresh = await openPage(origin, { link: postRestartLink });
  await until(() => siblingFresh.win.localStorage.getItem("highbay.session") !== null && siblingFresh.$("textarea[name=brief]"), "siblingFresh did not establish a newer post-restart session");
  const newerToken = siblingFresh.win.localStorage.getItem("highbay.session");
  staleTab.win.localStorage.setItem("highbay.session", newerToken);
  staleTab.setHidden(false);
  await until(() => staleTab.sent("GET", "/project/browser-session").some((r) =>
    r.status === 200 && r.headers.Authorization === "Bearer " + newerToken) && !staleTab.$("#highbay-session-ended"),
    "the stale tab did not recover through the newer session");
  expect(staleTab.win.localStorage.getItem("highbay.session") === newerToken, "staleTab 401 erased the sibling tab's newer stored session");
  staleTab.close();
  siblingFresh.close();

  // After an unhanded-off restart without a newer sibling token, 401 on GET /project/browser-session clears localStorage.
  await control(origin, "restart");
  expect(page.win.localStorage.getItem("highbay.session") !== null, "hidden page lost its pre-restart stored session before reload test");
  const restartedReload = await openPage(origin, { storage: page.win.localStorage });
  await until(() => restartedReload.sent("GET", "/project/browser-session").some((r) => r.status === 401) && restartedReload.$("#highbay-signed-out"), "a reload after restart did not receive 401 and sign out cleanly");
  expect(restartedReload.win.localStorage.getItem("highbay.session") === null, "401 on GET /project/browser-session did not clear localStorage");
  restartedReload.close();
  page.setHidden(false);

  const fresh = await (await fetch(origin + "/__test/link", { method: "POST" })).text();
  field.focus();
  field.setSelectionRange(2, 8);
  page.win.location.hash = "link=" + fresh;
  await until(() => page.win.location.hash === "" && page.sent("POST", "/project/browser-session").length === 3 &&
    page.win.localStorage.getItem("highbay.session") !== null && !page.$("#highbay-session-ended"),
    "a fresh link did not restore the same project in place");
  expect(page.beforeUnload(), "unsaved input did not guard unload");
  expect(page.$("textarea[name=brief]") === field && field.value === "Typed before the restart" &&
    page.doc.activeElement === field && field.selectionStart === 2 && field.selectionEnd === 8, "opening a link changed the draft, focus or selection");
  expect(page.text(".brief-files").includes(file.name) && !page.$("#highbay-pending-link"),
    "the same project did not keep the attached file in place");
  expect(!page.requests.some(r => r.method === "POST" && r.path !== "/project/browser-session"),
    "opening the new link sent work");
  const afterRestart = await fetch(origin + "/changes", { headers: { Authorization: session, "Sec-Fetch-Site": "same-origin" } });
  expect(afterRestart.status === 401, "a session from before the restart answered " + afterRestart.status);
  page.close();
`)
}

// TestViewsPageShellNavigation allows top-level navigation to the data-free
// shell while refusing cross-site frames, fetches and session exchanges.
func TestViewsPageShellNavigation(t *testing.T) {
	vp := startViewsProject(t, controlplane.Options{})
	for _, tc := range []struct {
		name, method, path, site, mode, destination string
		want                                        int
	}{
		{"bare address", "GET", "/", "none", "navigate", "document", http.StatusForbidden},
		{"extension navigation", "GET", "/views", "cross-site", "navigate", "document", http.StatusOK},
		{"address bar", "GET", "/views", "none", "navigate", "document", http.StatusOK},
		{"same-site navigation", "GET", "/views", "same-site", "navigate", "document", http.StatusOK},
		{"same-origin shell", "GET", "/views", "same-origin", "", "", http.StatusOK},
		{"cross-site frame", "GET", "/views", "cross-site", "navigate", "iframe", http.StatusForbidden},
		{"cross-site fetch", "GET", "/views", "cross-site", "cors", "empty", http.StatusForbidden},
		{"wrong mode", "GET", "/views", "cross-site", "no-cors", "document", http.StatusForbidden},
		{"missing destination", "GET", "/views", "cross-site", "navigate", "", http.StatusForbidden},
		{"other method", "POST", "/views", "cross-site", "navigate", "document", http.StatusForbidden},
		{"other route", "GET", "/project/identity", "cross-site", "navigate", "document", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := http.NewRequestWithContext(t.Context(), tc.method, vp.state.Origin()+tc.path, nil)
			require.NoError(t, err)
			request.Header.Set("Sec-Fetch-Site", tc.site)
			request.Header.Set("Sec-Fetch-Mode", tc.mode)
			request.Header.Set("Sec-Fetch-Dest", tc.destination)
			response, err := http.DefaultClient.Do(request)
			require.NoError(t, err)
			assert.Equal(t, tc.want, response.StatusCode)
			assert.Equal(t, "no-store", response.Header.Get("Cache-Control"))
			if tc.want == http.StatusOK {
				assert.Contains(t, response.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'")
				assert.Equal(t, "nosniff", response.Header.Get("X-Content-Type-Options"))
			}
			body, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			if tc.name == "bare address" {
				assert.Contains(t, string(body), "request must come from the project's own page")
				assert.Contains(t, string(body), "run highbay in the project folder, or ask your coding agent to open Highbay views")
				assert.NotContains(t, string(body), "run hbay")
			}
		})
	}
	link, err := vp.link()
	require.NoError(t, err)
	body, err := json.Marshal(&genprojectserver.ExchangeBrowserLinkRequestBody{Link: &link})
	require.NoError(t, err)
	for _, site := range []string{"cross-site", "same-site", "none", "same-origin"} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, vp.state.Origin()+"/project/browser-session", bytes.NewReader(body))
		require.NoError(t, err)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Sec-Fetch-Site", site)
		request.Header.Set("Sec-Fetch-Mode", "navigate")
		request.Header.Set("Sec-Fetch-Dest", "document")
		response, err := http.DefaultClient.Do(request)
		require.NoError(t, err)
		want := http.StatusForbidden
		if site == "same-origin" {
			want = http.StatusCreated // Refused requests never consumed the link.
		}
		assert.Equal(t, want, response.StatusCode, "exchange from %s", site)
		_, err = io.Copy(io.Discard, response.Body)
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
	}
}

// TestViewsPageReadsNeedTheSameOriginMark sends the page's two reads with a
// browser session straight to the project server, without a browser: a
// browser's same-origin mark is enough without an Origin header (browsers
// omit Origin on same-origin GET requests), and a missing mark, another
// site's mark, or another page's Origin is refused.
func TestViewsPageReadsNeedTheSameOriginMark(t *testing.T) {
	vp := startViewsProject(t, controlplane.Options{})
	management := controlplane.WithPrincipal(context.Background(), controlplane.Principal{ID: vp.state.Record.Owner, CallerID: "management", Kind: controlplane.CallerManagement})
	minted, err := vp.server.Load().BrowserLink(management)
	require.NoError(t, err)
	u, err := url.Parse(minted.URL)
	require.NoError(t, err)
	body, err := json.Marshal(&genproject.ExchangeBrowserLinkPayload{Link: strings.TrimPrefix(u.Fragment, "link=")})
	require.NoError(t, err)
	exchange, err := http.NewRequest(http.MethodPost, vp.state.Origin()+"/project/browser-session", strings.NewReader(string(body)))
	require.NoError(t, err)
	exchange.Header.Set("Content-Type", "application/json")
	exchange.Header.Set("Sec-Fetch-Site", "same-origin")
	exchange.Header.Set("Origin", vp.state.Origin())
	exchanged, err := http.DefaultClient.Do(exchange)
	require.NoError(t, err)
	var session genproject.BrowserSession
	require.NoError(t, json.NewDecoder(exchanged.Body).Decode(&session))
	require.NoError(t, exchanged.Body.Close())
	require.Equal(t, http.StatusCreated, exchanged.StatusCode)
	scope := exchanged.Header.Get("Highbay-Draft-Scope")
	require.Regexp(t, "^[a-f0-9]{64}$", scope)
	assert.NotEqual(t, vp.state.Record.ID, scope)
	assert.NotEqual(t, session.Session, scope)

	cases := []struct {
		name   string
		site   string
		origin string
		want   int
	}{
		{name: "same-origin mark without Origin", site: "same-origin", want: http.StatusOK},
		{name: "same-origin mark with the project's Origin", site: "same-origin", origin: vp.state.Origin(), want: http.StatusOK},
		{name: "no mark and no Origin", want: http.StatusUnauthorized},
		{name: "cross-site mark", site: "cross-site", want: http.StatusForbidden},
		{name: "same-site mark", site: "same-site", want: http.StatusForbidden},
		{name: "same-origin mark with another page's Origin", site: "same-origin", origin: "http://127.0.0.1:1", want: http.StatusForbidden},
	}
	for _, path := range []string{"/changes", "/change-updates?since=other", "/project/browser-session"} {
		for _, tc := range cases {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				req, err := http.NewRequest(http.MethodGet, vp.state.Origin()+path, nil)
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer "+session.Session)
				if tc.site != "" {
					req.Header.Set("Sec-Fetch-Site", tc.site)
				}
				if tc.origin != "" {
					req.Header.Set("Origin", tc.origin)
				}
				resp, err := http.DefaultClient.Do(req)
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				assert.Equal(t, tc.want, resp.StatusCode)
				if path == "/project/browser-session" && tc.want == http.StatusOK {
					assert.Equal(t, scope, resp.Header.Get("Highbay-Draft-Scope"))
				} else {
					assert.Empty(t, resp.Header.Get("Highbay-Draft-Scope"))
				}
			})
		}
	}
}

// TestViewsProjectRestartReportsStartupFailure preserves the constructor error
// instead of proceeding with nil servers or acknowledging a failed HTTP restart.
func TestViewsProjectRestartReportsStartupFailure(t *testing.T) {
	t.Run("initial construction", func(t *testing.T) {
		vp := &viewsProject{state: testState(t), opts: controlplane.Options{HighbayVersion: "invalid"}}
		err := vp.restart()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must be a canonical semantic version")
		assert.Nil(t, vp.cp.Load())
		assert.Nil(t, vp.server.Load())
		assert.Nil(t, vp.handler.Load())
	})
	t.Run("HTTP restart", func(t *testing.T) {
		vp := startViewsProject(t, controlplane.Options{})
		vp.opts.HighbayVersion = "invalid"
		resp, err := http.Post(vp.state.Origin()+"/__test/restart", "text/plain", nil)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, resp.Body.Close())
		require.NoError(t, err)
		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		assert.Contains(t, string(body), "must be a canonical semantic version")
	})
}

// TestViewsPageDetectsExternalUpdateAndScopesRoleRestart verifies that (1) a
// hidden tab shown after an external update probes GET /project/browser-session
// and offers Reload even when wait_for_changes succeeds immediately, (2) an
// already-visible tab detects an external handoff whose new version reaches
// an ordinary refresh before the waiting read, (3) restarting guide leaves an open builder
// TerminalDrawer untouched without requesting a second builder ticket, and
// (4) a tab whose change wait and workspace reads fail after an update still
// finds the new build and asks for a reload, and (5) a visible tab that only
// loses its change wait while the server switches builds checks the build on
// recovering: the same build asks for nothing, another build offers a reload.
func TestViewsPageDetectsExternalUpdateAndScopesRoleRestart(t *testing.T) {
	node := requireViewsPageTools(t)
	vp := startViewsProject(t, controlplane.Options{})
	guide := vp.agent(t, "guide")
	server := vp.server.Load()
	fixture := &viewsWorkspacePageFixture{
		ObservedService: vp.cp.Load(),
		version:         "v0.4.0",
		uiBuild:         controlplane.ViewsPageScriptSHA256,
		ticketCounts:    map[string]int{},
	}

	appMux := http.NewServeMux()
	appMux.Handle("GET /views", controlplane.ViewsPage())
	appMux.Handle("/", controlplane.NewHTTPHandler(fixture, server.Authenticate))
	baseHandler := server.Handler(appMux)

	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/__test/external-update" && r.Method == http.MethodPost:
			var req struct {
				Version    string `json:"version"`
				UIBuild    string `json:"ui_build"`
				Unreadable bool   `json:"unreadable"`
				WaitLost   bool   `json:"wait_lost"`
				HoldWait   bool   `json:"hold_wait"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			fixture.mu.Lock()
			fixture.version = req.Version
			fixture.uiBuild = req.UIBuild
			fixture.unreadable = req.Unreadable
			fixture.waitLost = req.WaitLost
			if req.HoldWait && fixture.heldWait == nil {
				fixture.heldWait = make(chan struct{})
			} else if !req.HoldWait && fixture.heldWait != nil {
				close(fixture.heldWait)
				fixture.heldWait = nil
			}
			fixture.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case fixture.losesWait() && r.URL.Path == genhighbayserver.WaitForChangesHighbayPath():
			conn, _, err := http.NewResponseController(w).Hijack()
			if assert.NoError(t, err) {
				assert.NoError(t, conn.Close())
			}
		case fixture.isUnreadable() && r.URL.Path == genhighbayserver.WaitForChangesHighbayPath():
			http.Error(w, "the server is restarting", http.StatusServiceUnavailable)
		case fixture.isUnreadable() && r.URL.Path == genhighbayserver.GetWorkspaceHighbayPath():
			w.Header().Set("Content-Type", "application/json")
			_, err := w.Write([]byte("{}"))
			assert.NoError(t, err)
		case r.URL.Path == "/project/browser-session" && r.Method == http.MethodPost:
			var req struct {
				Link string `json:"link"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			res, err := server.ExchangeBrowserLink(r.Context(), &genproject.ExchangeBrowserLinkPayload{Link: req.Link})
			if err != nil {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
			fixture.mu.Lock()
			version, uiBuild := fixture.version, fixture.uiBuild
			fixture.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Highbay-Draft-Scope", res.DraftScope)
			w.WriteHeader(http.StatusCreated)
			assert.NoError(t, json.NewEncoder(w).Encode(&genprojectserver.ExchangeBrowserLinkResponseBody{
				Session:     res.Session,
				ProjectName: res.ProjectName,
				Version:     version,
				UIBuild:     uiBuild,
			}))
		case r.URL.Path == "/project/browser-session" && r.Method == http.MethodGet:
			if _, err := server.Authenticate(r); err != nil {
				http.Error(w, err.Error(), http.StatusUnauthorized)
				return
			}
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			fixture.mu.Lock()
			version, uiBuild := fixture.version, fixture.uiBuild
			fixture.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Highbay-Draft-Scope", server.sessionResult(token).DraftScope)
			w.WriteHeader(http.StatusOK)
			assert.NoError(t, json.NewEncoder(w).Encode(&genprojectserver.GetBrowserSessionResponseBody{
				Session:     token,
				ProjectName: filepath.Base(vp.state.Record.Directory),
				Version:     version,
				UIBuild:     uiBuild,
			}))
		case r.URL.Path == "/project/update" && r.Method == http.MethodGet:
			if _, err := server.Authenticate(r); err != nil {
				http.Error(w, err.Error(), http.StatusUnauthorized)
				return
			}
			fixture.mu.Lock()
			version := fixture.version
			fixture.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			assert.NoError(t, json.NewEncoder(w).Encode(&genprojectserver.GetUpdateStatusResponseBody{
				CurrentVersion:  version,
				LatestVersion:   "v0.5.0",
				UpdateAvailable: version != "v0.5.0",
				ReleaseURL:      "https://github.com/goadesign/highbay/releases/tag/v0.5.0",
				CanAutoUpdate:   true,
			}))
		default:
			baseHandler.ServeHTTP(w, r)
		}
	})
	var handler http.Handler = wrapped
	vp.handler.Store(&handler)

	firstLink, err := vp.link()
	require.NoError(t, err)
	secondLink, err := vp.link()
	require.NoError(t, err)
	replacement, err := vp.link()
	require.NoError(t, err)
	thirdLink, err := vp.link()
	require.NoError(t, err)
	fourthLink, err := vp.link()
	require.NoError(t, err)

	runViewsPageScript(t, node, map[string]any{
		"origin": vp.state.Origin(),
		"first":  firstLink,
		"second": secondLink,
		"fresh":  replacement,
		"third":  thirdLink,
		"fourth": fourthLink,
		"guide":  guide,
	}, `
  // (1) Hidden-tab external update: tab hides, server updates to v0.5.0 with a
  // new UI digest, tab resumes, wait_for_changes succeeds, and Reload appears.
  const hiddenTab = await openPage(origin, { link: input.first });
  const loadedBuild = hiddenTab.$('meta[name="highbay-ui-build"]').content;
  const updateFixture = (body) => fetch(origin + "/__test/external-update", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body),
  });
  await until(() => hiddenTab.$("#highbay-update-install"), "initial UpdateBanner did not render");
  hiddenTab.setHidden(true);
  const updateHidden = await fetch(origin + "/__test/external-update", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ version: "v0.5.0", ui_build: "external-hidden-ui-build" }),
  });
  expect(updateHidden.status === 204, "external-update failed: " + updateHidden.status);
  const probesBeforeShow = hiddenTab.sent("GET", "/project/browser-session").length;
  hiddenTab.setHidden(false);
  await until(() => hiddenTab.$("#highbay-update-reload") && !hiddenTab.$("#highbay-update-install"), "resumed tab did not probe ui_build and replace Update & Restart with Reload");
  expect(hiddenTab.sent("GET", "/project/browser-session").length > probesBeforeShow, "resumed tab did not send GET /project/browser-session");
  // A new link replaces the credential, but the tab still runs its original script.
  hiddenTab.setHidden(true);
  hiddenTab.win.location.hash = "link=" + input.fresh;
  await until(() => hiddenTab.sent("POST", "/project/browser-session")[1]?.status === 201,
    "the replacement sign-in did not complete");
  const probesAfterLink = hiddenTab.sent("GET", "/project/browser-session").length;
  hiddenTab.setHidden(false);
  await until(() => hiddenTab.sent("GET", "/project/browser-session").slice(probesAfterLink).some(r => r.status === 200),
    "the renewed tab did not check the browser build");
  await new Promise((resolve) => hiddenTab.win.requestAnimationFrame(() => hiddenTab.win.requestAnimationFrame(resolve)));
  expect(hiddenTab.$("#highbay-update-reload"), "renewing the credential hid the changed page build");
  hiddenTab.close();

  // Return the fixture to the served build before opening a new terminal.
  expect((await updateFixture({ version: "v0.5.0", ui_build: loadedBuild })).status === 204,
    "the fixture could not restore the served build");
  // The selected agent alone supplies the terminal shown in the workspace.
  const visibleTab = await openPage(origin, { link: input.second });
  await until(() => visibleTab.$(".workspace-bar"), "visible tab did not finish initial load");
  expect(visibleTab.sent("POST", "/team/roles/builder/terminal-ticket").length === 0, "a terminal opened without an explicit user action");
  (await until(() => visibleTab.$("#highbay-team-toggle[data-has-requests]"), "Needs you did not list the Builder's request")).click();
  const builder = await until(() => visibleTab.$$("#highbay-workspace-team-panel button").find(item =>
    item.textContent.includes("Needs permission")), "the Builder's request did not offer its terminal");
  builder.click();
  const builderTickets = () => visibleTab.sent("POST", "/team/roles/builder/terminal-ticket");
  await until(() => builderTickets().length === 1 && builderTickets()[0].status === 201,
    "Respond did not get a terminal ticket for the selected Builder");
  const options = visibleTab.$('[data-detail-pane] [aria-label="Respond options"]');
  options.focus();
  options.dispatchEvent(new visibleTab.win.KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
  const full = await until(() => visibleTab.$$('[role="menuitem"]').find(item => item.textContent.trim() === "Open full terminal"),
    "Respond did not offer the Builder's full terminal");
  full.click();
  const builderPane = await until(() => visibleTab.$("#highbay-agents .workspace-terminal"), "the Builder terminal did not open in Activity");
  await until(() => builderTickets().length === 2 && builderTickets()[1].status === 201,
    "Activity did not get a terminal ticket for the selected Builder");
  expect(visibleTab.sent("POST", "/team/roles/guide/terminal-ticket").length === 0, "opening the Builder requested the Architect");
  const dockTab = (name) => visibleTab.$$("#highbay-agents [role=tab]").find((entry) => entry.textContent.startsWith(name));
  expect(!dockTab("Terminals"), "Agents must keep terminals inside Activity");
  dockTab("Project channel").focus();
  await until(() => dockTab("Project channel").getAttribute("aria-selected") === "true", "the channel tab did not open");
  expect(builderPane.isConnected && builderPane.closest("[role=tabpanel]").hidden, "tab switching unmounted the selected terminal");
  dockTab("Activity").focus();
  await until(() => dockTab("Activity").getAttribute("aria-selected") === "true", "Activity did not reopen");
  expect(visibleTab.$(".workspace-terminal") === builderPane && builderTickets().length === 2,
    "reopening the terminal tab created a new connection");
  expect(!visibleTab.$("#highbay-terminal-close"), "terminal toolbar must not duplicate the dock close control");
  visibleTab.$("#highbay-dock-close").click();
  await until(() => !visibleTab.$(".workspace-terminal"), "closing the dock did not unmount the terminal");

  const visibleUpdate = { version: "v0.6.0", ui_build: "external-visible-ui-build" };
  const updateVisible = await fetch(origin + "/__test/external-update", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ ...visibleUpdate, hold_wait: true }),
  });
  expect(updateVisible.status === 204, "the second external update failed");
  const probesBeforeRefresh = visibleTab.sent("GET", "/project/browser-session").length;
  const begun = await api(origin, "POST", "/changes/begin", { brief: "Verify the visible external update." }, input.guide);
  expect(begun.status === 201, "an Architect could not save a brief to change the project version");
  visibleTab.$(".workspace-where > a").click();
  await until(() => visibleTab.$("#highbay-update-reload"), "a refresh did not detect the new bundle while the wait was held");
  const refreshed = visibleTab.sent("GET", "/workspace/overview").length;
  const releaseVisible = await fetch(origin + "/__test/external-update", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(visibleUpdate),
  });
  expect(releaseVisible.status === 204, "the waiting read could not answer");
  await until(() => visibleTab.sent("GET", "/workspace/overview").slice(refreshed).some(read => read.status === 200),
    "the page did not acknowledge the successful waiting read");
  expect(visibleTab.sent("GET", "/project/browser-session").length === probesBeforeRefresh + 1,
    "the refresh and the wait probed the same version twice");
  visibleTab.close();

  // (4) A server updated past the page: its change wait fails and every
  // workspace answer fails the page's check, yet the tab finds the new build.
  // Reload explains that a new page is needed to read the updated workspace.
  expect((await updateFixture({ version: "v0.6.0", ui_build: loadedBuild })).status === 204,
    "the fixture could not start the third tab on the served build");
  const outdatedTab = await openPage(origin, { link: input.third });
  await until(() => outdatedTab.$(".workspace-bar"), "the third tab did not finish initial load");
  expect((await updateFixture({ version: "v0.6.0", ui_build: loadedBuild, unreadable: true })).status === 204,
    "the server could not start answering what the page cannot read");
  outdatedTab.setHidden(true);
  outdatedTab.setHidden(false);
  await until(() => outdatedTab.$$(".recovery-banner").some((banner) => !banner.hidden && banner.textContent.includes("Reconnecting")),
    "the tab never failed its workspace read");
  expect((await updateFixture({ version: "v0.7.0", ui_build: "external-unreadable-ui-build", unreadable: true })).status === 204,
    "the server could not change its build");
  await until(() => outdatedTab.$("#highbay-update-reload"), "a tab that cannot read the workspace never found the new build");
  const recovery = outdatedTab.$(".workspace-top .recovery-banner");
  expect(recovery?.getAttribute("data-tone") === "reload" &&
    outdatedTab.text(".workspace-top #highbay-update-message") === "Highbay was updated. Reload this page to continue." &&
    recovery.contains(outdatedTab.$("#highbay-update-reload")) && !recovery.textContent.includes("Reconnecting"),
    "the outdated tab still promised to reconnect instead of asking to reload: " + recovery?.textContent);
  expect(outdatedTab.$$("#highbay-update-reload").length === 1, "the outdated tab offered multiple reload actions");
  outdatedTab.close();

  // (5) A visible tab while the server switches builds: its change wait gets
  // no answer, and its next workspace read succeeds. That answer checks the
  // build once: the same build asks for nothing, another build offers a reload.
  expect((await updateFixture({ version: "v0.7.0", ui_build: loadedBuild })).status === 204,
    "the server could not answer readably again");
  const switchedTab = await openPage(origin, { link: input.fourth });
  await until(() => switchedTab.$(".workspace-bar"), "the fourth tab did not finish initial load");
  const buildChecks = () => switchedTab.sent("GET", "/project/browser-session").length;
  expect((await updateFixture({ version: "v0.7.0", ui_build: loadedBuild, wait_lost: true })).status === 204,
    "the server could not drop the change wait");
  await until(() => switchedTab.$$(".recovery-banner").some((banner) => !banner.hidden && banner.textContent.includes("Reconnecting")),
    "the tab never lost its change wait");
  const checksWhileLost = buildChecks();
  await until(() => buildChecks() > checksWhileLost, "recovering on the same build did not check the build");
  expect(!switchedTab.$("#highbay-update-reload"), "recovering on the same build offered a reload");
  expect((await updateFixture({ version: "v0.7.0", ui_build: "switched-ui-build", wait_lost: true })).status === 204,
    "the server could not switch builds");
  await until(() => switchedTab.$("#highbay-update-reload"), "a visible tab that reached another build never offered a reload");
  expect((await updateFixture({ version: "v0.7.0", ui_build: "switched-ui-build" })).status === 204,
    "the server could not keep the change wait open again");
  await until(() => switchedTab.text(".workspace-top #highbay-update-message") === "Reload this page before sending changes.",
    "the switched tab did not settle on a reload offer: " + switchedTab.text("#highbay-update-message"));
  switchedTab.close();

`)

	fixture.mu.Lock()
	restarted := append([]string{}, fixture.restartedRole...)
	tickets := map[string]int{}
	for role, count := range fixture.ticketCounts {
		tickets[role] = count
	}
	fixture.mu.Unlock()
	assert.Empty(t, restarted)
	assert.Equal(t, map[string]int{"builder": 2}, tickets, "Respond and the full terminal each request one ticket")
}

// isUnreadable reports whether the fixture answers as a server updated past the page.
func (f *viewsWorkspacePageFixture) isUnreadable() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.unreadable
}

// losesWait reports whether the fixture drops the page's change wait unanswered.
func (f *viewsWorkspacePageFixture) losesWait() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.waitLost
}

// WaitForChanges holds a completed response so a normal refresh can see its version first.
func (f *viewsWorkspacePageFixture) WaitForChanges(
	ctx context.Context, payload *genhighbay.WaitForChangesPayload,
) (*genhighbay.ChangeListVersion, error) {
	result, err := f.ObservedService.WaitForChanges(ctx, payload)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	held := f.heldWait
	f.mu.Unlock()
	if held != nil {
		select {
		case <-held:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return result, nil
}

// GetWorkspace supplies two managed terminals in an otherwise real project overview.
func (f *viewsWorkspacePageFixture) GetWorkspace(ctx context.Context) (*genhighbay.WorkspaceOverview, error) {
	overview, err := f.ObservedService.GetWorkspace(ctx)
	if err != nil {
		return nil, err
	}
	overview.Team = &genhighbay.TeamSnapshot{
		Team:                "refunds-team",
		Channel:             "#refunds-team",
		ChorusStatus:        "connected",
		MaxParallelBuilders: 4,
		Roles: []*genhighbay.TeamRoleState{
			{
				Availability:       "running",
				Role:               "guide",
				Handle:             "guide-refunds",
				ManagedTerminalIDs: []string{"guide-terminal"},
				HasTerminal:        true,
				TerminalManaged:    true,
				State:              "waiting",
				Attention:          "none",
				Assignment:         "no_work",
				AgentState:         genhighbay.NewAgentStateIdle(&genhighbay.AgentIdle{Session: "waiting"}),
				LaunchAction:       genhighbay.NewAgentLaunchActionRestart(&genhighbay.AgentRestart{}),
			},
			{
				Availability:       "running",
				Role:               "builder",
				Handle:             "builder-refunds",
				ManagedTerminalIDs: []string{"builder-terminal"},
				HasTerminal:        true,
				TerminalManaged:    true,
				State:              "needs_you",
				Attention:          "permission",
				Assignment:         "nothing_owed",
				AgentState: genhighbay.NewAgentStateNeedsTerminalInput(&genhighbay.TerminalPrompt{
					Reason: "permission", Terminal: "managed",
				}),
				LaunchAction: genhighbay.NewAgentLaunchActionRestart(&genhighbay.AgentRestart{}),
			},
		},
		SavedChoices:     map[string]*genhighbay.SavedAgentChoice{},
		DismissedNotices: []string{},
	}
	overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
		Request: genhighbay.NewWorkspaceRequestAgent(&genhighbay.WorkspaceAgentRequest{
			Role: "builder", Handle: "builder-refunds", Kind: "permission", Summary: "Needs permission",
		}),
	})
	return overview, nil
}

// GetTeamConversation returns an empty Chorus conversation for the workspace page test.
func (f *viewsWorkspacePageFixture) GetTeamConversation(context.Context) (*genhighbay.TeamConversation, error) {
	return &genhighbay.TeamConversation{
		Team:         "refunds-team",
		Channel:      "#refunds-team",
		ChorusStatus: "connected",
		Messages:     []*genhighbay.TeamMessage{},
	}, nil
}

// CreateTerminalTicket records per-role ticket requests for TerminalDrawer.
func (f *viewsWorkspacePageFixture) CreateTerminalTicket(
	_ context.Context, p *genhighbay.CreateTerminalTicketPayload,
) (*genhighbay.TerminalTicketResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ticketCounts[p.Role]++
	return &genhighbay.TerminalTicketResult{
		Ticket:     fmt.Sprintf("ticket-%s-%d", p.Role, f.ticketCounts[p.Role]),
		TerminalID: p.Role + "-terminal",
		ExpiresAt:  time.Now().UTC().Add(30 * time.Second).Format(time.RFC3339Nano),
	}, nil
}

// RestartTeamRole records per-role restart requests from the browser.
func (f *viewsWorkspacePageFixture) RestartTeamRole(
	_ context.Context, p *genhighbay.RestartTeamRolePayload,
) (*genhighbay.RestartTeamRoleResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restartedRole = append(f.restartedRole, p.Role)
	return &genhighbay.RestartTeamRoleResult{Outcome: "launched"}, nil
}

// startViewsProject starts a project on its saved address with a control
// plane configured by opts. Test-only endpoints restart the project
// (POST /__test/restart) and mint a browser link from the server currently
// answering (POST /__test/link). GET /__test/architect-terminal gives the
// scripted agent the address and program ID recorded by the fake launcher.
func startViewsProject(t *testing.T, opts controlplane.Options) *viewsProject {
	t.Helper()
	state := testState(t)
	vp := &viewsProject{state: state, opts: opts}
	require.NoError(t, vp.restart())
	t.Cleanup(func() {
		if cp := vp.cp.Load(); cp != nil {
			assert.NoError(t, cp.Close())
		}
	})
	var failNextExchange atomic.Bool
	api := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/__test/fail-next-exchange":
			failNextExchange.Store(true)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/project/browser-session" && failNextExchange.CompareAndSwap(true, false):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, err := io.WriteString(w, `{"name":"unavailable","id":"exchange-503","message":"Session store temporarily unavailable.","temporary":true,"timeout":false,"fault":false}`)
			assert.NoError(t, err)
		case r.Method == http.MethodPost && r.URL.Path == "/__test/restart":
			if err := vp.restart(); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/__test/link":
			link, err := vp.link()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if _, err := io.WriteString(w, link); err != nil {
				t.Errorf("write minted link: %v", err)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/__test/architect-terminal":
			vp.writeArchitectLaunch(t, w, r)
		default:
			(*vp.handler.Load()).ServeHTTP(w, r)
		}
	}))
	require.NoError(t, api.Listener.Close())
	var err error
	api.Listener, err = net.Listen("tcp", state.Address())
	require.NoError(t, err)
	api.Start()
	t.Cleanup(api.Close)
	return vp
}

// writeArchitectLaunch lets the browser script act as the current managed
// Architect. The terminal and ID come from the same fake Herdr launch.
func (vp *viewsProject) writeArchitectLaunch(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	terminals, err := vp.server.Load().team.dependencies.DialTerminals(r.Context())
	if err != nil {
		http.Error(w, "the fixture terminal connection is unavailable", http.StatusServiceUnavailable)
		return
	}
	core, ok := terminals.(*fakeCore)
	if !ok {
		http.Error(w, "the fixture requires a fake Herdr core", http.StatusInternalServerError)
		return
	}
	core.mu.Lock()
	var address, program string
	for _, launch := range slices.Backward(core.runs) {
		if launch.Labels[labelRole] == "guide" {
			if terminal := core.terminals[launch.address]; terminal.State == hc.StateLive {
				address, program = launch.address, launch.Env[ManagedProgramEnv]
			}
			break
		}
	}
	core.mu.Unlock()
	if program == "" {
		http.Error(w, "expected a live managed Architect with a program ID", http.StatusConflict)
		return
	}
	if r.URL.Query().Get("state") == "working" {
		terminal, _ := core.record(address)
		terminal.Status, terminal.Reported = &hc.Status{State: "working"}, true
		core.change(terminal, hc.StatusChanged{Status: terminal.Status, Reported: true})
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(struct {
		Terminal string `json:"terminal"`
		Program  string `json:"program"`
	}{Terminal: address, Program: program}); err != nil {
		t.Errorf("write the Architect's launch: %v", err)
	}
}

// restart stops the current control plane, if any, and starts a new control
// plane and project server on the same state, as starting Highbay again does.
func (vp *viewsProject) restart() error {
	if old := vp.cp.Load(); old != nil {
		if err := old.Close(); err != nil {
			return fmt.Errorf("stop the control plane: %w", err)
		}
	}
	server, err := NewServer(vp.state, func() {}, fixtureTeamDependencies(vp.state))
	if err != nil {
		return fmt.Errorf("start the project server: %w", err)
	}
	opts := vp.opts
	opts.CardsDir = vp.state.CardsDir()
	if opts.WorkspaceDir == "" {
		opts.WorkspaceDir = vp.state.Record.Directory
	}
	opts.Team = &controlplane.TeamBinding{Owner: vp.state.Record.Owner, Service: server}
	cp, err := newControlPlaneFixture(opts)
	if err != nil {
		return fmt.Errorf("start the control plane: %w", err)
	}
	application := http.NewServeMux()
	application.Handle("GET /views", controlplane.ViewsPage())
	application.Handle("/", controlplane.NewHTTPHandler(cp, server.Authenticate))
	handler := server.Handler(application)
	vp.cp.Store(cp)
	vp.server.Store(server)
	vp.handler.Store(&handler)
	return nil
}

// agent adds an agent in role to the project and returns its credential.
func (vp *viewsProject) agent(t *testing.T, role string) string {
	t.Helper()
	agent, err := registerTestAgent(vp.server.Load(), role, role, vp.server.Load().state.Record.Directory)
	require.NoError(t, err)
	credential, err := os.ReadFile(agent.CredentialFile)
	require.NoError(t, err)
	return string(credential)
}

// link mints a one-use browser link from the server currently answering and
// returns the value the page reads from its address fragment.
func (vp *viewsProject) link() (string, error) {
	minted, err := vp.server.Load().BrowserLink(vp.management())
	if err != nil {
		return "", err
	}
	u, err := url.Parse(minted.URL)
	if err != nil {
		return "", err
	}
	if origin := u.Scheme + "://" + u.Host; origin != vp.state.Origin() {
		return "", fmt.Errorf("link is for %s, not the project's %s", origin, vp.state.Origin())
	}
	return strings.TrimPrefix(u.Fragment, "link="), nil
}

// management is the context of the management caller `highbay` uses.
func (vp *viewsProject) management() context.Context {
	return controlplane.WithPrincipal(context.Background(), controlplane.Principal{
		ID: vp.state.Record.Owner, CallerID: "management", Kind: controlplane.CallerManagement,
	})
}

// requireViewsPageTools returns the node binary the views page tests run.
func requireViewsPageTools(t *testing.T) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to exercise the views page")
	}
	if _, err := os.Stat("../../ui/node_modules/jsdom"); err != nil {
		missingPageTool(t, "ui/node_modules is missing; run npm ci --prefix ui")
	}
	return node
}

// runViewsPageScript runs body in node with page_harness.cjs.
func runViewsPageScript(t *testing.T, node string, input map[string]any, body string) {
	t.Helper()
	runViewsPageScriptWithTimeout(t, node, input, body, 3*time.Minute)
}

// runViewsPageScriptWithTimeout runs body with a bounded timeout.
func runViewsPageScriptWithTimeout(
	t *testing.T, node string, input map[string]any, body string, timeout time.Duration,
) {
	t.Helper()
	raw, err := json.Marshal(input)
	require.NoError(t, err)
	inputPath := filepath.Join(t.TempDir(), "input.json")
	require.NoError(t, os.WriteFile(inputPath, raw, 0o600))
	harness, err := filepath.Abs("../../ui/testing/page_harness.cjs")
	require.NoError(t, err)
	harnessLiteral, err := json.Marshal(harness)
	require.NoError(t, err)
	script := `
const fs = require("fs");
const { api, control, expect, openPage, sleep, until } = require(` + string(harnessLiteral) + `);
const input = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
const origin = input.origin;
async function main() {
` + body + `
}
main().then(() => { process.stdout.write("PAGE-PASSED"); process.exit(0); }, (err) => { console.error(err && err.stack || err); process.exit(1); });
`
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "-e", script, inputPath)
	cmd.Env = append(os.Environ(), "CI=true")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "views page script failed:\n%s", out)
	require.True(t, strings.HasSuffix(string(out), "PAGE-PASSED"), "views page script output:\n%s", out)
}

// missingPageTool fails the test under CI=true and skips otherwise.
func missingPageTool(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv("CI") == "true" {
		t.Fatal(reason)
	}
	t.Skip(reason)
}
