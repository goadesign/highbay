package intake

import (
	"bytes"
	"context"
	"errors"
	"runtime"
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

// TestIngestAlertDeduplicatesRejectsBlankAndReopensAfterMitigation verifies
// blank-field rejection (invalid_alert), duplicate alert deduplication, and
// deduplication key cleanup after mitigation completes.
func TestIngestAlertDeduplicatesRejectsBlankAndReopensAfterMitigation(t *testing.T) {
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

	_, blankErr := svc.IngestAlert(t.Context(), &genintake.IngestAlertPayload{
		ServiceSlug: "   ", Severity: "sev1", Symptom: "5xx spike",
	})
	var se *goa.ServiceError
	require.ErrorAs(t, blankErr, &se)
	assert.Equal(t, "invalid_alert", se.Name)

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

// TestIngestAlertCoordinatesConcurrentWaitersOnFailureAndSuccess verifies that:
//  1. Unpublished incidents stay hidden from ReadErrorSpans and StreamTimeline.
//  2. A concurrent duplicate blocked on wait.done retries and opens a new
//     incident when the leader's publish fails, and deduplicates without a
//     second publish when the leader's publish succeeds.
func TestIngestAlertCoordinatesConcurrentWaitersOnFailureAndSuccess(t *testing.T) {
	publishEntered := make(chan string, 2)
	releasePublish := make(chan error, 2)
	var pubMu sync.Mutex
	pubCalls := 0
	pub := &eventmocks.Publisher{
		PublishIncidentOpenedFunc: func(_ context.Context, ev *incidentevents.IncidentOpenedEvent) (string, error) {
			pubMu.Lock()
			pubCalls++
			callNum := pubCalls
			pubMu.Unlock()
			if callNum <= 2 {
				publishEntered <- ev.IncidentID
				return "evt-coord", <-releasePublish
			}
			return "evt-ok", nil
		},
	}
	svc, closeFn, err := New(t.Context(), Dependencies{
		IncidentEventsPublisher:      pub,
		IncidentEventsRegisterReader: func(incidentevents.Handler) {},
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, closeFn()) })

	testCtx, cancelTest := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelTest()
	hasParkedWaiter := func() bool {
		buf := make([]byte, 256*1024)
		n := runtime.Stack(buf, true)
		// Leader is blocked inside PublishIncidentOpenedFunc; waiter is blocked in (*Service).IngestAlert select.
		return bytes.Count(buf[:n], []byte("(*Service).IngestAlert(")) >= 2
	}

	type callResult struct {
		res *genintake.IngestAlertResult
		err error
	}
	firstDone := make(chan callResult, 1)
	go func() {
		res, callErr := svc.IngestAlert(testCtx, &genintake.IngestAlertPayload{
			ServiceSlug: "checkout", Severity: "sev1", Symptom: "5xx spike",
		})
		firstDone <- callResult{res: res, err: callErr}
	}()

	select {
	case candidateID := <-publishEntered:
		// While PublishIncidentOpened is in flight, readers must see not_found.
		_, readErr := svc.ReadErrorSpans(testCtx, &genintake.ReadErrorSpansPayload{IncidentID: candidateID})
		var se *goa.ServiceError
		require.ErrorAs(t, readErr, &se)
		assert.Equal(t, "not_found", se.Name)

		streamErr := svc.StreamTimeline(testCtx, &genintake.StreamTimelinePayload{IncidentID: candidateID}, &memoryTimelineStream{})
		require.ErrorAs(t, streamErr, &se)
		assert.Equal(t, "not_found", se.Name)

		// Start a concurrent duplicate while call 1 is still blocked in PublishIncidentOpened.
		dup1Done := make(chan callResult, 1)
		go func() {
			res, callErr := svc.IngestAlert(testCtx, &genintake.IngestAlertPayload{
				ServiceSlug: "checkout", Severity: "sev1", Symptom: "5xx spike",
			})
			dup1Done <- callResult{res: res, err: callErr}
		}()
		require.Eventually(t, hasParkedWaiter, 2*time.Second, time.Millisecond)

		// Fail call 1: dup1 must wake from <-wait.done, loop via continue, and enter call 2.
		releasePublish <- errors.New("pulse unavailable")
		firstOut := <-firstDone
		require.ErrorContains(t, firstOut.err, "pulse unavailable")

		// dup1 is now the leader on call 2; attach dup2 while call 2 is blocked to test waiter success.
		var secondCandidateID string
		select {
		case secondCandidateID = <-publishEntered:
		case <-testCtx.Done():
			t.Fatal("timed out waiting for dup1 to retry PublishIncidentOpened")
		}
		assert.NotEqual(t, candidateID, secondCandidateID)

		dup2Done := make(chan callResult, 1)
		go func() {
			res, callErr := svc.IngestAlert(testCtx, &genintake.IngestAlertPayload{
				ServiceSlug: "checkout", Severity: "sev1", Symptom: "5xx spike",
			})
			dup2Done <- callResult{res: res, err: callErr}
		}()
		require.Eventually(t, hasParkedWaiter, 2*time.Second, time.Millisecond)

		// Succeed call 2: dup1 returns "opened" and dup2 returns "deduplicated" with no call 3.
		releasePublish <- nil
		var out1, out2 callResult
		select {
		case out1 = <-dup1Done:
		case <-testCtx.Done():
			t.Fatal("timed out waiting for dup1 result")
		}
		select {
		case out2 = <-dup2Done:
		case <-testCtx.Done():
			t.Fatal("timed out waiting for dup2 result")
		}
		require.NoError(t, out1.err)
		require.NoError(t, out2.err)
		assert.Equal(t, "opened", out1.res.Status)
		assert.Equal(t, secondCandidateID, out1.res.IncidentID)
		assert.Equal(t, "deduplicated", out2.res.Status)
		assert.Equal(t, secondCandidateID, out2.res.IncidentID)
	case <-testCtx.Done():
		t.Fatal("timed out waiting for initial PublishIncidentOpened")
	}

	pubMu.Lock()
	totalPubs := pubCalls
	pubMu.Unlock()
	assert.Equal(t, 2, totalPubs, "deduplicated waiter must not publish a third incident.opened")
}

// TestReadErrorSpansPaginatesBoundedResults verifies non-overlapping cursor
// pagination and invalid_cursor rejection (malformed, negative, and past-end).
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
		IncidentID: opened.IncidentID,
	})
	require.NoError(t, err)
	require.Len(t, page1.Spans, errorSpanPageSize)
	assert.Equal(t, errorSpanPageSize, page1.Returned)
	assert.Equal(t, checkoutTotalSpans, page1.Total)
	assert.True(t, page1.Truncated)
	require.NotNil(t, page1.NextCursor)
	assert.Equal(t, opened.IncidentID+"-trace-0001", page1.Spans[0].TraceID)
	assert.Equal(t, "v2.14.0-canary", page1.Spans[0].Release)

	page2, err := svc.ReadErrorSpans(t.Context(), &genintake.ReadErrorSpansPayload{
		IncidentID: opened.IncidentID, Cursor: page1.NextCursor,
	})
	require.NoError(t, err)
	require.Len(t, page2.Spans, checkoutTotalSpans-errorSpanPageSize)
	assert.Equal(t, checkoutTotalSpans-errorSpanPageSize, page2.Returned)
	assert.False(t, page2.Truncated)
	assert.Nil(t, page2.NextCursor)
	assert.Equal(t, opened.IncidentID+"-trace-0026", page2.Spans[0].TraceID)

	seen := make(map[string]bool, checkoutTotalSpans)
	for _, span := range page1.Spans {
		seen[span.TraceID] = true
	}
	for _, span := range page2.Spans {
		assert.False(t, seen[span.TraceID], "duplicate TraceID across pages: %s", span.TraceID)
		seen[span.TraceID] = true
	}
	assert.Len(t, seen, checkoutTotalSpans)

	for _, bad := range []string{"not-a-number", "-1", "40", "999"} {
		badCursor := bad
		_, err = svc.ReadErrorSpans(t.Context(), &genintake.ReadErrorSpansPayload{
			IncidentID: opened.IncidentID, Cursor: &badCursor,
		})
		var se *goa.ServiceError
		require.ErrorAs(t, err, &se, "cursor %q must return ServiceError", bad)
		assert.Equal(t, "invalid_cursor", se.Name, "cursor %q must return invalid_cursor", bad)
	}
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
