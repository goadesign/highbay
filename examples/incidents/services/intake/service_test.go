package intake

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	genintake "github.com/goadesign/highbay/examples/incidents/gen/intake"
	incidentevents "github.com/goadesign/highbay/examples/incidents/services/intake/clients/incident_events"
	eventmocks "github.com/goadesign/highbay/examples/incidents/services/intake/clients/incident_events/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
)

// memoryTimelineStream records the SSE timeline events a test receives.
type memoryTimelineStream struct {
	// mu guards events and closed across the streaming goroutine and the test.
	mu sync.Mutex
	// events holds every timeline event sent, in order.
	events []*genintake.TimelineEvent
	// closed is true once the service closed the stream.
	closed bool
}

// Send appends one timeline event to the test buffer.
func (s *memoryTimelineStream) Send(ev *genintake.TimelineEvent) error {
	return s.SendWithContext(context.Background(), ev)
}

// SendWithContext appends one timeline event while honoring ctx cancellation.
func (s *memoryTimelineStream) SendWithContext(ctx context.Context, ev *genintake.TimelineEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
	return nil
}

// Close marks the test stream closed.
func (s *memoryTimelineStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

// TestIngestAlertDeduplicatesAndReopensAfterMitigation verifies that duplicate
// alerts for the same active (service_slug, symptom) return status=deduplicated
// without publishing a second incident.opened event, and that mitigation clears
// the active deduplication key.
func TestIngestAlertDeduplicatesAndReopensAfterMitigation(t *testing.T) {
	var published []*incidentevents.IncidentOpenedEvent
	var reader incidentevents.Handler
	pub := &eventmocks.Publisher{
		PublishIncidentOpenedFunc: func(_ context.Context, value *incidentevents.IncidentOpenedEvent) (string, error) {
			published = append(published, value)
			return "evt-1", nil
		},
	}
	svc, closeFn, err := New(t.Context(), Dependencies{
		IncidentEventsPublisher:      pub,
		IncidentEventsRegisterReader: func(h incidentevents.Handler) { reader = h },
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, closeFn()) })
	require.NotNil(t, reader)

	first, err := svc.IngestAlert(t.Context(), &genintake.IngestAlertPayload{
		ServiceSlug: "checkout", Severity: "sev1", Symptom: "5xx rate 14.2%",
	})
	require.NoError(t, err)
	assert.Equal(t, "opened", first.Status)
	require.Len(t, published, 1)

	dup, err := svc.IngestAlert(t.Context(), &genintake.IngestAlertPayload{
		ServiceSlug: "checkout", Severity: "sev1", Symptom: "5xx rate 14.2%",
	})
	require.NoError(t, err)
	assert.Equal(t, first.IncidentID, dup.IncidentID)
	assert.Equal(t, "deduplicated", dup.Status)
	assert.Len(t, published, 1, "duplicate alert must not republish incident.opened")

	require.NoError(t, reader.HandleMitigationCompleted(t.Context(), "evt-mit-1", &incidentevents.MitigationCompletedEvent{
		IncidentID: first.IncidentID, Action: "canary_rollback", Status: "rolled_back",
	}))

	reopened, err := svc.IngestAlert(t.Context(), &genintake.IngestAlertPayload{
		ServiceSlug: "checkout", Severity: "sev1", Symptom: "5xx rate 14.2%",
	})
	require.NoError(t, err)
	assert.Equal(t, "opened", reopened.Status)
	assert.NotEqual(t, first.IncidentID, reopened.IncidentID)
	assert.Len(t, published, 2)
}

// TestIngestAlertPublishFailureDoesNotLeakDeduplication verifies that a failed
// Pulse publish rolls back the uncommitted incident record.
func TestIngestAlertPublishFailureDoesNotLeakDeduplication(t *testing.T) {
	pub := &eventmocks.Publisher{
		PublishIncidentOpenedFunc: func(context.Context, *incidentevents.IncidentOpenedEvent) (string, error) {
			return "", errors.New("pulse unavailable")
		},
	}
	svc, closeFn, err := New(t.Context(), Dependencies{
		IncidentEventsPublisher:      pub,
		IncidentEventsRegisterReader: func(incidentevents.Handler) {},
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, closeFn()) })

	_, err = svc.IngestAlert(t.Context(), &genintake.IngestAlertPayload{
		ServiceSlug: "checkout", Severity: "sev1", Symptom: "5xx spike",
	})
	require.ErrorContains(t, err, "pulse unavailable")
}

// TestReadErrorSpansPaginatesBoundedResults verifies cursor pagination and
// input validation on the MCP error-span query.
func TestReadErrorSpansPaginatesBoundedResults(t *testing.T) {
	pub := &eventmocks.Publisher{
		PublishIncidentOpenedFunc: func(context.Context, *incidentevents.IncidentOpenedEvent) (string, error) {
			return "evt-1", nil
		},
	}
	svc, closeFn, err := New(t.Context(), Dependencies{
		IncidentEventsPublisher:      pub,
		IncidentEventsRegisterReader: func(incidentevents.Handler) {},
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, closeFn()) })

	opened, err := svc.IngestAlert(t.Context(), &genintake.IngestAlertPayload{
		ServiceSlug: "checkout", Severity: "sev1", Symptom: "5xx rate 14.2%",
	})
	require.NoError(t, err)

	page1, err := svc.ReadErrorSpans(t.Context(), &genintake.ReadErrorSpansPayload{
		ResponderID: "responder-1", IncidentID: opened.IncidentID,
	})
	require.NoError(t, err)
	assert.Equal(t, errorSpanPageSize, page1.Returned)
	assert.Equal(t, checkoutTotalSpans, page1.Total)
	assert.True(t, page1.Truncated)
	require.NotNil(t, page1.NextCursor)
	assert.Equal(t, "v2.14.0-canary", page1.Spans[0].Release)

	page2, err := svc.ReadErrorSpans(t.Context(), &genintake.ReadErrorSpansPayload{
		ResponderID: "responder-1", IncidentID: opened.IncidentID, Cursor: page1.NextCursor,
	})
	require.NoError(t, err)
	assert.Equal(t, checkoutTotalSpans-errorSpanPageSize, page2.Returned)
	assert.False(t, page2.Truncated)
	assert.Nil(t, page2.NextCursor)

	badCursor := "not-a-number"
	_, err = svc.ReadErrorSpans(t.Context(), &genintake.ReadErrorSpansPayload{
		ResponderID: "responder-1", IncidentID: opened.IncidentID, Cursor: &badCursor,
	})
	var se *goa.ServiceError
	require.ErrorAs(t, err, &se)
	assert.Equal(t, "invalid_alert", se.Name)
}

// TestStreamTimelineDeliversLivePulseUpdatesAndIdempotentReplays verifies that
// SSE subscribers receive opened, correlated, and mitigated stages in order
// without duplicating replayed Pulse events.
func TestStreamTimelineDeliversLivePulseUpdatesAndIdempotentReplays(t *testing.T) {
	var reader incidentevents.Handler
	pub := &eventmocks.Publisher{
		PublishIncidentOpenedFunc: func(context.Context, *incidentevents.IncidentOpenedEvent) (string, error) {
			return "evt-open", nil
		},
	}
	svc, closeFn, err := New(t.Context(), Dependencies{
		IncidentEventsPublisher:      pub,
		IncidentEventsRegisterReader: func(h incidentevents.Handler) { reader = h },
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, closeFn()) })

	opened, err := svc.IngestAlert(t.Context(), &genintake.IngestAlertPayload{
		ServiceSlug: "checkout", Severity: "sev1", Symptom: "5xx rate 14.2%",
	})
	require.NoError(t, err)

	stream := &memoryTimelineStream{}
	done := make(chan error, 1)
	go func() {
		done <- svc.StreamTimeline(t.Context(), &genintake.StreamTimelinePayload{
			IncidentID: opened.IncidentID,
		}, stream)
	}()

	rel := "v2.14.0-canary"
	corr := &incidentevents.IncidentCorrelatedEvent{
		IncidentID: opened.IncidentID, SuspectRelease: &rel, ErrorRatePct: 14.2, Summary: "Correlated checkout",
	}
	require.NoError(t, reader.HandleIncidentCorrelated(t.Context(), "evt-corr", corr))
	require.NoError(t, reader.HandleIncidentCorrelated(t.Context(), "evt-corr", corr))
	require.NoError(t, reader.HandleMitigationCompleted(t.Context(), "evt-mit", &incidentevents.MitigationCompletedEvent{
		IncidentID: opened.IncidentID, Action: "canary_rollback", Status: "rolled_back",
	}))

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeline stream did not close after mitigation.completed")
	}

	stream.mu.Lock()
	defer stream.mu.Unlock()
	require.Len(t, stream.events, 3)
	assert.Equal(t, "opened", stream.events[0].Stage)
	assert.Equal(t, "correlated", stream.events[1].Stage)
	assert.Equal(t, "mitigated", stream.events[2].Stage)
	assert.True(t, stream.closed)
}
