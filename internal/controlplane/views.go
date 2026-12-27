// This file serves the views page: the fixed browser shell that holds no
// project data and talks only to the address it was loaded from.
package controlplane

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel"
)

// viewsPageHTML is the views page built from ui into views.html.
// It is the same for every project and caller: data arrives only through the
// requests the page sends with the session it obtains.
//
//go:embed views.html
var viewsPageHTML string

// viewsPageScriptSource is the Content-Security-Policy source that allows
// the views page's one inline script: the SHA-256 digest of its exact
// text, computed once at init from the embedded page itself
// (viewsPageScriptSourceOf). Deriving it from the served bytes means the
// policy can never name the digest of any other script than the page this
// server actually serves, so no second copy of the digest is kept.
var viewsPageScriptSource = viewsPageScriptSourceOf(viewsPageHTML)

// ViewsPageScriptSHA256 is the base64 SHA-256 digest of the views page's one
// inline script, derived from the embedded page at init. It identifies the
// page this server serves: the project server reports it to an open page,
// which compares it with its own to notice that a newer server has
// replaced the one it was loaded from.
var ViewsPageScriptSHA256 = strings.TrimSuffix(strings.TrimPrefix(viewsPageScriptSource, "'sha256-"), "'")

// viewsPageStart holds the small document prefix with its build information.
// viewsPageRest shares the embedded bytes, including the untouched script.
var viewsPageStart, viewsPageRest = viewsPageDocument(viewsPageHTML)

// ViewsPage returns the handler for the views page. The composition root
// mounts it at exact GET /views without a credential, behind the project
// server's address and browser-mark checks, which also mark every response
// as no-sniff and no-store. The page's security policy travels as a response
// header so it covers the document before any of it is parsed.
func ViewsPage() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", viewsPagePolicy(r.Host))
		if _, err := io.WriteString(w, viewsPageStart); err != nil {
			otel.Handle(err)
			return
		}
		if _, err := io.WriteString(w, viewsPageRest); err != nil {
			otel.Handle(err)
		}
	})
}

// viewsPageDocument stamps the exact script's digest outside that script
// and gives the page the server's read POST operations, once at startup.
func viewsPageDocument(page string) (string, string) {
	start, rest, ok := strings.Cut(page, "<head>\n")
	if !ok {
		panic("controlplane: views.html does not hold its generated head")
	}
	return start + "<head>\n" +
		`  <meta name="highbay-ui-build" content="` + ViewsPageScriptSHA256 +
		`" data-read-posts="` + strings.Join(browserReadPosts, " ") + `" />` + "\n", rest
}

// viewsPageScriptSourceOf returns the Content-Security-Policy source for
// page's one inline script: 'sha256-<digest>', the base64 SHA-256 of the
// script's exact text. The script runs from the first <script> tag to the
// page's only </script>: the UI build escapes every </script> inside the
// script text (inlineScriptText in ui/build.mjs, pinned by
// ui/build_test.mjs), so the closing tag appears exactly once, while
// <script> may also occur inside the script's own string literals. Keep
// the build's escape and this extractor in step. It panics when
// the page does not hold that one script, because a server that cannot
// name its page's script in its policy must fail at startup instead of
// serving a page its own policy would block.
func viewsPageScriptSourceOf(page string) string {
	open := strings.Index(page, "<script>")
	end := strings.Index(page, "</script>")
	if open < 0 || end < open+len("<script>") || strings.Count(page, "</script>") != 1 {
		panic("controlplane: views.html does not hold exactly one inline script")
	}
	digest := sha256.Sum256([]byte(page[open+len("<script>") : end]))
	return "'sha256-" + base64.StdEncoding.EncodeToString(digest[:]) + "'"
}

// viewsPagePolicy is the views page's Content-Security-Policy for a page
// loaded from host. The page may run only the script whose digest this
// package derives from the embedded page, so no other inline, injected or
// loaded script runs; it may use inline styles, send requests only to the
// address it was loaded from, load nothing else, never be shown inside
// another page, submit no form anywhere, and never change its base address.
//
// The terminal drawer opens a WebSocket to the same address. Not every
// browser lets 'self' cover the ws scheme, so the policy also names that one
// WebSocket address when host is a loopback IP address with a port, the only
// kind of address a project server listens on. Any other host gets 'self'
// alone.
func viewsPagePolicy(host string) string {
	connect := "'self'"
	if loopbackAddress(host) {
		connect += " ws://" + host
	}
	return "default-src 'none'; script-src " + viewsPageScriptSource + "; " +
		"style-src 'unsafe-inline'; connect-src " + connect + "; frame-ancestors 'none'; form-action 'none'; " +
		"base-uri 'none'"
}

// loopbackAddress reports whether host is a loopback IP address followed by a
// port number, written exactly as a browser sends it in the Host header.
func loopbackAddress(host string) bool {
	name, port, err := net.SplitHostPort(host)
	if err != nil {
		return false
	}
	addr, err := netip.ParseAddr(name)
	if err != nil || !addr.IsLoopback() {
		return false
	}
	number, err := strconv.ParseUint(port, 10, 16)
	return err == nil && number > 0 && strconv.FormatUint(number, 10) == port
}
