// Package intake implements the Incident Intake HTTP/SSE edge gateway and MCP
// telemetry server. It deduplicates incoming alert webhooks, streams live
// incident timelines over Server-Sent Events as Pulse events arrive, and serves
// bounded pages of OpenTelemetry error spans through MCP.
package intake

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	genintake "github.com/goadesign/highbay/examples/incidents/gen/intake"
	incidentevents "github.com/goadesign/highbay/examples/incidents/services/intake/clients/incident_events"
)

type (
	// Service implements the generated intake Goa service and the incident_events
	// Pulse stream handler.
	Service struct {
		// publisher broadcasts incident.opened events to the incident_events stream.
		publisher incidentevents.Publisher

		// mu guards all mutable incident, timeline, inflight, and deduplication state.
		mu sync.Mutex
		// nextSeq allocates monotonic incident identifiers.
		nextSeq int
		// incidents maps each incident ID to its stored record and timeline.
		incidents map[string]*incidentRecord
		// activeByKey maps published "(service_slug, symptom)" keys to open incident IDs.
		activeByKey map[string]string
		// inflight coordinates concurrent IngestAlert calls publishing the same key.
		inflight map[string]*inflightOpen
		// closed marks that the service has begun shutting down.
		closed bool
		// shutdown closes once the service releases resources, unblocking SSE streams.
		shutdown chan struct{}
	}

	// inflightOpen tracks an in-progress incident.opened stream publish so
	// concurrent duplicate alerts wait for publication instead of double-opening
	// or exposing an uncommitted incident ID.
	inflightOpen struct {
		// done closes once PublishIncidentOpened succeeds or fails.
		done chan struct{}
		// id is the candidate incident identifier being published.
		id string
		// err holds any publication failure observed by the leader.
		err error
		// waiters counts duplicate callers parked on done while publication is in flight.
		waiters int
	}

	// incidentRecord holds one incident's metadata, bounded error spans, and
	// ordered timeline updates.
	incidentRecord struct {
		// id is the stable incident identifier.
		id string
		// dedupKey uniquely identifies the open incident by service and symptom.
		dedupKey string
		// serviceSlug names the affected production service.
		serviceSlug string
		// severity records the alert severity level.
		severity string
		// symptom records the alert headline.
		symptom string
		// published becomes true only after incident.opened has been written to Pulse,
		// preventing HTTP/MCP readers from observing uncommitted incidents while
		// still capturing fast downstream stream events.
		published bool
		// spans holds the error spans associated with this incident for paging.
		spans []*genintake.ErrorSpanItem
		// timeline holds ordered timeline events delivered to SSE subscribers.
		timeline []*genintake.TimelineEvent
		// seenEvents records applied Pulse event IDs so replays stay idempotent.
		seenEvents map[string]bool
		// mitigated is true once mitigation.completed has been applied.
		mitigated bool
		// notify closes and is replaced whenever timeline or mitigated changes.
		notify chan struct{}
	}
)

const (
	// errorSpanPageSize bounds how many error spans read_error_spans returns per page.
	errorSpanPageSize = 25
	// checkoutTotalSpans is the number of error spans seeded for checkout canary spikes
	// so the first page is truncated and exposes a next_cursor.
	checkoutTotalSpans = 40
	// defaultTotalSpans is the number of error spans seeded for non-checkout incidents.
	defaultTotalSpans = 12
	// publishTimeout bounds each incident.opened write to the Pulse stream.
	publishTimeout = 10 * time.Second
)

// New constructs the intake service, registers its incident_events Pulse reader,
// and returns a release function that unblocks active SSE streams on shutdown.
func New(_ context.Context, deps Dependencies) (genintake.Service, func() error, error) {
	if deps.IncidentEventsPublisher == nil {
		return nil, nil, errors.New("intake requires an incident_events publisher")
	}
	if deps.IncidentEventsRegisterReader == nil {
		return nil, nil, errors.New("intake requires an incident_events reader registration")
	}
	svc := &Service{
		publisher:   deps.IncidentEventsPublisher,
		incidents:   make(map[string]*incidentRecord),
		activeByKey: make(map[string]string),
		inflight:    make(map[string]*inflightOpen),
		shutdown:    make(chan struct{}),
	}
	deps.IncidentEventsRegisterReader(svc)
	return svc, svc.close, nil
}

// IngestAlert accepts an alert webhook, opens or deduplicates an active incident
// for the (service_slug, symptom) pair, and publishes incident.opened before
// exposing the new incident to readers or deduplicating callers.
func (s *Service) IngestAlert(ctx context.Context, p *genintake.IngestAlertPayload) (*genintake.IngestAlertResult, error) {
	serviceSlug := strings.TrimSpace(p.ServiceSlug)
	symptom := strings.TrimSpace(p.Symptom)
	if serviceSlug == "" || symptom == "" {
		return nil, genintake.MakeInvalidAlert(errors.New("service_slug and symptom must not be blank"))
	}
	key := dedupKey(serviceSlug, symptom)

	for {
		s.mu.Lock()
		if existingID, ok := s.activeByKey[key]; ok {
			s.mu.Unlock()
			return &genintake.IngestAlertResult{
				IncidentID: existingID,
				Status:     "deduplicated",
			}, nil
		}
		if wait, ok := s.inflight[key]; ok {
			wait.waiters++
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-wait.done:
			}
			if wait.err != nil {
				continue
			}
			return &genintake.IngestAlertResult{
				IncidentID: wait.id,
				Status:     "deduplicated",
			}, nil
		}

		s.nextSeq++
		id := fmt.Sprintf("inc-%04d", s.nextSeq)
		rec := &incidentRecord{
			id:          id,
			dedupKey:    key,
			serviceSlug: serviceSlug,
			severity:    p.Severity,
			symptom:     symptom,
			spans:       seedErrorSpans(id, serviceSlug, symptom),
			timeline: []*genintake.TimelineEvent{
				{
					IncidentID: id,
					Stage:      "opened",
					Summary:    fmt.Sprintf("%s alert opened on %s: %s", p.Severity, serviceSlug, symptom),
				},
			},
			seenEvents: make(map[string]bool),
			notify:     make(chan struct{}),
		}
		wait := &inflightOpen{
			done: make(chan struct{}),
			id:   id,
		}
		s.incidents[id] = rec
		s.inflight[key] = wait
		s.mu.Unlock()

		pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), publishTimeout)
		_, pubErr := s.publisher.PublishIncidentOpened(pubCtx, &incidentevents.IncidentOpenedEvent{
			IncidentID:  id,
			ServiceSlug: serviceSlug,
			Severity:    p.Severity,
			Symptom:     symptom,
		})
		cancel()

		s.mu.Lock()
		delete(s.inflight, key)
		if pubErr != nil {
			delete(s.incidents, id)
			wait.err = fmt.Errorf("publish incident.opened for %s: %w", id, pubErr)
			close(wait.done)
			s.mu.Unlock()
			return nil, wait.err
		}
		rec.published = true
		if !rec.mitigated {
			s.activeByKey[key] = id
		}
		close(wait.done)
		s.mu.Unlock()

		return &genintake.IngestAlertResult{
			IncidentID: id,
			Status:     "opened",
		}, nil
	}
}

// StreamTimeline streams existing and live incident timeline events over
// Server-Sent Events until mitigation completes, ctx ends, or the service shuts down.
func (s *Service) StreamTimeline(ctx context.Context, p *genintake.StreamTimelinePayload, stream genintake.StreamTimelineServerStream) error {
	s.mu.Lock()
	rec, ok := s.incidents[p.IncidentID]
	visible := ok && rec.published
	s.mu.Unlock()
	if !visible {
		return genintake.MakeNotFound(fmt.Errorf("incident %s not found", p.IncidentID))
	}

	sent := 0
	for {
		s.mu.Lock()
		pending := append([]*genintake.TimelineEvent(nil), rec.timeline[sent:]...)
		sent += len(pending)
		done := rec.mitigated
		notify := rec.notify
		s.mu.Unlock()

		for _, ev := range pending {
			if err := stream.SendWithContext(ctx, ev); err != nil {
				return err
			}
		}
		if done {
			return stream.Close()
		}
		select {
		case <-ctx.Done():
			return stream.Close()
		case <-s.shutdown:
			return stream.Close()
		case <-notify:
		}
	}
}

// ReadErrorSpans returns one bounded page of error spans for the requested incident.
func (s *Service) ReadErrorSpans(_ context.Context, p *genintake.ReadErrorSpansPayload) (*genintake.ReadErrorSpansResult, error) {
	offset := 0
	if p.Cursor != nil && *p.Cursor != "" {
		parsed, err := strconv.Atoi(*p.Cursor)
		if err != nil || parsed < 0 {
			return nil, genintake.MakeInvalidCursor(fmt.Errorf("invalid pagination cursor %q", *p.Cursor))
		}
		offset = parsed
	}

	s.mu.Lock()
	rec, ok := s.incidents[p.IncidentID]
	if !ok || !rec.published {
		s.mu.Unlock()
		return nil, genintake.MakeNotFound(fmt.Errorf("incident %s not found", p.IncidentID))
	}
	allSpans := rec.spans
	s.mu.Unlock()

	total := len(allSpans)
	if offset > 0 && offset >= total {
		return nil, genintake.MakeInvalidCursor(fmt.Errorf("pagination cursor %d is out of range for %d error spans", offset, total))
	}
	end := min(offset+errorSpanPageSize, total)
	page := make([]*genintake.ErrorSpanItem, end-offset)
	for i, span := range allSpans[offset:end] {
		cp := *span
		page[i] = &cp
	}
	truncated := end < total
	var nextCursor *string
	if truncated {
		cursor := strconv.Itoa(end)
		nextCursor = &cursor
	}
	return &genintake.ReadErrorSpansResult{
		Spans:      page,
		Returned:   len(page),
		Total:      total,
		Truncated:  truncated,
		NextCursor: nextCursor,
	}, nil
}

// HandleIncidentCorrelated records the correlation milestone on the incident's
// timeline and wakes active SSE subscribers. Replayed event IDs are ignored.
func (s *Service) HandleIncidentCorrelated(_ context.Context, eventID string, value *incidentevents.IncidentCorrelatedEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.incidents[value.IncidentID]
	if !ok {
		return nil
	}
	if eventID != "" && rec.seenEvents[eventID] {
		return nil
	}
	if eventID != "" {
		rec.seenEvents[eventID] = true
	}
	if rec.mitigated {
		return nil
	}
	rec.timeline = append(rec.timeline, &genintake.TimelineEvent{
		IncidentID: value.IncidentID,
		Stage:      "correlated",
		Summary:    value.Summary,
	})
	wakeSubscribers(rec)
	return nil
}

// HandleMitigationCompleted records the terminal mitigation outcome on the
// incident's timeline, clears active deduplication for the incident, and wakes
// SSE subscribers so streams close cleanly.
func (s *Service) HandleMitigationCompleted(_ context.Context, eventID string, value *incidentevents.MitigationCompletedEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.incidents[value.IncidentID]
	if !ok {
		return nil
	}
	if eventID != "" && rec.seenEvents[eventID] {
		return nil
	}
	if eventID != "" {
		rec.seenEvents[eventID] = true
	}
	if rec.mitigated {
		return nil
	}
	rec.timeline = append(rec.timeline, &genintake.TimelineEvent{
		IncidentID: value.IncidentID,
		Stage:      "mitigated",
		Summary:    fmt.Sprintf("Mitigation %s finished with status %s", value.Action, value.Status),
	})
	rec.mitigated = true
	if s.activeByKey[rec.dedupKey] == rec.id {
		delete(s.activeByKey, rec.dedupKey)
	}
	wakeSubscribers(rec)
	return nil
}

// close signals active SSE streams to close when the service shuts down.
func (s *Service) close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.shutdown)
	}
	return nil
}

// dedupKey normalizes a service slug and symptom pair into a stable deduplication key.
func dedupKey(serviceSlug, symptom string) string {
	return serviceSlug + "\x00" + symptom
}

// wakeSubscribers closes and replaces rec.notify while s.mu is held.
func wakeSubscribers(rec *incidentRecord) {
	close(rec.notify)
	rec.notify = make(chan struct{})
}

// seedErrorSpans creates deterministic OpenTelemetry error spans for an incident.
// Checkout spikes seed 40 spans tagged with v2.14.0-canary so bounded paging
// returns 25 spans with a next_cursor; other services seed 12 spans.
func seedErrorSpans(incidentID, serviceSlug, symptom string) []*genintake.ErrorSpanItem {
	count := defaultTotalSpans
	release := serviceSlug + "-stable"
	operation := "POST /" + serviceSlug + "/process"
	if serviceSlug == "checkout" {
		count = checkoutTotalSpans
		release = "v2.14.0-canary"
		operation = "POST /checkout/authorize"
	} else if strings.Contains(strings.ToLower(serviceSlug), "no-canary") {
		release = "v1.9.0-stable"
	}
	spans := make([]*genintake.ErrorSpanItem, count)
	for i := range count {
		spans[i] = &genintake.ErrorSpanItem{
			TraceID:      fmt.Sprintf("%s-trace-%04d", incidentID, i+1),
			Operation:    operation,
			Release:      release,
			ErrorMessage: fmt.Sprintf("%s: upstream 503 (%s)", operation, symptom),
		}
	}
	return spans
}
