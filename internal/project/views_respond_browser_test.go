//go:build browser

// This test follows managed prompts through the real workspace and terminal stream.
package project

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/testbrowser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRespondInARealBrowser sends keys through two managed terminals, preserving
// repeats started in one terminal without allowing repeats into the next one.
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
	original := make(map[string]hc.Terminal, 2)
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
		original[role] = terminal
		core.add(terminal)
	}
	core.stream.events <- hc.TerminalOutput{Data: []byte("Allow the agent to read the working copy?\r\n\r\n  Allow once\r\n  Cancel\r\n")}
	observeCore(t, server, &teamFakes{core: core})
	workspace, err := vp.cp.Load().GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, workspace.Waiting, 2, "both observed programs need the owner")

	upstream := *vp.handler.Load()
	var replaced atomic.Bool
	var upgradeAttempts atomic.Int32
	replacement := original["guide"]
	replacement.Address = "replacement-architect-terminal"
	var routed http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/team/roles/guide/terminal-ticket" &&
			replaced.CompareAndSwap(false, true) {
			// Herdr has replaced the program, but the workspace has not seen
			// an event. The real ticket endpoint looks up the live address.
			core.mu.Lock()
			delete(core.terminals, addresses["guide"])
			core.terminals[replacement.Address] = replacement
			core.mu.Unlock()
		}
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") && strings.HasSuffix(r.URL.Path, "/terminal") {
			upgradeAttempts.Add(1)
		}
		if r.Method == http.MethodPost && r.URL.Path == "/__test/response-restore" {
			core.mu.Lock()
			delete(core.terminals, replacement.Address)
			core.terminals[addresses["guide"]] = original["guide"]
			core.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/__test/response-traffic" {
			core.mu.Lock()
			attached := len(core.attaches)
			core.mu.Unlock()
			core.stream.mu.Lock()
			input := string(core.stream.input)
			core.stream.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(struct {
				Upgrades int32  `json:"upgrades"`
				Attached int    `json:"attached"`
				Input    string `json:"input"`
			}{upgradeAttempts.Load(), attached, input}); err != nil {
				t.Error(err)
			}
			return
		}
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
		if r.Method == http.MethodPost && r.URL.Path == "/__test/response-dismiss" {
			questions := server.openPersonQuestions()
			if len(questions) != 1 {
				http.Error(w, "the fixture needs one open question", http.StatusConflict)
				return
			}
			if err := server.DismissPersonQuestion(r.Context(), questions[0].QuestionID); err != nil {
				http.Error(w, "the fixture could not dismiss its question", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/__test/response-ready" {
			upstream.ServeHTTP(w, r)
			return
		}
		role := r.URL.Query().Get("role")
		terminal, found := core.record(addresses[role])
		if !found {
			http.Error(w, "the fixture has no terminal for that role", http.StatusNotFound)
			return
		}
		switch r.URL.Query().Get("state") {
		case "attached":
			attached, labelErr := core.Label(r.Context(), terminal.Address, map[string]string{labelManaged: ""})
			if labelErr != nil {
				http.Error(w, "the fixture could not attach its terminal", http.StatusInternalServerError)
				return
			}
			attached.Status = original[role].Status
			core.change(attached, hc.StatusChanged{Status: attached.Status, Reported: true})
		case "stopped":
			terminal.State = hc.StateFinished
			core.change(terminal, hc.Finished{})
		case "blocked":
			terminal.Status = original[role].Status
			core.change(terminal, hc.StatusChanged{Status: terminal.Status, Reported: true})
		case "idle", "working":
			terminal.Status = &hc.Status{State: r.URL.Query().Get("state")}
			core.change(terminal, hc.StatusChanged{Status: terminal.Status, Reported: true})
		default:
			http.Error(w, "the fixture has no such status", http.StatusBadRequest)
			return
		}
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
	require.Len(t, attached, 8)
	assert.Equal(t, addresses["guide"], attached[0].Terminal)
	assert.Equal(t, addresses["skeptic"], attached[1].Terminal)
	assert.Equal(t, addresses["guide"], attached[2].Terminal)
	assert.Equal(t, addresses["skeptic"], attached[3].Terminal)
	assert.Equal(t, addresses["skeptic"], attached[4].Terminal)
	for _, viewer := range attached[5:] {
		assert.Equal(t, addresses["guide"], viewer.Terminal)
		assert.True(t, viewer.Observe, "the attached terminal opens as a read-only viewer")
	}
	core.stream.mu.Lock()
	defer core.stream.mu.Unlock()
	assert.Equal(t, "\x1b[A\x1b[B\x1b[B\r\r", string(core.stream.input),
		"repeats begun on this terminal pass, and a held Enter never crosses to another terminal")
}
