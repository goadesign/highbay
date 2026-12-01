// This file declares the Pulse event streams and consistent-hash worker pools
// coordinating intake, correlator, and commander.
package design

import (
	"github.com/goadesign/highbay/examples/incidents/design/shared"
	"github.com/goadesign/highbay/story/pulse"
	. "goa.design/goa/v3/dsl"
)

var _ = pulse.Stream("incident_events", func() {
	Description("Durable incident lifecycle stream consumed by correlator and live SSE timelines.")
	pulse.MaxLen(10000)
	pulse.Event("incident.opened", shared.IncidentOpenedEvent)
	pulse.Event("incident.correlated", shared.IncidentCorrelatedEvent)
	pulse.Event("mitigation.completed", shared.MitigationCompletedEvent)
})

var _ = pulse.Pool("diagnostic_jobs", func() {
	Description("Consistent-hash worker pool running parallel deploy-diff and trace-anomaly jobs per incident.")
	pulse.MaxQueuedJobs(256)
	pulse.RecoveryGrace("30s")
	pulse.Job("diff_recent_deploy", shared.DiagnosticJobPayload)
	pulse.Job("scan_trace_anomalies", shared.DiagnosticJobPayload)
})
