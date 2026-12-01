package correlator

import (
	"context"
	"errors"
	"testing"

	gencorrelator "github.com/goadesign/highbay/examples/incidents/gen/correlator"
	diagnosticjobs "github.com/goadesign/highbay/examples/incidents/services/correlator/clients/diagnostic_jobs"
	jobmocks "github.com/goadesign/highbay/examples/incidents/services/correlator/clients/diagnostic_jobs/mocks"
	incidentevents "github.com/goadesign/highbay/examples/incidents/services/correlator/clients/incident_events"
	eventmocks "github.com/goadesign/highbay/examples/incidents/services/correlator/clients/incident_events/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
)

// TestCorrelatorFansOutJobsStopsKeysAndPublishesOnceBothComplete verifies that
// incident.opened dispatches both diagnostic job keys BEFORE stopping them,
// GetCorrelation reports Ready=false until both finish, and incident.correlated
// publishes once.
func TestCorrelatorFansOutJobsStopsKeysAndPublishesOnceBothComplete(t *testing.T) {
	var (
		ops              []string
		dispatchedDeploy []string
		dispatchedTrace  []string
		published        []*incidentevents.IncidentCorrelatedEvent
		reader           incidentevents.Handler
		worker           diagnosticjobs.JobHandler
	)
	svc, closeFn, err := New(t.Context(), Dependencies{
		DiagnosticJobsDispatcher: &jobmocks.Dispatcher{
			DispatchDiffRecentDeployFunc: func(_ context.Context, id string, _ *diagnosticjobs.DiagnosticJobPayload) error {
				ops = append(ops, "dispatch:"+id)
				dispatchedDeploy = append(dispatchedDeploy, id)
				return nil
			},
			DispatchScanTraceAnomaliesFunc: func(_ context.Context, id string, _ *diagnosticjobs.DiagnosticJobPayload) error {
				ops = append(ops, "dispatch:"+id)
				dispatchedTrace = append(dispatchedTrace, id)
				return nil
			},
			StopFunc: func(_ context.Context, key string) error {
				ops = append(ops, "stop:"+key)
				return nil
			},
		},
		DiagnosticJobsRegisterWorker: func(h diagnosticjobs.JobHandler) { worker = h },
		IncidentEventsPublisher: &eventmocks.Publisher{
			PublishIncidentCorrelatedFunc: func(_ context.Context, value *incidentevents.IncidentCorrelatedEvent) (string, error) {
				published = append(published, value)
				return "evt-corr-1", nil
			},
		},
		IncidentEventsRegisterReader: func(h incidentevents.Handler) { reader = h },
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, closeFn()) })
	require.NotNil(t, reader)
	require.NotNil(t, worker)

	opened := &incidentevents.IncidentOpenedEvent{
		IncidentID: "inc-0001", ServiceSlug: "checkout", Severity: "sev1", Symptom: "5xx rate 14.2%",
	}
	require.NoError(t, reader.HandleIncidentOpened(t.Context(), "evt-1", opened))
	require.NoError(t, reader.HandleIncidentOpened(t.Context(), "evt-1", opened))
	assert.Equal(t, []string{
		"dispatch:inc-0001:diff_recent_deploy",
		"dispatch:inc-0001:scan_trace_anomalies",
		"stop:inc-0001:diff_recent_deploy",
		"stop:inc-0001:scan_trace_anomalies",
	}, ops, "both jobs must be dispatched before their keys are stopped")

	job := &diagnosticjobs.DiagnosticJobPayload{IncidentID: "inc-0001", ServiceSlug: "checkout", WindowMinutes: 15}
	require.NoError(t, worker.StartDiffRecentDeploy(t.Context(), dispatchedDeploy[0], job))
	partial, err := svc.GetCorrelation(t.Context(), &gencorrelator.GetCorrelationPayload{IncidentID: "inc-0001"})
	require.NoError(t, err)
	assert.False(t, partial.Ready)
	assert.Empty(t, published, "must not publish before trace anomaly worker reports")

	require.NoError(t, worker.StartScanTraceAnomalies(t.Context(), dispatchedTrace[0], job))
	ready, err := svc.GetCorrelation(t.Context(), &gencorrelator.GetCorrelationPayload{IncidentID: "inc-0001"})
	require.NoError(t, err)
	assert.True(t, ready.Ready)
	require.NotNil(t, ready.SuspectRelease)
	assert.Equal(t, "v2.14.0-canary", *ready.SuspectRelease)
	require.NotNil(t, ready.ChangedFlag)
	assert.Equal(t, "checkout_fast_retry_v2", *ready.ChangedFlag)
	assert.InDelta(t, 14.2, ready.ErrorRatePct, 0.001)
	require.Len(t, published, 1)
	assert.Equal(t, "inc-0001", published[0].IncidentID)

	// Replayed worker execution must not republish incident.correlated.
	require.NoError(t, worker.StartScanTraceAnomalies(t.Context(), dispatchedTrace[0], job))
	assert.Len(t, published, 1)
	require.NoError(t, worker.Stop(t.Context(), dispatchedTrace[0]))
}

// TestHandleIncidentOpenedStopsStartedJobOnPartialDispatchFailure verifies that
// if one diagnostic job dispatch succeeds and the second fails, the started job
// key is stopped immediately and a retry can dispatch cleanly.
func TestHandleIncidentOpenedStopsStartedJobOnPartialDispatchFailure(t *testing.T) {
	var (
		traceCalls  int
		stoppedKeys []string
		reader      incidentevents.Handler
	)
	_, closeFn, err := New(t.Context(), Dependencies{
		DiagnosticJobsDispatcher: &jobmocks.Dispatcher{
			DispatchDiffRecentDeployFunc: func(context.Context, string, *diagnosticjobs.DiagnosticJobPayload) error {
				return nil
			},
			DispatchScanTraceAnomaliesFunc: func(context.Context, string, *diagnosticjobs.DiagnosticJobPayload) error {
				traceCalls++
				if traceCalls == 1 {
					return errors.New("pool saturated")
				}
				return nil
			},
			StopFunc: func(_ context.Context, key string) error {
				stoppedKeys = append(stoppedKeys, key)
				return nil
			},
		},
		DiagnosticJobsRegisterWorker: func(diagnosticjobs.JobHandler) {},
		IncidentEventsPublisher:      &eventmocks.Publisher{},
		IncidentEventsRegisterReader: func(h incidentevents.Handler) { reader = h },
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, closeFn()) })

	opened := &incidentevents.IncidentOpenedEvent{
		IncidentID: "inc-partial", ServiceSlug: "checkout", Severity: "sev1", Symptom: "5xx spike",
	}
	err = reader.HandleIncidentOpened(t.Context(), "evt-1", opened)
	require.ErrorContains(t, err, "pool saturated")
	assert.Equal(t, []string{"inc-partial:diff_recent_deploy"}, stoppedKeys,
		"started deploy job key must be stopped when sibling dispatch fails")

	// Retry after partial failure must succeed and stop both keys.
	require.NoError(t, reader.HandleIncidentOpened(t.Context(), "evt-1", opened))
	assert.Equal(t, []string{
		"inc-partial:diff_recent_deploy",
		"inc-partial:diff_recent_deploy",
		"inc-partial:scan_trace_anomalies",
	}, stoppedKeys)
}

// TestGetCorrelationNotFound verifies missing incident IDs return not_found.
func TestGetCorrelationNotFound(t *testing.T) {
	svc, closeFn, err := New(t.Context(), Dependencies{
		DiagnosticJobsDispatcher:     &jobmocks.Dispatcher{},
		DiagnosticJobsRegisterWorker: func(diagnosticjobs.JobHandler) {},
		IncidentEventsPublisher:      &eventmocks.Publisher{},
		IncidentEventsRegisterReader: func(incidentevents.Handler) {},
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, closeFn()) })

	_, err = svc.GetCorrelation(t.Context(), &gencorrelator.GetCorrelationPayload{IncidentID: "inc-missing"})
	var se *goa.ServiceError
	require.ErrorAs(t, err, &se)
	assert.Equal(t, "not_found", se.Name)
}
