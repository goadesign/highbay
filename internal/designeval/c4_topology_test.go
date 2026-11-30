// This test runs generated service commands and the independent evaluator.
package designeval

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/verify/suite"
	"goa.design/goa-ai/eval"
)

// TestGeneratedC4Evaluator builds two candidate commands and one evaluator.
// Two concurrent scenarios traverse the same C4 relationships with different
// fake replies. The live launch then serves the same commands with its own
// fixture. The focused test took 35 seconds with a warm Go cache.
func TestGeneratedC4Evaluator(t *testing.T) {
	if testing.Short() {
		t.Skip("runs generated service and evaluator binaries")
	}
	module := testmodule.Module(t, "example.com/design", "", map[string]string{
		"design/design.go": `package design
import (
 _ "example.com/design/diagram/model"
 . "goa.design/goa/v3/dsl"
)
var _ = API("Incidents", func() {})
`,
		"services/intake/design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var Intake = Service("intake", func() {
 Method("open", func() { Result(String); HTTP(func() { POST("/incidents"); Response(StatusOK) }) })
})
`,
		"services/alerts/design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var Alerts = Service("alerts", func() {
 Method("status", func() { Result(String); HTTP(func() { GET("/status"); Response(StatusOK) }) })
})
`,
		"diagram/model/model.go": `package model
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
   Uses(metrics,"Reads evidence",func(){ Transport("http"); Calls("read") })
  })
  Container(intake.Intake, "Intake", func() {
   Key("entry")
   Uses(worker, "Reads alert status", func() {
    Transport("http")
    Calls("status")
   })
  })
 })
 Person("Responder", "Opens an incident", func() {
   Uses("Incidents/Intake", "Opens incidents")
 })
})
`,
	})
	manifests := map[string]string{"go.mod": module["go.mod"], "go.sum": module["go.sum"]}
	delete(module, "go.mod")
	delete(module, "go.sum")
	system, err := testEvaluator.EvaluateSystem(t.Context(), module, manifests)
	require.NoError(t, err)
	require.NotEmpty(t, system.ModelJSON)
	base := ContractFilesClosure{Files: module, Manifests: manifests, DesignDeps: system.DesignDeps}
	dir, files := stageSuiteFixture(t, base)
	files["design/externals.go"] = `package design
import . "goa.design/goa/v3/dsl"
var _ = Service("metrics", func(){
  Method("read",func(){ Result(String); HTTP(func(){ GET("/evidence"); Response(StatusOK) }) })
})
`
	require.NoError(t, stageSnapshot(dir, map[string]string{"design/externals.go": files["design/externals.go"]}))
	generated, err := testEvaluator.GenerateSuite(t.Context(), base, files)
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
		"acceptance/hooks.go": `package acceptance
import (
 "context"
 "encoding/json"
 "errors"
 "fmt"
 "net/http"
 "github.com/goadesign/highbay/verify/suite"
 "goa.design/goa-ai/eval"
 "example.com/design/eval/gen/topology"
)
type Hooks struct{ h *topology.Harness }
func New(h *topology.Harness) *Hooks { return &Hooks{h:h} }
func (h *Hooks) IntakeAcceptsAlert(ctx context.Context) (eval.Result,error) { return h.check(ctx, "first") }
func (h *Hooks) MitigationRequiresConfirmation(ctx context.Context) (eval.Result,error) { return h.check(ctx, "second") }
type metrics struct{ value string }
func (m *metrics) Read(context.Context) (string,error) { return m.value,nil }
func LiveOptions() topology.ScenarioOptions { return topology.ScenarioOptions{Metrics:&metrics{value:"live"}} }
func (h *Hooks) check(ctx context.Context, expected string) (_ eval.Result, retErr error) {
  fixture := &metrics{value:expected}
  sc, err := h.h.StartScenario(ctx, topology.ScenarioOptions{Metrics:fixture})
  if err != nil { return eval.Result{}, err }
  defer func(){retErr=errors.Join(retErr,sc.Close())}()
  request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+sc.Address("intake",suite.HTTPListener)+"/incidents", nil)
  if err != nil { return eval.Result{}, err }
  reply, err := http.DefaultClient.Do(request)
  if err != nil { return eval.Result{}, err }
  var evidence string
  if err := errors.Join(json.NewDecoder(reply.Body).Decode(&evidence), reply.Body.Close()); err != nil { return eval.Result{}, err }
  if reply.StatusCode != http.StatusOK { return eval.Result{}, fmt.Errorf("forwarded alert status = %d", reply.StatusCode) }
  return eval.Result{Artifacts:sc.Artifacts(), Checks:[]eval.Check{{Name:"scenario_evidence",Passed:evidence==expected && sc.Metrics==fixture}}}, nil
}
`,
	}))
	binary := filepath.Join(dir, "evaluator")
	build := exec.CommandContext(t.Context(), "go", "build", "-mod=mod", "-o", binary, "./gen/cmd/design-evals")
	build.Dir = dir
	build.Env = append(goEnv(), "GOWORK=off", "GOPROXY=off", "GOCACHE="+testmodule.CompilerCache(t))
	out, err := build.CombinedOutput()
	require.NoError(t, err, "%s", out)
	describe := exec.CommandContext(t.Context(), binary, "--describe")
	describe.Env = []string{}
	out, err = describe.CombinedOutput()
	require.NoError(t, err, "%s", out)
	var declaration suite.Declaration
	require.NoError(t, json.Unmarshal(out, &declaration))
	assert.Equal(t, "incident_checks", declaration.ID)
	stagedSystem := filepath.Dir(dir)
	source := make(map[string]string)
	for name, data := range module {
		source[name] = data
	}
	source["go.mod"], source["go.sum"] = manifests["go.mod"], manifests["go.sum"]
	candidateFiles := make(map[string]string)
	candidateFiles["services/intake/service.go"] = `package intake
import (
 "context"
 genintake "example.com/design/gen/intake"
)
func New(_ context.Context, deps Dependencies) (genintake.Service,func()error,error) {
 return &app{deps},func()error{return nil},nil
}
type app struct{deps Dependencies}
func (a *app) Open(ctx context.Context) (string,error) { return a.deps.Alerts.Status(ctx) }
`
	candidateFiles["services/alerts/service.go"] = `package alerts
import (
 "context"
 genalerts "example.com/design/gen/alerts"
)
func New(_ context.Context, deps Dependencies) (genalerts.Service,func()error,error) {
 return &app{deps},func()error{return nil},nil
}
type app struct{deps Dependencies}
func (a *app) Status(ctx context.Context) (string,error){return a.deps.Metrics.Read(ctx)}
`
	candidateFiles["services/alerts/clients/metrics/client.go"] = `package metrics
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
`
	require.NoError(t, stageSnapshot(stagedSystem, candidateFiles))
	require.NoError(t, os.WriteFile(filepath.Join(stagedSystem, "go.mod"), []byte(manifests["go.mod"]+highbayRequire), 0o600))
	authoredRuntime := testmodule.WithFile(source, "services/alerts/clients/metrics/client.go", candidateFiles["services/alerts/clients/metrics/client.go"])
	candidateCode, err := testEvaluator.Generate(t.Context(), authoredRuntime)
	require.NoError(t, err)
	require.Contains(t, candidateCode, "services/intake/cmd/intake/main.go")
	project, err := os.OpenRoot(stagedSystem)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, project.Close()) })
	_, err = genpublish.Publish(t.Context(), project, candidateCode)
	require.NoError(t, err)
	for _, name := range []string{"intake", "alerts"} {
		candidateBuild := exec.CommandContext(t.Context(), "go", "build", "-mod=mod", "-o", filepath.Join(dir, name), "./services/"+name+"/cmd/"+name)
		candidateBuild.Dir = stagedSystem
		candidateBuild.Env = build.Env
		out, err := candidateBuild.CombinedOutput()
		require.NoError(t, err, "%s", out)
	}
	args := []string{"--artifact", "intake=" + filepath.Join(dir, "intake"), "--artifact", "alerts=" + filepath.Join(dir, "alerts")}
	run := exec.CommandContext(t.Context(), binary, args...)
	run.Env = []string{}
	out, err = run.CombinedOutput()
	require.NoError(t, err, "%s", out)
	var report eval.Report
	require.NoError(t, json.Unmarshal(out, &report))
	assert.True(t, report.Passed)
	require.Len(t, report.Scenarios, 2)
	assertGeneratedC4Live(t, binary, args)
}

// assertGeneratedC4Live waits for the ready line from the real evaluator,
// calls the selected public entry, then stops the entire live copy.
func assertGeneratedC4Live(t *testing.T, binary string, args []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	run := exec.CommandContext(ctx, binary, append([]string{"--live"}, args...)...)
	run.Env = []string{suite.LiveKeyEnv + "=live-fixture"}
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
	require.NoError(t, err)
	ready, err := suite.DecodeLiveReady(line)
	require.NoError(t, err)
	assert.Len(t, ready.Services, 2)
	assert.Equal(t, ready.Services["intake"].URL, ready.URL)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, ready.URL+"/incidents", nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	var evidence string
	require.NoError(t, errors.Join(json.NewDecoder(response.Body).Decode(&evidence), response.Body.Close()))
	assert.Equal(t, "live", evidence)
	require.NoError(t, run.Process.Signal(os.Interrupt))
	err = run.Wait()
	require.NoError(t, err, "%s", diagnostics.String())
}
