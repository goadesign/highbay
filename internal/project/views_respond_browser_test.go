//go:build browser

// This test follows managed prompts through the real workspace and terminal stream.
package project

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/testbrowser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRespondInARealBrowser sends keys through two managed terminals and verifies
// that keys pressed during automatic advance never reach the next program.
func TestRespondInARealBrowser(t *testing.T) {
	executable := FindTestBrowser(t)
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	skipWithoutNodeWebSocket(t, node)
	harness, err := filepath.Abs("../../ui/testing/browser_harness.cjs")
	require.NoError(t, err)
	vp := startViewsProject(t, controlplane.Options{})
	server := vp.server.Load()
	user := userContext(vp.state)
	require.NoError(t, server.StartRole(user, &genhighbay.StartTeamRolePayload{Role: "guide"}))
	require.NoError(t, ensureSkepticForTest(server, t.Context()))
	client, err := server.team.dependencies.DialTerminals(t.Context())
	require.NoError(t, err)
	core, ok := client.(*fakeCore)
	require.True(t, ok)
	addresses := make(map[string]string, 2)
	for _, role := range []string{"guide", "skeptic"} {
		core.mu.Lock()
		terminals := core.matching(map[string]string{labelRole: role}, true)
		core.mu.Unlock()
		require.Len(t, terminals, 1)
		terminal := terminals[0]
		addresses[role] = terminal.Address
		terminal.Status, terminal.Reported = &hc.Status{State: "blocked"}, true
		if role == "guide" {
			terminal.Status = &hc.Status{State: "blocked", Kind: "permission", Title: "Read the working copy"}
			terminal.StatusMS = uint64(core.now().UnixMilli())
		}
		core.add(terminal)
	}
	core.stream.events <- hc.TerminalOutput{Data: []byte("Allow the agent to read the working copy?\r\n\r\n  Allow once\r\n  Cancel\r\n")}
	observeCore(t, server, &teamFakes{core: core})
	workspace, err := vp.cp.Load().GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, workspace.Waiting, 2, "both observed programs need the owner")

	upstream := *vp.handler.Load()
	var routed http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/__test/response-question" {
			record, roles := server.currentTeam()
			guide := server.guide(record, roles)
			_, err := server.AskPersonQuestion(r.Context(), guide.Role, guide.Handle,
				"Which amount is allowed?", "Refunds need an approval threshold.", projectSubject())
			if err != nil {
				http.Error(w, "the fixture could not post its question", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/__test/response-ready" {
			upstream.ServeHTTP(w, r)
			return
		}
		terminal, found := core.record(addresses[r.URL.Query().Get("role")])
		if !found {
			http.Error(w, "the fixture has no terminal for that role", http.StatusNotFound)
			return
		}
		terminal.Status = &hc.Status{State: "working"}
		core.change(terminal, hc.StatusChanged{Status: terminal.Status, Reported: true})
		w.WriteHeader(http.StatusNoContent)
	})
	vp.handler.Store(&routed)
	link, err := vp.link()
	require.NoError(t, err)
	browser := testbrowser.Start(t, executable, t.TempDir())
	driveBrowser(t, node, harness, browserInput{
		DevTools: browser.DevTools(), Origin: vp.state.Origin(), Link: link, Respond: true,
		CaptureDirectory: os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	browser.StopAndCheck(t)
	assert.Empty(t, server.openPersonQuestions(), "the browser's answer closes the exact saved question")
	core.mu.Lock()
	attached := slices.Clone(core.attaches)
	core.mu.Unlock()
	require.Len(t, attached, 2)
	assert.Equal(t, addresses["guide"], attached[0].Terminal)
	assert.Equal(t, addresses["skeptic"], attached[1].Terminal)
	core.stream.mu.Lock()
	defer core.stream.mu.Unlock()
	assert.Equal(t, "\r\r", string(core.stream.input), "each deliberate Enter reaches its terminal once")
}
