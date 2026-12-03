// This file generates the evaluator entry point for a C4 system. The
// independent acceptance package supplies scenario bodies and dependencies.
package designeval

import (
	"fmt"
	"path"
	"strings"

	"goa.design/goa/v3/codegen"
)

// suiteCommandEnvironment identifies the generated evaluator's dependency profile.
const suiteCommandEnvironment = "scripted-model"

// c4SuiteCommandSource is rendered only for a suite whose base declares a
// C4 topology. The --describe path constructs no runtime process.
const c4SuiteCommandSource = `// environment names the profile exercised by the scenarios.
const environment = {{ printf "%q" .Environment }}

func main() {
	suite.Main(suite.Command{
		Environment: environment,
		Binaries: gentopology.Binaries(),
		MaxConcurrency: 2,
		Declare: func() (eval.Suite, error) {
			return genevals.New(&acceptance.Hooks{}, genevals.Inputs{})
		},
		Setup: func(ctx context.Context, pinned map[string]candidate.Artifact) (eval.Suite, func() error, error) {
			harness, err := gentopology.New(ctx, pinned)
			if err != nil { return eval.Suite{}, nil, err }
			declared, err := genevals.New(acceptance.New(harness), genevals.Inputs{})
			if err != nil { return eval.Suite{}, nil, errors.Join(err, harness.Close()) }
			return declared, harness.Close, nil
		},
		Live: startLive,
	})
}

// startLive wires the interactive cluster and hands teardown to its Done channel.
func startLive(ctx context.Context, pinned map[string]candidate.Artifact, key string) (suite.LiveTarget, error) {
	{{- if .LiveOptions }}
	options := acceptance.LiveOptions()
	{{- else if .Agents }}
	var options gentopology.ScenarioOptions
	{{- end }}
	{{- if .Agents }}
	address := os.Getenv("HIGHBAY_LIVE_MODEL_GATEWAY")
	providerName, modelName := os.Getenv("HIGHBAY_LIVE_MODEL_PROVIDER"), os.Getenv("HIGHBAY_LIVE_MODEL_NAME")
	if address != "" && (providerName != "" || modelName != "") {
		return suite.LiveTarget{}, errors.New("the live target received both a model gateway and a direct provider")
	}
	if address == "" {
		if providerName == "" || modelName == "" {
			return suite.LiveTarget{}, errors.New("configure a live model gateway or a provider and model in Highbay")
		}
		provider, err := liveProvider(providerName, modelName, os.Getenv)
		if err != nil { return suite.LiveTarget{}, err }
		options.Model = provider
	}
	{{- end }}
	harness, err := gentopology.New(ctx, pinned)
	if err != nil { return suite.LiveTarget{}, err }
	live, err := harness.StartLive(ctx, key{{ if or .Agents .LiveOptions }}, options{{ end }}{{ if .Agents }}, address{{ end }})
	if err != nil { return suite.LiveTarget{}, errors.Join(err, harness.Close()) }
	return live, nil
}
`

// liveProviderSource constructs the selected live-model provider for the evaluator.
const liveProviderSource = `
// liveProvider builds the selected provider from its inherited API key.
func liveProvider(providerName, modelName string, getenv func(string) string) (model.Provider, error) {
	switch providerName {
	case "anthropic":
		return anthropic.NewProviderFromAPIKey(getenv("ANTHROPIC_API_KEY"), modelName)
	case "openai":
		return openai.NewProviderFromAPIKey(getenv("OPENAI_API_KEY"), modelName)
	default:
		return nil, fmt.Errorf("unsupported model provider %q for the live target", providerName)
	}
}
`

// c4SuiteCommandData supplies facts selected before rendering the evaluator.
type c4SuiteCommandData struct {
	Environment string // dependency profile declared for verification
	Agents      bool   // include a model only if the topology needs one
	LiveOptions bool   // take live fixture values from acceptance
}

// c4SuiteCommandFile creates a command in the evaluator module rather than
// importing the candidate module's service implementations.
func c4SuiteCommandFile(genpkg, name string, hasAgents, liveOptions bool) (*codegen.File, error) {
	system, ok := TestModuleService(path.Dir(genpkg))
	if !ok {
		return nil, fmt.Errorf("the C4 evaluation module path must end in /eval, got %q", path.Dir(genpkg))
	}
	imports := []*codegen.ImportSpec{
		codegen.SimpleImport("context"),
		codegen.SimpleImport("errors"),
		codegen.SimpleImport("github.com/goadesign/highbay/verify/candidate"),
		codegen.SimpleImport("github.com/goadesign/highbay/verify/suite"),
		codegen.SimpleImport("goa.design/goa-ai/eval"),
		codegen.SimpleImport(path.Join(path.Dir(genpkg), AcceptancePackage)),
		codegen.NewImport("genevals", path.Join(genpkg, "evals", name)),
		codegen.NewImport("gentopology", path.Join(genpkg, "topology")),
	}
	source := c4SuiteCommandSource
	if hasAgents {
		imports = append(imports,
			codegen.SimpleImport("fmt"), codegen.SimpleImport("os"),
			codegen.SimpleImport("goa.design/goa-ai/features/model/anthropic"),
			codegen.SimpleImport("goa.design/goa-ai/features/model/openai"),
			codegen.SimpleImport("goa.design/goa-ai/runtime/agent/model"),
		)
		source += liveProviderSource
	}
	return &codegen.File{
		Path: path.Join(strings.TrimPrefix(SuiteCommandPackage(system), "./"), "main.go"),
		SectionTemplates: []*codegen.SectionTemplate{
			codegen.Header("Evaluator for the "+system+" system", "main", imports),
			{
				Name: "c4-suite-command", Source: source,
				Data: c4SuiteCommandData{Environment: suiteCommandEnvironment, Agents: hasAgents, LiveOptions: liveOptions},
			},
		},
	}, nil
}
