// This file exercises the generated clients against their real Goa transports.
package designeval

// c4NativeConsumers is compiled in the generated target module.
const c4NativeConsumers = `package proof

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	rpcclient "example.com/incidents/services/commander/clients/correlator"
	mcpclient "example.com/incidents/services/commander/clients/intake"
	gencorrelator "example.com/incidents/gen/correlator"
	genpb "example.com/incidents/gen/grpc/correlator/pb"
	genrpcserver "example.com/incidents/gen/grpc/correlator/server"
	genintake "example.com/incidents/gen/intake"
	genmcp "example.com/incidents/gen/mcp_intake"
	genmcpserver "example.com/incidents/gen/jsonrpc/mcp_intake/server"
	mcpruntime "goa.design/goa-ai/runtime/mcp"
	goahttp "goa.design/goa/v3/http"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

type correlator struct{}

func (correlator) GetCorrelation(_ context.Context, input *gencorrelator.GetCorrelationPayload) (*gencorrelator.CorrelationBundle, error) {
	return &gencorrelator.CorrelationBundle{IncidentID:input.IncidentID, Ready:true}, nil
}

func (correlator) Follow(_ context.Context, stream gencorrelator.FollowServerStream) error {
	if err := stream.Send(&gencorrelator.CorrelationBundle{IncidentID:"follow", Ready:true}); err != nil { return err }
	return stream.Close()
}

func (correlator) Submit(_ context.Context, stream gencorrelator.SubmitServerStream) error {
	input, err := stream.Recv()
	if err != nil { return err }
	return stream.SendAndClose(&gencorrelator.CorrelationBundle{IncidentID:input.ID, Ready:true})
}

func (correlator) Exchange(_ context.Context, stream gencorrelator.ExchangeServerStream) error {
	input, err := stream.Recv()
	if err != nil { return err }
	if err := stream.Send(&gencorrelator.CorrelationBundle{IncidentID:input.ID, Ready:true}); err != nil { return err }
	return stream.Close()
}

func TestNativeGRPC(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil { t.Fatal(err) }
	server := grpc.NewServer()
	genpb.RegisterCorrelatorServer(server, genrpcserver.New(gencorrelator.NewEndpoints(correlator{}), nil, nil))
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		if err := <-done; err != nil && !errors.Is(err, grpc.ErrServerStopped) { t.Error(err) }
	})
	client, closer, err := rpcclient.New(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil { t.Fatal(err) }
	t.Cleanup(func() { if err := closer.Close(); err != nil { t.Error(err) } })
	one, err := client.GetCorrelation(ctx, &rpcclient.GetCorrelationPayload{IncidentID:"unary"})
	if err != nil || one.IncidentID != "unary" { t.Fatalf("get correlation: %+v, %v", one, err) }

	follow, err := client.Follow(ctx)
	if err != nil { t.Fatal(err) }
	item, err := follow.Recv()
	if err != nil || item.IncidentID != "follow" { t.Fatalf("follow: %+v, %v", item, err) }
	if _, err := follow.Recv(); !errors.Is(err, io.EOF) { t.Fatalf("follow EOF: %v", err) }

	submit, err := client.Submit(ctx)
	if err != nil { t.Fatal(err) }
	if err := submit.Send(&rpcclient.SubmitStreamingPayload{ID:"submit"}); err != nil { t.Fatal(err) }
	item, err = submit.CloseAndRecv()
	if err != nil || item.IncidentID != "submit" { t.Fatalf("submit: %+v, %v", item, err) }

	exchange, err := client.Exchange(ctx)
	if err != nil { t.Fatal(err) }
	if err := exchange.Send(&rpcclient.ExchangeStreamingPayload{ID:"exchange"}); err != nil { t.Fatal(err) }
	item, err = exchange.Recv()
	if err != nil || item.IncidentID != "exchange" { t.Fatalf("exchange: %+v, %v", item, err) }
	if err := exchange.Close(); err != nil { t.Fatal(err) }
}

type intake struct{ genintake.Service }

func (intake) ReadErrorSpans(_ context.Context, in *genintake.ReadErrorSpansPayload) (*genintake.ReadErrorSpansResult, error) {
	if in.ResponderID != "responder-1" || in.IncidentID != "incident-1" {
		return nil, errors.New("wrong tool arguments")
	}
	return &genintake.ReadErrorSpansResult{Spans:[]*genintake.ErrorSpanItem{}, Total:17}, nil
}

func (intake) QueryEcho(_ context.Context, args *genintake.ReviewQuery) (*genintake.ReviewQuery, error) {
	return args, nil
}

func (intake) Summarize(_ context.Context, args *genintake.SummarizePayload) (*genintake.ReviewSummary, string, error) {
	if args.IncidentID != "incident-1" {
		return nil, "", errors.New("wrong summary incident")
	}
	detail := "default view only"
	view := "default"
	if args.Query == "tiny" { view = "tiny" }
	return &genintake.ReviewSummary{ID:"summary-1", Detail:&detail}, view, nil
}

func (intake) RawReview(context.Context) (*genintake.ReviewRich, error) {
	return &genintake.ReviewRich{Summary:"summary", HostData:&genintake.ReviewHostData{Value:"host value"}}, nil
}

func (service intake) CompactReview(ctx context.Context) (*genintake.ReviewRich, error) {
	return service.RawReview(ctx)
}

func TestNativeMCP(t *testing.T) {
	adapter := genmcp.NewMCPAdapter(genintake.NewEndpoints(intake{}), nil)
	mux := goahttp.NewMuxer()
	transport := genmcpserver.New(genmcp.NewEndpoints(adapter), mux, goahttp.RequestDecoder, goahttp.ResponseEncoder,
		func(_ context.Context, w http.ResponseWriter, err error) { http.Error(w, err.Error(), http.StatusInternalServerError) })
	genmcpserver.Mount(mux, transport)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/organizations/incident-1/mcp" {
			http.NotFound(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	client, err := mcpclient.New("http", strings.TrimPrefix(server.URL, "http://"), server.Client(),
		mcpruntime.ClientInfo{Name:"test", Version:"1.0.0"}, mcpruntime.InputSupport{}, "incident-1")
	if err != nil { t.Fatal(err) }
	reply, err := client.ReadErrorSpans(t.Context(), &mcpclient.ReadErrorSpansPayloadArguments{
		ResponderID:"responder-1",
	})
	if err != nil || reply.Total != 17 || reply.Spans == nil { t.Fatalf("read spans: %+v, %v", reply, err) }
	echo, err := client.QueryEcho(t.Context(), &mcpclient.ReviewQueryArguments{Query:"echo"})
	if err != nil || echo.IncidentID != "incident-1" || echo.Query != "echo" { t.Fatalf("echo: %+v, %v", echo, err) }
	full, err := client.Summarize(t.Context(), &mcpclient.SummarizePayloadArguments{Query:"full"})
	if err != nil { t.Fatal(err) }
	if value, ok := full.AsDefault(); !ok || value.ID != "summary-1" || value.Detail == nil || *value.Detail != "default view only" {
		t.Fatalf("default view: %+v, %v", value, ok)
	}
	tiny, err := client.Summarize(t.Context(), &mcpclient.SummarizePayloadArguments{Query:"tiny"})
	if err != nil { t.Fatal(err) }
	if value, ok := tiny.AsTiny(); !ok || value.ID != "summary-1" { t.Fatalf("tiny view: %+v, %v", value, ok) }

	raw, err := client.RawReview(t.Context())
	if err != nil || raw.Summary != "summary" || raw.HostData == nil || raw.HostData.Value != "host value" { t.Fatalf("raw review: %+v, %v", raw, err) }
	compact, err := client.CompactReview(t.Context())
	if err != nil || compact.Summary != "summary" { t.Fatalf("compact review: %+v, %v", compact, err) }
	if _, present := reflect.TypeOf(compact).Elem().FieldByName("HostData"); present {
		t.Fatal("structured result contains the host metadata field of the full type")
	}
	_, err = client.Toolset().CallTool(t.Context(), mcpruntime.CallRequest{Tool:"not_declared", Payload:[]byte("{}")})
	if err == nil || !strings.Contains(err.Error(), "outside this C4 relationship") { t.Fatalf("undeclared tool: %v", err) }
}
`

// c4NativePulseConsumer exercises the wrapper contracts on a run-owned Redis.
const c4NativePulseConsumer = `package proof

import (
	"context"
	"os"
	"testing"
	"time"

	genevents "example.com/incidents/services/intake/clients/incident_events"
	correlatorevents "example.com/incidents/services/correlator/clients/incident_events"
	"example.com/incidents/services/correlator/clients/diagnostic_jobs"
	streammocks "example.com/incidents/services/correlator/clients/incident_events/mocks"
	jobmocks "example.com/incidents/services/correlator/clients/diagnostic_jobs/mocks"
	redis "github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

func TestNativePulse(t *testing.T) {
	address := os.Getenv("HIGHBAY_TEST_PULSE_ENDPOINT")
	if address == "" {
		t.Skip("native Redis or Valkey 7+ is unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	db := redis.NewClient(&redis.Options{
		Addr: address, Password:os.Getenv("HIGHBAY_TEST_PULSE_PASSWORD"), Protocol:2,
	})
	t.Cleanup(func() { if err := db.Close(); err != nil { t.Error(err) } })
	otel.SetTextMapPropagator(propagation.TraceContext{})
	parent := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{42}, SpanID: trace.SpanID{1}, TraceFlags:trace.FlagsSampled,
	})
	ctx = trace.ContextWithSpanContext(ctx, parent)

	// A service's reader can start before any publisher has written to a
	// fresh namespace. The reader must establish the stream instead of
	// failing with Pulse's "stream is not initialized" error.
	read := make(chan string, 1)
	readerResult := make(chan error, 1)
	readerCtx, stopReader := context.WithCancel(ctx)
	go func() {
		readerResult <- correlatorevents.RunReader(readerCtx, db, "native-reader", &streammocks.Handler{
			HandleIncidentOpenedFunc: func(_ context.Context, _ string, event *correlatorevents.IncidentOpenedEvent) error {
				read <- event.IncidentID
				return nil
			},
		})
	}()
	select {
	case err := <-readerResult:
		stopReader()
		t.Fatalf("reader on a fresh namespace stopped before any event: %v", err)
	case <-time.After(500*time.Millisecond):
	}
	readerPublisher, err := genevents.NewPublisher(db, "native-reader")
	if err != nil { t.Fatal(err) }
	if _, err := readerPublisher.PublishIncidentOpened(ctx, &genevents.IncidentOpenedEvent{
		IncidentID:"first", ServiceSlug:"checkout", Severity:"sev1", Symptom:"payment errors",
	}); err != nil { t.Fatal(err) }
	select {
	case incident := <-read:
		if incident != "first" { t.Fatalf("reader received %q instead of first", incident) }
	case err := <-readerResult:
		t.Fatalf("reader stopped before delivering the first event: %v", err)
	case <-ctx.Done():
		t.Fatal("reader started before the publisher did not deliver the event")
	}
	stopReader()
	if err := <-readerResult; err != nil { t.Fatal(err) }

	arrived := make(chan string, 1)
	sinkResult := make(chan error, 1)
	sinkCtx, stopSink := context.WithCancel(ctx)
	t.Cleanup(func() {
		stopSink()
		select {
		case err := <-sinkResult:
			if err != nil { t.Error(err) }
		case <-time.After(12*time.Second):
			t.Error("Pulse sink did not close")
		}
	})
	go func() {
		sinkResult <- correlatorevents.RunSink(sinkCtx, db, "native", "correlator", &streammocks.Handler{
			HandleIncidentOpenedFunc: func(ctx context.Context, id string, event *correlatorevents.IncidentOpenedEvent) error {
				if id == "" || trace.SpanContextFromContext(ctx).TraceID() != parent.TraceID() {
					t.Error("Pulse delivery lost its identity or trace")
				}
				arrived <- event.IncidentID
				return nil
			},
		})
	}()
	publisher, err := genevents.NewPublisher(db, "native")
	if err != nil { t.Fatal(err) }
	if _, err := publisher.PublishIncidentOpened(ctx, &genevents.IncidentOpenedEvent{
		IncidentID:"incident", ServiceSlug:"checkout", Severity:"sev1", Symptom:"payment errors",
	}); err != nil { t.Fatal(err) }
	select {
	case incident := <-arrived:
		if incident != "incident" { t.Fatalf("received %q instead of incident", incident) }
	case <-ctx.Done():
		t.Fatal("Pulse wrapper did not deliver the incident")
	}

	started, stopped := make(chan string, 1), make(chan string, 1)
	closeWorker, err := diagnostic_jobs.StartWorker(ctx, db, "native", &jobmocks.JobHandler{
		StartDiffRecentDeployFunc: func(ctx context.Context, id string, job *diagnostic_jobs.DiagnosticJobPayload) error {
			cluster, selected := job.Scope.AsCluster()
			if trace.SpanContextFromContext(ctx).TraceID() != parent.TraceID() || job.WindowMinutes != 15 || !selected || cluster != "checkout" {
				t.Error("Pulse job lost its trace or typed lookback")
			}
			started <- id
			return nil
		},
		StopFunc: func(_ context.Context, id string) error { stopped <- id; return nil },
	})
	if err != nil { t.Fatal(err) }
	t.Cleanup(func() { closeNode(t, closeWorker) })
	dispatcher, closeDispatcher, err := diagnostic_jobs.NewDispatcher(ctx, db, "native")
	if err != nil { t.Fatal(err) }
	t.Cleanup(func() { closeNode(t, closeDispatcher) })
	job := &diagnostic_jobs.DiagnosticJobPayload{IncidentID:"incident", ServiceSlug:"checkout", WindowMinutes:15}
	job.Scope.SetCluster("checkout")
	if err := dispatcher.DispatchDiffRecentDeploy(ctx, "job-1", job); err != nil { t.Fatal(err) }
	expectJob(t, ctx, started)
	if err := dispatcher.Stop(ctx, "job-1"); err != nil { t.Fatal(err) }
	expectJob(t, ctx, stopped)
}

func closeNode(t *testing.T, close func(context.Context) error) {
	t.Helper()
	// Pulse joins the worker's idle read, which can block for 15 seconds
	// with the default worker TTL, before releasing its Redis resources.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := close(ctx); err != nil { t.Error(err) }
}

func expectJob(t *testing.T, ctx context.Context, events <-chan string) {
	t.Helper()
	select {
	case id := <-events:
		if id != "job-1" { t.Fatalf("Pulse job id = %s", id) }
	case <-ctx.Done():
		t.Fatal("Pulse wrapper did not deliver the job event")
	}
}
`

// c4NativeMCPTypes shares the named query across arguments and results, with
// the incident populated by the route only on entry.
const c4NativeMCPTypes = `
var ReviewQuery = Type("ReviewQuery", func() {
	Attribute("incident_id", String)
	Attribute("query", String)
	Required("incident_id", "query")
})

var ReviewHostData = Type("ReviewHostData", func() {
	Attribute("value", String)
	Required("value")
})

var ReviewRich = Type("ReviewRich", func() {
	Attribute("summary", String)
	Attribute("hostData", ReviewHostData)
	Required("summary", "hostData")
})

var ReviewSummary = ResultType("application/vnd.highbay.review.summary", func() {
	TypeName("ReviewSummary")
	Attributes(func() {
		Attribute("id", String)
		Attribute("detail", String)
		Required("id")
	})
	View("default", func() { Attribute("id"); Attribute("detail") })
	View("tiny", func() { Attribute("id") })
})

`

// c4NativeMCPMethods exercises typed Go values for the shared named shape
// and both envelopes whose view is selected by the remote method.
const c4NativeMCPMethods = `Method("query_echo", func() {
	Payload(ReviewQuery)
	Result(ReviewQuery)
	Tool("query_echo", "Return the effective incident query.")
})

Method("summarize", func() {
	Payload(func() {
		Attribute("incident_id", String)
		Attribute("query", String)
		Required("incident_id", "query")
	})
	Result(ReviewSummary)
	Tool("summarize", "Return the selected summary view.")
})

Method("raw_review", func() {
	Result(ReviewRich)
	Tool("raw_review", "Return the full review.")
})

Method("compact_review", func() {
	Result(ReviewRich)
	Tool("compact_review", "Return the structured summary.", func() {
		ToolMetadata("hostData")
	})
})

	`
