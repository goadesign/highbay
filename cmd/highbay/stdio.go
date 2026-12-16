// This file implements "highbay stdio": the MCP server every coding agent on
// this computer starts, registered once by `highbay setup -global`. It speaks
// newline-delimited JSON-RPC 2.0 on stdin and stdout.
//
// The agent's working folder determines its role. An interactive guide gets
// discovery from the installed MCP catalog; its first tool call or resource
// read starts or attaches to the project's server, hands over this shell's
// model settings, and attaches the guide. A worker or Highbay-managed guide
// connects to the running server with its registered credential before
// discovery, so that server supplies the protocol and catalog as well as
// handling calls.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	mcpruntime "goa.design/goa-ai/runtime/mcp"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/jsonrpc"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genmcpserver "github.com/goadesign/highbay/gen/jsonrpc/mcp_highbay/server"
	genmcp "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/project"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

type (
	// stdioProcess holds the identity inherited from the coding agent's
	// terminal. A managed launch keeps its program ID across relay binds.
	stdioProcess struct {
		terminal       string
		managedProgram string
	}

	// stdioSession is one coding agent's connection. Its role is fixed when
	// stdio starts. Its relay is set on the first request that needs the
	// running project and replaced when the server stops accepting it.
	stdioSession struct {
		// role is derived from the working folder.
		role controlplane.CallerKind
		// terminal is the Herdr address inherited from the calling terminal.
		terminal string
		// tracer records relay phases when the operator configures OTLP export.
		tracer trace.Tracer
		// guideDiscovery answers discovery for an interactive guide before it binds.
		guideDiscovery http.Handler
		// checkManagedGuide reports on demand whether this session's terminal
		// matches the running project's persisted managed guide terminal.
		checkManagedGuide func(ctx context.Context) bool
		// bindManaged connects a registered Highbay-managed guide directly to
		// the running server across on-disk binary upgrades.
		bindManaged func(ctx context.Context) (*stdioRelay, error)
		// bind returns a relay to the project server for role, given the MCP
		// client name the agent reported in initialize ("" when unknown). A
		// guide's bind attaches and returns reconnect once the attach
		// succeeded, even when a later step failed, or when the attach's
		// answer was lost. Every other bind claims nothing and returns no
		// reconnect.
		bind func(ctx context.Context, client string) (relay *stdioRelay, reconnect guideReconnect, err error)
		// binding serializes binds so concurrent first calls share one start
		// and one guide attachment. Offline guide discovery and requests
		// that already have a relay proceed independently.
		binding sync.Mutex
		// mu guards client, managed, reconnect, and relay.
		mu sync.Mutex
		// client is the coding-agent client named by initialize's clientInfo.
		client string
		// managed remembers that this session bound as a managed guide so a
		// reconnect after 401 or ECONNREFUSED stays on bindManaged.
		managed bool
		// reconnect connects again, after the server stops accepting the
		// relay or a bind failed after sending its attach, as the project's
		// guide under this session's program: never by attaching again,
		// which would take the Architect from a session that attached since.
		// It is nil until a guide session's attach succeeds or its answer is
		// lost, and for every other session, whose bind claims nothing.
		reconnect guideReconnect
		// relay is the bound server connection, nil until the first bind.
		relay *stdioRelay
	}

	// guideReconnect connects a guide session that sent its attach to the
	// project server again, as the project's guide under the same program,
	// without attaching.
	guideReconnect func(ctx context.Context) (*stdioRelay, error)

	// stdioRelay sends JSON-RPC frames to one project server's /mcp as one
	// registered agent.
	stdioRelay struct {
		// endpoint is the server's MCP URL.
		endpoint string
		// credential is the agent's bearer credential; it never leaves the
		// Authorization header.
		credential string
		// program identifies this session's attachment or managed launch,
		// and stays fixed even if it connects again after a replacement.
		program string
		// http has no overall timeout: each request carries its own context.
		http *http.Client
	}

	// stdioFrame carries one raw line or read error from the stdin reader.
	stdioFrame struct {
		// payload is one trimmed non-empty JSON-RPC line.
		payload []byte
		// err is a non-EOF read error.
		err error
	}

	// stdioWriter serializes single-line JSON-RPC responses onto out.
	stdioWriter struct {
		// mu guards out and err.
		mu sync.Mutex
		// out receives newline-terminated frames.
		out io.Writer
		// err is the first write failure; later writes are skipped.
		err error
	}

	// stdioCancels maps in-flight request IDs to their cancel functions so
	// notifications/cancelled can stop them.
	stdioCancels struct {
		// mu guards next and active.
		mu sync.Mutex
		// next numbers registrations so release never removes a newer request
		// that reused an ID.
		next uint64
		// active maps a canonical JSON request ID to its registration.
		active map[string]stdioCancelEntry
	}

	// stdioCancelEntry is one registered in-flight request.
	stdioCancelEntry struct {
		// seq is the registration number.
		seq uint64
		// cancel stops the request's context.
		cancel context.CancelFunc
	}

	// memoryResponseWriter captures the in-process discovery handler's reply.
	memoryResponseWriter struct {
		// header holds the handler's response headers.
		header http.Header
		// status is the first status written.
		status int
		// body buffers the response bytes.
		body bytes.Buffer
	}
)

// stdioBindTimeout bounds starting or attaching to the project server. A
// relayed request has no stdio deadline: the server bounds its own operations
// (some run 30 minutes), and the agent stops one with notifications/cancelled.
const stdioBindTimeout = 2 * time.Minute

var (
	// errStdioServerStopped is a worker's answer when its project server is
	// not running: only the user starts it.
	errStdioServerStopped = errors.New("this project's Highbay server is not running; ask the user to run highbay in the project folder, or to reopen Highbay from their project coding agent (/highbay), then call the tool again")
	// errStdioProjectReplaced is a guide session's answer when the project it
	// attached to is no longer the one at its folder.
	errStdioProjectReplaced = errors.New("the Highbay project this session worked in was replaced; ask the user to reopen Highbay from their coding agent (/highbay)")
	// stdioClientNames maps a word in the MCP clientInfo name to the client
	// attach_guide accepts.
	stdioClientNames = []string{"claude", "codex", "antigravity", "cursor", "opencode"}
)

// runStdio serves MCP on in and out for the coding agent that started
// `highbay stdio` in its working folder, until in ends or the process gets
// SIGINT or SIGTERM. Notices go to diagnostics, never to out.
func runStdio(args []string, in io.Reader, out, diagnostics io.Writer, runtime projectRuntime) (err error) {
	fs := flag.NewFlagSet("stdio", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	caller := stdioProcess{
		terminal:       os.Getenv("HC_TERMINAL_ID"),
		managedProgram: os.Getenv(project.ManagedProgramEnv),
	}
	session, err := newStdioSession(runtime, cwd, caller, diagnostics)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if session.terminal != "" &&
		(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != "") {
		provider, traceErr := newTraceProvider(ctx, diagnostics, os.Getenv)
		if traceErr != nil {
			if _, reportErr := fmt.Fprintln(diagnostics, traceErr); reportErr != nil {
				return errors.Join(traceErr, reportErr)
			}
		} else {
			session.tracer = provider.Tracer("highbay/stdio")
			defer func() {
				shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				err = errors.Join(err, provider.Shutdown(shutdown))
			}()
		}
	}
	return serveStdioLoop(ctx, in, out, session.dispatch)
}

// newStdioSession derives the agent's role from the physical folder cwd and
// prepares its binding and, for an interactive guide, offline discovery without
// creating any project state.
func newStdioSession(
	runtime projectRuntime, cwd string, caller stdioProcess, diagnostics io.Writer,
) (*stdioSession, error) {
	return newStdioSessionWithLineage(runtime, cwd, caller, diagnostics, defaultStdioLineageInspector())
}

// newStdioSessionWithLineage prepares a relay after checking whether a shared
// process passed down someone else's terminal or managed launch ID.
func newStdioSessionWithLineage(
	runtime projectRuntime, cwd string, caller stdioProcess, diagnostics io.Writer, lineage stdioLineageInspector,
) (*stdioSession, error) {
	physical, err := abspath.Eval(cwd)
	if err != nil {
		return nil, fmt.Errorf("resolve the working folder: %w", err)
	}
	role, folder := stdioWorkerRole(physical)
	if caller.managedProgram != "" || role != controlplane.CallerGuide && caller.terminal != "" {
		// The daemon's environment belongs to the session that started it, not
		// to an individual conversation it now serves.
		if _, shared := lineage.inspectLineage(context.Background()); shared {
			caller = stdioProcess{}
		}
	}
	terminal := caller.terminal
	session := &stdioSession{role: role, terminal: terminal}
	if role == controlplane.CallerGuide && caller.managedProgram != "" {
		// A managed Architect never attempts to attach as an interactive
		// Architect, even if its first call arrives after its replacement.
		session.managed = true
		session.bindManaged = func(ctx context.Context) (*stdioRelay, error) {
			return bindStdioManagedGuide(ctx, runtime, physical, terminal, caller.managedProgram)
		}
		return session, nil
	}
	if role == controlplane.CallerGuide {
		// One stdio process serves one coding-agent program: every attach it
		// makes, including after the project server restarts, names it the same.
		program, err := newStdioProgramID()
		if err != nil {
			return nil, err
		}
		session.guideDiscovery = newStdioGuideDiscovery()
		if terminal != "" {
			session.checkManagedGuide = func(ctx context.Context) bool {
				if !managedGuideRegistered(ctx, runtime, physical, terminal) {
					return false
				}
				return lineage.effectiveTerminal(ctx, terminal) != ""
			}
			session.bindManaged = func(ctx context.Context) (*stdioRelay, error) {
				return bindStdioManagedGuide(ctx, runtime, physical, terminal, "")
			}
		}
		session.bind = func(ctx context.Context, client string) (*stdioRelay, guideReconnect, error) {
			return bindStdioGuideWithLineage(ctx, runtime, physical, terminal, client, program, diagnostics, lineage)
		}
	} else {
		session.bind = func(ctx context.Context, _ string) (*stdioRelay, guideReconnect, error) {
			relay, err := bindStdioWorker(ctx, runtime, physical, role, folder, caller.managedProgram)
			return relay, nil, err
		}
	}
	return session, nil
}

// newStdioGuideDiscovery mounts the generated catalog for guides before they
// attach. It uses the same role policy as the project server.
func newStdioGuideDiscovery() http.Handler {
	endpoints := genmcp.NewEndpoints(genmcp.NewMCPAdapter(&genhighbay.Endpoints{}, nil))
	tools := endpoints.ToolsList
	endpoints.ToolsList = func(ctx context.Context, req any) (any, error) {
		result, err := tools(ctx, req)
		if err != nil {
			return nil, err
		}
		catalog := result.(*genmcp.ToolsListResult)
		catalog.Tools = slices.DeleteFunc(catalog.Tools, func(tool *genmcp.ToolInfo) bool {
			return !controlplane.OperationAllowed(controlplane.CallerGuide, tool.Name)
		})
		return catalog, nil
	}
	resources := endpoints.ResourcesList
	endpoints.ResourcesList = func(ctx context.Context, req any) (any, error) {
		result, err := resources(ctx, req)
		if err != nil {
			return nil, err
		}
		catalog := result.(*genmcp.ResourcesListResult)
		catalog.Resources = slices.DeleteFunc(catalog.Resources, func(resource *genmcp.ResourceInfo) bool {
			return !controlplane.OperationAllowed(controlplane.CallerGuide, resource.Name)
		})
		return catalog, nil
	}
	mux := goahttp.NewMuxer()
	genmcpserver.Mount(mux, genmcpserver.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil))
	return mux
}

// dispatch answers one JSON-RPC request. A worker or Highbay-managed guide
// binds before its first request. An interactive guide binds on its first call
// or resource read and uses the offline catalog until then. A bound session
// relays every request. If the server rejects the credential or refuses the
// connection, the session connects again and sends the request once more: a
// guide that attached reconnects as that guide without attaching again. It
// reports other failures to avoid repeating an operation that may already have run.
func (s *stdioSession) dispatch(
	ctx context.Context, payload []byte, raw *jsonrpc.RawRequest, notify func([]byte),
) ([]byte, error) {
	method := ""
	if raw != nil && !raw.Invalid {
		method = raw.Method
	}
	if method == "initialize" {
		s.recordClient(raw.Params)
	}
	if s.tracer != nil && (method == "initialize" || method == "tools/list") {
		var span trace.Span
		ctx, span = s.tracer.Start(ctx, "highbay.mcp.relay",
			trace.WithAttributes(attribute.String("herdr.terminal", s.terminal), attribute.String("mcp.method", method)))
		defer span.End()
	}
	span := trace.SpanFromContext(ctx)
	relay, managed, attached := s.relayAndBinding()
	if relay == nil && s.guideDiscovery != nil && !managed {
		if !attached && s.checkManagedGuide != nil && s.checkManagedGuide(ctx) {
			managed = true
		} else if method != "tools/call" && method != "resources/read" {
			return serveStdioDiscovery(ctx, s.guideDiscovery, payload, raw)
		}
	}
	for attempt := 0; ; attempt++ {
		if relay == nil {
			start := time.Now()
			var err error
			relay, err = s.bindRelay(ctx, managed)
			span.AddEvent("mcp.bind", trace.WithAttributes(attribute.Int64("elapsed_us", time.Since(start).Microseconds())))
			if err != nil {
				recordStdioRelayError(ctx, span, err)
				return stdioErrorResponse(raw, err), nil
			}
		}
		start := time.Now()
		status, body, err := relay.send(ctx, s.terminal, payload, raw, notify)
		span.AddEvent("mcp.relay.response", trace.WithAttributes(
			attribute.Int64("elapsed_us", time.Since(start).Microseconds()),
			attribute.Int("response.bytes", len(body)), attribute.Int("http.response.status_code", status)))
		if ctx.Err() != nil {
			recordStdioRelayError(ctx, span, ctx.Err())
			return nil, ctx.Err()
		}
		if attempt == 0 && (status == http.StatusUnauthorized || errors.Is(err, syscall.ECONNREFUSED)) {
			s.dropRelay(relay)
			relay = nil
			continue
		}
		if err != nil {
			recordStdioRelayError(ctx, span, err)
			return nil, err
		}
		result, err := validateStdioHTTPResponse(status, body, relay.endpoint)
		if err != nil {
			recordStdioRelayError(ctx, span, err)
		}
		return result, err
	}
}

// recordStdioRelayError records the origin of an interrupted relay exchange
// without copying its request or response contents into telemetry.
func recordStdioRelayError(ctx context.Context, span trace.Span, err error) {
	if ctx.Err() != nil {
		span.AddEvent("mcp.client_cancelled")
		return
	}
	span.RecordError(err)
	span.SetStatus(codes.Error, "MCP relay failed")
}

// recordClient keeps the attach_guide client named by initialize's
// clientInfo, such as "claude" for "claude-code".
func (s *stdioSession) recordClient(params json.RawMessage) {
	var initialize struct {
		// ClientInfo names the connecting MCP client.
		ClientInfo struct {
			// Name is the client's self-reported name.
			Name string `json:"name"`
		} `json:"clientInfo"`
	}
	if json.Unmarshal(params, &initialize) != nil {
		return
	}
	name := strings.ToLower(initialize.ClientInfo.Name)
	for _, client := range stdioClientNames {
		if strings.Contains(name, client) {
			s.mu.Lock()
			s.client = client
			s.mu.Unlock()
			return
		}
	}
}

// currentRelay returns the bound relay, or nil before the first bind.
func (s *stdioSession) currentRelay() *stdioRelay {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.relay
}

// relayAndBinding returns the bound relay and whether this session has
// already bound as a managed guide or attached as the guide.
func (s *stdioSession) relayAndBinding() (relay *stdioRelay, managed, attached bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.relay, s.managed, s.reconnect != nil
}

// bindRelay binds the session once at a time: concurrent first calls share
// one start and one guide attachment. A guide session that attached
// reconnects as the project's guide, including when its first bind failed
// after the attach or lost the attach's answer; every other session binds as
// it first did, which claims nothing.
func (s *stdioSession) bindRelay(ctx context.Context, managed bool) (*stdioRelay, error) {
	s.binding.Lock()
	defer s.binding.Unlock()
	s.mu.Lock()
	relay, client, wasManaged, reconnect := s.relay, s.client, s.managed, s.reconnect
	s.mu.Unlock()
	if relay != nil {
		return relay, nil
	}
	bindCtx, cancel := context.WithTimeout(ctx, stdioBindTimeout)
	defer cancel()
	useManaged := reconnect == nil && (managed || wasManaged) && s.bindManaged != nil
	var (
		attached guideReconnect
		err      error
	)
	switch {
	case reconnect != nil:
		relay, err = reconnect(bindCtx)
	case useManaged:
		relay, err = s.bindManaged(bindCtx)
	default:
		relay, attached, err = s.bind(bindCtx, client)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if attached != nil {
		s.reconnect = attached
	}
	if err != nil {
		return nil, err
	}
	s.relay = relay
	if useManaged {
		s.managed = true
	}
	return relay, nil
}

// dropRelay forgets relay unless another request already replaced it.
func (s *stdioSession) dropRelay(relay *stdioRelay) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.relay == relay {
		s.relay = nil
	}
}

// send posts payload to the server as the relay's agent and returns the
// HTTP status and the response body. A request that asks for progress may be
// answered as an event stream: send passes each notification of the stream
// to notify as it arrives, such as the phases of init_project, and returns
// the stream's one response.
func (r *stdioRelay) send(
	ctx context.Context, terminal string, payload []byte, raw *jsonrpc.RawRequest, notify func([]byte),
) (status int, body []byte, err error) {
	req, err := newStdioMCPRequest(ctx, r.endpoint, payload, raw)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+r.credential)
	if terminal != "" {
		req.Header.Set(project.ManagedTerminalHeader, terminal)
	}
	if r.program != "" {
		req.Header.Set(project.ProgramHeader, r.program)
	}
	if stdioAsksProgress(raw) {
		req.Header.Set("Accept", "application/json, text/event-stream")
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	if media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); media == "text/event-stream" {
		body, err = readStdioEventStream(resp.Body, notify)
		return resp.StatusCode, body, err
	}
	body, err = io.ReadAll(resp.Body)
	return resp.StatusCode, body, err
}

// stdioAsksProgress reports whether the frame's _meta carries a progress
// token, the client's request for progress notifications.
func stdioAsksProgress(raw *jsonrpc.RawRequest) bool {
	if raw == nil || raw.Invalid || len(raw.Params) == 0 {
		return false
	}
	var params struct {
		// Meta carries the client's progress token.
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if json.Unmarshal(raw.Params, &params) != nil {
		return false
	}
	token, asks := params.Meta["progressToken"]
	return asks && !bytes.Equal(bytes.TrimSpace(token), []byte("null"))
}

// readStdioEventStream reads a server-sent event stream whose events each
// hold one JSON-RPC message in their data. It passes every message without
// an ID, a notification, to notify and returns the one message with an ID,
// the response; data that is no JSON object is skipped. Comment lines, which the server sends to keep a long call
// alive, and other fields are skipped. Only an event ended by its blank line
// counts: data cut off by the end of the stream is dropped, as the server's
// own reader drops it. The response ends the read at once, without waiting
// for the stream to close, so a connection that fails afterwards cannot
// discard it. A stream that ends without a complete response is an error:
// the call's outcome is unknown.
func readStdioEventStream(stream io.Reader, notify func([]byte)) ([]byte, error) {
	reader := bufio.NewReader(stream)
	var data, response []byte
	flush := func() {
		message := bytes.TrimSpace(data)
		data = nil
		if len(message) == 0 {
			return
		}
		var envelope struct {
			// ID is present on a response and absent on a notification.
			ID json.RawMessage `json:"id"`
		}
		switch {
		case json.Unmarshal(message, &envelope) != nil:
			// Not a JSON-RPC message: neither forwarded nor a response.
		case len(envelope.ID) == 0:
			notify(message)
		default:
			response = message
		}
	}
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			// The stream ended: a line without its newline and an event
			// without its blank line were both cut off, and are dropped.
			if !errors.Is(err, io.EOF) {
				return nil, err
			}
			return nil, errors.New("the server's event stream ended without a response")
		}
		line = bytes.TrimRight(line, "\r\n")
		switch {
		case len(line) == 0:
			if flush(); response != nil {
				return response, nil
			}
		case bytes.HasPrefix(line, []byte("data:")):
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, bytes.TrimPrefix(bytes.TrimPrefix(line, []byte("data:")), []byte(" "))...)
		}
	}
}

// serveStdioDiscovery answers one discovery request with the in-process
// catalog handler.
func serveStdioDiscovery(ctx context.Context, handler http.Handler, payload []byte, raw *jsonrpc.RawRequest) ([]byte, error) {
	req, err := newStdioMCPRequest(ctx, "http://highbay-stdio/mcp", payload, raw)
	if err != nil {
		return nil, err
	}
	w := &memoryResponseWriter{header: make(http.Header)}
	handler.ServeHTTP(w, req)
	return validateStdioHTTPResponse(w.status, w.body.Bytes(), "the offline catalog")
}

// stdioErrorResponse reports a failed bind to the agent as a JSON-RPC error
// with the request's ID, so the agent can tell the user what to do.
func stdioErrorResponse(raw *jsonrpc.RawRequest, err error) []byte {
	var id any
	if raw != nil && raw.HasID {
		id = raw.ID
	}
	out, marshalErr := json.Marshal(jsonrpc.MakeErrorResponse(id, jsonrpc.InternalError, "highbay: "+err.Error(), nil))
	if marshalErr != nil {
		return nil
	}
	return out
}

// serveStdioLoop reads frames from in and dispatches each request on its own
// goroutine, so a long tool call does not hold up pings or discovery, until
// in ends or ctx is done. It cancels in-flight requests before waiting for them.
func serveStdioLoop(
	ctx context.Context,
	in io.Reader,
	out io.Writer,
	dispatch func(context.Context, []byte, *jsonrpc.RawRequest, func([]byte)) ([]byte, error),
) error {
	ctx, stopRequests := context.WithCancel(ctx)
	frames := make(chan stdioFrame)
	go readStdioFrames(ctx, in, frames)
	writer := &stdioWriter{out: out}
	cancels := &stdioCancels{active: make(map[string]stdioCancelEntry)}
	var (
		wg      sync.WaitGroup
		readErr error
	)
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case frame, ok := <-frames:
			if !ok {
				break loop
			}
			if frame.err != nil {
				readErr = frame.err
				break loop
			}
			var raw jsonrpc.RawRequest
			decoded := raw.UnmarshalJSON(frame.payload) == nil
			if decoded && !raw.Invalid && raw.JSONRPC == "2.0" && raw.HasMethod && raw.Method != "" && !raw.HasID {
				handleStdioNotification(&raw, cancels)
				continue
			}
			var rawPtr *jsonrpc.RawRequest
			if decoded {
				rawPtr = &raw
			}
			reqCtx, cancel := context.WithCancel(ctx)
			idKey, seq := "", uint64(0)
			if rawPtr != nil && !rawPtr.Invalid && rawPtr.HasID {
				// Register before starting the request so a cancellation that
				// follows immediately finds it.
				if idKey = canonicalStdioIDKey(rawPtr.ID); idKey != "" {
					seq = cancels.track(idKey, cancel)
				}
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer cancel()
				if idKey != "" {
					defer cancels.release(idKey, seq)
				}
				// A notification the server sends while it works, such as
				// progress, goes out at once, ahead of the response.
				notify := func(message []byte) {
					if line := compactStdioJSON(message); len(line) > 0 && reqCtx.Err() == nil {
						writer.writeLine(line)
					}
				}
				resp, err := dispatch(reqCtx, frame.payload, rawPtr, notify)
				if reqCtx.Err() != nil {
					return
				}
				if err != nil {
					resp = stdioErrorResponse(rawPtr, err)
				}
				if line := compactStdioJSON(resp); len(line) > 0 {
					writer.writeLine(line)
				}
			}()
		}
	}
	stopRequests()
	wg.Wait()
	if readErr != nil {
		return fmt.Errorf("read stdio input: %w", readErr)
	}
	return writer.firstErr()
}

// readStdioFrames sends each non-empty trimmed line of in to frames until
// EOF, a read error or ctx's end, then closes frames.
func readStdioFrames(ctx context.Context, in io.Reader, frames chan<- stdioFrame) {
	defer close(frames)
	reader := bufio.NewReader(in)
	for {
		line, err := reader.ReadBytes('\n')
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			select {
			case frames <- stdioFrame{payload: bytes.Clone(trimmed)}:
			case <-ctx.Done():
				return
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				select {
				case frames <- stdioFrame{err: err}:
				case <-ctx.Done():
				}
			}
			return
		}
	}
}

// handleStdioNotification stops the request a notifications/cancelled
// names. Other notifications need no reply and are not forwarded.
func handleStdioNotification(raw *jsonrpc.RawRequest, cancels *stdioCancels) {
	if raw.Method != "notifications/cancelled" || len(raw.Params) == 0 {
		return
	}
	var params struct {
		// RequestID is the ID of the request to stop.
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(raw.Params, &params) != nil || len(params.RequestID) == 0 {
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(params.RequestID))
	decoder.UseNumber()
	var id any
	if decoder.Decode(&id) != nil {
		return
	}
	if key := canonicalStdioIDKey(id); key != "" {
		cancels.cancel(key)
	}
}

// validateStdioHTTPResponse requires a JSON body: every dispatched frame is a
// request, so an empty or 202 reply means the server failed it.
func validateStdioHTTPResponse(status int, body []byte, target string) ([]byte, error) {
	trimmed := bytes.TrimSpace(body)
	if status == http.StatusAccepted || len(trimmed) == 0 {
		return nil, fmt.Errorf("unexpected empty HTTP %d response from %s", status, target)
	}
	if !json.Valid(trimmed) {
		return nil, fmt.Errorf("unexpected HTTP %d response from %s that is not JSON", status, target)
	}
	return trimmed, nil
}

// newStdioMCPRequest builds the HTTP POST for one frame. A frame whose params
// carry the 2026-07-28 protocol version in _meta gets that version, the
// method header and, for a method that names its target, the name header;
// any other request after initialize gets the legacy protocol version, which
// the generated server serves statelessly.
func newStdioMCPRequest(ctx context.Context, target string, payload []byte, raw *jsonrpc.RawRequest) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if raw != nil && !raw.Invalid {
		// Typed fields keep the lookup the same as the generated decoder's,
		// so the header names the target the server dispatches.
		var params struct {
			// Name is a tools/call tool name or a prompts/get prompt name.
			Name json.RawMessage `json:"name"`
			// URI is a resources/read resource.
			URI json.RawMessage `json:"uri"`
			// TaskID is a task method's task.
			TaskID json.RawMessage `json:"taskId"`
			// Meta carries the modern protocol version.
			Meta map[string]any `json:"_meta"`
		}
		if len(raw.Params) > 0 && json.Unmarshal(raw.Params, &params) == nil {
			if version, ok := params.Meta["io.modelcontextprotocol/protocolVersion"].(string); ok && version != "" {
				req.Header.Set("MCP-Protocol-Version", version)
				req.Header.Set("Mcp-Method", raw.Method)
				// The protocol mirrors one params field per method in the
				// name header; the server refuses a missing or different one.
				var field json.RawMessage
				switch raw.Method {
				case "tools/call", "prompts/get":
					field = params.Name
				case "resources/read":
					field = params.URI
				case "tasks/get", "tasks/update", "tasks/cancel":
					field = params.TaskID
				}
				var name string
				if len(field) > 0 && json.Unmarshal(field, &name) == nil {
					req.Header.Set("Mcp-Name", encodeMCPHeaderValue(name))
				}
				return req, nil
			}
		}
		if raw.Method == "initialize" {
			return req, nil
		}
	}
	req.Header.Set("MCP-Protocol-Version", mcpruntime.LegacyProtocolVersion)
	return req, nil
}

// encodeMCPHeaderValue wraps a header value in MCP's base64 envelope when it
// has surrounding spaces, bytes outside printable ASCII or the envelope's
// own prefix.
func encodeMCPHeaderValue(value string) string {
	unsafe := strings.HasPrefix(value, "=?base64?") || strings.TrimSpace(value) != value
	for i := range len(value) {
		if value[i] < 0x20 || value[i] > 0x7e {
			unsafe = true
			break
		}
	}
	if unsafe {
		return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(value)) + "?="
	}
	return value
}

// canonicalStdioIDKey encodes a decoded request ID as a map key that keeps
// numbers and strings distinct, or "" for a null ID.
func canonicalStdioIDKey(id any) string {
	if id == nil {
		return ""
	}
	encoded, err := json.Marshal(id)
	if err != nil || bytes.Equal(encoded, []byte("null")) {
		return ""
	}
	return string(encoded)
}

// compactStdioJSON removes newlines so each response is one stdout line.
func compactStdioJSON(raw []byte) []byte {
	var compact bytes.Buffer
	if err := json.Compact(&compact, bytes.TrimSpace(raw)); err != nil {
		return nil
	}
	return compact.Bytes()
}

// Header returns the buffered response headers.
func (w *memoryResponseWriter) Header() http.Header { return w.header }

// Write appends response bytes, recording 200 when no status was written.
func (w *memoryResponseWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(p)
}

// WriteHeader records the first status written.
func (w *memoryResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

// writeLine writes one newline-terminated frame, keeping the first error.
func (w *stdioWriter) writeLine(line []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return
	}
	if _, err := w.out.Write(append(line, '\n')); err != nil {
		w.err = err
	}
}

// firstErr returns the first write error.
func (w *stdioWriter) firstErr() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

// track registers cancel for the request idKey and returns its number.
func (c *stdioCancels) track(idKey string, cancel context.CancelFunc) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next++
	c.active[idKey] = stdioCancelEntry{seq: c.next, cancel: cancel}
	return c.next
}

// cancel stops the request idKey when it is in flight.
func (c *stdioCancels) cancel(idKey string) {
	c.mu.Lock()
	entry, ok := c.active[idKey]
	delete(c.active, idKey)
	c.mu.Unlock()
	if ok {
		entry.cancel()
	}
}

// release removes the registration seq of idKey when it is still current.
func (c *stdioCancels) release(idKey string, seq uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.active[idKey]; ok && entry.seq == seq {
		delete(c.active, idKey)
	}
}
