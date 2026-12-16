//go:build e2e && docker

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/testmodule"
)

const (
	studioJourneyModule = "example.com/ticketrouting"
	// Generated service and evaluation programs use these public runner APIs.
	studioJourneyRuntime = testmodule.StudioHighbayVersion
)

// studioJourneyServices lists the HTTP path in request order.
var studioJourneyServices = []string{"intake", "triage", "audit"}

// studioJourneySeed commits only the two modules. The Guide adds all four
// design layers in its draft, so all three services need a Builder.
func (j *wholeJourney) studioJourneySeed(t *testing.T) map[string]string {
	t.Helper()
	design := studioJourneyDesign()
	story := "github.com/goadesign/highbay/story"
	mod := testmodule.ModuleSeed(t, studioJourneyModule, "", design)
	mod["go.mod"] += "\nrequire " + story + " " + testmodule.HighbayVersion(t, story) +
		"\nrequire github.com/goadesign/highbay " + studioJourneyRuntime + "\n"
	for _, dependency := range []string{"goa.design/clue", "go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"} {
		mod["go.mod"] += "\nrequire " + dependency + " " + testmodule.HighbayVersion(t, dependency) + "\n"
	}
	// Seed the graph the generated launchers and HTTP adapters will use.
	const runtimeImports = `package dependencies

import (
	_ "github.com/goadesign/highbay/verify/service"
	_ "go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	_ "goa.design/clue/clue"
	_ "goa.design/clue/health"
)
`
	mod["internal/dependencies/runtime.go"] = runtimeImports
	mod = testmodule.Tidy(t, mod)

	// Resolve the evaluator against exactly the parent graph it will read
	// during generation and acceptance.
	staged := t.TempDir()
	for name, content := range mod {
		writeJourneyFile(t, filepath.Join(staged, name), content)
	}
	evalDir := filepath.Join(staged, "eval")
	suiteMod := strings.Replace(mod["go.mod"], "module "+studioJourneyModule+"\n", "module "+studioJourneyModule+"/eval\n", 1) +
		"\nrequire goa.design/goa-ai " + testmodule.HighbayVersion(t, "goa.design/goa-ai") + "\n" +
		"\nrequire " + studioJourneyModule + " v0.0.0\nreplace " + studioJourneyModule + " => ..\n"
	systemImport := "package design\n\nimport _ \"" + studioJourneyModule + "/design\"\n"
	writeJourneyFile(t, filepath.Join(evalDir, "go.mod"), suiteMod)
	writeJourneyFile(t, filepath.Join(evalDir, "design/suite.go"), studioJourneySuite)
	writeJourneyFile(t, filepath.Join(evalDir, "design/system.go"), systemImport)
	writeJourneyFile(t, filepath.Join(evalDir, "internal/dependencies/runtime.go"),
		"package dependencies\n\nimport _ \"github.com/goadesign/highbay/verify/suite\"\n")
	tidy := exec.CommandContext(stepContext(t, journeyStepWait), "go", "mod", "tidy")
	tidy.Dir = evalDir
	tidy.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local", "GOFLAGS=-mod=mod")
	out, err := tidy.CombinedOutput()
	require.NoError(t, err, "%s", out)

	dir := filepath.Join(j.workspace, "ticket-routing")
	writeJourneyFile(t, filepath.Join(dir, "go.mod"), mod["go.mod"])
	writeJourneyFile(t, filepath.Join(dir, "go.sum"), mod["go.sum"])
	writeJourneyFile(t, filepath.Join(dir, "internal/dependencies/runtime.go"), runtimeImports)
	writeJourneyFile(t, filepath.Join(dir, "eval/go.mod"), readJourneyFile(t, filepath.Join(evalDir, "go.mod")))
	writeJourneyFile(t, filepath.Join(dir, "eval/go.sum"), readJourneyFile(t, filepath.Join(evalDir, "go.sum")))
	writeJourneyFile(t, filepath.Join(dir, "eval/design/suite.go"), studioJourneySuite)
	// Suite generation evaluates the parent design from the agreed commit.
	writeJourneyFile(t, filepath.Join(dir, "eval/design/system.go"), systemImport)
	writeJourneyFile(t, filepath.Join(dir, ".gitignore"), ".highbay*/\n")
	runTestGit(t, dir, "init", "-b", "main")
	seedRepoGitIdentity(t, dir)
	physical, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	j.dir = physical
	j.projectCommit = journeyCommitAll(t, dir, "Seed the system and evaluation modules")
	return design
}

// studioJourneyDesign gives each domain area its own service. The public
// intake method calls triage, which calls audit using generated HTTP clients.
func studioJourneyDesign() map[string]string {
	files := map[string]string{
		"docs/design/index.md":      "# Ticket routing\n\nSubmit a ticket through @method:intake.open.\n",
		"design/stories/routing.go": studioJourneyStory,
	}
	var imports, modelImports, containers strings.Builder
	for i, service := range studioJourneyServices {
		fmt.Fprintf(&imports, "\t_ %q\n", studioJourneyModule+"/services/"+service+"/design")
		fmt.Fprintf(&modelImports, "\t%s %q\n", service, studioJourneyModule+"/services/"+service+"/design")
		method, verb, path := "status", "GET", "/status"
		if i == 0 {
			method, verb, path = "open", "POST", "/tickets"
		}
		files["services/"+service+"/design/design.go"] = fmt.Sprintf(`package design

import . "goa.design/goa/v3/dsl"

var Definition = Service(%q, func() {
	Description(%q)
	Method(%q, func() {
		Description(%q)
		Result(String)
		HTTP(func() {
			%s(%q)
			Response(StatusOK)
		})
	})
})
`, service, "Handles the "+service+" step of ticket routing.", method,
			"Returns this service's ticket routing status.", verb, path)
		files["docs/design/"+service+".md"] = fmt.Sprintf("# %s\n\n@service:%s serves @method:%s.%s.\n",
			service, service, service, method)
	}
	for i := len(studioJourneyServices) - 1; i >= 0; i-- {
		service := studioJourneyServices[i]
		binding := ""
		if i > 0 {
			binding = service + " := "
		}
		fmt.Fprintf(&containers, "\t\t%sContainer(%s.Definition, %q, func() {\n\t\t\tKey(%q)\n",
			binding, service, service, service)
		if i < len(studioJourneyServices)-1 {
			fmt.Fprintf(&containers, "\t\t\tUses(%s, \"Read routing status\", func() {\n\t\t\t\tTransport(\"http\")\n\t\t\t\tCalls(\"status\")\n\t\t\t})\n",
				studioJourneyServices[i+1])
		}
		containers.WriteString("\t\t})\n")
	}
	files["design/design.go"] = fmt.Sprintf(`package design

import (
	_ %q
	_ %q
%s	. "goa.design/goa/v3/dsl"
)

var _ = API("Routing", func() {
	Title("Ticket routing")
})
`, studioJourneyModule+"/design/stories", studioJourneyModule+"/diagram/model", imports.String())
	files["diagram/model/model.go"] = fmt.Sprintf(`package model

import (
%s	. "goa.design/model/dsl"
)

var _ = Design("Routing", "Route support tickets.", func() {
	system := SoftwareSystem("Routing", "Routes support tickets to a queue.", func() {
		Key("routing")
%s	})
	Person("Caller", "Submits support tickets.", func() {
		Key("caller")
		Uses("Routing/intake", "Submit a ticket", func() {
			Transport("http")
			Calls("open")
		})
	})
	Views(func() {
		ContainerView(system, "routing", "Ticket routing services.", func() { AddAll() })
	})
})
`, modelImports.String(), containers.String())
	return files
}

// studioJourneyImplementation implements one service in its own Builder copy.
func studioJourneyImplementation(service string) string {
	method, body := "Status", "return \"recorded\", nil"
	switch service {
	case "intake":
		method, body = "Open", "status, err := a.deps.Triage.Status(ctx)\n\treturn \"routed/\" + status, err"
	case "triage":
		body = "status, err := a.deps.Audit.Status(ctx)\n\treturn \"queued/\" + status, err"
	}
	return fmt.Sprintf(`package %s

import (
	"context"

	gen %q
)

type app struct{ deps Dependencies }

func New(_ context.Context, deps Dependencies) (gen.Service, func() error, error) {
	return &app{deps: deps}, nil, nil
}

func (a *app) %s(ctx context.Context) (string, error) {
	%s
}
`, service, studioJourneyModule+"/gen/"+service, method, body)
}

const studioJourneyStory = `package stories

import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("Routing", func() {
	Actor("caller", "Caller", func() { Description("Submits support tickets.") })
	Area("intake", "Ticket intake", func() { InContainer("intake") })
	Area("triage", "Ticket triage", func() { InContainer("triage") })
	Area("audit", "Routing audit", func() { InContainer("audit") })
	Flow("route_ticket", "Route a ticket", func() {
		Trigger("submit", "caller", "Caller submits a ticket", func() {
			InArea("intake")
			Calls("intake", "open")
		})
		Happens("assign", "Triage assigns a queue", func() {
			After("submit")
			InArea("triage")
		})
		Happens("record", "Audit records the routing outcome", func() {
			After("assign")
			InArea("audit")
			AsOutcome()
		})
		Decision("receipt", "What should the receipt say?", func() {
			Option("Tracked", func() {
				Commitment("The receipt says the request was tracked.")
				NoStructuralChange()
			})
			DraftOption("Routed")
		})
		Example("ticket_receipt", "Receive a routing receipt", func() {
			Input("A submitted support ticket")
			Expect("tracked/queued/recorded")
			Kind("deterministic")
		})
	})
})
`

const studioJourneySuite = `package design

import (
	. "goa.design/goa-ai/eval/dsl"
	"goa.design/goa/v3/dsl"
)

var _ = Suite("ticket_routing", func() {
	dsl.Description("Checks that a ticket receives a receipt after it is routed and recorded.")
	dsl.Timeout("30s")
})
`

// studioJourneyHooks exercises the public route and records the exact binaries
// the generated topology launched for this scenario.
const studioJourneyHooks = `package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"example.com/ticketrouting/eval/gen/topology"
	"github.com/goadesign/highbay/verify/suite"
	"goa.design/goa-ai/eval"
)

type Hooks struct{ harness *topology.Harness }

func New(h *topology.Harness) *Hooks { return &Hooks{harness: h} }

func (h *Hooks) %s(ctx context.Context) (_ eval.Result, retErr error) {
	scenario, err := h.harness.StartScenario(ctx, topology.ScenarioOptions{})
	if err != nil {
		return eval.Result{}, err
	}
	defer func() { retErr = errors.Join(retErr, scenario.Close()) }()
	addr := scenario.Address("intake", suite.HTTPListener)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/tickets", nil)
	if err != nil {
		return eval.Result{}, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return eval.Result{}, err
	}
	defer func() { retErr = errors.Join(retErr, res.Body.Close()) }()
	if res.StatusCode != http.StatusOK {
		return eval.Result{}, fmt.Errorf("open ticket: HTTP %%d", res.StatusCode)
	}
	var receipt string
	if err := json.NewDecoder(res.Body).Decode(&receipt); err != nil {
		return eval.Result{}, err
	}
	return eval.Result{
		Artifacts: scenario.Artifacts(),
		Checks: []eval.Check{{Name: "returned routing receipt", Passed: receipt == "routed/queued/recorded"}},
	}, nil
}
`
