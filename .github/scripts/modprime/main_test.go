// These tests keep the cold module-cache primer aligned with testmodule's
// synthetic fixture versions and sumdb-priming requirements.
package main

import (
	"go/parser"
	"go/token"
	"slices"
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
		version := testmodule.HighbayVersion(t, modulePath)
		assert.True(t, slices.ContainsFunc(modelPlugin.Require, func(req *modfile.Require) bool {
			return req.Mod.Path == modulePath && req.Mod.Version == version
		}), "Model plugin fixture must require %s %s from Highbay's go.mod", modulePath, version)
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
