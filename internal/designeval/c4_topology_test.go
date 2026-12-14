// This test runs generated service commands and the independent evaluator.
package designeval

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/verify/suite"
	"goa.design/goa-ai/eval"
)

// generatedC4Fixture supplies authored code and expectations for one system run.
type generatedC4Fixture struct {
	design             map[string]string
	poolDesign         string
	external           string
	metricsClient      string
	intake             string
	alerts             string
	hooks              string
	env                []string
	environment        string
	liveEnv            []string
	liveEvidence       string
	holdUnreadLiveConn bool
	prepareLive        func(*testing.T, context.Context, suite.LiveReady)
}

// TestGeneratedC4Evaluator runs two concurrent scenarios and a separate live
// copy against generated HTTP and MCP services and an HTTP fake without a Goa
// declaration. Both scenarios and Live share the compiled binaries. The check
// takes about 30 seconds with a warm Go cache.
func TestGeneratedC4Evaluator(t *testing.T) {
	verifyGeneratedC4Evaluator(t, testEvaluator, httpMCPFixture())
}

// verifyGeneratedC4Evaluator builds both candidate commands and one separately
// compiled evaluator. It starts the executable's real suite and live entrypoints.
func verifyGeneratedC4Evaluator(t *testing.T, evaluator *Evaluator, fixture generatedC4Fixture) {
	t.Helper()
	if testing.Short() {
		t.Skip("runs generated service and evaluator binaries")
	}
	const metricsPath = "services/alerts/clients/metrics/client.go"
	authored := maps.Clone(fixture.design)
	authored[metricsPath] = fixture.metricsClient
	module := testmodule.Module(t, "example.com/design", "", authored)
	if fixture.poolDesign != "" {
		const story = "github.com/goadesign/highbay/story"
		module["go.mod"] += "\nrequire " + story + " " + testmodule.HighbayVersion(t, story) + "\n"
		module["design/pool.go"] = fixture.poolDesign
		module = testmodule.Tidy(t, module)
	}
	delete(module, metricsPath)
	manifests := map[string]string{"go.mod": module["go.mod"], "go.sum": module["go.sum"]}
	delete(module, "go.mod")
	delete(module, "go.sum")
	done := b78Phase(t, "c4 EvaluateSystem")
	system, err := evaluator.EvaluateSystem(t.Context(), module, manifests)
	done()
	require.NoError(t, err)
	require.NotEmpty(t, system.ModelJSON)
	base := ContractFilesClosure{Files: module, Manifests: manifests, DesignDeps: system.DesignDeps}
	dir, files := stageSuiteFixture(t, base)
	if fixture.external != "" {
		files["design/externals.go"] = fixture.external
		require.NoError(t, stageSnapshot(dir, map[string]string{"design/externals.go": fixture.external}))
	}
	done = b78Phase(t, "c4 GenerateSuite")
	generated, err := evaluator.GenerateSuite(t.Context(), base, files)
	done()
	require.NoError(t, err)
	const launcher = "gen/topology/cluster_gen.go"
	require.Contains(t, generated, launcher)
	assert.Contains(t, string(generated[launcher]), `"HIGHBAY_SERVICE_ALERTS_HTTP_ADDR=" + address("alerts", suite.HTTPListener)`)
	assert.Contains(t, string(generated[launcher]), `URL: registry["intake"].URL`)
	require.Contains(t, generated, "gen/cmd/design-evals/main.go")
	staged := make(map[string]string)
	for name, content := range generated {
		staged[name] = string(content)
	}
	require.NoError(t, stageSnapshot(dir, staged))
	root, err := filepath.Abs("../..")
	require.NoError(t, err)
	highbayRequire := "\nrequire github.com/goadesign/highbay v0.0.0\nreplace github.com/goadesign/highbay => " + root + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte(files["go.mod"]+highbayRequire), 0o600))
	require.NoError(t, stageSnapshot(dir, map[string]string{
		"acceptance/hooks.go": fixture.hooks,
	}))
	binary := filepath.Join(dir, "evaluator")
	tidyEnv := append(goEnv(), "GOWORK=off", "GOCACHE="+testmodule.CompilerCache(t))
	build := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "-o", binary, "./gen/cmd/design-evals")
	build.Dir = dir
	build.Env = append(slices.Clone(tidyEnv), "GOPROXY=off")
	done = b78Phase(t, "c4 tidy evaluator module")
	tidyC4Fixture(t, dir, tidyEnv)
	done()
	done = b78Phase(t, "c4 build evaluator binary")
	out, err := build.CombinedOutput()
	done()
	require.NoError(t, err, "%s", out)
	describe := exec.CommandContext(t.Context(), binary, "--describe")
	describe.Env = []string{}
	out, err = describe.CombinedOutput()
	require.NoError(t, err, "%s", out)
	var declaration suite.Declaration
	require.NoError(t, json.Unmarshal(out, &declaration))
	assert.Equal(t, "incident_checks", declaration.ID)
	assert.Equal(t, fixture.environment, declaration.Environment)
	stagedSystem := filepath.Dir(dir)
	source := maps.Clone(module)
	source["go.mod"], source["go.sum"] = manifests["go.mod"], manifests["go.sum"]
	candidateFiles := map[string]string{
		"services/intake/service.go": fixture.intake,
		"services/alerts/service.go": fixture.alerts,
		metricsPath:                  fixture.metricsClient,
	}
	require.NoError(t, stageSnapshot(stagedSystem, candidateFiles))
	require.NoError(t, os.WriteFile(filepath.Join(stagedSystem, "go.mod"), []byte(manifests["go.mod"]+highbayRequire), 0o600))
	authoredRuntime := testmodule.WithFile(source, metricsPath, fixture.metricsClient)
	done = b78Phase(t, "c4 candidate Generate")
	candidateCode, err := evaluator.Generate(t.Context(), authoredRuntime)
	done()
	require.NoError(t, err)
	require.Contains(t, candidateCode, "services/intake/cmd/intake/main.go")
	project, err := os.OpenRoot(stagedSystem)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, project.Close()) })
	_, err = genpublish.Publish(t.Context(), project, candidateCode)
	require.NoError(t, err)
	done = b78Phase(t, "c4 tidy candidate module")
	tidyC4Fixture(t, stagedSystem, tidyEnv)
	done()
	// Compile the shared dependency graph once for both commands.
	candidateBuild := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "-o", dir,
		"./services/intake/cmd/intake", "./services/alerts/cmd/alerts")
	candidateBuild.Dir, candidateBuild.Env = stagedSystem, build.Env
	done = b78Phase(t, "c4 build candidate commands")
	out, err = candidateBuild.CombinedOutput()
	done()
	require.NoError(t, err, "%s", out)
	args := []string{"--artifact", "intake=" + filepath.Join(dir, "intake"), "--artifact", "alerts=" + filepath.Join(dir, "alerts")}
	run := exec.CommandContext(t.Context(), binary, args...)
	run.Env = fixture.env
	done = b78Phase(t, "c4 run evaluator (temporal)")
	out, err = run.CombinedOutput()
	done()
	require.NoError(t, err, "%s", out)
	var report eval.Report
	require.NoError(t, json.Unmarshal(out, &report))
	assert.True(t, report.Passed)
	require.Len(t, report.Scenarios, 2)
	done = b78Phase(t, "c4 live assert")
	assertGeneratedC4Live(t, binary, args, fixture)
	done()
}

// b78Phase times one step of the generated-C4 or protobuf incident
// verification. Temporary B78 measurement tooling: deleted before the PR.
func b78Phase(t *testing.T, name string) func() {
	t.Helper()
	start := time.Now()
	return func() {
		t.Helper()
		t.Logf("B78PHASE %-30s %v", name, time.Since(start))
	}
}

// tidyC4Fixture prepares only the private test module. Builds thereafter use
// the same manifest restrictions as verification of a candidate.
func tidyC4Fixture(t *testing.T, dir string, env []string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "mod", "tidy")
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
}

// assertGeneratedC4Live waits for the ready line from the real evaluator,
// calls the selected public entry, then stops the entire live copy.
func assertGeneratedC4Live(t *testing.T, binary string, args []string, fixture generatedC4Fixture) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	run := exec.CommandContext(ctx, binary, append([]string{"--live"}, args...)...)
	run.Env = append([]string{suite.LiveKeyEnv + "=live-fixture"}, fixture.liveEnv...)
	var diagnostics bytes.Buffer
	run.Stderr = &diagnostics
	stdout, err := run.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, run.Start())
	t.Cleanup(func() {
		if run.ProcessState == nil {
			err := run.Process.Kill()
			if err != nil && !errors.Is(err, os.ErrProcessDone) {
				t.Error(err)
			}
			var exit *exec.ExitError
			if err := run.Wait(); err != nil && !errors.As(err, &exit) {
				t.Error(err)
			}
		}
	})

	line, err := bufio.NewReaderSize(stdout, 16<<10).ReadSlice(10)
	if err != nil {
		signalErr := run.Process.Signal(os.Interrupt)
		if errors.Is(signalErr, os.ErrProcessDone) {
			signalErr = nil
		}
		waitErr := run.Wait()
		t.Fatalf("read the evaluator's ready line: %v\n%s", errors.Join(err, signalErr, waitErr), diagnostics.String())
	}
	ready, err := suite.DecodeLiveReady(line)
	require.NoError(t, err)
	assert.Len(t, ready.Services, 2)
	assert.Equal(t, ready.Services["intake"].URL, ready.URL)
	if fixture.prepareLive != nil {
		fixture.prepareLive(t, ctx, ready)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, ready.URL+"/incidents", nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	var evidence string
	require.NoError(t, errors.Join(json.NewDecoder(response.Body).Decode(&evidence), response.Body.Close()))
	assert.Equal(t, fixture.liveEvidence, evidence)
	if fixture.holdUnreadLiveConn {
		// Dial an unread TCP socket, then complete a fresh non-keepalive /livez
		// request behind it on the same listener so http.Server.Serve's single
		// Accept loop has provably recorded StateNew before SIGINT arrives.
		var dialer net.Dialer
		unreadConn, err := dialer.DialContext(ctx, "tcp", strings.TrimPrefix(ready.URL, "http://"))
		require.NoError(t, err)
		t.Cleanup(func() {
			if closeErr := unreadConn.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
				t.Errorf("close unread live probe socket: %v", closeErr)
			}
		})
		barrierReq, err := http.NewRequestWithContext(ctx, http.MethodGet, ready.URL+"/livez", nil)
		require.NoError(t, err)
		barrierClient := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		barrierResp, err := barrierClient.Do(barrierReq)
		require.NoError(t, err)
		require.NoError(t, barrierResp.Body.Close())
		require.Equal(t, http.StatusOK, barrierResp.StatusCode)
	}
	require.NoError(t, run.Process.Signal(os.Interrupt))
	err = run.Wait()
	require.NoError(t, err, "%s", diagnostics.String())
}

// generatedC4Design shares the two-service model across both transport profiles.
func generatedC4Design(transport, route, intake, alerts string) map[string]string {
	return map[string]string{
		"design/design.go": `package design
import (
 _ "example.com/design/diagram/model"
 . "goa.design/goa/v3/dsl"
)
var _ = API("Incidents", func() {})
`,
		"services/intake/design/design.go": intake,
		"services/alerts/design/design.go": alerts,
		"diagram/model/model.go": fmt.Sprintf(`package model
import (
 alerts "example.com/design/services/alerts/design"
 intake "example.com/design/services/intake/design"
 . "goa.design/model/dsl"
)
var _ = Design("Incidents", func() {
 metrics := SoftwareSystem("Telemetry", "Reports incident evidence", func() {
  Key("metrics")
  External()
 })
 SoftwareSystem("Incidents", "Coordinates response", func() {
  worker := Container(alerts.Alerts, "Alerts", func() {
   Key("worker")
   Uses(metrics,"Reads evidence",func(){ Transport(%q); Calls("read") })
  })
  Container(intake.Intake, "Intake", func() {
   Key("entry")
   Uses(worker, "Reads alert status", func() {
    Transport("http")
    Calls("status")
   })%s
  })
 })
 Person("Responder", "Opens an incident", func() {
   Uses("Incidents/Intake", "Opens incidents")
 })
})
`, transport, route),
	}
}

// generatedC4Hooks connects both test profiles to the owning Story scenarios.
const generatedC4Hooks = `
type Hooks struct{ h *topology.Harness }
func New(h *topology.Harness) *Hooks { return &Hooks{h:h} }
func (h *Hooks) IntakeAcceptsAlert(ctx context.Context) (eval.Result,error) { return h.check(ctx, "first") }
func (h *Hooks) MitigationRequiresConfirmation(ctx context.Context) (eval.Result,error) { return h.check(ctx, "second") }
`

// generatedC4Request calls the real public service and decodes its evidence.
const generatedC4Request = `
  request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+sc.Address("intake",suite.HTTPListener)+"/incidents", nil)
  if err != nil { return eval.Result{}, err }
  reply, err := http.DefaultClient.Do(request)
  if err != nil { return eval.Result{}, err }
  if reply.StatusCode != http.StatusOK {
    data, err := io.ReadAll(reply.Body)
    return eval.Result{}, errors.Join(fmt.Errorf("forwarded alert status = %d: %s", reply.StatusCode, data), err, reply.Body.Close())
  }
  var evidence string
  if err := errors.Join(json.NewDecoder(reply.Body).Decode(&evidence), reply.Body.Close()); err != nil { return eval.Result{}, err }
`

// httpMCPFixture makes the public service use both a peer HTTP client and a
// route-bound MCP caller against the same peer in Verify and Live.
func httpMCPFixture() generatedC4Fixture {
	return generatedC4Fixture{
		design: generatedC4Design("http", `
   Uses(worker, "Read organization",func(){
    Transport("mcp"); Calls("read_organization"); Prop("clientPackage","alerts_mcp")
   })`, `package design
import . "goa.design/goa/v3/dsl"
var Intake = Service("intake", func() {
 Method("open", func() { Result(String); HTTP(func() { POST("/incidents"); Response(StatusOK) }) })
})
`, `package design
import (
 . "goa.design/goa/v3/dsl"
 . "goa.design/goa-ai/dsl"
)
var Alerts = Service("alerts", func() {
 MCP("alerts-mcp", "1.0.0")
 JSONRPC(func(){POST("/organizations/{organization}/mcp")})
 Method("read_organization",func(){
    Result(func(){Attribute("org", String); Required("org")})
    Tool("read_organization", "Read assigned organization")
 })
 Method("status", func() { Result(String); HTTP(func() { GET("/status"); Response(StatusOK) }) })
})
`),
		intake: `package intake
import (
 "context"
 genintake "example.com/design/gen/intake"
)
func New(_ context.Context, deps Dependencies) (genintake.Service,func()error,error) {
 return &app{deps},nil,nil
}
type app struct{deps Dependencies}
func (a *app) Open(ctx context.Context) (string,error) {
 org,err:=a.deps.AlertsMcp.ReadOrganization(ctx)
 if err!=nil{return "",err}
 status,err:=a.deps.Alerts.Status(ctx)
 return org.Org+"/"+status,err
}
`,
		alerts: `package alerts
import (
 "context"
 "time"
 genalerts "example.com/design/gen/alerts"
)
func New(_ context.Context, deps Dependencies) (genalerts.Service,func()error,error) {
 return &app{deps},func()error{
  ctx,cancel:=context.WithTimeout(context.Background(),time.Second)
  defer cancel()
  _,err:=deps.Metrics.Read(ctx)
  return err
 },nil
}
type app struct{deps Dependencies}
func (a *app) Status(ctx context.Context) (string,error){return a.deps.Metrics.Read(ctx)}
func (a *app) ReadOrganization(ctx context.Context)(*genalerts.ReadOrganizationResult,error){
 return &genalerts.ReadOrganizationResult{Org:"organization"},nil
}
`,
		metricsClient: `package metrics
import (
 "context"
 "encoding/json"
 "errors"
 "net/http"
)
type Client interface{ Read(context.Context)(string,error) }
type api struct{ addr string }
func New(addr string) Client {return &api{addr}}
func (a *api) Read(ctx context.Context)(string,error){
 req,err:=http.NewRequestWithContext(ctx,http.MethodGet,"http://"+a.addr+"/evidence",nil)
 if err!=nil{return "",err}
 resp,err:=http.DefaultClient.Do(req)
 if err!=nil{return "",err}
 var evidence string
 return evidence,errors.Join(json.NewDecoder(resp.Body).Decode(&evidence),resp.Body.Close())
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
 "strings"
 "github.com/goadesign/highbay/verify/suite"
 "goa.design/goa-ai/eval"
 "example.com/design/eval/gen/topology"
)
` + generatedC4Hooks + `type metrics struct{ value string }
func (m *metrics) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
 if err:=json.NewEncoder(w).Encode(m.value);err!=nil {http.Error(w,err.Error(),http.StatusInternalServerError)}
}
func LiveOptions() topology.ScenarioOptions { return topology.ScenarioOptions{Metrics:&metrics{value:"live"},AlertsMCPOrganization:"live-org"} }
func (h *Hooks) check(ctx context.Context, expected string) (_ eval.Result, retErr error) {
  fixture := &metrics{value:expected}
  invalid, err := h.h.StartScenario(ctx, topology.ScenarioOptions{Metrics:fixture})
  if err == nil {
    return eval.Result{}, errors.Join(errors.New("missing MCP organization started a scenario"), invalid.Close())
  }
  if !strings.Contains(err.Error(), "ScenarioOptions.AlertsMCPOrganization") {
    return eval.Result{}, err
  }
  sc, err := h.h.StartScenario(ctx, topology.ScenarioOptions{Metrics:fixture,AlertsMCPOrganization:expected+"-org"})
  if err != nil { return eval.Result{}, err }
  defer func(){retErr=errors.Join(retErr,sc.Close())}()
` + generatedC4Request + `  return eval.Result{Artifacts:sc.Artifacts(), Checks:[]eval.Check{{Name:"scenario_evidence",Passed:evidence=="organization/"+expected && sc.Metrics==fixture}}}, nil
}
`,
		environment:        "service-test",
		liveEvidence:       "organization/live",
		holdUnreadLiveConn: true,
	}
}
