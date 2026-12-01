// Package acceptance wires generated Goa HTTP/SSE, MCP, and gRPC clients plus
// the typed Deploy Controller loopback fake around each started topology scenario.
package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	gendeploycontroller "github.com/goadesign/highbay/examples/incidents/eval/gen/deploy_controller"
	gentopology "github.com/goadesign/highbay/examples/incidents/eval/gen/topology"
	"github.com/goadesign/highbay/examples/incidents/eval/scriptedmodel"
	gencommander "github.com/goadesign/highbay/examples/incidents/gen/commander"
	gencorrelator "github.com/goadesign/highbay/examples/incidents/gen/correlator"
	gencommandergrpc "github.com/goadesign/highbay/examples/incidents/gen/grpc/commander/client"
	gencorrelatorgrpc "github.com/goadesign/highbay/examples/incidents/gen/grpc/correlator/client"
	genintakehttp "github.com/goadesign/highbay/examples/incidents/gen/http/intake/client"
	genintake "github.com/goadesign/highbay/examples/incidents/gen/intake"
	genmcpintake "github.com/goadesign/highbay/examples/incidents/gen/jsonrpc/mcp_intake/client"
	"github.com/goadesign/highbay/verify/suite"
	"goa.design/goa-ai/eval"
	mcpruntime "goa.design/goa-ai/runtime/mcp"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

type (
	// rollbackRecord captures one confirmed canary rollback received by the fake
	// Deploy Controller during a scenario.
	rollbackRecord struct {
		// IncidentID is the incident whose canary release was rolled back.
		IncidentID string
		// ResponderID is the responder who approved the rollback.
		ResponderID string
		// Release is the canary release tag rolled back.
		Release string
	}

	// flagPinRecord captures one feature-flag kill switch received by the fake
	// Deploy Controller during a scenario.
	flagPinRecord struct {
		// IncidentID is the incident whose feature flag was pinned off.
		IncidentID string
		// ResponderID is the responder who authorized the flag pin.
		ResponderID string
		// FlagKey is the feature flag key pinned off.
		FlagKey string
	}

	// fakeDeployController implements gendeploycontroller.Service in memory for a
	// single scenario or live run.
	fakeDeployController struct {
		// mu guards records and pins.
		mu sync.Mutex
		// records stores executed rollbacks in arrival order.
		records []rollbackRecord
		// pins stores executed feature-flag kill switches in arrival order.
		pins []flagPinRecord
	}

	// scenarioClients bundles the started topology scenario, typed service
	// clients, metered scripted model, and fake Deploy Controller.
	scenarioClients struct {
		// scenario owns the candidate processes and scenario loopback servers.
		scenario *gentopology.Scenario
		// intake calls intake's HTTP and SSE endpoints.
		intake *genintake.Client
		// mcp calls intake's JSON-RPC MCP server.
		mcp mcpruntime.Caller
		// correlator calls correlator's gRPC endpoints.
		correlator *gencorrelator.Client
		// commander calls commander's gRPC endpoints.
		commander *gencommander.Client
		// deploy inspects recorded Deploy Controller rollbacks and flag pins.
		deploy *fakeDeployController
		// model tracks token usage across Incident Commander turns.
		model *meteredProvider
		// conns holds gRPC client connections closed before stopping processes.
		conns []*grpc.ClientConn
		// closed ensures close runs at most once when called explicitly and deferred.
		closed bool
	}
)

// newFakeDeployController constructs an empty scenario-local Deploy Controller fake.
func newFakeDeployController() *fakeDeployController {
	return &fakeDeployController{}
}

// ExecuteRollback records the confirmed rollback and returns its rollback outcome.
func (f *fakeDeployController) ExecuteRollback(_ context.Context, p *gendeploycontroller.ExecuteRollbackPayload) (*gendeploycontroller.ExecuteRollbackResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, rollbackRecord{
		IncidentID:  p.IncidentID,
		ResponderID: p.ResponderID,
		Release:     p.SuspectRelease,
	})
	return &gendeploycontroller.ExecuteRollbackResult{
		IncidentID: p.IncidentID,
		Status:     "rolled_back",
		Release:    p.SuspectRelease,
	}, nil
}

// PinFeatureFlag records the feature-flag kill switch and returns its outcome.
func (f *fakeDeployController) PinFeatureFlag(_ context.Context, p *gendeploycontroller.PinFeatureFlagPayload) (*gendeploycontroller.PinFeatureFlagResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pins = append(f.pins, flagPinRecord{
		IncidentID:  p.IncidentID,
		ResponderID: p.ResponderID,
		FlagKey:     p.FlagKey,
	})
	return &gendeploycontroller.PinFeatureFlagResult{
		IncidentID: p.IncidentID,
		Status:     "flag_pinned",
		FlagKey:    p.FlagKey,
	}, nil
}

// rollbacks returns a copy of all recorded rollbacks and the total call count.
func (f *fakeDeployController) rollbacks() ([]rollbackRecord, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]rollbackRecord, len(f.records))
	copy(out, f.records)
	return out, len(out)
}

// flagPins returns a copy of all recorded feature-flag pins and the total call count.
func (f *fakeDeployController) flagPins() ([]flagPinRecord, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]flagPinRecord, len(f.pins))
	copy(out, f.pins)
	return out, len(out)
}

// startScenarioClients starts a fresh isolated topology scenario and constructs
// generated Goa HTTP/SSE, MCP, and gRPC clients connected to its listeners.
func startScenarioClients(ctx context.Context, h *gentopology.Harness) (_ *scenarioClients, retErr error) {
	metered := newMeteredProvider(scriptedmodel.New())
	deploy := newFakeDeployController()
	sc, err := h.StartScenario(ctx, gentopology.ScenarioOptions{
		Model:            metered,
		DeployController: deploy,
	})
	if err != nil {
		return nil, err
	}
	clients := &scenarioClients{
		scenario: sc,
		deploy:   deploy,
		model:    metered,
	}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, clients.close())
		}
	}()

	intakeAddr := sc.Address("intake", suite.HTTPListener)
	httpCli := &http.Client{Timeout: 45 * time.Second}
	intakeWire := genintakehttp.NewClient("http", intakeAddr, httpCli, goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	clients.intake = genintake.NewClient(intakeWire.IngestAlert(), intakeWire.StreamTimeline(), nil)

	mcpWire := genmcpintake.NewClient("http", intakeAddr, httpCli, goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	mcpCaller, err := genmcpintake.NewCaller(mcpWire, mcpruntime.ClientInfo{Name: "incidents-eval", Version: "1.0.0"}, mcpruntime.InputSupport{}, mcpruntime.HTTPRetryPolicy{})
	if err != nil {
		return nil, fmt.Errorf("connect intake MCP caller: %w", err)
	}
	clients.mcp = mcpCaller

	corrConn, err := grpc.NewClient(sc.Address("correlator", suite.GRPCListener), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("connect correlator gRPC: %w", err)
	}
	clients.conns = append(clients.conns, corrConn)
	corrWire := gencorrelatorgrpc.NewClient(corrConn)
	clients.correlator = gencorrelator.NewClient(corrWire.GetCorrelation())

	cmdConn, err := grpc.NewClient(sc.Address("commander", suite.GRPCListener), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("connect commander gRPC: %w", err)
	}
	clients.conns = append(clients.conns, cmdConn)
	cmdWire := gencommandergrpc.NewClient(cmdConn)
	clients.commander = gencommander.NewClient(cmdWire.TriageIncident(), cmdWire.ConfirmMitigation(), nil, nil)

	return clients, nil
}

// artifacts returns the pinned candidate binary evidence for the scenario.
func (c *scenarioClients) artifacts() []eval.Artifact {
	return c.scenario.Artifacts()
}

// waitCorrelationReady polls correlator's GetCorrelation gRPC endpoint until
// the parallel diagnostic_jobs workers mark the bundle ready.
func (c *scenarioClients) waitCorrelationReady(ctx context.Context, incidentID string) (*gencorrelator.CorrelationBundle, error) {
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()
	for {
		bundle, err := c.correlator.GetCorrelation(ctx, &gencorrelator.GetCorrelationPayload{IncidentID: incidentID})
		if err == nil && bundle.Ready {
			return bundle, nil
		}
		if err != nil && !errorNamed(err, "not_found") {
			return nil, fmt.Errorf("poll correlation bundle for %s: %w", incidentID, err)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for correlation bundle %s: %w", incidentID, ctx.Err())
		case <-ticker.C:
		}
	}
}

// callReadErrorSpans invokes intake's read_error_spans MCP tool over JSON-RPC
// using the generated intake payload and result contracts.
func (c *scenarioClients) callReadErrorSpans(ctx context.Context, req *genintake.ReadErrorSpansPayload) (*genintake.ReadErrorSpansResult, error) {
	payload := struct {
		IncidentID string  `json:"incident_id"`
		Cursor     *string `json:"cursor,omitempty"`
	}{
		IncidentID: req.IncidentID,
		Cursor:     req.Cursor,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	reply, err := c.mcp.CallTool(ctx, mcpruntime.CallRequest{
		Tool:    "read_error_spans",
		Payload: raw,
	})
	if err != nil {
		return nil, err
	}
	var wire struct {
		Spans []struct {
			TraceID      string `json:"trace_id"`
			Operation    string `json:"operation"`
			Release      string `json:"release"`
			ErrorMessage string `json:"error_message"`
		} `json:"spans"`
		Returned   int     `json:"returned"`
		Total      int     `json:"total"`
		Truncated  bool    `json:"truncated"`
		NextCursor *string `json:"next_cursor"`
	}
	if err := json.Unmarshal(reply.StructuredContent, &wire); err != nil {
		return nil, fmt.Errorf("decode read_error_spans result: %w", err)
	}
	spans := make([]*genintake.ErrorSpanItem, len(wire.Spans))
	for i, s := range wire.Spans {
		spans[i] = &genintake.ErrorSpanItem{
			TraceID:      s.TraceID,
			Operation:    s.Operation,
			Release:      s.Release,
			ErrorMessage: s.ErrorMessage,
		}
	}
	return &genintake.ReadErrorSpansResult{
		Spans:      spans,
		Returned:   wire.Returned,
		Total:      wire.Total,
		Truncated:  wire.Truncated,
		NextCursor: wire.NextCursor,
	}, nil
}

// close shuts down gRPC client connections and stops the scenario's processes.
func (c *scenarioClients) close() error {
	if c.closed {
		return nil
	}
	c.closed = true
	var err error
	for _, conn := range c.conns {
		err = errors.Join(err, conn.Close())
	}
	return errors.Join(err, c.scenario.Close())
}

// errorNamed reports whether err is a Goa ServiceError with the given name.
func errorNamed(err error, name string) bool {
	var svcErr *goa.ServiceError
	return errors.As(err, &svcErr) && svcErr.GoaErrorName() == name
}
