// These tests keep the cold module-cache primer aligned with testmodule's
// synthetic fixture versions and sumdb-priming requirements.
package main

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"

	"github.com/goadesign/highbay/internal/testmodule"
)

// TestPrimeProfilesCoverAllFixtureVersionsWithoutInitialGoSum verifies that
// every synthetic primer profile parses as valid Go and go.mod source, omits
// an initial go.sum so go mod tidy populates sumdb tiles, and includes every
// pinned fixture module version. The Model plugin fixture must exercise the
// same core stack as Highbay while retaining its historical plugin.
func TestPrimeProfilesCoverAllFixtureVersionsWithoutInitialGoSum(t *testing.T) {
	profiles, err := testmodule.PrimeProfiles()
	require.NoError(t, err)
	require.NotEmpty(t, profiles)

	var allGoMods, allDesigns strings.Builder
	var modelPlugin *modfile.File
	for _, p := range profiles {
		require.NotEmpty(t, p.Name)
		assert.NotContains(t, p.Files, "go.sum", "%s must omit go.sum so go mod tidy populates sumdb", p.Name)
		rawMod, ok := p.Files["go.mod"]
		require.True(t, ok, "%s must include go.mod", p.Name)
		manifest, err := modfile.Parse("go.mod", []byte(rawMod), nil)
		require.NoError(t, err, "%s go.mod", p.Name)
		if p.Name == "legacy-model-plugin" {
			modelPlugin = manifest
		}
		allGoMods.WriteString(rawMod)
		allGoMods.WriteByte('\n')

		rawGo, ok := p.Files["design/design.go"]
		require.True(t, ok, "%s must include design/design.go", p.Name)
		_, err = parser.ParseFile(token.NewFileSet(), "design.go", rawGo, parser.ImportsOnly)
		require.NoError(t, err, "%s design.go", p.Name)
		allDesigns.WriteString(rawGo)
		allDesigns.WriteByte('\n')
	}

	require.NotNil(t, modelPlugin, "the compiler primer must include the Model plugin fixture")
	for _, modulePath := range []string{"goa.design/goa/v3", "goa.design/goa-ai", "goa.design/model"} {
		assertFixtureVersion(t, modelPlugin, modulePath, testmodule.HighbayVersion(t, modulePath))
	}

	combined := allGoMods.String()
	for _, want := range []string{
		"github.com/goadesign/highbay " + testmodule.PublishedHighbayVersion,
		"github.com/goadesign/highbay " + testmodule.StudioHighbayVersion,
		"github.com/goadesign/highbay/story " + testmodule.HighbayVersion(t, "github.com/goadesign/highbay/story"),
		"goa.design/goa/v3 " + testmodule.HighbayVersion(t, "goa.design/goa/v3"),
		"goa.design/goa/v3 " + testmodule.CompleteSourcesGoaVersion,
		"goa.design/goa/v3 " + testmodule.StarterPreCompleteSourcesGoaVersion,
		"goa.design/goa/v3 " + testmodule.MinimumGoaAIGoaVersion,
		"goa.design/goa-ai " + testmodule.HighbayVersion(t, "goa.design/goa-ai"),
		"goa.design/model " + testmodule.HighbayVersion(t, "goa.design/model"),
		"rsc.io/binaryregexp " + testmodule.BinaryRegexpVersion,
		"rsc.io/qr " + testmodule.QRVersion,
		"github.com/kr/text " + testmodule.KRTextVersion,
	} {
		assert.Contains(t, combined, want)
	}

	designs := allDesigns.String()
	for _, pkg := range []string{
		`"github.com/goadesign/highbay/verify/suite"`,
		`"github.com/goadesign/highbay/verify/service"`,
		`"github.com/goadesign/highbay/verify/targetprompt"`,
		`"go.temporal.io/sdk/client"`,
		`"goa.design/clue/clue"`,
		`"goa.design/clue/health"`,
		`"goa.design/goa-ai/runtime/agent/engine/temporal"`,
		`"goa.design/pulse/pool"`,
		`"goa.design/goa-ai/features/model/anthropic"`,
		`"goa.design/goa-ai/features/model/openai"`,
		`"goa.design/goa/v3/codegen/generator"`,
	} {
		assert.Contains(t, designs, pkg)
	}
}

// TestCommittedFixtureVersions keeps fixtures that exercise the current stack
// aligned with the same root requirements used to resolve them. Compatibility
// fixtures keep the specific releases their tests exercise.
func TestCommittedFixtureVersions(t *testing.T) {
	const (
		goa      = "goa.design/goa/v3"
		goaAI    = "goa.design/goa-ai"
		model    = "goa.design/model"
		story    = "github.com/goadesign/highbay/story"
		otelHTTP = "go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	)
	fixtures := []struct {
		dir     string
		current []string
		fixed   map[string]string
	}{
		{dir: "cmd/highbay/testdata/story-table", current: []string{goa, goaAI}},
		{dir: "cmd/highbay/testdata/studio-gen", current: []string{goa, goaAI, model, story}},
		{dir: "cmd/highbay/testdata/studio-gen/eval", current: []string{goa, goaAI, model}},
		{
			dir: "internal/controlplane/testdata/studio-verification",
			current: []string{
				goa, model, story, "goa.design/clue", "go.opentelemetry.io/otel", otelHTTP, "golang.org/x/sync",
			},
		},
		{
			dir:     "internal/designeval/testdata/c4-http-client",
			current: []string{goa, goaAI, model, "github.com/redis/go-redis/v9", otelHTTP},
		},
		{
			dir:   "internal/designeval/testdata/starter-pre-complete-sources",
			fixed: map[string]string{goa: testmodule.StarterPreCompleteSourcesGoaVersion},
		},
		{
			dir:     "internal/designeval/testdata/story-complete-sources-goa",
			current: []string{story},
			fixed:   map[string]string{goa: testmodule.CompleteSourcesGoaVersion},
		},
		{
			dir:     "internal/designeval/testdata/story-minimum-goa",
			current: []string{story},
			fixed:   map[string]string{goa: testmodule.MinimumGoaAIGoaVersion},
		},
		{dir: "internal/designeval/testdata/suite-parent", current: []string{goa}},
		{
			dir:     "internal/project/testdata/story-evaluator",
			current: []string{goa, story},
			fixed:   map[string]string{goaAI: testmodule.MinimumGoaAIVersion},
		},
		{dir: "internal/testmodule/testdata/adopted-suite-runtime", current: []string{goa, goaAI}},
		{
			dir: "internal/testmodule/testdata/evaluator-minimum",
			fixed: map[string]string{
				goa:   testmodule.MinimumGoaAIGoaVersion,
				goaAI: testmodule.MinimumGoaAIVersion,
			},
		},
		{dir: "internal/testmodule/testdata/goa-ai-model-design", current: []string{goa, goaAI, model}},
		{dir: "internal/testmodule/testdata/goa-design", current: []string{goa}},
		{
			dir:   "internal/testmodule/testdata/goa-design-complete-sources",
			fixed: map[string]string{goa: testmodule.CompleteSourcesGoaVersion},
		},
		{
			dir:   "internal/testmodule/testdata/goa-design-minimum",
			fixed: map[string]string{goa: testmodule.MinimumGoaAIGoaVersion},
		},
		{dir: "internal/testmodule/testdata/goa-goaai-dsl", current: []string{goa, goaAI}},
		{dir: "internal/testmodule/testdata/goa-goaai-evaluator", current: []string{goa, goaAI}},
		{dir: "internal/testmodule/testdata/goa-model-design", current: []string{goa, model}},
		{dir: "internal/testmodule/testdata/studio-build-design", current: []string{goa, model, story}},
		{dir: "internal/testwriter/testdata/studio-writer", current: []string{goa, model}},
		{dir: "internal/testwriter/testdata/studio-writer/eval", current: []string{goa, goaAI, model}},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.dir, func(t *testing.T) {
			path := filepath.Join("..", "..", "..", fixture.dir, "go.mod")
			raw, err := os.ReadFile(path)
			require.NoError(t, err)
			manifest, err := modfile.Parse(path, raw, nil)
			require.NoError(t, err)
			for _, dependency := range fixture.current {
				assertFixtureVersion(t, manifest, dependency, testmodule.HighbayVersion(t, dependency))
			}
			for dependency, version := range fixture.fixed {
				assertFixtureVersion(t, manifest, dependency, version)
			}
		})
	}
}

// assertFixtureVersion reports the committed requirement to refresh when a
// fixture selects a different version from the one it is meant to exercise.
func assertFixtureVersion(t *testing.T, manifest *modfile.File, dependency, want string) {
	t.Helper()
	var got string
	for _, requirement := range manifest.Require {
		if requirement.Mod.Path == dependency {
			got = requirement.Mod.Version
			break
		}
	}
	assert.Equal(t, want, got, "%s must require %s at its intended version", manifest.Syntax.Name, dependency)
}
