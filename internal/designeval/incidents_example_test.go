// This file verifies that the runnable 3-service examples/incidents showcase
// and its independent examples/incidents/eval suite satisfy the 4-layer System
// Studio compiler, authored drawings, importguard, StoryTests, and EvaluateSuite contracts.
package designeval

import (
	"encoding/json"
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/model/mdl"

	"github.com/goadesign/highbay/internal/importguard"
)

func TestExamplesIncidentsContractsAndSuite(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite covers it")
	}

	sysDir, sysRoot, err := OpenModuleRoot("../../examples/incidents")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, sysRoot.Close()) })

	authored, manifests, err := ReadSystemDesignFromRoot(sysRoot, "design")
	require.NoError(t, err)

	sysEval, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: authored, Manifests: manifests})
	require.NoError(t, err)
	assert.Equal(t, OutcomeSucceeded, sysEval.Outcome)
	assert.Empty(t, sysEval.Diagnostics)
	serviceKeys := make([]string, 0, len(sysEval.ServiceContracts))
	for _, service := range sysEval.ServiceContracts {
		serviceKeys = append(serviceKeys, service.ServiceKey)
	}
	drawings, err := AuthoredArchitectureOf(sysEval, serviceKeys)
	require.NoError(t, err)
	require.NotNil(t, drawings, "the example declares an authored Model")
	assert.True(t, drawings.CoversSystemContext(), "show the system and its outside connections: %+v", drawings)
	assert.True(t, drawings.CoversServices(), "show all services and their connections: %+v", drawings)

	invBytes, err := ReadRegularFile(sysRoot, importguard.InventoryPath, 1<<20)
	require.NoError(t, err)
	inv, err := importguard.ParseInventory(invBytes)
	require.NoError(t, err)
	guardFindings, err := importguard.Check(t.Context(), sysDir, "design", inv, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, guardFindings)

	allSysFiles, err := ReadModuleSnapshotFromRoot(t.Context(), sysDir, sysRoot)
	require.NoError(t, err)
	closureFiles := make(map[string]string)
	for rel, content := range allSysFiles {
		if IsContractClosurePath(rel, "design") {
			closureFiles[rel] = content
		}
	}
	modelBytes, err := ReadRegularFile(sysRoot, "diagram/design.json", 4<<20)
	require.NoError(t, err)
	var publishedModel mdl.Design
	require.NoError(t, json.Unmarshal(modelBytes, &publishedModel))
	authoredModel, err := readAuthoredModel(sysEval)
	require.NoError(t, err)
	assert.Equal(t, authoredModel, &publishedModel, "the shipped drawing matches the authored Model")
	closureFiles["diagram/design.json"] = string(modelBytes)
	base := ContractFilesClosure{
		Files:      closureFiles,
		Manifests:  maps.Clone(manifests),
		DesignDeps: maps.Clone(sysEval.DesignDeps),
	}

	evalDir, evalRoot, err := OpenModuleRoot("../../examples/incidents/eval")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, evalRoot.Close()) })

	wantTable, scenarios, err := StoryTests(evalRoot.FS(), sysEval.Stories)
	require.NoError(t, err)
	require.Len(t, scenarios, 1)
	assert.Equal(t, "auto_triage_and_rollback", scenarios[0].Scenario)
	assert.Equal(t, "AutoTriageAndRollback", scenarios[0].Hook)
	assert.Equal(t, []string{"sev1_checkout_canary"}, scenarios[0].ExampleIDs)

	gotTable, err := ReadRegularFile(evalRoot, StoryTestsPath, 1<<20)
	require.NoError(t, err)
	assert.Equal(t, string(wantTable), string(gotTable))

	evalFiles, err := ReadModuleSnapshotFromRoot(t.Context(), evalDir, evalRoot)
	require.NoError(t, err)
	suiteEval, err := testEvaluator.EvaluateSuite(t.Context(), base, evalFiles)
	require.NoError(t, err)
	assert.Equal(t, "incidents_acceptance", suiteEval.SuiteID)
	assert.Equal(t, []SuiteScenario{
		{ID: "alert_deduplication_and_correlation"},
		{ID: "rejected_rollback_pins_feature_flag"},
		{ID: "bounded_error_spans_cursor_pagination"},
		{ID: "mitigation_recovery_and_idempotent_replay"},
		{ID: "holdout_unauthorized_rollback_blocked", Holdout: true},
		{ID: "auto_triage_and_rollback", FlowKey: "auto_triage_and_rollback", CoveredExampleIDs: []string{"sev1_checkout_canary"}},
	}, suiteEval.Scenarios)
}
