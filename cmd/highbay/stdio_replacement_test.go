// These tests follow coding sessions through `highbay stdio` across project
// server restarts: sessions that attach as the Architect, also across lost
// answers and a project replaced in their folder, and a Builder whose terminal
// stays open.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/server"
	genprojecthttp "github.com/goadesign/highbay/gen/http/project/server"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/project"
	mcpruntime "goa.design/goa-ai/runtime/mcp"
)

// Each attach_guide answer the replacement test's project server gives: sent;
// lost with the connection before the server receives the request; or, after
// the server saved the attach, a success answer that arrives unreadable.
const (
	answerAttach int32 = iota
	loseAttachBeforeSave
	loseAttachAfterSave
)

// TestStdioArchitectReplacementSurvivesAServerRestart checks that a session
// sends attach_guide at most once, unless the server refused it: also when its
// bind fails after the attach succeeded, and when the attach's answer is lost
// before or after the server saved it. After the server restarts, each
// session finds the project again under its own program, only the session
// that attached last can report progress, and reads keep working for the
// sessions it replaced.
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
	// failHandOver makes the next model settings hand-over fail, as a server
	// that stops between a session's attach and the rest of its bind does.
	var failHandOver atomic.Bool
	// loseAttach makes the next attach_guide lose its answer.
	var loseAttach atomic.Int32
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
			if r.URL.Path == genhighbayhttp.HandOverModelSettingsHighbayPath() && failHandOver.CompareAndSwap(true, false) {
				http.Error(w, "the project server is stopping", http.StatusServiceUnavailable)
				return
			}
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
				switch loseAttach.Swap(answerAttach) {
				case loseAttachBeforeSave:
					dropConnection(t, w)
					return
				case loseAttachAfterSave:
					next.ServeHTTP(httptest.NewRecorder(), r)
					w.Header().Set("Content-Type", "application/json")
					_, err := io.WriteString(w, `{"team":`)
					assert.NoError(t, err)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
	_, stop := serveRestartableProject(t, state, workspace, record)
	runtime := testProjectRuntime()
	runtime.preflight = func(bool) error { return nil }
	editors := &stdioEditors{t: t, runtime: runtime, workspace: workspace}
	editor, call, reads, report := editors.open, editors.call, editors.reads, editors.report
	const replaced = "Another session now runs this project's Architect"

	// 0. Z's first attach is lost before the server receives it, while the
	// project has no Architect. Z never attaches on a later call: its attach
	// may still arrive.
	z := editor("claude-code")
	loseAttach.Store(loseAttachBeforeSave)
	lost := call(z, "list_changes", "{}")
	require.NotNil(t, lost.Error, "Z's attach got no answer: %s", lost.Result)
	unregistered := call(z, "list_changes", "{}")
	require.NotNil(t, unregistered.Error, "Z cannot connect as an Architect nobody registered: %s", unregistered.Result)
	assert.Contains(t, unregistered.Error.Message, "no Architect registered")
	require.Len(t, attached(), 1, "Z does not attach again")

	// 1. A attaches, then the rest of its first bind fails.
	a := editor("claude-code")
	failHandOver.Store(true)
	unbound := call(a, "list_changes", "{}")
	require.NotNil(t, unbound.Error, "A's bind failed after it attached: %s", unbound.Result)
	require.Len(t, attached(), 2)

	// 2. B attaches while A has no connection.
	b := editor("codex")
	reads(b, "B reads")
	require.Len(t, attached(), 3)
	programA, programB := attached()[1], attached()[2]
	assert.NotEqual(t, programA, programB, "another session is another program")

	// A connects again as the project's guide, without attaching.
	reads(a, "A reads after its first bind failed")
	assert.Len(t, attached(), 3, "a bind that failed after attaching does not attach again")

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
	assert.Len(t, attached(), 3, "binding again after a restart does not attach")
	assert.Equal(t, programA, lastRelayed(), "A's calls keep A's program")

	// 7. B still runs the Architect.
	assert.Contains(t, report(a, "A after restart"), replaced)
	assert.NotContains(t, report(b, "B after restart"), replaced)
	assert.Len(t, attached(), 3)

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
	require.Len(t, attached(), 4)
	assert.NotContains(t, report(c, "C drafting"), replaced)
	assert.Contains(t, report(b, "B after C attached"), replaced)

	// 10. The server saves D's attach, but its answer is lost. D connects
	// again without attaching and, as nobody attached since, runs the
	// Architect. Then E attaches and D's next call does not take it back.
	d := editor("claude-code")
	loseAttach.Store(loseAttachAfterSave)
	lost = call(d, "list_changes", "{}")
	require.NotNil(t, lost.Error, "D's attach got no answer: %s", lost.Result)
	require.Len(t, attached(), 5)
	reads(d, "D reads after its lost answer")
	assert.NotContains(t, report(d, "D drafting"), replaced, "D's lost attach was saved")
	assert.Contains(t, report(c, "C after D attached"), replaced)
	e := editor("codex")
	reads(e, "E reads")
	require.Len(t, attached(), 6)
	reads(d, "D reads after E attached")
	assert.Contains(t, report(d, "D after E attached"), replaced)
	assert.NotContains(t, report(e, "E drafting"), replaced)

	// 11. F's attach is lost before the server receives it, while E runs the
	// Architect. F connects as the project's guide under its own program,
	// without attaching, and E keeps the Architect.
	f := editor("claude-code")
	loseAttach.Store(loseAttachBeforeSave)
	lost = call(f, "list_changes", "{}")
	require.NotNil(t, lost.Error, "F's attach got no answer: %s", lost.Result)
	reads(f, "F reads after its lost request")
	assert.Contains(t, report(f, "F drafting"), replaced)
	assert.NotContains(t, report(e, "E after F's lost attach"), replaced)
	assert.Len(t, attached(), 7, "neither D nor F attaches again")
}

// TestStdioWorkerKeepsItsSessionAcrossARestart checks that a Builder whose
// terminal stays open while its project server restarts on another build, as
// when an earlier server restarts on this build, keeps its stdio session: the
// session's next calls reach the new server with the Builder's saved
// credential, and the tool list it asks for next comes from the new server.
func TestStdioWorkerKeepsItsSessionAcrossARestart(t *testing.T) {
	isolateServeWorkspace(t)
	workspace, err := abspath.Eval(t.TempDir())
	require.NoError(t, err)
	state, err := fixtureProjectState(workspace)
	require.NoError(t, err)
	// mark prefixes each tool description a server returns with its build.
	mark := func(build string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/mcp" {
					next.ServeHTTP(w, r)
					return
				}
				recorder := httptest.NewRecorder()
				next.ServeHTTP(recorder, r)
				body := bytes.ReplaceAll(recorder.Body.Bytes(), []byte(`"description":"`), []byte(`"description":"`+build+`: `))
				for key, values := range recorder.Header() {
					w.Header()[key] = values
				}
				w.Header().Del("Content-Length")
				w.WriteHeader(recorder.Code)
				_, err := w.Write(body)
				assert.NoError(t, err)
			})
		}
	}
	earlier, stop := serveRestartableProject(t, state, workspace, mark("Earlier build"))
	builder := filepath.Join(workspace, ".highbay-build", "app")
	tester := filepath.Join(workspace, ".highbay-tests", "eval")
	for _, folder := range []string{builder, tester} {
		require.NoError(t, os.MkdirAll(folder, 0o755))
	}
	require.NoError(t, earlier.RegisterBuildRoles(t.Context(), controlplane.SliceBuilders{
		Builders:         []controlplane.BuilderWorkerSlot{{Folder: builder, ServiceKey: "shop"}},
		TestWriterFolder: tester,
	}))
	session, err := newStdioSession(testProjectRuntime(), builder, stdioProcess{}, io.Discard)
	require.NoError(t, err)
	id := 0
	send := func(method, params string) string {
		t.Helper()
		id++
		reply := runStdioFrames(t, session, stdioRequest(id, method, params, mcpruntime.ProtocolVersion))[strconv.Itoa(id)]
		require.Nil(t, reply.Error, "%s: %s", method, reply.Result)
		return string(reply.Result)
	}
	send("server/discover", "")
	assert.Contains(t, send("tools/list", ""), "Earlier build: ")

	stop()
	serveRestartableProject(t, state, workspace, mark("New build"))
	listed := send("tools/list", "")
	assert.Contains(t, listed, "New build: ")
	assert.NotContains(t, listed, "Earlier build: ")
	assert.Contains(t, send("resources/read", `"uri":"highbay://golden-path"`), "# Golden Path",
		"the new server accepts the Builder's saved credential")
}

// TestStdioGuideReconnectsOnlyToItsOwnProject checks that a guide session
// whose project server stopped starts its own project again, and that it
// refuses a project that replaced its own in the same folder before it
// initializes or starts that project.
func TestStdioGuideReconnectsOnlyToItsOwnProject(t *testing.T) {
	isolateServeWorkspace(t)
	workspace, err := abspath.Eval(t.TempDir())
	require.NoError(t, err)
	state, err := fixtureProjectState(workspace)
	require.NoError(t, err)
	unwrapped := func(next http.Handler) http.Handler { return next }
	_, stop := serveRestartableProject(t, state, workspace, unwrapped)
	runtime := testProjectRuntime()
	runtime.preflight = func(bool) error { return nil }
	// launches counts the project servers the session starts; installed
	// answers as the build at the installed path does.
	var launches int
	installed := unwrapped
	runtime.startTerminal = func(context.Context, *project.State) (string, error) {
		launches++
		_, stop = serveRestartableProject(t, state, workspace, installed)
		return "t-project", nil
	}
	runtime.waitTerminal = func(ctx context.Context, _ string) (bool, error) {
		<-ctx.Done()
		return false, nil
	}
	editors := &stdioEditors{t: t, runtime: runtime, workspace: workspace}
	a := editors.open("claude-code")
	editors.reads(a, "A reads")

	// A's project server stops. A's next call starts it again and reconnects.
	stop()
	editors.reads(a, "A reads after starting its project again")
	assert.Equal(t, 1, launches)

	// An update replaces A's project server with another build. A reconnects
	// to it, and starts nothing while it answers.
	stop()
	localBuild, err := project.BuildIdentity()
	require.NoError(t, err)
	installed = func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != genprojecthttp.IdentityProjectPath() {
				next.ServeHTTP(w, r)
				return
			}
			recorder := httptest.NewRecorder()
			next.ServeHTTP(recorder, r)
			body := bytes.Replace(recorder.Body.Bytes(), []byte(localBuild), []byte(strings.Repeat("d", 64)), 1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(recorder.Code)
			_, err := w.Write(body)
			assert.NoError(t, err)
		})
	}
	_, stop = serveRestartableProject(t, state, workspace, installed)
	_, err = reconnectStdioGuide(t.Context(), runtime, workspace, state.Record.ID, "claude-code", io.Discard)
	require.NoError(t, err, "A reconnects to its project's server on another build")
	assert.Equal(t, 1, launches, "A starts no server while its project's server answers")
	// The server stops, and the installed path now holds that build: A
	// starts it and reconnects to it.
	stop()
	_, err = reconnectStdioGuide(t.Context(), runtime, workspace, state.Record.ID, "claude-code", io.Discard)
	require.NoError(t, err, "A reconnects to the build it started")
	assert.Equal(t, 2, launches)

	// Another project replaces A's in the same folder while the server is
	// stopped: A neither initializes nor starts it.
	stop()
	recordFile := filepath.Join(state.Dir, "project.json")
	saved, err := os.ReadFile(recordFile)
	require.NoError(t, err)
	var record map[string]any
	require.NoError(t, json.Unmarshal(saved, &record))
	record["id"] = strings.Repeat("ab", 32)
	replacement, err := json.Marshal(record)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(recordFile, replacement, 0o600))
	refused := editors.call(a, "list_changes", "{}")
	require.NotNil(t, refused.Error, "A's project was replaced: %s", refused.Result)
	assert.Contains(t, refused.Error.Message, "was replaced")
	assert.Equal(t, 2, launches, "A starts no server for the replacement")
	unchanged, err := os.ReadFile(recordFile)
	require.NoError(t, err)
	assert.Equal(t, replacement, unchanged, "A does not initialize the replacement")
}

// stdioEditors opens coding sessions that run `highbay stdio` from an editor
// outside Herdr Core in workspace, and calls Highbay tools through them.
type stdioEditors struct {
	t         *testing.T
	runtime   projectRuntime
	workspace string
	// id numbers each MCP request.
	id int
}

// open starts a session whose MCP client reports itself as client.
func (e *stdioEditors) open(client string) *stdioSession {
	// The editor's ancestry contains no terminal process.
	lineage := stdioLineageInspector{selfPID: func() int { return 0 }}
	session, err := newStdioSessionWithLineage(e.runtime, e.workspace, stdioProcess{}, io.Discard, lineage)
	require.NoError(e.t, err)
	reply := runStdioFrames(e.t, session, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{`+
		`"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"`+client+`","version":"1"}}}`)["1"]
	require.Nil(e.t, reply.Error)
	return session
}

// call calls the Highbay tool name with arguments through session.
func (e *stdioEditors) call(session *stdioSession, name, arguments string) stdioReply {
	e.id++
	return runStdioFrames(e.t, session, stdioRequest(e.id+100, "tools/call",
		`"name":"`+name+`","arguments":`+arguments, mcpruntime.ProtocolVersion))[strconv.Itoa(e.id+100)]
}

// reads checks that session can list the project's changes.
func (e *stdioEditors) reads(session *stdioSession, step string) {
	e.t.Helper()
	reply := e.call(session, "list_changes", "{}")
	require.Nil(e.t, reply.Error, "%s: %s", step, reply.Result)
	assert.NotContains(e.t, string(reply.Result), `"isError":true`, step)
}

// report reports progress with headline through session and returns the
// reply's text: its error message or its result.
func (e *stdioEditors) report(session *stdioSession, headline string) string {
	reply := e.call(session, "report_progress", `{"stage":"designing","headline":"`+headline+`"}`)
	if reply.Error != nil {
		return reply.Error.Message
	}
	return string(reply.Result)
}

// dropConnection closes the connection of the request w answers without
// writing a response, as a server that stops mid-request does.
func dropConnection(t *testing.T, w http.ResponseWriter) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if assert.NoError(t, err) {
		assert.NoError(t, conn.Close())
	}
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
