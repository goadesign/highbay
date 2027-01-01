// These tests prove that equal failure text does not identify the check or
// its Builder, and that private tests cannot become reply subjects.
package controlplane

import (
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	suitecmd "github.com/goadesign/highbay/verify/suite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/eval"
)

// TestVerificationReplyUsesSavedCheckAndAssignment exercises bounded report
// projection and the actual repair assignment with two separate services.
func TestVerificationReplyUsesSavedCheckAndAssignment(t *testing.T) {
	started := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC)
	stories := []designeval.StorySummary{{
		Name: "Stock",
		Flows: []designeval.StoryFlow{
			{Key: "show-catalog", Title: "Show catalog", Complete: true},
			{Key: "reserve-stock", Title: "Reserve stock", Complete: true},
		},
	}}
	build := buildFile{
		ChangeID: "stock", RequestRevision: "rev-1", StartedAt: started, Number: 1,
		LastRepairedRunID: "run-1", Stories: stories,
		WorkerSlots: []savedBuilderWorkerSlot{{Slot: 0, Handle: "builder-0"}, {Slot: 1, Handle: "builder-1"}},
		Slices: []sliceAssignment{
			{ServiceKey: "catalog", State: "active", WorkerSlot: 0, WorkerHandle: "builder-0"},
			{ServiceKey: "stock", State: "active", WorkerSlot: 1, WorkerHandle: "builder-1"},
		},
	}
	catalog, stock := "catalog-area", "stock-area"
	record := storedChangeCard{
		owner: "owner", card: &genhighbay.ChangeCard{RequestRevision: build.RequestRevision},
		systemEval: &designeval.SystemEvaluation{
			Bindings: designeval.CrossLayerBindings{AreaContainers: map[string]string{catalog: "catalog", stock: "stock"}},
			Flows: []*genhighbay.StudioFlow{
				{Key: "show-catalog", Steps: []*genhighbay.StudioFlowStep{{AreaKey: &catalog, UsesTools: []string{}}}},
				{Key: "reserve-stock", Steps: []*genhighbay.StudioFlowStep{{AreaKey: &stock, UsesTools: []string{}}}},
			},
		},
	}
	run := verifyrun.Run{
		Request: verifyrun.Request{
			RunID: build.LastRepairedRunID, ChangeID: build.ChangeID, Owner: record.owner,
			AcceptedAt: started.Add(time.Minute), Plan: verify.Plan{RequestRevision: build.RequestRevision},
			StoryContext: verifyrun.StoryContext{
				BuildNumber: build.Number, BuildStartedAt: started, Stories: stories,
				CheckedServices: []string{"catalog", "stock"},
			},
		},
		State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: verify.Report{
			SuiteExit: suitecmd.ExitFailed,
			Scenarios: []verify.ScenarioResult{
				{ID: "show_catalog", Outcome: verify.OutcomeFailed, Detail: &eval.ScenarioReport{
					Result: &eval.Result{Checks: []eval.Check{
						{Name: "response", Passed: true}, {Name: "status", Diagnostic: "Expected OK"},
					}},
				}},
				{ID: "reserve_stock", Outcome: verify.OutcomeFailed, Detail: &eval.ScenarioReport{
					Result: &eval.Result{Checks: []eval.Check{{Name: "status", Diagnostic: "Expected OK"}}},
				}},
				{ID: "private_scenario", Holdout: true, Outcome: verify.OutcomeFailed, Detail: &eval.ScenarioReport{
					Result: &eval.Result{Checks: []eval.Check{{Name: "private check", Diagnostic: "Private diagnostic"}}},
				}},
			},
		}},
	}
	reasons, err := verificationFailureReasons(build, run)
	require.NoError(t, err)
	require.Len(t, reasons, 3)
	assert.Equal(t, reasons[0].Reason, reasons[1].Reason)
	assert.Equal(t, &genhighbay.VerificationCheckLocation{ScenarioID: "show_catalog", CheckIndex: 1}, reasons[0].Check)
	assert.Equal(t, &genhighbay.VerificationCheckLocation{ScenarioID: "reserve_stock", CheckIndex: 0}, reasons[1].Check)
	assert.Equal(t, "A private acceptance test did not pass.", reasons[2].Reason)
	assert.Nil(t, reasons[2].Check)

	for i, reason := range reasons[:2] {
		builder, err := verificationRepairBuilder(build, record.owner, record.systemEval, run, reason.Check.ScenarioID)
		require.NoError(t, err)
		require.NotNil(t, builder)
		assert.Equal(t, build.Slices[i].WorkerHandle, builder.Handle)
	}
	build.Slices[0].State = "queued"
	builder, err := verificationRepairBuilder(build, record.owner, record.systemEval, run, "show_catalog")
	require.NoError(t, err)
	assert.Nil(t, builder)

	build.Slices[0].State = "active"
	build.LastRepairedRunID = "run-2"
	builder, err = verificationRepairBuilder(build, record.owner, record.systemEval, run, "show_catalog")
	require.NoError(t, err)
	assert.Nil(t, builder, "a later repair cannot receive a reply for a superseded assignment")
}
