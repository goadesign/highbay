// This test follows two coding sessions that attach as the Architect through
// `highbay stdio`, across a project server restart.
package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genprojecthttp "github.com/goadesign/highbay/gen/http/project/server"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/project"
	mcpruntime "goa.design/goa-ai/runtime/mcp"
)

// TestStdioArchitectReplacementSurvivesAServerRestart checks that a session
// attaches as the Architect only on its first bind. After the server
// restarts, each session finds the project again under its own program, only
// the session that attached last can report progress, and reads keep working
// for the session it replaced.
func TestStdioArchitectReplacementSurvivesAServerRestart(t *testing.T) {
	isolateServeWorkspace(t)
	workspace, err := abspath.Eval(t.TempDir())
	require.NoError(t, err)
	state, err := fixtureProjectState(workspace)
	require.NoError(t, err)
	// attaches lists the program_id of each attach_guide the server receives,
	// and relayed the program header of each relayed MCP call.
	var attaches, relayed []string
	var mu sync.Mutex
	attached := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(attaches)
	}
	lastRelayed := func() string {
		mu.Lock()
		defer mu.Unlock()
		require.NotEmpty(t, relayed)
		return relayed[len(relayed)-1]
	}
	record := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/mcp" {
				mu.Lock()
				relayed = append(relayed, r.Header.Get(project.ProgramHeader))
				mu.Unlock()
			}
			if r.URL.Path == genprojecthttp.AttachGuideProjectPath() {
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				var payload struct {
					ProgramID string `json:"program_id"`
				}
				assert.NoError(t, json.Unmarshal(body, &payload))
				mu.Lock()
				attaches = append(attaches, payload.ProgramID)
				mu.Unlock()
				r.Body = io.NopCloser(bytes.NewReader(body))
			}
			next.ServeHTTP(w, r)
		})
	}
	_, stop := serveRestartableProject(t, state, workspace, record)
	runtime := testProjectRuntime()
	runtime.preflight = func(bool) error { return nil }
	// Every editor is outside Herdr Core: its ancestry contains no terminal process.
	editorLineage := stdioLineageInspector{selfPID: func() int { return 0 }}
	editor := func(client string) *stdioSession {
		session, err := newStdioSessionWithLineage(runtime, workspace, "", io.Discard, editorLineage)
		require.NoError(t, err)
		reply := runStdioFrames(t, session, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{`+
			`"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"`+client+`","version":"1"}}}`)["1"]
		require.Nil(t, reply.Error)
		return session
	}
	id := 100
	call := func(session *stdioSession, name, arguments string) stdioReply {
		id++
		return runStdioFrames(t, session, stdioRequest(id, "tools/call",
			`"name":"`+name+`","arguments":`+arguments, mcpruntime.ProtocolVersion))[strconv.Itoa(id)]
	}
	reads := func(session *stdioSession, step string) {
		t.Helper()
		reply := call(session, "list_changes", "{}")
		require.Nil(t, reply.Error, "%s: %s", step, reply.Result)
		assert.NotContains(t, string(reply.Result), `"isError":true`, step)
	}
	report := func(session *stdioSession, headline string) string {
		reply := call(session, "report_progress", `{"stage":"designing","headline":"`+headline+`"}`)
		if reply.Error != nil {
			return reply.Error.Message
		}
		return string(reply.Result)
	}
	const replaced = "Another session now runs this project's Architect"

	// 1-2. Each editor attaches once, under its own program.
	a := editor("claude-code")
	reads(a, "A reads")
	require.Len(t, attached(), 1)
	b := editor("codex")
	reads(b, "B reads")
	require.Len(t, attached(), 2)
	programA, programB := attached()[0], attached()[1]
	assert.NotEqual(t, programA, programB, "another session is another program")

	// 3-4. Only the session that attached last reports; the other still reads.
	assert.NotContains(t, report(b, "B drafting"), replaced)
	assert.Contains(t, report(a, "A drafting"), replaced)
	reads(a, "A reads after B attached")

	// 5. The project server restarts on the same project and address. A call
	// while it is down is refused, so A must find the project again.
	stop()
	refused := call(a, "list_changes", "{}")
	require.NotNil(t, refused.Error, "a stopped server cannot answer: %s", refused.Result)
	restarted, _ := serveRestartableProject(t, state, workspace, record)

	// 6. A finds the project again without attaching, under its own program.
	reads(a, "A reads after the restart")
	assert.Len(t, attached(), 2, "binding again after a restart does not attach")
	assert.Equal(t, programA, lastRelayed(), "A's calls keep A's program")

	// 7. B still runs the Architect.
	assert.Contains(t, report(a, "A after restart"), replaced)
	assert.NotContains(t, report(b, "B after restart"), replaced)
	assert.Len(t, attached(), 2)

	// 8. The restarted server shows B's report, current or last, and client.
	team, err := restarted.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	at := slices.IndexFunc(team.Snapshot.Roles, func(role *genhighbay.TeamRoleState) bool { return role.Role == "guide" })
	require.NotEqual(t, -1, at)
	guide := team.Snapshot.Roles[at]
	headline := ""
	if guide.Progress != nil {
		headline = guide.Progress.Headline
	} else if last := team.ObservedWork[guide.Handle].LastReport; last != nil {
		headline = last.Headline
	}
	assert.Equal(t, "B after restart", headline)
	assert.Equal(t, new("codex"), guide.AttachedClient)

	// 9. A third editor attaching replaces B.
	c := editor("codex")
	reads(c, "C reads")
	require.Len(t, attached(), 3)
	assert.NotContains(t, report(c, "C drafting"), replaced)
	assert.Contains(t, report(b, "B after C attached"), replaced)
}

// serveRestartableProject serves state's project on its address with the real
// project server and control plane, as `highbay serve` does, and returns a
// function that stops it so a test can start the project again. Each server
// reads workspace's saved project state from disk, as a new process does.
func serveRestartableProject(
	t *testing.T, state *project.State, workspace string, wrap func(http.Handler) http.Handler,
) (*project.Server, func()) {
	t.Helper()
	loaded, err := project.Discover(filepath.Dir(state.Dir), workspace)
	require.NoError(t, err)
	management, err := project.NewServer(loaded, func() {}, fixtureTeamDependencies(loaded))
	require.NoError(t, err)
	cp, err := newControlPlaneFixture(fixtureProjectOptions(loaded, management))
	require.NoError(t, err)
	api := httptest.NewUnstartedServer(wrap(management.Handler(controlplane.NewHTTPHandler(cp, management.Authenticate))))
	require.NoError(t, api.Listener.Close())
	api.Listener, err = net.Listen("tcp", loaded.Address())
	require.NoError(t, err)
	api.Start()
	stop := sync.OnceFunc(func() {
		api.Close()
		assert.NoError(t, cp.Close())
	})
	t.Cleanup(stop)
	require.NoError(t, management.PublishRunning(os.Getpid(), "fixture"))
	return management, stop
}
