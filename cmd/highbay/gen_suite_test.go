package main

import (
	"bytes"
	"io"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/testmodule"
)

// TestGenStudioSuiteUsesItsParent runs the CLI on a nested evaluator whose
// Story and service topology come from the same parent. Publication must
// preserve the parent and refuse to overwrite an authored Story-table path.
func TestGenStudioSuiteUsesItsParent(t *testing.T) {
	if testing.Short() {
		t.Skip("uses the Go toolchain to compile the system design and suite")
	}
	parent, eval := stageStudioGenFixture(t)
	staleGen := filepath.Join(parent, "gen")
	staleDiagram := filepath.Join(parent, "diagram", "design.json")
	require.NoError(t, os.WriteFile(staleGen, []byte("stale generated output"), 0o644))
	require.NoError(t, os.Mkdir(staleDiagram, 0o755))
	t.Chdir(parent)
	args := []string{"-dir", "eval"}
	var output bytes.Buffer
	require.NoError(t, runGen(args, &output, io.Discard))
	assert.Contains(t, output.String(), "The evaluator was generated")
	assert.NotContains(t, output.String(), "Next: highbay preview")
	remainingGen, err := os.ReadFile(staleGen)
	require.NoError(t, err)
	assert.Equal(t, "stale generated output", string(remainingGen))
	assert.DirExists(t, staleDiagram, "publishes only inside the suite module")
	generated := files(t, eval, "gen")
	assert.Contains(t, generated, "gen/topology/cluster_gen.go")
	assert.Contains(t, generated, "gen/cmd/incidents-evals/main.go")
	assert.Contains(t, generated["gen/evals/incidents_acceptance/suite.go"], "AutoTriageAndRollback(")

	tablePath := filepath.Join(eval, filepath.FromSlash(designeval.StoryTestsPath))
	table, err := os.ReadFile(tablePath)
	require.NoError(t, err)
	assert.Contains(t, string(table), `name: "auto_triage_and_rollback"`)
	assert.Contains(t, string(table), `exampleIDs: []string{"sev1_checkout_canary"}`)

	output.Reset()
	require.NoError(t, runGen(args, &output, io.Discard))
	assert.Contains(t, output.String(), "added: 0\nchanged: 0\nremoved: 0")

	handwritten := []byte("package design\n\n// Handwritten notes.\n")
	require.NoError(t, os.WriteFile(tablePath, handwritten, 0o644))
	require.ErrorIs(t, runGen(args, io.Discard, io.Discard), genpublish.ErrHandwrittenOutput)
	remaining, err := os.ReadFile(tablePath)
	require.NoError(t, err)
	assert.Equal(t, handwritten, remaining)
	assert.Equal(t, generated, files(t, eval, "gen"), "refusal leaves the generated suite intact")
}

// stageStudioGenFixture uses the compiler's existing three-service design
// with committed parent and suite manifests.
func stageStudioGenFixture(t *testing.T) (parent, eval string) {
	t.Helper()
	root, err := os.OpenRoot("../../internal/designeval/testdata/incidents_v2")
	require.NoError(t, err)
	authored, _, err := designeval.ReadSystemDesignFromRoot(root, "design")
	require.NoError(t, err)
	require.NoError(t, root.Close())

	const fixture = "testdata/studio-gen"
	maps.Copy(authored, testmodule.FixtureManifests(t, fixture))
	parent = writeModule(t, authored)
	eval = filepath.Join(parent, "eval")
	suite := testmodule.FixtureManifests(t, filepath.Join(fixture, "eval"))
	suite["design/suite.go"] = studioGenSuiteDesign
	layout(t, eval, suite)
	return parent, eval
}

// studioGenSuiteDesign imports the fixture's system design once. The
// programmer's suite gets its scenarios from the parent Story.
const studioGenSuiteDesign = `package design

import (
	_ "example.com/incidents/design"
	. "goa.design/goa-ai/eval/dsl"
	"goa.design/goa/v3/dsl"
)

var _ = Suite("incidents_acceptance", func() {
	dsl.Description("Checks the incident workflow.")
	dsl.Timeout("30s")
})
`
