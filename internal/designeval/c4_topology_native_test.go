// This native journey exercises the generated Temporal and model gateway
// bindings and a gRPC external fake using the same evaluator command.
package designeval

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/features/model/gateway"
	"goa.design/goa-ai/runtime/agent/model"
	goahttp "goa.design/goa/v3/http"
	"google.golang.org/grpc"

	genpromptsclient "github.com/goadesign/highbay/internal/targetprompt/gen/http/prompts/client"
	genprompts "github.com/goadesign/highbay/internal/targetprompt/gen/prompts"
	"github.com/goadesign/highbay/verify/suite"
)

// c4LiveModel responds to the actual rendered inputs from both live services.
type c4LiveModel struct{}

func (c4LiveModel) Complete(_ context.Context, in *model.Request) (*model.Response, error) {
	return &model.Response{StopReason: "end_turn", Content: []model.Message{{Role: model.ConversationRoleAssistant, Parts: []model.Part{model.TextPart{Text: "model:" + in.Messages[0].Text()}}}}}, nil
}
func (c4LiveModel) Stream(context.Context, *model.Request) (model.Streamer, error) {
	return nil, errors.New("unexpected stream")
}

// verifyGeneratedC4AgentEvaluator uses the native partition's existing
// evaluator and exact tools. The two scenarios and Live share three binaries
// and take about 40 seconds to generate, compile, and run with a warm cache.
func verifyGeneratedC4AgentEvaluator(t *testing.T, evaluator *Evaluator, temporal string) {
	t.Helper()
	server, err := gateway.NewServer(gateway.WithProvider(c4LiveModel{}))
	require.NoError(t, err)
	grpcServer := grpc.NewServer()
	gateway.RegisterGRPCServer(grpcServer, server)
	liveGateway, err := suite.StartScenarioGRPC(grpcServer)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, liveGateway.Close()) })

	fixture := grpcAgentFixture()
	fixture.env = []string{"PATH=" + filepath.Dir(temporal)}
	fixture.liveEnv = append(fixture.env, "HIGHBAY_LIVE_MODEL_GATEWAY="+liveGateway.Address())
	fixture.prepareLive = overrideGeneratedC4LivePrompt
	verifyGeneratedC4Evaluator(t, evaluator, fixture)
}

// overrideGeneratedC4LivePrompt edits only Alerts. The next Intake request
// calls Alerts and asks the model to echo each service's rendered prompt.
func overrideGeneratedC4LivePrompt(t *testing.T, ctx context.Context, ready suite.LiveReady) {
	t.Helper()
	for _, service := range ready.Services {
		require.Equal(t, []string{"incident.summary"}, service.PromptIDs)
	}
	wire := genpromptsclient.NewClient("http", strings.TrimPrefix(ready.Services["alerts"].URL, "http://"), http.DefaultClient, goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	prompts := genprompts.NewClient(wire.ListPrompts(), wire.OverridePrompt())
	saved, err := prompts.OverridePrompt(ctx, &genprompts.OverridePromptPayload{Key: "live-fixture", PromptID: "incident.summary", Template: "only-alerts"})
	require.NoError(t, err)
	assert.NotEmpty(t, saved.Version)
}

// grpcAgentFixture declares the same prompt ID in two agent-hosting commands.
// The model returns scenario-specific evidence from both commands.
func grpcAgentFixture() generatedC4Fixture {
	return generatedC4Fixture{
		design: generatedC4Design("grpc", "", `package design
import (
 . "goa.design/goa/v3/dsl"
 ai "goa.design/goa-ai/dsl"
)
var Intake = Service("intake", func() {
 ai.Agent("intake_summary", "Summarizes incidents", func(){})
 Method("open", func() { Result(String); HTTP(func() { POST("/incidents"); Response(StatusOK) }) })
})
`, `package design
import (
 . "goa.design/goa/v3/dsl"
 ai "goa.design/goa-ai/dsl"
)
var Alerts = Service("alerts", func() {
 ai.Agent("alerts_summary", "Summarizes incidents", func(){})
 Method("status", func() { Result(String); HTTP(func() { GET("/status"); Response(StatusOK) }) })
})
`),
		external: `package design
import . "goa.design/goa/v3/dsl"
var Reading = Type("Reading", func(){
  Meta("struct:pkg:path", "fixture_types")
  Field(1,"value",String)
  Required("value")
})
var _ = Service("metrics", func(){
  Method("read",func(){ Result(Reading); GRPC(func(){}) })
})
`,
		intake: `package intake
import (
 "context"
 genintake "example.com/design/gen/intake"
 "goa.design/goa-ai/runtime/agent/prompt"
 "goa.design/goa-ai/runtime/agent/model"
)
func New(_ context.Context, deps Dependencies) (genintake.Service,func()error,error) {
 if err := deps.Runtime.PromptRegistry.Register(prompt.PromptSpec{ID:"incident.summary",Role:prompt.PromptRoleSystem,Template:"intake"}); err!=nil {return nil,nil,err}
 return &app{deps},func()error{return nil},nil
}
type app struct{deps Dependencies}
func (a *app) Open(ctx context.Context) (string,error) {
 peer,err:=a.deps.Alerts.Status(ctx)
 if err!=nil{return "",err}
 content,err:=a.deps.Runtime.PromptRegistry.Render(ctx,"incident.summary",prompt.Scope{},nil)
 if err!=nil{return "",err}
 client,ok:=a.deps.Runtime.ModelClient("default")
 if !ok{panic("the generated runtime did not register the default model")}
 reply,err:=client.Complete(ctx,&model.Request{Model:"stub",Messages:[]*model.Message{{Role:model.ConversationRoleUser,Parts:[]model.Part{model.TextPart{Text:content.Text}}}}})
 if err!=nil{return "",err}
 return reply.Content[0].Text()+"/"+peer,nil
}
`,
		alerts: `package alerts
import (
 "context"
 genalerts "example.com/design/gen/alerts"
 "goa.design/goa-ai/runtime/agent/prompt"
 "goa.design/goa-ai/runtime/agent/model"
)
func New(_ context.Context, deps Dependencies) (genalerts.Service,func()error,error) {
 if err := deps.Runtime.PromptRegistry.Register(prompt.PromptSpec{ID:"incident.summary",Role:prompt.PromptRoleSystem,Template:"alerts"}); err!=nil {return nil,nil,err}
 return &app{deps},func()error{return nil},nil
}
type app struct{deps Dependencies}
func (a *app) Status(ctx context.Context) (string,error) {
 peer,err:=a.deps.Metrics.Read(ctx)
 if err!=nil{return "",err}
 content,err:=a.deps.Runtime.PromptRegistry.Render(ctx,"incident.summary",prompt.Scope{},nil)
 if err!=nil{return "",err}
 client,ok:=a.deps.Runtime.ModelClient("default")
 if !ok{panic("the generated runtime did not register the default model")}
 reply,err:=client.Complete(ctx,&model.Request{Model:"stub",Messages:[]*model.Message{{Role:model.ConversationRoleUser,Parts:[]model.Part{model.TextPart{Text:content.Text}}}}})
 if err!=nil{return "",err}
 return reply.Content[0].Text()+"/"+peer,nil
}
`,
		metricsClient: `package metrics
import (
 "context"
 "errors"
 "google.golang.org/grpc"
 "google.golang.org/grpc/credentials/insecure"
 "google.golang.org/protobuf/types/known/emptypb"
 "google.golang.org/protobuf/types/known/wrapperspb"
)
type Client interface{ Read(context.Context)(string,error) }
type api struct{ addr string }
func New(addr string) Client {return &api{addr}}
func (a *api) Read(ctx context.Context)(value string, retErr error){
 conn,err:=grpc.NewClient(a.addr,grpc.WithTransportCredentials(insecure.NewCredentials()))
 if err!=nil{return "",err}
 defer func(){retErr=errors.Join(retErr,conn.Close())}()
 out:=new(wrapperspb.StringValue)
 err=conn.Invoke(ctx,"/metrics.Metrics/Read",&emptypb.Empty{},out)
 return out.Value,err
}
`,
		hooks: `package acceptance
import (
 "context"
 "encoding/json"
 "errors"
 "fmt"
 "io"
 "net/http"
 "github.com/goadesign/highbay/verify/suite"
 "goa.design/goa-ai/eval"
 genfixturetypes "example.com/design/eval/gen/fixture_types"
 "goa.design/goa-ai/runtime/agent/model"
 "example.com/design/eval/gen/topology"
)
` + generatedC4Hooks + `type scripted struct{ prefix string }
func (s scripted) Complete(_ context.Context,in *model.Request)(*model.Response,error){
 return &model.Response{StopReason:"end_turn",Content:[]model.Message{{Role:model.ConversationRoleAssistant,Parts:[]model.Part{model.TextPart{Text:s.prefix+":"+in.Messages[0].Text()}}}}},nil
}
func (s scripted) Stream(context.Context,*model.Request)(model.Streamer,error){return nil,errors.New("unexpected stream")}
type metrics struct{ value string }
func (m *metrics) Read(context.Context) (*genfixturetypes.Reading,error) { return &genfixturetypes.Reading{Value:m.value},nil }
func LiveOptions() topology.ScenarioOptions { return topology.ScenarioOptions{Metrics:&metrics{value:"live"}} }
func (h *Hooks) check(ctx context.Context, expected string) (_ eval.Result, retErr error) {
  fixture := &metrics{value:expected}
  sc, err := h.h.StartScenario(ctx, topology.ScenarioOptions{Metrics:fixture, Model:scripted{prefix:expected}})
  if err != nil { return eval.Result{}, err }
  defer func(){retErr=errors.Join(retErr,sc.Close())}()
` + generatedC4Request + `  return eval.Result{Artifacts:sc.Artifacts(), Checks:[]eval.Check{{Name:"scenario_evidence",Passed:evidence==expected+":intake/"+expected+":alerts/"+expected && sc.Metrics==fixture}}}, nil
}
`,
		liveEvidence: "model:intake/model:only-alerts/live",
	}
}

// c4CompiledPulseService supplies the authored service package used to build
// the generated Correlator command. The endpoint behavior belongs to the
// native client probes. Here the actual command must type-check both a stream
// reader and a worker pool and pass the dispatcher into this factory.
const c4CompiledPulseService = `package correlator
import (
 "context"
 "errors"

 gencorrelator "example.com/incidents/gen/correlator"
 jobmocks "example.com/incidents/services/correlator/clients/diagnostic_jobs/mocks"
 streammocks "example.com/incidents/services/correlator/clients/incident_events/mocks"
)
type fixture struct{gencorrelator.Service}
func New(_ context.Context, deps Dependencies) (gencorrelator.Service,func()error,error) {
 if deps.DiagnosticJobsDispatcher == nil {return nil,nil,errors.New("missing diagnostic jobs dispatcher")}
 deps.DiagnosticJobsRegisterWorker(&jobmocks.JobHandler{})
 deps.IncidentEventsRegisterReader(&streammocks.Handler{})
 return &fixture{},nil,nil
}
`
