// Package correlator implements the Signal Correlator internal gRPC service.
// It subscribes to incident.opened events on incident_events, fans out parallel
// deploy-diff and trace-anomaly jobs on the diagnostic_jobs worker pool,
// releases finished pool job keys once workers complete, and publishes
// incident.correlated once both workers report for an incident.
package correlator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	gencorrelator "github.com/goadesign/highbay/examples/incidents/gen/correlator"
	diagnosticjobs "github.com/goadesign/highbay/examples/incidents/services/correlator/clients/diagnostic_jobs"
	incidentevents "github.com/goadesign/highbay/examples/incidents/services/correlator/clients/incident_events"
)

type (
	// Service implements the generated correlator gRPC service, the
	// incident_events Pulse stream handler, and the diagnostic_jobs pool worker.
	Service struct {
		// dispatcher enqueues and stops deploy-diff and trace-anomaly diagnostic jobs.
		dispatcher diagnosticjobs.Dispatcher
		// publisher emits incident.correlated once both diagnostic jobs finish.
		publisher incidentevents.Publisher

		// mu guards bundles.
		mu sync.Mutex
		// bundles maps each incident ID to its diagnostic correlation state.
		bundles map[string]*correlationState
	}

	// correlationState tracks the fan-out progress and findings for one incident.
	correlationState struct {
		// incidentID is the correlated incident identifier.
		incidentID string
		// serviceSlug names the affected production service.
		serviceSlug string
		// dispatched prevents duplicate fan-out when incident.opened is replayed.
		dispatched bool
		// deployDone is true once diff_recent_deploy has reported.
		deployDone bool
		// traceDone is true once scan_trace_anomalies has reported.
		traceDone bool
		// published prevents duplicate incident.correlated broadcasts.
		published bool
		// suspectRelease holds the suspect canary tag when deploy diff finds one.
		suspectRelease *string
		// changedFlag holds the recently toggled feature flag key when identified.
		changedFlag *string
		// errorRatePct holds the observed 5xx error percentage from trace scanning.
		errorRatePct float64
	}
)

const (
	// diagnosticWindowMinutes is the lookback window dispatched to diagnostic jobs.
	diagnosticWindowMinutes = 15
	// checkoutSuspectRelease is the canary release attributed to checkout spikes.
	checkoutSuspectRelease = "v2.14.0-canary"
	// checkoutChangedFlag is the fallback feature flag key for checkout spikes.
	checkoutChangedFlag = "checkout_fast_retry_v2"
	// checkoutErrorRatePct is the 5xx error percentage observed for checkout spikes.
	checkoutErrorRatePct = 14.2
	// defaultErrorRatePct is the baseline 5xx error percentage for other services.
	defaultErrorRatePct = 8.5
	// ioTimeout bounds each Pulse pool dispatch, stop, or stream publication call.
	ioTimeout = 10 * time.Second
)

// New constructs the correlator service and registers both its incident_events
// stream reader and its diagnostic_jobs pool worker.
func New(_ context.Context, deps Dependencies) (gencorrelator.Service, func() error, error) {
	if deps.DiagnosticJobsDispatcher == nil {
		return nil, nil, errors.New("correlator requires a diagnostic_jobs dispatcher")
	}
	if deps.DiagnosticJobsRegisterWorker == nil {
		return nil, nil, errors.New("correlator requires a diagnostic_jobs worker registration")
	}
	if deps.IncidentEventsPublisher == nil {
		return nil, nil, errors.New("correlator requires an incident_events publisher")
	}
	if deps.IncidentEventsRegisterReader == nil {
		return nil, nil, errors.New("correlator requires an incident_events reader registration")
	}
	svc := &Service{
		dispatcher: deps.DiagnosticJobsDispatcher,
		publisher:  deps.IncidentEventsPublisher,
		bundles:    make(map[string]*correlationState),
	}
	deps.DiagnosticJobsRegisterWorker(svc)
	deps.IncidentEventsRegisterReader(svc)
	return svc, func() error { return nil }, nil
}

// GetCorrelation returns the current deploy-diff and trace-anomaly correlation
// bundle for an incident, or not_found if the incident has not been observed.
func (s *Service) GetCorrelation(_ context.Context, p *gencorrelator.GetCorrelationPayload) (*gencorrelator.CorrelationBundle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.bundles[p.IncidentID]
	if !ok {
		return nil, gencorrelator.MakeNotFound(fmt.Errorf("correlation bundle for incident %s not found", p.IncidentID))
	}
	return &gencorrelator.CorrelationBundle{
		IncidentID:     st.incidentID,
		SuspectRelease: cloneString(st.suspectRelease),
		ChangedFlag:    cloneString(st.changedFlag),
		ErrorRatePct:   st.errorRatePct,
		Ready:          st.deployDone && st.traceDone,
	}, nil
}

// HandleIncidentOpened receives an incident.opened event, dispatches parallel
// diff_recent_deploy and scan_trace_anomalies jobs on the diagnostic_jobs pool,
// and releases both pool job keys once synchronous worker execution completes.
func (s *Service) HandleIncidentOpened(ctx context.Context, _ string, value *incidentevents.IncidentOpenedEvent) error {
	s.mu.Lock()
	st := s.ensureBundleLocked(value.IncidentID, value.ServiceSlug)
	if st.dispatched {
		s.mu.Unlock()
		return nil
	}
	st.dispatched = true
	s.mu.Unlock()

	job := &diagnosticjobs.DiagnosticJobPayload{
		IncidentID:    value.IncidentID,
		ServiceSlug:   value.ServiceSlug,
		WindowMinutes: diagnosticWindowMinutes,
	}
	deployKey := deployJobKey(value.IncidentID)
	traceKey := traceJobKey(value.IncidentID)

	deployCtx, cancelDeploy := context.WithTimeout(ctx, ioTimeout)
	deployErr := s.dispatcher.DispatchDiffRecentDeploy(deployCtx, deployKey, job)
	cancelDeploy()

	traceCtx, cancelTrace := context.WithTimeout(ctx, ioTimeout)
	traceErr := s.dispatcher.DispatchScanTraceAnomalies(traceCtx, traceKey, job)
	cancelTrace()

	if err := errors.Join(deployErr, traceErr); err != nil {
		var cleanupErr error
		stopCtx, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), ioTimeout)
		if deployErr == nil {
			cleanupErr = errors.Join(cleanupErr, s.dispatcher.Stop(stopCtx, deployKey))
		}
		if traceErr == nil {
			cleanupErr = errors.Join(cleanupErr, s.dispatcher.Stop(stopCtx, traceKey))
		}
		cancelStop()
		s.mu.Lock()
		st.dispatched = false
		s.mu.Unlock()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("dispatch diagnostic jobs for %s: %w", value.IncidentID, errors.Join(ctxErr, err, cleanupErr))
		}
		return fmt.Errorf("dispatch diagnostic jobs for %s: %w", value.IncidentID, errors.Join(err, cleanupErr))
	}

	stopCtx, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), ioTimeout)
	defer cancelStop()
	stopErr := errors.Join(
		s.dispatcher.Stop(stopCtx, deployKey),
		s.dispatcher.Stop(stopCtx, traceKey),
	)
	if stopErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("stop diagnostic jobs for %s: %w", value.IncidentID, errors.Join(ctxErr, stopErr))
		}
		return fmt.Errorf("stop diagnostic jobs for %s: %w", value.IncidentID, stopErr)
	}
	return nil
}

// StartDiffRecentDeploy inspects recent deployments for the incident's service
// and publishes incident.correlated once trace anomaly scanning has also reported.
func (s *Service) StartDiffRecentDeploy(ctx context.Context, _ string, value *diagnosticjobs.DiagnosticJobPayload) error {
	suspectRelease, changedFlag := analyzeDeployDiff(value.ServiceSlug)

	s.mu.Lock()
	st := s.ensureBundleLocked(value.IncidentID, value.ServiceSlug)
	st.deployDone = true
	st.suspectRelease = suspectRelease
	st.changedFlag = changedFlag
	event := s.claimPublishLocked(st)
	s.mu.Unlock()

	return s.publishCorrelated(ctx, value.IncidentID, event)
}

// StartScanTraceAnomalies clusters recent error spans for the incident's service
// and publishes incident.correlated once deploy diffing has also reported.
func (s *Service) StartScanTraceAnomalies(ctx context.Context, _ string, value *diagnosticjobs.DiagnosticJobPayload) error {
	errorRate := analyzeTraceAnomalies(value.ServiceSlug)

	s.mu.Lock()
	st := s.ensureBundleLocked(value.IncidentID, value.ServiceSlug)
	st.traceDone = true
	st.errorRatePct = errorRate
	event := s.claimPublishLocked(st)
	s.mu.Unlock()

	return s.publishCorrelated(ctx, value.IncidentID, event)
}

// Stop acknowledges pool job completion or worker rebalance handoff.
func (s *Service) Stop(context.Context, string) error {
	return nil
}

// ensureBundleLocked returns the existing correlation state for incidentID or
// creates a new entry while s.mu is held.
func (s *Service) ensureBundleLocked(incidentID, serviceSlug string) *correlationState {
	st, ok := s.bundles[incidentID]
	if !ok {
		st = &correlationState{
			incidentID:  incidentID,
			serviceSlug: serviceSlug,
		}
		s.bundles[incidentID] = st
	} else if st.serviceSlug == "" {
		st.serviceSlug = serviceSlug
	}
	return st
}

// claimPublishLocked builds the incident.correlated event exactly once after
// both diagnostic workers have reported, while s.mu is held.
func (s *Service) claimPublishLocked(st *correlationState) *incidentevents.IncidentCorrelatedEvent {
	if !st.deployDone || !st.traceDone || st.published {
		return nil
	}
	st.published = true
	summary := fmt.Sprintf("Correlated %s: %.1f%% 5xx error rate", st.serviceSlug, st.errorRatePct)
	if st.suspectRelease != nil {
		summary = fmt.Sprintf("Correlated %s: %.1f%% 5xx on suspect canary %s", st.serviceSlug, st.errorRatePct, *st.suspectRelease)
	}
	return &incidentevents.IncidentCorrelatedEvent{
		IncidentID:     st.incidentID,
		SuspectRelease: cloneString(st.suspectRelease),
		ErrorRatePct:   st.errorRatePct,
		Summary:        summary,
	}
}

// publishCorrelated emits event to incident_events when non-nil, rolling back
// the published guard on failure so a retried worker can try again.
func (s *Service) publishCorrelated(ctx context.Context, incidentID string, event *incidentevents.IncidentCorrelatedEvent) error {
	if event == nil {
		return nil
	}
	pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ioTimeout)
	defer cancel()
	if _, err := s.publisher.PublishIncidentCorrelated(pubCtx, event); err != nil {
		s.mu.Lock()
		if st, ok := s.bundles[incidentID]; ok {
			st.published = false
		}
		s.mu.Unlock()
		return fmt.Errorf("publish incident.correlated for %s: %w", incidentID, err)
	}
	return nil
}

// deployJobKey returns the consistent-hash pool key for an incident's deploy-diff job.
func deployJobKey(incidentID string) string {
	return incidentID + ":diff_recent_deploy"
}

// traceJobKey returns the consistent-hash pool key for an incident's trace-anomaly job.
func traceJobKey(incidentID string) string {
	return incidentID + ":scan_trace_anomalies"
}

// analyzeDeployDiff computes the deterministic suspect canary release and
// recently toggled feature flag for serviceSlug.
func analyzeDeployDiff(serviceSlug string) (suspectRelease *string, changedFlag *string) {
	if serviceSlug == "checkout" {
		rel := checkoutSuspectRelease
		flag := checkoutChangedFlag
		return &rel, &flag
	}
	if strings.Contains(strings.ToLower(serviceSlug), "no-canary") {
		flag := serviceSlug + "_kill_switch"
		return nil, &flag
	}
	rel := serviceSlug + "-canary-1"
	flag := serviceSlug + "_flag_v2"
	return &rel, &flag
}

// analyzeTraceAnomalies computes the observed 5xx error percentage for serviceSlug.
func analyzeTraceAnomalies(serviceSlug string) float64 {
	if serviceSlug == "checkout" {
		return checkoutErrorRatePct
	}
	return defaultErrorRatePct
}

// cloneString returns an independent copy of an optional string pointer.
func cloneString(v *string) *string {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}
