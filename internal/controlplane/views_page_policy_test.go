// This file checks the Content-Security-Policy the views page is served with.
package controlplane

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestServedPagePolicyNamesOnlyALoopbackWebSocket serves the views page for
// each Host header and reads the policy it answers with. The page may always
// connect to the address it was loaded from ('self'). The policy also names
// that address's WebSocket, ws://<host>, only when the Host is a loopback IP
// address followed by a port number written the way a browser sends it; a
// host name, another address, a missing port, port 0, a port above 65535 and
// a port with a leading zero get 'self' alone. The rest of the policy is the
// same for every Host.
func TestServedPagePolicyNamesOnlyALoopbackWebSocket(t *testing.T) {
	for _, tc := range []struct {
		host string
		// webSocket reports whether the policy names ws://<host>.
		webSocket bool
	}{
		{host: "127.0.0.1:54120", webSocket: true},
		{host: "[::1]:54120", webSocket: true},
		{host: "localhost:54120"},
		{host: "example.com:80"},
		{host: "127.0.0.1"},
		{host: "127.0.0.1:0"},
		{host: "127.0.0.1:99999"},
		{host: "127.0.0.1:054120"},
	} {
		t.Run(tc.host, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/views", nil)
			request.Host = tc.host
			response := httptest.NewRecorder()
			ViewsPage().ServeHTTP(response, request)
			policy := response.Header().Get("Content-Security-Policy")
			assert.Equal(t, viewsPagePolicy(tc.host), policy, "the page was served with another policy than its Host's")

			connect := "connect-src 'self'"
			if tc.webSocket {
				connect += " ws://" + tc.host
			}
			assert.Equal(t, "default-src 'none'; script-src "+viewsPageScriptSource+"; style-src 'unsafe-inline'; "+
				connect+"; frame-ancestors 'none'; form-action 'none'; base-uri 'none'", policy)
			assert.Equal(t, tc.webSocket, strings.Contains(policy, "ws:"))
		})
	}
}

// TestViewsPageScriptSourceDigestsTheServedScript proves the security
// policy names the digest of the exact script bytes this server serves:
// it extracts the one inline script from the embedded page itself,
// digests those bytes, and compares with the policy source and the
// reported page digest. The extraction is written out here rather than
// shared with the production helper, so a derivation that ever hashes
// anything other than the served script fails this test.
func TestViewsPageScriptSourceDigestsTheServedScript(t *testing.T) {
	open := strings.Index(viewsPageHTML, "<script>")
	end := strings.Index(viewsPageHTML, "</script>")
	require.GreaterOrEqual(t, open, 0, "the embedded page has no opening script tag")
	require.GreaterOrEqual(t, end, open+len("<script>"),
		"the embedded page has no closing script tag after its opening tag")
	script := viewsPageHTML[open+len("<script>") : end]
	digest := sha256.Sum256([]byte(script))
	encoded := base64.StdEncoding.EncodeToString(digest[:])
	assert.Equal(t, "'sha256-"+encoded+"'", viewsPageScriptSource,
		"the policy does not name the digest of the served script")
	assert.Equal(t, encoded, ViewsPageScriptSHA256,
		"the reported page digest is not the digest of the served script")
	response := httptest.NewRecorder()
	ViewsPage().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/views", nil))
	served := response.Body.String()
	head, scriptAndRest, ok := strings.Cut(served, "<script>")
	require.True(t, ok)
	assert.Contains(t, head, `<meta name="highbay-ui-build" content="`+encoded+`"`)
	assert.Contains(t, head, `data-read-posts="`+strings.Join(browserReadPosts, " ")+`"`)
	assert.True(t, viewsPageHTML[open+len("<script>"):] == scriptAndRest,
		"stamping the document leaves the inline script and its policy intact")
}

// TestViewsPageScriptSourceOfRequiresOneInlineScript checks the extractor
// the package init depends on: a page whose script cannot be identified
// exactly (no opening tag, no closing tag after it, a closing tag before
// the opening one, or more than one closing tag) is refused, because the
// server must fail at startup rather than serve a policy that blocks or
// wrongly allows its script. A <script> inside the script's own string
// literals is part of the script, not a second script.
func TestViewsPageScriptSourceOfRequiresOneInlineScript(t *testing.T) {
	for _, tc := range []struct {
		name string
		page string
	}{
		{name: "no script", page: "<html><body>plain page</body></html>"},
		{name: "opening tag without closing tag", page: "<script>var answer = 42;"},
		{name: "closing tag before opening tag", page: "stray</script><script>var answer = 42;"},
		{name: "two closing tags", page: "<script>one</script><script>two</script>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Panics(t, func() { viewsPageScriptSourceOf(tc.page) },
				"a page without exactly one inline script must be refused")
		})
	}

	script := `var marker = "<script>";`
	page := "<script>" + script + "</script>"
	digest := sha256.Sum256([]byte(script))
	assert.Equal(t, "'sha256-"+base64.StdEncoding.EncodeToString(digest[:])+"'",
		viewsPageScriptSourceOf(page),
		"a script tag inside the script text must not split the script")
}
