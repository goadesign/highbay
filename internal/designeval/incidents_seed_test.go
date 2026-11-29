// This file verifies that the 3-service incidents_v2 showcase seed under
// testdata/incidents_v2 reads cleanly through ReadSystemDesignFromRoot, parses
// all modular docs/design/ @symbol anchors, and evaluates end to end through
// EvaluateSystem.
package designeval

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/testmodule"
)

func TestIncidentsV2SeedEvaluatesEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite covers it")
	}

	root, err := os.OpenRoot("testdata/incidents_v2")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })

	authored, _, err := ReadSystemDesignFromRoot(root)
	require.NoError(t, err)
	assert.Contains(t, authored, "design/design.go")
	assert.Contains(t, authored, "design/events.go")
	assert.Contains(t, authored, "design/stories/incidents.go")
	assert.Contains(t, authored, "services/intake/design/design.go")
	assert.Contains(t, authored, "services/correlator/design/design.go")
	assert.Contains(t, authored, "services/commander/design/design.go")
	assert.Contains(t, authored, "diagram/model/model.go")
	assert.Contains(t, authored, "docs/design/index.md")
	assert.Contains(t, authored, "docs/design/intake.md")
	assert.Contains(t, authored, "docs/design/correlator.md")
	assert.Contains(t, authored, "docs/design/commander.md")
	assert.Contains(t, authored, "docs/design/decisions/rollback_gate.md")

	files := make(map[string]string, len(authored)+1)
	for k, v := range authored {
		files[k] = v
	}
	files["go.mod"] = "module example.com/incidents\n\ngo 1.24\n\nrequire (\n" +
		"\tgithub.com/goadesign/highbay/story " + testmodule.HighbayVersion(t, "github.com/goadesign/highbay/story") + "\n" +
		"\tgoa.design/goa-ai " + testmodule.HighbayVersion(t, "goa.design/goa-ai") + "\n" +
		"\tgoa.design/goa/v3 " + testmodule.HighbayVersion(t, "goa.design/goa/v3") + "\n" +
		"\tgoa.design/model " + testmodule.HighbayVersion(t, "goa.design/model") + "\n" +
		")\n"
	tidied := testmodule.Tidy(t, files)
	manifests := map[string]string{
		"go.mod": tidied["go.mod"],
		"go.sum": tidied["go.sum"],
	}

	sysEval, err := testEvaluator.EvaluateSystem(t.Context(), authored, manifests)
	require.NoError(t, err)
	assert.Equal(t, OutcomeSucceeded, sysEval.Outcome)
	for _, modulePath := range []string{
		"goa.design/goa/v3", "goa.design/goa-ai", "goa.design/model", "github.com/goadesign/highbay/story",
	} {
		assert.Regexp(t, `^v.+#h1:[A-Za-z0-9+/]+={0,2}$`, sysEval.DesignDeps[modulePath], modulePath)
	}
	assert.NotContains(t, sysEval.DesignDeps, "example.com/incidents", "authored files already bind the main module")
	assert.Contains(t, sysEval.Declarations, "Service:intake/Method:ingest_alert")
	assert.Contains(t, sysEval.Declarations, "Service:intake/Method:stream_timeline")
	assert.Contains(t, sysEval.Declarations, "Service:intake/Method:read_error_spans")
	assert.Contains(t, sysEval.Declarations, "Service:correlator/Method:get_correlation")
	assert.Contains(t, sysEval.Declarations, "Service:commander/Method:triage_incident")
	assert.Contains(t, sysEval.Declarations, "Service:commander/Method:confirm_mitigation")
	require.NotNil(t, sysEval.ParsedDocs)
	assert.True(t, sysEval.ParsedDocs.HasModularIndex)
	assert.Contains(t, sysEval.ParsedDocs.ServiceDocs, "intake")
	assert.Contains(t, sysEval.ParsedDocs.ServiceDocs, "correlator")
	assert.Contains(t, sysEval.ParsedDocs.ServiceDocs, "commander")
	assert.Contains(t, sysEval.ParsedDocs.DecisionDocs, "rollback_gate")
	assert.GreaterOrEqual(t, len(sysEval.ParsedDocs.Refs), 10)
}
