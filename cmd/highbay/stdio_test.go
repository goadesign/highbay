package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mcpruntime "goa.design/goa-ai/runtime/mcp"
	"goa.design/goa/v3/jsonrpc"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genprojecthttp "github.com/goadesign/highbay/gen/http/project/server"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/project"
)

// stdioReply is one JSON-RPC response line read back from stdout.
type stdioReply struct {
	// ID is the request ID the response answers.
	ID json.RawMessage `json:"id"`
	// Result is the successful result.
	Result json.RawMessage `json:"result"`
	// Error is the failure, when there is one.
	Error *struct {
		// Code is the JSON-RPC error code.
		Code int `json:"code"`
		// Message explains the failure.
		Message string `json:"message"`
	} `json:"error"`
}

// runStdioFrames serves lines through a live session and indexes its replies.
func runStdioFrames(t *testing.T, session *stdioSession, lines ...string) map[string]stdioReply {
	t.Helper()
	replies := make(map[string]stdioReply)
	for _, line := range exchangeStdioFrames(t, session, lines...) {
		var reply stdioReply
		require.NoError(t, json.Unmarshal([]byte(line), &reply))
		replies[string(reply.ID)] = reply
	}
	return replies
}

// exchangeStdioFrames leaves input open until each request has a reply.
// Notifications require no reply and progress may arrive before a reply.
func exchangeStdioFrames(t *testing.T, session *stdioSession, lines ...string) []string {
	t.Helper()
	pending := 0
	for _, line := range lines {
		var request jsonrpc.RawRequest
		require.NoError(t, request.UnmarshalJSON([]byte(line)))
		if request.HasID {
			pending++
		}
	}
	connection, done := openStdioTestConnection(t, session)
	_, err := io.WriteString(connection, strings.Join(lines, "\n")+"\n")
	require.NoError(t, err)
	reader := bufio.NewReader(connection)
	result := make([]string, 0, pending)
	for pending > 0 {
		line, err := reader.ReadString('\n')
		require.NoError(t, err)
		var frame stdioReply
		require.NoError(t, json.Unmarshal([]byte(line), &frame))
		if len(frame.ID) > 0 {
			pending--
		}
		result = append(result, line)
	}
	closeStdioTestConnection(t, connection, done)
	return result
}

// openStdioTestConnection connects the relay to a client that reads and
// writes concurrently. It uses the test's deadline so the client can wait
// for the server's normal assignment timeout.
func openStdioTestConnection(t *testing.T, session *stdioSession) (net.Conn, <-chan error) {
	t.Helper()
	server, client := net.Pipe()
	t.Cleanup(func() {
		assert.NoError(t, client.Close())
		assert.NoError(t, server.Close())
	})
	if deadline, ok := t.Deadline(); ok {
		require.NoError(t, client.SetDeadline(deadline))
	}
	done := make(chan error, 1)
	go func() {
		err := serveStdioLoop(t.Context(), server, server, session.dispatch)
		done <- errors.Join(err, server.Close())
	}()
	return client, done
}

// closeStdioTestConnection signals shutdown after the client has read its replies.
func closeStdioTestConnection(t *testing.T, client net.Conn, done <-chan error) {
	t.Helper()
	require.NoError(t, client.Close())
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the stdio test connection did not shut down")
	}
}

// toolNames lists the tool names of a tools/list result.
func toolNames(t *testing.T, result json.RawMessage) []string {
	t.Helper()
	var list struct {
		// Tools is the catalog.
		Tools []struct {
			// Name is the tool's name.
			Name string `json:"name"`
		} `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(result, &list))
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// failingBind fails the test when a session binds: discovery must not.
func failingBind(t *testing.T) func(context.Context, string) (*stdioRelay, guideReconnect, error) {
	return func(context.Context, string) (*stdioRelay, guideReconnect, error) {
		t.Error("discovery bound the session")
		return nil, nil, io.ErrUnexpectedEOF
	}
}

func TestStdioDiscoveryCreatesNothing(t *testing.T) {
	configRoot := t.TempDir()
	dir := t.TempDir()
	session, err := newStdioSession(testProjectRuntimeAt(configRoot), dir, stdioProcess{terminal: "t42"}, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, controlplane.CallerGuide, session.role)
	session.bind = failingBind(t)

	replies := runStdioFrames(t, session,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"claude-code","version":"2"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"resources/list"}`,
	)
	require.Len(t, replies, 4)
	for id, reply := range replies {
		assert.Nil(t, reply.Error, id)
	}
	var initialize struct {
		// ProtocolVersion is the negotiated version.
		ProtocolVersion string `json:"protocolVersion"`
		// ServerInfo names the server.
		ServerInfo struct {
			// Name is the server's name.
			Name string `json:"name"`
		} `json:"serverInfo"`
	}
	require.NoError(t, json.Unmarshal(replies["1"].Result, &initialize))
	assert.Equal(t, "2025-11-25", initialize.ProtocolVersion)
	assert.Equal(t, "highbay", initialize.ServerInfo.Name)
	tools := toolNames(t, replies["3"].Result)
	for _, name := range []string{"propose_change", "revise_change", "init_project", "open_views", "update_draft", "get_build"} {
		assert.Contains(t, tools, name)
	}
	for _, name := range []string{"generate_code", "confirm_intent", "approve_merge", "report_tests_finished"} {
		assert.NotContains(t, tools, name)
	}
	assert.Contains(t, string(replies["4"].Result), "highbay://golden-path")
	assert.Equal(t, "claude", session.client)

	for _, folder := range []string{configRoot, dir} {
		entries, err := os.ReadDir(folder)
		require.NoError(t, err)
		assert.Empty(t, entries, "discovery wrote into %s", folder)
	}
}

func TestStdioSelectsRoleFromPhysicalWorkingFolder(t *testing.T) {
	projectDir := t.TempDir()
	repair := filepath.Join("cards", ".highbay-test-repair-0123456789abcdef0123456789abcdef", "module")
	cleanup := filepath.Join("cards", ".highbay-cleanup-0123456789abcdef0123456789abcdef", "module")
	for _, dir := range []string{
		".highbay-build/highbay/build-1/sub", ".highbay-tests/eval", ".highbay-skeptic",
		"nested/.highbay-build/x/.highbay-tests/y", repair, cleanup,
	} {
		require.NoError(t, os.MkdirAll(filepath.Join(projectDir, dir), 0o755))
	}
	alias := filepath.Join(t.TempDir(), "alias")
	require.NoError(t, os.Symlink(filepath.Join(projectDir, ".highbay-build", "highbay"), alias))

	cases := []struct {
		name, dir string
		role      controlplane.CallerKind
	}{
		{"project folder", projectDir, controlplane.CallerGuide},
		{"builder copy with a nested prefix", filepath.Join(projectDir, ".highbay-build", "highbay", "build-1", "sub"), controlplane.CallerBuilder},
		{"builder copy through a symlink", filepath.Join(alias, "build-1"), controlplane.CallerBuilder},
		{"test writer's eval module", filepath.Join(projectDir, ".highbay-tests", "eval"), controlplane.CallerTestWriter},
		{"skeptic isolated folder", filepath.Join(projectDir, ".highbay-skeptic"), controlplane.CallerSkeptic},
		{"test repair isolated module", filepath.Join(projectDir, repair), controlplane.CallerTestRepair},
		{"cleanup isolated module", filepath.Join(projectDir, cleanup), controlplane.CallerLegacyCleanup},
		{"innermost copy decides", filepath.Join(projectDir, "nested", ".highbay-build", "x", ".highbay-tests", "y"), controlplane.CallerTestWriter},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			session, err := newStdioSession(testProjectRuntimeAt(t.TempDir()), c.dir, stdioProcess{}, io.Discard)
			require.NoError(t, err)
			assert.Equal(t, c.role, session.role)
			assert.Equal(t, c.role == controlplane.CallerGuide, session.guideDiscovery != nil)
		})
	}
}

func TestStdioWorkerWithoutARunningProjectNeverBecomesAGuide(t *testing.T) {
	configRoot := t.TempDir()
	runtime := testProjectRuntimeAt(configRoot)
	workspace, err := abspath.Eval(t.TempDir())
	require.NoError(t, err)
	worker := filepath.Join(workspace, ".highbay-tests", "eval")
	require.NoError(t, os.MkdirAll(worker, 0o755))
	discover := `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`

	// No operator storage: the copy belongs to no project.
	session, err := newStdioSession(runtime, worker, stdioProcess{terminal: "t42"}, io.Discard)
	require.NoError(t, err)
	reply := runStdioFrames(t, session, discover)["7"]
	require.NotNil(t, reply.Error)
	assert.Contains(t, reply.Error.Message, "belongs to no Highbay project")
	entries, err := os.ReadDir(configRoot)
	require.NoError(t, err)
	assert.Empty(t, entries, "a worker bind created operator storage")

	// A project whose server is stopped: the worker is told to ask the user.
	root, err := runtime.operatorRoot(workspace)
	require.NoError(t, err)
	initializeTestProject(t, root, workspace)
	session, err = newStdioSession(runtime, worker, stdioProcess{terminal: "t42"}, io.Discard)
	require.NoError(t, err)
	reply = runStdioFrames(t, session, discover)["7"]
	require.NotNil(t, reply.Error)
	assert.Contains(t, reply.Error.Message, errStdioServerStopped.Error())
}

// initializeTestProject saves a project record for workspace under the
// operator root, as the first `highbay` start does, without starting a server.
func initializeTestProject(t *testing.T, root, workspace string) {
	t.Helper()
	state, err := project.Discover(root, workspace)
	require.NoError(t, err)
	lock, err := state.StartLock(context.Background())
	require.NoError(t, err)
	created, err := state.Initialize("uid:test")
	require.NoError(t, err)
	require.True(t, created)
	require.NoError(t, lock.Close())
}

func TestStdioRelaysCallsWithTheBoundCredential(t *testing.T) {
	var (
		mu       sync.Mutex
		received []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			// ID is the relayed request's ID.
			ID json.RawMessage `json:"id"`
			// Method is the relayed method.
			Method string `json:"method"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		mu.Lock()
		received = append(received, request.Method+" "+r.Header.Get("Authorization")+" "+r.Header.Get("MCP-Protocol-Version"))
		mu.Unlock()
		if r.Header.Get("Authorization") == "Bearer stale" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, err := io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(request.ID)+`,"result":{"method":"`+request.Method+`"}}`)
		assert.NoError(t, err)
	}))
	defer server.Close()

	session, err := newStdioSession(testProjectRuntimeAt(t.TempDir()), t.TempDir(), stdioProcess{}, io.Discard)
	require.NoError(t, err)
	var binds []string
	credentials := []string{"stale", "fresh"}
	session.bind = func(_ context.Context, client string) (*stdioRelay, guideReconnect, error) {
		binds = append(binds, client)
		credential := credentials[len(binds)-1]
		return &stdioRelay{endpoint: server.URL + "/mcp", credential: credential, http: server.Client()}, nil, nil
	}

	replies := runStdioFrames(t, session,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"codex-mcp-client","version":"1"}}}`,
	)
	assert.Nil(t, replies["1"].Error)
	replies = runStdioFrames(t, session,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_changes","arguments":{}}}`,
	)
	assert.JSONEq(t, `{"method":"tools/call"}`, string(replies["2"].Result))
	replies = runStdioFrames(t, session, `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	assert.JSONEq(t, `{"method":"tools/list"}`, string(replies["3"].Result))

	assert.Equal(t, []string{"codex", "codex"}, binds, "a refused credential binds once more")
	assert.Equal(t, []string{
		"tools/call Bearer stale 2025-11-25",
		"tools/call Bearer fresh 2025-11-25",
		"tools/list Bearer fresh 2025-11-25",
	}, received)
}

func TestStdioReportsABindFailureToTheAgent(t *testing.T) {
	session, err := newStdioSession(testProjectRuntimeAt(t.TempDir()), t.TempDir(), stdioProcess{}, io.Discard)
	require.NoError(t, err)
	session.bind = func(context.Context, string) (*stdioRelay, guideReconnect, error) {
		return nil, nil, errStdioServerStopped
	}
	reply := runStdioFrames(t, session, `{"jsonrpc":"2.0","id":"a","method":"resources/read","params":{"uri":"highbay://golden-path"}}`)[`"a"`]
	require.NotNil(t, reply.Error)
	assert.Equal(t, -32603, reply.Error.Code)
	assert.Equal(t, "highbay: "+errStdioServerStopped.Error(), reply.Error.Message)
	assert.Nil(t, session.currentRelay(), "a failed bind binds nothing")
}

func TestStdioCancelledRequestGetsNoReply(t *testing.T) {
	started := make(chan struct{})
	disconnected := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The server notices a closed connection only after reading the body.
		_, err := io.Copy(io.Discard, r.Body)
		assert.NoError(t, err)
		close(started)
		<-r.Context().Done()
		close(disconnected)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	session, err := newStdioSession(testProjectRuntimeAt(t.TempDir()), t.TempDir(), stdioProcess{}, io.Discard)
	require.NoError(t, err)
	session.bind = func(context.Context, string) (*stdioRelay, guideReconnect, error) {
		return &stdioRelay{endpoint: server.URL + "/mcp", credential: "c", http: server.Client()}, nil, nil
	}

	in, input := io.Pipe()
	defer func() { assert.NoError(t, input.Close()) }()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- serveStdioLoop(ctx, in, &out, session.dispatch) }()
	_, err = io.WriteString(input, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"wait_for_changes","arguments":{}}}`+"\n")
	require.NoError(t, err)
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the call never reached the server")
	}
	_, err = io.WriteString(input, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":9}}`+"\n")
	require.NoError(t, err)
	select {
	case <-disconnected:
	case <-time.After(5 * time.Second):
		t.Fatal("the cancellation notification did not disconnect the HTTP request")
	}
	require.NoError(t, input.Close())
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the cancelled call kept the loop running")
	}
	assert.Empty(t, out.String())
}

// TestStdioEOFDisconnectsWaitingTestWriter verifies shutdown when the agent
// closes its input while the relay is waiting on the project server.
func TestStdioEOFDisconnectsWaitingTestWriter(t *testing.T) {
	started := make(chan struct{})
	disconnected := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Contains(t, string(body), "get_test_writer_assignment")
		close(started)
		<-r.Context().Done()
		disconnected <- r.Context().Err()
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	session, err := newStdioSession(testProjectRuntimeAt(t.TempDir()), t.TempDir(), stdioProcess{}, io.Discard)
	require.NoError(t, err)
	session.bind = func(context.Context, string) (*stdioRelay, guideReconnect, error) {
		return &stdioRelay{endpoint: server.URL + "/mcp", credential: "c", http: server.Client()}, nil, nil
	}

	in, input := io.Pipe()
	defer func() { assert.NoError(t, input.Close()) }()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- serveStdioLoop(ctx, in, &out, session.dispatch) }()
	_, err = io.WriteString(input, stdioCall(1, "get_test_writer_assignment")+"\n")
	require.NoError(t, err)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the work read never reached the server")
	}

	require.NoError(t, input.Close())
	select {
	case err := <-disconnected:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("closing stdin left the Tester's HTTP request running")
	}
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("the relay did not exit after the Tester's request disconnected")
	}
	assert.Empty(t, out.String())
}

func TestStdioDiscoveryAnswersWhileTheFirstCallBinds(t *testing.T) {
	session, err := newStdioSession(testProjectRuntimeAt(t.TempDir()), t.TempDir(), stdioProcess{}, io.Discard)
	require.NoError(t, err)
	binding := make(chan struct{})
	release := make(chan struct{})
	session.bind = func(context.Context, string) (*stdioRelay, guideReconnect, error) {
		close(binding)
		<-release
		return nil, nil, errStdioServerStopped
	}
	in, input := io.Pipe()
	out := &stdioLockedWriter{w: &bytes.Buffer{}}
	done := make(chan error, 1)
	go func() { done <- serveStdioLoop(context.Background(), in, out, session.dispatch) }()
	_, err = io.WriteString(input, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_changes","arguments":{}}}`+"\n")
	require.NoError(t, err)
	<-binding
	_, err = io.WriteString(input, `{"jsonrpc":"2.0","id":2,"method":"ping"}`+"\n")
	require.NoError(t, err)
	assert.Eventually(t, func() bool { return strings.Contains(out.String(), `"id":2`) }, 10*time.Second, 10*time.Millisecond)
	close(release)
	require.NoError(t, input.Close())
	require.NoError(t, <-done)
}

// stdioLockedWriter lets a test read output while the loop writes it.
type stdioLockedWriter struct {
	// mu guards w.
	mu sync.Mutex
	// w receives the loop's output.
	w *bytes.Buffer
}

// Write appends p under the lock.
func (l *stdioLockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// String returns what was written so far.
func (l *stdioLockedWriter) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.String()
}

// startStdioProjectServer serves state's project on its own address with the
// real project server and control plane, as `highbay serve` does, and
// publishes its management credential.
func startStdioProjectServer(
	t *testing.T, state *project.State, wrappers ...func(http.Handler) http.Handler,
) *project.Server {
	t.Helper()
	management, err := project.NewServer(state, func() {}, fixtureTeamDependencies(state))
	require.NoError(t, err)
	cp, err := newControlPlaneFixture(fixtureProjectOptions(state, management))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })
	handler := management.Handler(controlplane.NewHTTPHandler(cp, management.Authenticate))
	for _, wrap := range wrappers {
		handler = wrap(handler)
	}
	api := httptest.NewUnstartedServer(handler)
	require.NoError(t, api.Listener.Close())
	api.Listener, err = net.Listen("tcp", state.Address())
	require.NoError(t, err)
	api.Start()
	t.Cleanup(api.Close)
	require.NoError(t, management.PublishRunning(os.Getpid(), "fixture"))
	return management
}

// stdioCall is a tools/call frame for name with the 2026-07-28 protocol
// version in _meta, as current clients send it.
func stdioCall(id int, name string) string {
	return stdioRequest(id, "tools/call", `"name":"`+name+`","arguments":{}`, mcpruntime.ProtocolVersion)
}

// stdioRead is a resources/read frame for uri with the 2026-07-28 protocol
// version in _meta, as current clients send it.
func stdioRead(id int, uri string) string {
	return stdioRequest(id, "resources/read", `"uri":"`+uri+`"`, mcpruntime.ProtocolVersion)
}

func TestStdioBindsToARealProjectServer(t *testing.T) {
	isolateServeWorkspace(t)
	workspace, err := abspath.Eval(t.TempDir())
	require.NoError(t, err)
	state, err := fixtureProjectState(workspace)
	require.NoError(t, err)
	// programs lists the program_id of each attach_guide the server receives,
	// and relayed the program header of each relayed MCP call.
	var programs, relayed []string
	var programsMu sync.Mutex
	attached := func() []string {
		programsMu.Lock()
		defer programsMu.Unlock()
		return slices.Clone(programs)
	}
	lastRelayed := func() string {
		programsMu.Lock()
		defer programsMu.Unlock()
		require.NotEmpty(t, relayed)
		return relayed[len(relayed)-1]
	}
	recordAttach := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/mcp" {
				programsMu.Lock()
				relayed = append(relayed, r.Header.Get(project.ProgramHeader))
				programsMu.Unlock()
			}
			if r.URL.Path == genprojecthttp.AttachGuideProjectPath() {
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				var payload struct {
					ProgramID string `json:"program_id"`
				}
				assert.NoError(t, json.Unmarshal(body, &payload))
				programsMu.Lock()
				programs = append(programs, payload.ProgramID)
				programsMu.Unlock()
				r.Body = io.NopCloser(bytes.NewReader(body))
			}
			next.ServeHTTP(w, r)
		})
	}
	management := startStdioProjectServer(t, state, recordAttach)
	runtime := testProjectRuntime()
	runtime.preflight = func(bool) error { return nil }
	// Both editors are outside Herdr Core. Their ancestry contains no terminal
	// process, even if the host uses a PID assigned by the Core fixture.
	editorLineage := stdioLineageInspector{selfPID: func() int { return 0 }}

	// The guide binds from its own folder, not the process's.
	cwd, err := os.Getwd()
	require.NoError(t, err)
	require.NotEqual(t, workspace, cwd)
	guide, err := newStdioSessionWithLineage(runtime, workspace, stdioProcess{}, io.Discard, editorLineage)
	require.NoError(t, err)
	reply := runStdioFrames(t, guide, stdioCall(1, "list_changes"))["1"]
	require.Nil(t, reply.Error, string(reply.Result))
	first := guide.currentRelay()
	require.NotNil(t, first)
	require.Len(t, attached(), 1)
	assert.Regexp(t, "^[0-9a-f]{32}$", attached()[0])
	assert.Equal(t, attached()[0], lastRelayed(), "the guide's calls carry the program it attached with")

	// The playbook resource is read under the same protocol version, which
	// requires the resource's URI in the name header.
	reply = runStdioFrames(t, guide, stdioRead(5, "highbay://golden-path"))["5"]
	require.Nil(t, reply.Error, string(reply.Result))
	assert.Contains(t, string(reply.Result), "# Golden Path")

	// A call that asks for progress is answered whether or not the server
	// has any to report: the relay accepts a stream and plain JSON alike.
	progress := strings.Replace(stdioCall(6, "list_changes"), `"_meta":{`, `"_meta":{"progressToken":"p-6",`, 1)
	reply = runStdioFrames(t, guide, progress)["6"]
	require.Nil(t, reply.Error, string(reply.Result))
	assert.Contains(t, string(reply.Result), "changes")

	// A rotated credential is refused once, then the guide connects again
	// with the new one.
	var guideHandle string
	reloaded, err := project.Discover(filepath.Dir(state.Dir), workspace)
	require.NoError(t, err)
	for handle, agent := range reloaded.Record.Agents {
		if agent.Role == "guide" {
			guideHandle = handle
		}
	}
	require.NotEmpty(t, guideHandle)
	require.NoError(t, os.WriteFile(state.AgentFile(guideHandle), []byte(strings.Repeat("ab", 32)), 0o600))
	reply = runStdioFrames(t, guide, stdioCall(2, "list_changes"))["2"]
	require.Nil(t, reply.Error, string(reply.Result))
	assert.Equal(t, strings.Repeat("ab", 32), guide.currentRelay().credential)
	// It does not attach again: only a session's first bind claims the
	// Architect, so a session another one replaced cannot take it back.
	require.Len(t, attached(), 1)
	assert.Equal(t, attached()[0], lastRelayed(), "the reconnected guide keeps the program it attached with")

	// Workers bind to the registered folder that holds them, in the project
	// folder's own copy and in a child project folder's copy.
	for _, builder := range []string{
		filepath.Join(workspace, ".highbay-build", "app"),
		filepath.Join(workspace, "shop", ".highbay-build", "app"),
	} {
		require.NoError(t, os.MkdirAll(filepath.Join(builder, "sub"), 0o755))
		require.NoError(t, management.RegisterBuildRoles(t.Context(), controlplane.SliceBuilders{
			Builders: []controlplane.BuilderWorkerSlot{{Folder: builder, ServiceKey: "shop"}},
		}))
		worker, err := newStdioSession(runtime, filepath.Join(builder, "sub"), stdioProcess{}, io.Discard)
		require.NoError(t, err)
		require.Equal(t, controlplane.CallerBuilder, worker.role)
		reply := runStdioFrames(t, worker, stdioRequest(3, "tools/list", "", mcpruntime.ProtocolVersion))["3"]
		require.Nil(t, reply.Error, string(reply.Result))
		assert.Contains(t, toolNames(t, reply.Result), "get_builder_assignment")
		assert.Empty(t, lastRelayed(), "a worker never attaches, so its calls carry no program")
	}

	// A test writer's copy left from an earlier build has no registered agent
	// on a builder-only build, and never becomes a guide.
	leftover := filepath.Join(workspace, "shop", ".highbay-tests", "eval")
	require.NoError(t, os.MkdirAll(leftover, 0o755))
	worker, err := newStdioSession(runtime, leftover, stdioProcess{}, io.Discard)
	require.NoError(t, err)
	reply = runStdioFrames(t, worker, stdioRequest(4, "tools/list", "", mcpruntime.ProtocolVersion))["4"]
	require.NotNil(t, reply.Error)
	assert.Contains(t, reply.Error.Message, "this project has no registered test_writer")
	assert.Nil(t, worker.currentRelay())

	// A second editor sees the management conflict instead of receiving the
	// credential of a running managed Architect.
	err = management.StartRole(t.Context(), &genhighbay.StartTeamRolePayload{Role: "guide", Choice: &genhighbay.RoleAgentChoice{Client: "codex", Program: "/fixture/codex"}})
	require.NoError(t, err)
	second, err := newStdioSessionWithLineage(runtime, workspace, stdioProcess{}, io.Discard, editorLineage)
	require.NoError(t, err)
	reply = runStdioFrames(t, second, stdioCall(7, "list_changes"))["7"]
	require.NotNil(t, reply.Error)
	assert.Contains(t, reply.Error.Message, "Continue with it in Project channel.")
	assert.Nil(t, second.currentRelay())
	require.Len(t, attached(), 2)
	assert.NotEqual(t, attached()[0], attached()[1], "another session is another program")
}

func TestStdioWorkerRootMatchesItsRegisteredWorktree(t *testing.T) {
	isolateServeWorkspace(t)
	repo, err := abspath.Eval(t.TempDir())
	require.NoError(t, err)
	workspace := filepath.Join(repo, ".highbay-build", "apps", "shop")
	registeredRoot := filepath.Join(workspace, ".highbay-build")
	registeredModule := filepath.Join(registeredRoot, "apps", "shop")
	otherRoot := filepath.Join(workspace, ".highbay-build-2")
	nestedRoot := filepath.Join(workspace, "scratch", ".highbay-build")
	siblingModule := filepath.Join(registeredRoot, "apps", "billing")
	for _, folder := range []string{registeredModule, otherRoot, nestedRoot, siblingModule} {
		require.NoError(t, os.MkdirAll(folder, 0o755))
	}
	state, err := fixtureProjectState(workspace)
	require.NoError(t, err)
	management := startStdioProjectServer(t, state)
	require.NoError(t, management.RegisterBuildRoles(t.Context(), controlplane.SliceBuilders{
		Builders: []controlplane.BuilderWorkerSlot{{Folder: registeredModule, ServiceKey: "shop"}},
	}))
	runtime := testProjectRuntime()
	discover := stdioRequest(1, "tools/list", "", mcpruntime.ProtocolVersion)

	t.Run("registered worktree root", func(t *testing.T) {
		session, err := newStdioSession(runtime, registeredRoot, stdioProcess{}, io.Discard)
		require.NoError(t, err)
		reply := runStdioFrames(t, session, discover)["1"]
		require.Nil(t, reply.Error)
		assert.Contains(t, toolNames(t, reply.Result), "get_builder_assignment")
	})

	for _, test := range []struct {
		name, folder string
	}{
		{"different worktree root", otherRoot},
		{"same name outside the registered worktree", nestedRoot},
		{"sibling module in the worktree", siblingModule},
		{"parent outside the registered worktree", workspace},
	} {
		t.Run(test.name, func(t *testing.T) {
			session, err := newStdioSession(runtime, test.folder, stdioProcess{}, io.Discard)
			require.NoError(t, err)
			reply := runStdioFrames(t, session, discover)["1"]
			require.NotNil(t, reply.Error)
			assert.Contains(t, reply.Error.Message, "work only in the folder your assignment names")
			assert.Nil(t, session.currentRelay())
		})
	}
}

func TestStdioParallelBuildersUseTheirOwnWorktreeRoot(t *testing.T) {
	isolateServeWorkspace(t)
	repo, err := abspath.Eval(t.TempDir())
	require.NoError(t, err)
	workspace := filepath.Join(repo, "apps", "shop")
	firstRoot := filepath.Join(workspace, ".highbay-build-1")
	secondRoot := filepath.Join(workspace, ".highbay-build-2")
	slots := []controlplane.BuilderWorkerSlot{
		{Slot: 1, Folder: filepath.Join(firstRoot, "apps", "shop"), ServiceKey: "orders"},
		{Slot: 2, Folder: filepath.Join(secondRoot, "apps", "shop"), ServiceKey: "payments"},
	}
	for _, slot := range slots {
		require.NoError(t, os.MkdirAll(slot.Folder, 0o755))
	}
	state, err := fixtureProjectState(workspace)
	require.NoError(t, err)
	management := startStdioProjectServer(t, state)
	require.NoError(t, management.RegisterBuildRoles(t.Context(), controlplane.SliceBuilders{Builders: slots}))
	registry, err := project.Discover(filepath.Dir(state.Dir), workspace)
	require.NoError(t, err)
	runtime := testProjectRuntime()

	for _, test := range []struct {
		folder, service string
	}{
		{firstRoot, "orders"},
		{secondRoot, "payments"},
		{filepath.Join(secondRoot, "apps"), "payments"},
	} {
		t.Run(filepath.Base(test.folder), func(t *testing.T) {
			session, err := newStdioSession(runtime, test.folder, stdioProcess{}, io.Discard)
			require.NoError(t, err)
			reply := runStdioFrames(t, session, stdioRequest(1, "tools/list", "", mcpruntime.ProtocolVersion))["1"]
			require.Nil(t, reply.Error, string(reply.Result))
			assert.Contains(t, toolNames(t, reply.Result), "get_builder_assignment")
			relay := session.currentRelay()
			require.NotNil(t, relay)
			request := httptest.NewRequest(http.MethodPost, "/mcp", nil)
			request.Header.Set("Authorization", "Bearer "+relay.credential)
			principal, err := management.Authenticate(request)
			require.NoError(t, err)
			assert.Equal(t, test.service, registry.Record.Agents[principal.CallerID].ServiceKey)
		})
	}
}

func TestStdioWorkersDiscoverAndUseTheRunningServerAcrossBuilds(t *testing.T) {
	isolateServeWorkspace(t)
	workspace, err := abspath.Eval(t.TempDir())
	require.NoError(t, err)
	state, err := fixtureProjectState(workspace)
	require.NoError(t, err)
	localBuild, err := project.BuildIdentity()
	require.NoError(t, err)
	runningBuild := strings.Repeat("a", 64)
	require.NotEqual(t, localBuild, runningBuild)
	projectID := state.Record.ID
	var wrongProject atomic.Bool

	// Keep the real management and MCP authentication. Mark the generated
	// replies so local discovery cannot pass as discovery from this server.
	management := startStdioProjectServer(t, state, func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, r)
			body := recorder.Body.Bytes()
			if recorder.Code == http.StatusOK {
				switch r.URL.Path {
				case genprojecthttp.IdentityProjectPath():
					body = bytes.Replace(body, []byte(localBuild), []byte(runningBuild), 1)
					if wrongProject.Load() {
						body = bytes.Replace(body, []byte(projectID), []byte("different-project"), 1)
					}
				case "/mcp":
					body = bytes.ReplaceAll(body, []byte(`"name":"highbay"`), []byte(`"name":"running-highbay"`))
					body = bytes.ReplaceAll(body, []byte(`"description":"`), []byte(`"description":"Running Highbay: `))
				}
			}
			for key, values := range recorder.Header() {
				w.Header()[key] = values
			}
			w.Header().Del("Content-Length")
			w.WriteHeader(recorder.Code)
			_, err := w.Write(body)
			assert.NoError(t, err)
		})
	})
	identity, err := confirmProject(t.Context(), state, projectClient(state))
	require.NoError(t, err)
	require.Equal(t, runningBuild, identity.Build)
	builder := filepath.Join(workspace, ".highbay-build", "app")
	tester := filepath.Join(workspace, ".highbay-tests", "eval")
	for _, folder := range []string{builder, tester} {
		require.NoError(t, os.MkdirAll(folder, 0o755))
	}
	require.NoError(t, management.RegisterBuildRoles(t.Context(), controlplane.SliceBuilders{
		Builders:         []controlplane.BuilderWorkerSlot{{Folder: builder, ServiceKey: "shop"}},
		TestWriterFolder: tester,
	}))

	legacyHandshake := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"codex","version":"1"}}}`
	runtime := testProjectRuntime()
	for _, worker := range []struct {
		name, folder, assignment, denied string
	}{
		{"builder", builder, "get_builder_assignment", "get_test_writer_assignment"},
		{"tester", tester, "get_test_writer_assignment", "get_builder_assignment"},
	} {
		for _, protocol := range []struct {
			version, handshake string
		}{
			{mcpruntime.LegacyProtocolVersion, legacyHandshake},
			{mcpruntime.ProtocolVersion, stdioRequest(1, "server/discover", "", mcpruntime.ProtocolVersion)},
		} {
			t.Run(worker.name+"/"+protocol.version, func(t *testing.T) {
				session, err := newStdioSession(runtime, worker.folder, stdioProcess{}, io.Discard)
				require.NoError(t, err)
				handshake := runStdioFrames(t, session, protocol.handshake)["1"]
				require.Nil(t, handshake.Error, string(handshake.Result))
				assert.Contains(t, string(handshake.Result), "running-highbay")
				assert.Contains(t, string(handshake.Result), protocol.version)

				requests := []string{
					stdioRequest(2, "tools/list", "", protocol.version),
					stdioRequest(3, "resources/list", "", protocol.version),
					stdioRequest(5, "resources/read", `"uri":"highbay://golden-path"`, protocol.version),
					stdioRequest(6, "tools/call", `"name":"`+worker.denied+`","arguments":{}`, protocol.version),
				}
				const answer = "Use the existing test plan."
				var questionID string
				if worker.name == "tester" {
					questionID = answerStdioTesterQuestion(t, management, state.Record.Owner, answer)
					requests = append(requests, stdioRequest(4, "tools/call",
						`"name":"`+worker.assignment+`","arguments":{}`, protocol.version))
				}
				results := runStdioFrames(t, session, requests...)
				for _, id := range []string{"2", "3", "5"} {
					require.Nil(t, results[id].Error, id)
				}
				tools := toolNames(t, results["2"].Result)
				assert.Contains(t, string(results["2"].Result), "Running Highbay: ")
				assert.Contains(t, tools, worker.assignment)
				assert.NotContains(t, tools, worker.denied)
				assert.Contains(t, string(results["3"].Result), "Running Highbay: ")
				assert.Contains(t, string(results["3"].Result), "highbay://golden-path")
				if worker.name == "tester" {
					require.Nil(t, results["4"].Error)
					assert.Contains(t, string(results["4"].Result), `"state":"no_work"`)
					assert.Contains(t, string(results["4"].Result), questionID)
					assert.Contains(t, string(results["4"].Result), answer)
				}
				assert.Contains(t, string(results["5"].Result), "# Golden Path")
				assert.Contains(t, string(results["6"].Result), `"isError":true`)
				assert.Contains(t, string(results["6"].Result), "may not call "+worker.denied)
			})
		}
	}

	unregistered := filepath.Join(workspace, "shop", ".highbay-build-2", "app")
	require.NoError(t, os.MkdirAll(unregistered, 0o755))
	session, err := newStdioSession(runtime, unregistered, stdioProcess{}, io.Discard)
	require.NoError(t, err)
	reply := runStdioFrames(t, session, legacyHandshake)["1"]
	require.NotNil(t, reply.Error)
	assert.Contains(t, reply.Error.Message, "belongs to no Highbay project")
	assert.Nil(t, session.currentRelay())

	wrongProject.Store(true)
	session, err = newStdioSession(runtime, builder, stdioProcess{}, io.Discard)
	require.NoError(t, err)
	reply = runStdioFrames(t, session, legacyHandshake)["1"]
	require.NotNil(t, reply.Error)
	assert.Contains(t, reply.Error.Message, errWrongProject.Error())
	assert.Nil(t, session.currentRelay())
}

// answerStdioTesterQuestion saves a reply for the registered Tester. The
// pending answer makes an idle work read return through the normal relay
// without waiting for the assignment deadline.
func answerStdioTesterQuestion(t *testing.T, server *project.Server, owner, answer string) string {
	t.Helper()
	ctx := t.Context()
	team, err := server.ReadTeam(ctx)
	require.NoError(t, err)
	at := slices.IndexFunc(team.Roles, func(role *genhighbay.TeamRoleState) bool {
		return role.Role == "test_writer"
	})
	require.GreaterOrEqual(t, at, 0, "the fixture must register a Tester")
	tester := team.Roles[at]
	subject := &genhighbay.PersonQuestionSubject{
		Subject: genhighbay.NewQuestionSubjectProject(&genhighbay.ProjectSubject{}),
	}
	question, err := server.AskPersonQuestion(ctx, tester.Role, tester.Handle,
		"Which test plan should I use?", "", subject)
	require.NoError(t, err)
	user := controlplane.WithPrincipal(ctx, controlplane.Principal{
		ID: owner, CallerID: owner, Kind: controlplane.CallerUser,
	})
	_, err = server.SendMessage(user, &genhighbay.SendTeamMessagePayload{
		To: tester.Role, Text: answer, ReplyTo: &question.Message.Seq,
	}, nil)
	require.NoError(t, err)
	return question.QuestionID
}

// stdioRequest adds the per-request metadata only for the modern MCP wire protocol.
func stdioRequest(id int, method, params, version string) string {
	if version == mcpruntime.ProtocolVersion {
		if params != "" {
			params += ","
		}
		params += `"_meta":{"io.modelcontextprotocol/protocolVersion":"` + version +
			`","io.modelcontextprotocol/clientCapabilities":{}}`
	}
	return `{"jsonrpc":"2.0","id":` + strconv.Itoa(id) + `,"method":"` + method + `","params":{` + params + `}}`
}

func TestStdioRequestHeadersNameTheFrameTarget(t *testing.T) {
	modern := `"_meta":{"io.modelcontextprotocol/protocolVersion":"` + mcpruntime.ProtocolVersion + `"}`
	tests := []struct {
		// name describes the frame.
		name string
		// method and params form the frame the client sent.
		method, params string
		// wantVersion is the protocol version header.
		wantVersion string
		// wantName is the Mcp-Name header values, nil when the header is absent.
		wantName []string
	}{
		{"tool call", "tools/call", `{"name":"get_change",` + modern + `}`, mcpruntime.ProtocolVersion, []string{"get_change"}},
		{"resource read", "resources/read", `{"uri":"highbay://golden-path",` + modern + `}`, mcpruntime.ProtocolVersion, []string{"highbay://golden-path"}},
		{"prompt", "prompts/get", `{"name":"p",` + modern + `}`, mcpruntime.ProtocolVersion, []string{"p"}},
		{"task", "tasks/get", `{"taskId":"t-1",` + modern + `}`, mcpruntime.ProtocolVersion, []string{"t-1"}},
		{"encoded name", "resources/read", `{"uri":"highbay://é",` + modern + `}`, mcpruntime.ProtocolVersion, []string{"=?base64?aGlnaGJheTovL8Op?="}},
		{"field in another case", "resources/read", `{"URI":"highbay://golden-path","_META":{"io.modelcontextprotocol/protocolVersion":"` +
			mcpruntime.ProtocolVersion + `"}}`, mcpruntime.ProtocolVersion, []string{"highbay://golden-path"}},
		{"target not a string", "resources/read", `{"uri":7,` + modern + `}`, mcpruntime.ProtocolVersion, nil},
		{"no target", "tools/list", `{"name":"ignored",` + modern + `}`, mcpruntime.ProtocolVersion, nil},
		{"legacy frame", "resources/read", `{"uri":"highbay://golden-path"}`, mcpruntime.LegacyProtocolVersion, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload := []byte(`{"jsonrpc":"2.0","id":1,"method":"` + tt.method + `","params":` + tt.params + `}`)
			var raw jsonrpc.RawRequest
			require.NoError(t, raw.UnmarshalJSON(payload))
			req, err := newStdioMCPRequest(t.Context(), "http://127.0.0.1:1/mcp", payload, &raw)
			require.NoError(t, err)
			assert.Equal(t, tt.wantVersion, req.Header.Get("MCP-Protocol-Version"))
			assert.Equal(t, tt.wantName, req.Header.Values("Mcp-Name"))
			if tt.wantVersion == mcpruntime.ProtocolVersion {
				assert.Equal(t, tt.method, req.Header.Get("Mcp-Method"))
			}
		})
	}
}

// TestStdioForwardsProgressAheadOfTheResponse relays a call whose client
// asked for progress to a server that answers with an event stream. The
// server sends its response only after the client has read the first
// notification from the relay's output, so the test proves each notification
// is passed on as it arrives. The keep-alive comment is dropped and the
// response follows the notifications. A call without a progress token asks
// for plain JSON. A stream that ends without a response, or whose response
// is cut off before its blank line, is an error.
func TestStdioForwardsProgressAheadOfTheResponse(t *testing.T) {
	const (
		first  = `{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"p","progress":0,"total":8,"message":"Resolving the service's Go modules"}}`
		second = `{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"p","progress":1,"total":8,"message":"Generating the service's code"}}`
	)
	var accepts []string
	var mu sync.Mutex
	seen := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		accepts = append(accepts, r.Header.Get("Accept"))
		mu.Unlock()
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			_, err = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"plain":true}}`)
			assert.NoError(t, err)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		write := func(event string) {
			_, err := io.WriteString(w, event)
			assert.NoError(t, err)
			w.(http.Flusher).Flush()
		}
		write(":\n\n")
		write("event: message\ndata: " + first + "\n\n")
		switch {
		case bytes.Contains(body, []byte(`"lost"`)):
		case bytes.Contains(body, []byte(`"cut_off"`)):
			write("data: {\"jsonrpc\":\"2.0\",\"id\":4,\"result\":{\"streamed\":true}}\n")
		default:
			// The response waits until the client has the first notification.
			select {
			case <-seen:
			case <-time.After(10 * time.Second):
				assert.Fail(t, "the first notification did not reach the client before the response")
			}
			// One event may spread its data over lines; a line break between
			// two members is JSON whitespace.
			half := strings.Index(second, `"params"`)
			write("data: " + second[:half] + "\ndata: " + second[half:] + "\r\n\r\n")
			write("data: not a message\n\n")
			write("data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"streamed\":true}}\n\n")
			// The relay has its response; a connection that then stays open
			// until the client leaves, or fails, changes nothing for the call.
			<-r.Context().Done()
		}
	}))
	defer server.Close()
	session, err := newStdioSession(testProjectRuntimeAt(t.TempDir()), t.TempDir(), stdioProcess{}, io.Discard)
	require.NoError(t, err)
	session.bind = func(context.Context, string) (*stdioRelay, guideReconnect, error) {
		return &stdioRelay{endpoint: server.URL + "/mcp", credential: "c", http: &http.Client{}}, nil, nil
	}
	// The client reads the relay's output line by line while the call runs.
	connection, done := openStdioTestConnection(t, session)
	require.NoError(t, connection.SetDeadline(time.Now().Add(20*time.Second)))
	frame := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"init_project","arguments":{},"_meta":{"progressToken":"p"}}}`
	_, err = io.WriteString(connection, frame+"\n")
	require.NoError(t, err)
	reader := bufio.NewReader(connection)
	line, err := reader.ReadString('\n')
	require.NoError(t, err)
	assert.JSONEq(t, first, line)
	close(seen)
	for _, want := range []string{second, `{"jsonrpc":"2.0","id":1,"result":{"streamed":true}}`} {
		line, err := reader.ReadString('\n')
		require.NoError(t, err)
		assert.JSONEq(t, want, line)
	}
	closeStdioTestConnection(t, connection, done)

	got := exchangeStdioFrames(t, session, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_changes","arguments":{},"_meta":{"progressToken":null}}}`)
	require.Len(t, got, 1)
	assert.JSONEq(t, `{"jsonrpc":"2.0","id":2,"result":{"plain":true}}`, got[0])

	for id, name := range map[int]string{3: "lost", 4: "cut_off"} {
		got = exchangeStdioFrames(t, session, `{"jsonrpc":"2.0","id":`+strconv.Itoa(id)+`,"method":"tools/call","params":{"name":"`+name+`","arguments":{},"_meta":{"progressToken":"p"}}}`)
		require.Len(t, got, 2, "%s: the notification arrived before the stream ended", name)
		var failed stdioReply
		require.NoError(t, json.Unmarshal([]byte(got[1]), &failed))
		require.NotNil(t, failed.Error, name)
		assert.Contains(t, failed.Error.Message, "event stream ended without a response", name)
	}

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, "application/json, text/event-stream", accepts[0])
	assert.Equal(t, "application/json", accepts[1])
	assert.Len(t, accepts, 4)
}

func TestStdioRetriesOnlyRequestsTheServerNeverRan(t *testing.T) {
	var calls int
	var mu sync.Mutex
	dropped := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		// The server received the call, then the connection ends without a reply.
		conn, _, err := w.(http.Hijacker).Hijack()
		if assert.NoError(t, err) {
			assert.NoError(t, conn.Close())
		}
	}))
	defer dropped.Close()
	answering := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
		assert.NoError(t, err)
	}))
	defer answering.Close()
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	refused := "http://" + closed.Addr().String() + "/mcp"
	require.NoError(t, closed.Close())

	cases := []struct {
		name      string
		endpoints []string
		binds     int
		wantError bool
	}{
		{name: "refused connection binds again", endpoints: []string{refused, answering.URL + "/mcp"}, binds: 2},
		{name: "dropped call is not sent again", endpoints: []string{dropped.URL + "/mcp", answering.URL + "/mcp"}, binds: 1, wantError: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			session, err := newStdioSession(testProjectRuntimeAt(t.TempDir()), t.TempDir(), stdioProcess{}, io.Discard)
			require.NoError(t, err)
			binds := 0
			session.bind = func(context.Context, string) (*stdioRelay, guideReconnect, error) {
				binds++
				return &stdioRelay{endpoint: c.endpoints[binds-1], credential: "c", http: &http.Client{}}, nil, nil
			}
			reply := runStdioFrames(t, session, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"verify_change","arguments":{}}}`)["1"]
			assert.Equal(t, c.binds, binds)
			assert.Equal(t, c.wantError, reply.Error != nil)
		})
	}
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, calls, "the dropped call reached the server once")
}

// TestStdioGuideBindErrorsRetryTheTool binds a guide to a real project server
// whose published management credential no longer matches, so the first tool
// call fails inside the bind. The agent sees the shared management error,
// which names calling again, never typing highbay.
func TestStdioGuideBindErrorsRetryTheTool(t *testing.T) {
	isolateServeWorkspace(t)
	workspace, err := abspath.Eval(t.TempDir())
	require.NoError(t, err)
	state, err := fixtureProjectState(workspace)
	require.NoError(t, err)
	startStdioProjectServer(t, state)
	require.NoError(t, state.SaveRunning(project.Running{PID: os.Getpid(), Terminal: "", ManagementCredential: strings.Repeat("b", 64)}))
	runtime := testProjectRuntime()
	runtime.preflight = func(bool) error { return nil }

	guide, err := newStdioSession(runtime, workspace, stdioProcess{}, io.Discard)
	require.NoError(t, err)
	reply := runStdioFrames(t, guide, stdioCall(1, "list_changes"))["1"]
	require.NotNil(t, reply.Error)
	assert.Contains(t, reply.Error.Message, "try again")
	assert.NotContains(t, strings.ToLower(reply.Error.Message), "run highbay")
	assert.NotContains(t, reply.Error.Message, strings.Repeat("b", 64))
	assert.Nil(t, guide.currentRelay())
}

// TestParseProcessTable checks the PID, parent, and command fields used
// by the stdio attachment check.
func TestParseProcessTable(t *testing.T) {
	t.Parallel()
	table, err := parseProcessTable([]byte(
		"  100     1 claude --dangerously-skip-permissions\n" +
			"  101   100 /Users/x/bin/highbay stdio\n"))
	require.NoError(t, err)
	assert.Equal(t, processInfo{PPID: 1, Args: "claude --dangerously-skip-permissions"}, table[100])
	assert.Equal(t, processInfo{PPID: 100, Args: "/Users/x/bin/highbay stdio"}, table[101])

	// One unparseable process line fails the whole table: the caller treats
	// the tree as unknown instead of judging from a partial snapshot.
	_, err = parseProcessTable([]byte("  100     no-parent claude\n"))
	assert.Error(t, err)
}

func TestStdioLineageInspectorAttachPayload(t *testing.T) {
	t.Run("direct CLI session keeps HcTerminalID and AncestorPids", func(t *testing.T) {
		tree := map[int]struct {
			ppid int
			args string
		}{
			900: {800, "/opt/highbay/bin/highbay stdio"},
			800: {700, "node /usr/local/bin/claude"},
			700: {1, "-zsh"},
		}
		inspector := stdioLineageInspector{
			selfPID:  func() int { return 900 },
			selfPPID: func() int { return 800 },
			processTable: func(context.Context) (map[int]processInfo, error) {
				table := make(map[int]processInfo, len(tree))
				for pid, entry := range tree {
					table[pid] = processInfo{PPID: entry.ppid, Args: entry.args}
				}
				return table, nil
			},
		}

		payload := inspector.attachPayload(t.Context(), "t-herdr", "claude", attachingProgram)
		require.NotNil(t, payload.HcTerminalID)
		assert.Equal(t, "t-herdr", *payload.HcTerminalID)
		require.NotNil(t, payload.Client)
		assert.Equal(t, "claude", *payload.Client)
		assert.Equal(t, []int{900, 800, 700}, payload.AncestorPids)
		assert.Equal(t, attachingProgram, payload.ProgramID)
	})

	t.Run("shared codex app-server omits HcTerminalID and AncestorPids to stay external", func(t *testing.T) {
		tree := map[int]struct {
			ppid int
			args string
		}{
			73900: {73230, "/opt/highbay/bin/highbay stdio"},
			73230: {2239, "/Users/dev/.codex/bin/codex app-server --listen unix:// --managed-daemon"},
			2239:  {1, "/Users/dev/.codex/bin/codex app-server daemon pid-update-loop"},
		}
		inspector := stdioLineageInspector{
			selfPID:  func() int { return 73900 },
			selfPPID: func() int { return 73230 },
			processTable: func(context.Context) (map[int]processInfo, error) {
				table := make(map[int]processInfo, len(tree))
				for pid, entry := range tree {
					table[pid] = processInfo{PPID: entry.ppid, Args: entry.args}
				}
				return table, nil
			},
		}

		payload := inspector.attachPayload(t.Context(), "t-stale-daemon-launch", "codex", attachingProgram)
		assert.Nil(t, payload.HcTerminalID, "daemon's launch HC_TERMINAL_ID must be dropped")
		assert.Nil(t, payload.AncestorPids, "daemon's launch ancestors must be dropped")
		require.NotNil(t, payload.Client)
		assert.Equal(t, "codex", *payload.Client)
		assert.Equal(t, attachingProgram, payload.ProgramID, "the daemon's session still names its program")
	})
}

// TestStdioAttachedGuideReconnectsWithoutAttaching covers a guide session
// whose terminal turns out to be the managed Architect's only after it
// attached, for example when the launch took longer to save than the session
// waited. After the server refuses its credential and a reconnect fails, the
// session reconnects as the guide it attached as, with its program_id. It
// neither attaches again, which would take the Architect back from a session
// that attached since, nor binds as the managed guide, which would drop the
// program_id the server tells its reports apart by.
func TestStdioAttachedGuideReconnectsWithoutAttaching(t *testing.T) {
	var refuse atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if refuse.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, err := io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
		assert.NoError(t, err)
	}))
	defer server.Close()
	session, err := newStdioSession(testProjectRuntimeAt(t.TempDir()), t.TempDir(), stdioProcess{}, io.Discard)
	require.NoError(t, err)
	var managedNow atomic.Bool
	var attaches, reconnects, managedBinds atomic.Int32
	session.checkManagedGuide = func(context.Context) bool { return managedNow.Load() }
	session.bindManaged = func(context.Context) (*stdioRelay, error) {
		managedBinds.Add(1)
		return &stdioRelay{endpoint: server.URL + "/mcp", credential: "c", http: server.Client()}, nil
	}
	reconnect := func(context.Context) (*stdioRelay, error) {
		if reconnects.Add(1) == 1 {
			return nil, errors.New("the project server is restarting")
		}
		return &stdioRelay{endpoint: server.URL + "/mcp", credential: "c", program: "p", http: server.Client()}, nil
	}
	session.bind = func(context.Context, string) (*stdioRelay, guideReconnect, error) {
		attaches.Add(1)
		return &stdioRelay{endpoint: server.URL + "/mcp", credential: "c", program: "p", http: server.Client()}, reconnect, nil
	}

	reply := runStdioFrames(t, session, stdioCall(1, "list_changes"))["1"]
	require.Nil(t, reply.Error, string(reply.Result))
	managedNow.Store(true)
	refuse.Store(true)
	reply = runStdioFrames(t, session, stdioCall(1, "list_changes"))["1"]
	require.NotNil(t, reply.Error, "the reconnect failed while the server restarted")
	refuse.Store(false)
	reply = runStdioFrames(t, session, stdioCall(1, "list_changes"))["1"]
	require.Nil(t, reply.Error, string(reply.Result))
	assert.Equal(t, int32(1), attaches.Load(), "a session attaches once")
	assert.Equal(t, int32(2), reconnects.Load())
	assert.Zero(t, managedBinds.Load(), "a session that attached never binds as the managed guide")
	assert.Equal(t, "p", session.currentRelay().program)
}

func TestStdioManagedGuideRelaysAcrossBuildsWhileInteractiveKeepsBuildCheck(t *testing.T) {
	isolateServeWorkspace(t)
	workspace, err := abspath.Eval(t.TempDir())
	require.NoError(t, err)
	subdir := filepath.Join(workspace, "nested")
	require.NoError(t, os.MkdirAll(subdir, 0o755))
	state, err := fixtureProjectState(workspace)
	require.NoError(t, err)
	localBuild, err := project.BuildIdentity()
	require.NoError(t, err)
	runningBuild := strings.Repeat("c", 64)
	require.NotEqual(t, localBuild, runningBuild)

	// Mark the running server as another Highbay build and tag its MCP catalog
	// so offline local discovery cannot pass as discovery from this server.
	var relayedProgram, relayedTerminal atomic.Value
	management := startStdioProjectServer(t, state, func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/mcp" {
				relayedProgram.Store(r.Header.Get(project.ProgramHeader))
				relayedTerminal.Store(r.Header.Get(project.ManagedTerminalHeader))
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, r)
			body := recorder.Body.Bytes()
			if recorder.Code == http.StatusOK {
				switch r.URL.Path {
				case genprojecthttp.IdentityProjectPath():
					body = bytes.Replace(body, []byte(localBuild), []byte(runningBuild), 1)
				case "/mcp":
					body = bytes.ReplaceAll(body, []byte(`"name":"highbay"`), []byte(`"name":"running-highbay"`))
					body = bytes.ReplaceAll(body, []byte(`"description":"`), []byte(`"description":"Running Highbay: `))
				}
			}
			for key, values := range recorder.Header() {
				w.Header()[key] = values
			}
			w.Header().Del("Content-Length")
			w.WriteHeader(recorder.Code)
			_, writeErr := w.Write(body)
			assert.NoError(t, writeErr)
		})
	})

	runtime := testProjectRuntime()
	runtime.preflight = func(bool) error { return nil }
	var tableReads atomic.Int32
	directLineage := stdioLineageInspector{
		selfPID:  func() int { return 900 },
		selfPPID: func() int { return 800 },
		processTable: func(context.Context) (map[int]processInfo, error) {
			tableReads.Add(1)
			return map[int]processInfo{
				900: {PPID: 800, Args: "/opt/highbay/bin/highbay stdio"},
				800: {PPID: 700, Args: "codex"},
				700: {PPID: 1, Args: "-zsh"},
			}, nil
		},
	}
	daemonLineage := stdioLineageInspector{
		selfPID:  func() int { return 900 },
		selfPPID: func() int { return 800 },
		processTable: func(context.Context) (map[int]processInfo, error) {
			return map[int]processInfo{
				900: {PPID: 800, Args: "/opt/highbay/bin/highbay stdio"},
				800: {PPID: 1, Args: "/usr/local/bin/codex app-server --managed-daemon"},
			}, nil
		},
	}

	legacyHandshake := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"codex","version":"1"}}}`

	// Child stdio created BEFORE StartRole finishes persisting "t1" must still
	// relay to the running server once StartRole completes (no eager offline latch).
	earlySession, err := newStdioSessionWithLineage(runtime, subdir, stdioProcess{terminal: "t1"}, io.Discard, directLineage)
	require.NoError(t, err)

	// Launch a managed guide through the real StartRole path so project.json
	// records its managed herdr-core terminal address ("t1").
	err = management.StartRole(t.Context(), &genhighbay.StartTeamRolePayload{Role: "guide", Choice: &genhighbay.RoleAgentChoice{Client: "codex", Program: "/fixture/codex"}})
	require.NoError(t, err)
	var sessions map[string]struct {
		Program string `json:"attached_program"`
	}
	rawSessions, err := os.ReadFile(filepath.Join(state.Dir, "managed-agent-sessions.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(rawSessions, &sessions))
	program := sessions["guide-"+state.Record.ID[:12]].Program
	require.NotEmpty(t, program)

	t.Run("managed_guide_created_before_registration_relays_after_start", func(t *testing.T) {
		handshake := runStdioFrames(t, earlySession, legacyHandshake)["1"]
		require.Nil(t, handshake.Error, string(handshake.Result))
		assert.Contains(t, string(handshake.Result), "running-highbay")

		results := runStdioFrames(t, earlySession,
			stdioRequest(2, "tools/list", "", mcpruntime.LegacyProtocolVersion),
			stdioRequest(3, "tools/call", `"name":"list_changes","arguments":{}`, mcpruntime.LegacyProtocolVersion),
		)
		require.Nil(t, results["2"].Error)
		assert.Contains(t, string(results["2"].Result), "Running Highbay: ")
		require.Nil(t, results["3"].Error)
		assert.Contains(t, string(results["3"].Result), "changes")
	})

	// Concurrent startup race: while startRole holds guide-launch.lock before
	// persisting the new terminal ID, an early stdio handshake waits for the
	// lock and relays to the running server instead of serving offline discovery.
	t.Run("managed_guide_waits_for_in_flight_launch_lock", func(t *testing.T) {
		guideLock, lockErr := state.LockGuideLaunch(t.Context())
		require.NoError(t, lockErr)
		released := false
		defer func() {
			if !released {
				assert.NoError(t, guideLock.Close())
			}
		}()
		session, sessErr := newStdioSessionWithLineage(
			runtime, subdir, stdioProcess{terminal: "t2", managedProgram: program}, io.Discard, directLineage,
		)
		require.NoError(t, sessErr)

		done := make(chan map[string]stdioReply, 1)
		go func() {
			done <- runStdioFrames(t, session,
				legacyHandshake,
				stdioRequest(2, "tools/call", `"name":"list_changes","arguments":{}`, mcpruntime.LegacyProtocolVersion),
			)
		}()
		select {
		case <-done:
			t.Fatal("stdio handshake must wait for in-flight guide-launch.lock")
		case <-time.After(25 * time.Millisecond):
		}

		// Simulate startRole finishing persistence before releasing guide-launch.lock.
		raw, readErr := os.ReadFile(filepath.Join(state.Dir, "project.json"))
		require.NoError(t, readErr)
		updated := bytes.Replace(raw, []byte(`"terminal":"t1"`), []byte(`"terminal":"t2"`), 1)
		require.NotEqual(t, raw, updated)
		require.NoError(t, os.WriteFile(filepath.Join(state.Dir, "project.json"), updated, 0o600))
		require.NoError(t, guideLock.Close())
		released = true

		results := <-done
		require.Nil(t, results["1"].Error, string(results["1"].Result))
		assert.Contains(t, string(results["1"].Result), "running-highbay")
		require.Nil(t, results["2"].Error)
		assert.Contains(t, string(results["2"].Result), "changes")
		assert.Equal(t, program, relayedProgram.Load())

		// Restore persisted terminal back to "t1" for the remaining subtests.
		require.NoError(t, os.WriteFile(filepath.Join(state.Dir, "project.json"), raw, 0o600))
	})

	for _, protocol := range []struct {
		version, handshake string
	}{
		{mcpruntime.LegacyProtocolVersion, legacyHandshake},
		{mcpruntime.ProtocolVersion, stdioRequest(1, "server/discover", "", mcpruntime.ProtocolVersion)},
	} {
		t.Run("managed_guide_relays_discovery_and_calls/"+protocol.version, func(t *testing.T) {
			session, sessErr := newStdioSessionWithLineage(runtime, subdir, stdioProcess{terminal: "t1"}, io.Discard, directLineage)
			require.NoError(t, sessErr)

			handshake := runStdioFrames(t, session, protocol.handshake)["1"]
			require.Nil(t, handshake.Error, string(handshake.Result))
			assert.Contains(t, string(handshake.Result), "running-highbay")
			assert.Contains(t, string(handshake.Result), protocol.version)

			results := runStdioFrames(t, session,
				stdioRequest(2, "tools/list", "", protocol.version),
				stdioRequest(3, "resources/list", "", protocol.version),
				stdioRequest(4, "tools/call", `"name":"list_changes","arguments":{}`, protocol.version),
			)
			for _, id := range []string{"2", "3", "4"} {
				require.Nil(t, results[id].Error, id)
			}
			assert.Contains(t, string(results["2"].Result), "Running Highbay: ")
			assert.Contains(t, toolNames(t, results["2"].Result), "list_changes")
			assert.Contains(t, string(results["3"].Result), "Running Highbay: ")
			assert.Contains(t, string(results["4"].Result), "changes")
		})
	}

	// Interactive guides keep offline discovery and strict errOtherBuild even
	// when a shared app-server inherited the running Architect's launch identity.
	for _, tc := range []struct {
		name           string
		terminal       string
		program        string
		lineage        stdioLineageInspector
		checkZeroProcs bool
	}{
		{name: "no_terminal", terminal: "", lineage: directLineage},
		{name: "unrecorded_terminal", terminal: "t-other", lineage: directLineage, checkZeroProcs: true},
		{name: "codex_app_server_inherited_launch", terminal: "t1", program: program, lineage: daemonLineage},
	} {
		t.Run("interactive_guide_preserves_errOtherBuild/"+tc.name, func(t *testing.T) {
			tableReads.Store(0)
			caller := stdioProcess{terminal: tc.terminal, managedProgram: tc.program}
			session, sessErr := newStdioSessionWithLineage(runtime, workspace, caller, io.Discard, tc.lineage)
			require.NoError(t, sessErr)

			results := runStdioFrames(t, session,
				legacyHandshake,
				stdioRequest(2, "tools/list", "", mcpruntime.LegacyProtocolVersion),
			)
			require.Nil(t, results["1"].Error)
			assert.NotContains(t, string(results["1"].Result), "running-highbay", "offline discovery must answer before binding")
			require.Nil(t, results["2"].Error)
			assert.NotContains(t, string(results["2"].Result), "Running Highbay: ")
			if tc.checkZeroProcs {
				assert.Zero(t, tableReads.Load(), "unrecorded Herdr terminals must not read the process table during discovery")
			}
			callResult := runStdioFrames(t, session, stdioCall(3, "list_changes"))["3"]
			require.NotNil(t, callResult.Error)
			assert.Contains(t, callResult.Error.Message, errOtherBuild.Error())
		})
	}

	t.Run("shared_daemon_worker_uses_registration_without_launch_identity", func(t *testing.T) {
		builder := filepath.Join(workspace, ".highbay-build", "app")
		require.NoError(t, os.MkdirAll(builder, 0o755))
		require.NoError(t, management.RegisterBuildRoles(t.Context(), controlplane.SliceBuilders{
			Builders: []controlplane.BuilderWorkerSlot{{Folder: builder, ServiceKey: "shop"}},
		}))
		for _, inheritedProgram := range []string{"", program} {
			caller := stdioProcess{terminal: "t1", managedProgram: inheritedProgram}
			session, err := newStdioSessionWithLineage(runtime, builder, caller, io.Discard, daemonLineage)
			require.NoError(t, err)
			reply := runStdioFrames(t, session, legacyHandshake)["1"]
			require.Nil(t, reply.Error)
			assert.Contains(t, string(reply.Result), "running-highbay")
			assert.Equal(t, "", relayedProgram.Load())
			assert.Equal(t, "", relayedTerminal.Load())
		}
	})

	// Restart retires the previous managed terminal. Its old MCP process
	// cannot bind as the Architect once the replacement is registered.
	team, err := management.ReadTeam(t.Context())
	require.NoError(t, err)
	guideIndex := slices.IndexFunc(team.Roles, func(role *genhighbay.TeamRoleState) bool {
		return role.Role == "guide"
	})
	require.NotEqual(t, -1, guideIndex)
	restarted, err := management.RestartRole(t.Context(), &genhighbay.RestartTeamRolePayload{
		Role: "guide", AgentHandle: team.Roles[guideIndex].Handle, ManagedTerminalIDs: []string{"t1"},
	})
	require.NoError(t, err)
	assert.Equal(t, "launched", restarted.Outcome)
	assert.False(t, managedGuideRegistered(t.Context(), runtime, workspace, "t1"))
	assert.True(t, managedGuideRegistered(t.Context(), runtime, workspace, "t2"))
	_, err = bindStdioManagedGuide(t.Context(), runtime, workspace, "t1", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no longer registered")
	late, err := newStdioSessionWithLineage(
		runtime, subdir, stdioProcess{terminal: "t1", managedProgram: program}, io.Discard, directLineage,
	)
	require.NoError(t, err)
	refusal := runStdioFrames(t, late, stdioCall(1, "list_changes"))["1"]
	require.NotNil(t, refusal.Error)
	assert.Contains(t, refusal.Error.Message, "no longer registered")

	// A stopped project (card store not in use) never reports a managed guide
	// registered even if a stale Terminal remained on disk, and stopProjectAgents
	// clears the persisted managed guide terminal when stopping.
	t.Run("stopped_project_not_registered_and_stop_clears_terminal", func(t *testing.T) {
		stoppedWorkspace, evalErr := abspath.Eval(t.TempDir())
		require.NoError(t, evalErr)
		stoppedState, stateErr := fixtureProjectState(stoppedWorkspace)
		require.NoError(t, stateErr)
		raw, readErr := os.ReadFile(filepath.Join(stoppedState.Dir, "project.json"))
		require.NoError(t, readErr)
		var record project.Record
		require.NoError(t, json.Unmarshal(raw, &record))
		handle := "guide-" + record.ID[:12]
		rawMap := map[string]any{}
		require.NoError(t, json.Unmarshal(raw, &rawMap))
		rawMap["agents"] = map[string]any{
			handle: map[string]any{
				"role":     "guide",
				"folder":   stoppedWorkspace,
				"terminal": "t9",
			},
		}
		encoded, marshalErr := json.MarshalIndent(rawMap, "", "  ")
		require.NoError(t, marshalErr)
		require.NoError(t, os.WriteFile(filepath.Join(stoppedState.Dir, "project.json"), encoded, 0o600))

		assert.False(t, managedGuideRegistered(t.Context(), runtime, stoppedWorkspace, "t9"),
			"stopped project without card-store lock must not claim managed guide registration")

		_, stopErr := stopProjectAgents(t.Context(), stoppedState, func(context.Context) (herdrDownClient, error) {
			return nil, nil
		}, admitEveryAgent)
		require.NoError(t, stopErr)
		reopened, discErr := project.Discover(filepath.Dir(stoppedState.Dir), stoppedWorkspace)
		require.NoError(t, discErr)
		assert.Empty(t, reopened.Record.Agents[handle].Terminal,
			"stopProjectAgents must clear persisted managed guide terminal on disk")
	})
}
