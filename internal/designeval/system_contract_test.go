// This file tests authored contract path classification, ContractFilesClosure
// boundaries, symlink-safe ReadSystemDesignFromRoot walking, and AffectedServices
// derivation (Plan §1.3 & §3.2).
package designeval

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

func TestSystemContractPathClassification(t *testing.T) {
	t.Parallel()

	authoredCases := []struct {
		path string
		want bool
	}{
		{"design/design.go", true},
		{"design/events.go", true},
		{"design/stories/incidents.go", true},
		{"services/intake/design/design.go", true},
		{"diagram/model/model.go", true},
		{"diagram/views.go", true},
		{"docs/design/index.md", true},
		{"docs/design/intake.md", true},
		{"docs/design/decisions/rollback_gate.md", true},
		{"docs/design.md", false},
		{"diagram/design.json", false},
		{"diagram/layout.json", false},
		{"diagram/arch.svg", false},
		{"gen/highbay_manifest.json", false},
		{"services/intake/service.go", false},
		{"services/intake/design/design_test.go", false},
		{"design/code_gen.go", false},
		{`design/unsafe\name.go`, false},
		{"go.mod", false},
		{"docs/other/readme.md", false},
	}
	for _, tc := range authoredCases {
		assert.Equal(t, tc.want, IsAuthoredDesignPath(tc.path), "IsAuthoredDesignPath(%q)", tc.path)
	}

	closureCases := []struct {
		path string
		want bool
	}{
		{"design/design.go", true},
		{"services/intake/design/design.go", true},
		{"diagram/model/model.go", true},
		{"diagram/design.json", true},
		{"gen/intake/service.go", true},
		{"gen/sub/go.mod", false},
		{"gen/sub/go.sum", false},
		{"gen/go.work", false},
		{"gen/go.work.sum", false},
		{`gen/unsafe\name.go`, false},
		{"diagram/layout.json", false},
		{"docs/design/index.md", false},
		{"services/intake/service.go", false},
		{"go.mod", false},
	}
	for _, tc := range closureCases {
		assert.Equal(t, tc.want, IsContractClosurePath(tc.path, "design"), "IsContractClosurePath(%q)", tc.path)
	}
}

func TestReadSystemDesignFromRootRejectsFileAndDirectorySymlinks(t *testing.T) {
	t.Parallel()

	// 1. File symlink inside design/ is rejected.
	dir1 := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir1, "design"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir1, "outside.go"), []byte("package design\n"), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(dir1, "outside.go"), filepath.Join(dir1, "design", "link.go")))
	r1, err := os.OpenRoot(dir1)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, r1.Close()) })
	_, _, err = ReadSystemDesignFromRoot(r1, "design")
	require.ErrorContains(t, err, "cannot be a symlink")

	// 2. Directory symlink at services/intake/design is rejected.
	dir2 := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir2, "services", "intake"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(dir2, "real-design"), 0o750))
	require.NoError(t, os.Symlink(filepath.Join(dir2, "real-design"), filepath.Join(dir2, "services", "intake", "design")))
	r2, err := os.OpenRoot(dir2)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, r2.Close()) })
	_, _, err = ReadSystemDesignFromRoot(r2, "design")
	require.ErrorContains(t, err, "cannot be a symlink")
}

// TestEvaluateSystemDoesNotStageImplementation keeps a caller from using
// the authored or manifest input to bring business code into the compiler.
func TestEvaluateSystemDoesNotStageImplementation(t *testing.T) {
	_, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: map[string]string{
		"services/intake/service.go": "package intake\n",
	}, Manifests: nil})
	require.ErrorContains(t, err, "outside the authored system design")
	_, err = testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: nil, Manifests: map[string]string{
		"services/intake/service.go": "package intake\n",
	}})
	require.ErrorContains(t, err, "module manifests cannot supply")
}

// TestEvaluateSystemPackagePlan observes actual Goa ownership for Model
// relationships, including Pulse and gRPC, during the normal Studio compiler.
func TestEvaluateSystemPackagePlan(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the target's Go evaluator")
	}
	root, err := os.OpenRoot("testdata/incidents_v2")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	authored, manifests, err := ReadSystemDesignFromRoot(root, "design")
	require.NoError(t, err)
	evaluation, plan, err := testEvaluator.EvaluateSystemPackagePlan(t.Context(), SystemSnapshot{
		Authored: authored, Manifests: manifests, EntryDir: "design", Source: SourceFromRoot(root),
	})
	require.NoError(t, err)
	require.NoError(t, plan.Failure)
	require.NotNil(t, evaluation)
	assert.Equal(t, "gen/intake", plan.Services["intake"].ServicePackage)
	assert.Equal(t, []string{"incident_events"}, plan.Services["intake"].Clients)
	assert.Equal(t, []string{"diagnostic_jobs", "incident_events"}, plan.Services["correlator"].Clients)
	assert.Equal(t, []string{"correlator", "deployctrl", "incident_events", "intake"}, plan.Services["commander"].Clients)
	assert.Equal(t, []string{"deployctrl"}, plan.Services["commander"].ExternalClients)
}

// TestEvaluateSystemRefusesLocalDesignLinks checks the evaluator's diagnostic
// before it attempts to compile the project's code.
func TestEvaluateSystemRefusesLocalDesignLinks(t *testing.T) {
	t.Parallel()
	const document = "docs/design/boundary/report.md"
	_, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: map[string]string{
		document: "[Contract](/local/contracts/arrivals.yaml)",
	}, Manifests: nil})
	require.ErrorContains(t, err, document+" links to a local file")
	assert.NotContains(t, err.Error(), "/local/contracts/arrivals.yaml")
}

func TestAffectedServicesHandlesUnboundContainersDocsAndExamples(t *testing.T) {
	t.Parallel()

	intakeCtr := "intake|gateway"
	correlatorCtr := "correlator"
	triageArea := "triage"

	baseFlow := func(expectVal string) *genhighbay.StudioFlow {
		return &genhighbay.StudioFlow{
			Key:      "mitigate",
			Title:    "Mitigate",
			Story:    "Incident response",
			Complete: true,
			Steps: []*genhighbay.StudioFlowStep{
				{
					Key:        "open",
					Kind:       "trigger",
					Summary:    "Open",
					AreaKey:    &triageArea,
					Calls:      []*genhighbay.StudioFlowCall{{ServiceKey: "intake", Operation: "ingest_alert"}},
					After:      []string{},
					Publishes:  []*genhighbay.StudioFlowStreamEvent{},
					Dispatches: []*genhighbay.StudioFlowPoolJob{},
					Processes:  []*genhighbay.StudioFlowPoolJob{},
				},
			},
			Branches:  []*genhighbay.StudioFlowBranch{},
			Decisions: []*genhighbay.StudioDecision{},
			Examples: []*genhighbay.StudioFlowExample{
				{
					Key:              "ex1",
					Title:            "Ex1",
					Input:            "in",
					StepValues:       map[string]string{},
					Expect:           expectVal,
					VerificationKind: "deterministic",
				},
			},
		}
	}

	makeEval := func(expectVal string, unboundDraftSvc bool) *SystemEvaluation {
		contracts := []*genhighbay.StudioServiceContract{
			{
				ServiceKey:   "intake",
				ContainerKey: &intakeCtr,
				Title:        "Intake",
				Transports:   []string{"http"},
				AreaKeys:     []string{triageArea},
			},
			{
				ServiceKey:   "correlator",
				ContainerKey: &correlatorCtr,
				Title:        "Correlator",
				Transports:   []string{"grpc", "pulse"},
				AreaKeys:     []string{},
			},
		}
		if unboundDraftSvc {
			contracts = append(contracts, &genhighbay.StudioServiceContract{
				ServiceKey: "draft_svc",
				Title:      "Draft Svc",
				Transports: []string{"grpc"},
			})
		}
		return &SystemEvaluation{
			ServiceContracts: contracts,
			Flows:            []*genhighbay.StudioFlow{baseFlow(expectVal)},
		}
	}

	before := makeEval("202 Accepted", false)
	beforeFiles := map[string]string{
		"docs/design/correlator.md": "# Correlator v1\n",
	}
	call := CallSnapKey(intakeCtr, correlatorCtr, "get_correlation")
	before.Structural.Calls = map[string]CallSnap{call: {GRPC: "v1"}}
	changedCall := makeEval("202 Accepted", false)
	changedCall.Structural.Calls = map[string]CallSnap{call: {GRPC: "v2"}}
	assert.Equal(t, []string{"correlator", "intake"},
		AffectedServices(before, changedCall, beforeFiles, beforeFiles, nil),
		"a changed call contract affects its consumer and provider")
	before.Structural.Calls = nil

	// Identical before/after derives 0 affected services.
	assert.Empty(t, AffectedServices(before, makeEval("202 Accepted", false), beforeFiles, beforeFiles, nil))

	// Example update touching intake's hosted Area marks only intake.
	assert.Equal(t, []string{"intake"}, AffectedServices(before, makeEval("200 OK", false), beforeFiles, beforeFiles, nil))

	// A Flow can address a service by its Model container key. Its modified
	// Example still belongs to that service when the step's Area is elsewhere.
	beforeAlias, afterAlias := makeEval("202 Accepted", false), makeEval("200 OK", false)
	for _, eval := range []*SystemEvaluation{beforeAlias, afterAlias} {
		step := eval.Flows[0].Steps[0]
		step.AreaKey = nil
		step.Calls[0].ServiceKey = intakeCtr
	}
	assert.Equal(t, []string{"intake"}, AffectedServices(beforeAlias, afterAlias, beforeFiles, beforeFiles, nil))

	// Updating docs/design/correlator.md marks only correlator.
	afterDocFiles := map[string]string{
		"docs/design/correlator.md": "# Correlator v2\n",
	}
	assert.Equal(t, []string{"correlator"}, AffectedServices(before, makeEval("202 Accepted", false), beforeFiles, afterDocFiles, nil))

	// Adding an unbound draft service (ContainerKey == nil) does not panic and marks draft_svc.
	assert.Equal(t, []string{"draft_svc"}, AffectedServices(before, makeEval("202 Accepted", true), beforeFiles, beforeFiles, nil))

	// Mixed persisted pre-ServiceGenerated vs fresh evaluation produces zero phantom slices,
	// while differing ServiceGenerated digests on both sides mark only that service.
	withGenOnlyAfter := makeEval("202 Accepted", false)
	withGenOnlyAfter.Declarations = map[string]string{"ServiceGenerated:intake": "gen-v1"}
	assert.Empty(t, AffectedServices(before, withGenOnlyAfter, beforeFiles, beforeFiles, nil))

	withGenBefore := makeEval("202 Accepted", false)
	withGenBefore.Declarations = map[string]string{"ServiceGenerated:intake": "gen-v1", "ServiceGenerated:correlator": "corr-v1"}
	withGenChanged := makeEval("202 Accepted", false)
	withGenChanged.Declarations = map[string]string{"ServiceGenerated:intake": "gen-v2", "ServiceGenerated:correlator": "corr-v1"}
	assert.Equal(t, []string{"intake"}, AffectedServices(withGenBefore, withGenChanged, beforeFiles, beforeFiles, nil))
}

func TestAuthoredServiceChanges(t *testing.T) {
	t.Parallel()

	changes := AuthoredServiceChanges(
		[]string{"commander", "intake", "correlator"},
		[]string{
			"docs/design/commander.md",
			"services/intake/design/design.go",
			"services/commander/design/design.go",
			"design/design.go",
			"services/unknown/design/design.go",
			"docs/design/unknown.md",
			"docs/design/index.md",
		},
	)
	assert.Equal(t, []ServiceChange{
		{ServiceKey: "commander"},
		{ServiceKey: "intake"},
	}, changes,
		"a service design change wins over its specification-only change; shared and unknown paths attribute nowhere")
	assert.Equal(t, []ServiceChange{
		{ServiceKey: "correlator", CanReuseFlow: true},
	}, AuthoredServiceChanges([]string{"correlator"}, []string{"docs/design/correlator.md"}))
}
