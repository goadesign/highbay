// This file provides the top-level and nested DSL functions for declaring Pulse
// streams, events, worker pools, and jobs in design/events.go.
package pulse

import (
	"strings"

	"goa.design/goa/v3/eval"
	goaexpr "goa.design/goa/v3/expr"
)

// Stream declares a named Pulse event stream at the top level of a design.
// Inside fn, call Event, Unbounded or MaxLen, and Goa's Description.
func Stream(key string, fn func()) *StreamExpr {
	if eval.Current() != eval.Top {
		eval.ReportError("invalid use of Stream: must appear at the top level")
		return nil
	}
	if fn == nil {
		eval.ReportError("invalid use of Stream %q: nested function must not be nil", key)
		return nil
	}
	s := &StreamExpr{
		Key:     key,
		DSLFunc: fn,
	}
	Root.Streams = append(Root.Streams, s)
	return s
}

// Event declares a typed topic on the enclosing Stream. Payload must be either
// a Goa UserType (such as Type("OrderPlaced", ...)) or a non-empty string type
// name when drafting event flows before Goa payload schemas are defined.
func Event(topic string, payload any, fn ...func()) *EventExpr {
	stream, ok := eval.Current().(*StreamExpr)
	if !ok {
		eval.ReportError("invalid use of Event: must appear in Stream")
		return nil
	}
	typeName, ut, ok := resolvePayloadRef("Event", payload)
	if !ok {
		return nil
	}
	dslFn, ok := optionalNestedDSL(fn)
	if !ok {
		return nil
	}
	ev := &EventExpr{
		Stream:          stream,
		Topic:           topic,
		PayloadTypeName: typeName,
		PayloadType:     ut,
		DSLFunc:         dslFn,
	}
	stream.Events = append(stream.Events, ev)
	return ev
}

// Unbounded configures the enclosing Stream to retain all published events
// without automatic length trimming. Cannot be combined with MaxLen.
func Unbounded() {
	stream, ok := eval.Current().(*StreamExpr)
	if !ok {
		eval.ReportError("invalid use of Unbounded: must appear in Stream")
		return
	}
	if stream.retentionSet {
		eval.ReportError("stream %q cannot set retention policy more than once", stream.Key)
		return
	}
	stream.retentionSet = true
	stream.Retention = RetentionUnbounded
}

// MaxLen configures the enclosing Stream to cap retained events at n (>= 1).
// Cannot be combined with Unbounded.
func MaxLen(n int) {
	stream, ok := eval.Current().(*StreamExpr)
	if !ok {
		eval.ReportError("invalid use of MaxLen: must appear in Stream")
		return
	}
	if stream.retentionSet {
		eval.ReportError("stream %q cannot set retention policy more than once", stream.Key)
		return
	}
	if n < 1 {
		eval.ReportError("invalid MaxLen(%d) in stream %q: must be >= 1", n, stream.Key)
		return
	}
	stream.retentionSet = true
	stream.Retention = RetentionMaxLen
	stream.MaxLen = n
}

// Pool declares a named Pulse distributed worker pool at the top level of a
// design. Inside fn, call Job, MaxQueuedJobs, RecoveryGrace, and Goa's Description.
func Pool(key string, fn func()) *PoolExpr {
	if eval.Current() != eval.Top {
		eval.ReportError("invalid use of Pool: must appear at the top level")
		return nil
	}
	if fn == nil {
		eval.ReportError("invalid use of Pool %q: nested function must not be nil", key)
		return nil
	}
	p := &PoolExpr{
		Key:     key,
		DSLFunc: fn,
	}
	Root.Pools = append(Root.Pools, p)
	return p
}

// Job declares a typed job kind on the enclosing Pool. Payload must be either a
// Goa UserType or a non-empty string type name for early drafts.
func Job(key string, payload any, fn ...func()) *JobExpr {
	pool, ok := eval.Current().(*PoolExpr)
	if !ok {
		eval.ReportError("invalid use of Job: must appear in Pool")
		return nil
	}
	typeName, ut, ok := resolvePayloadRef("Job", payload)
	if !ok {
		return nil
	}
	dslFn, ok := optionalNestedDSL(fn)
	if !ok {
		return nil
	}
	job := &JobExpr{
		Pool:            pool,
		Key:             key,
		PayloadTypeName: typeName,
		PayloadType:     ut,
		DSLFunc:         dslFn,
	}
	pool.Jobs = append(pool.Jobs, job)
	return job
}

// MaxQueuedJobs sets the positive maximum queued job count on the enclosing Pool.
func MaxQueuedJobs(n int) {
	pool, ok := eval.Current().(*PoolExpr)
	if !ok {
		eval.ReportError("invalid use of MaxQueuedJobs: must appear in Pool")
		return
	}
	if n < 1 {
		eval.ReportError("invalid MaxQueuedJobs(%d) in pool %q: must be >= 1", n, pool.Key)
		return
	}
	pool.MaxQueuedJobs = n
}

// RecoveryGrace sets the positive Go duration string passed to
// goa.design/pulse/pool.WithRecoveryGrace on the enclosing Pool, controlling
// sink idle recovery and orphan job convergence when a worker node disappears.
func RecoveryGrace(duration string) {
	pool, ok := eval.Current().(*PoolExpr)
	if !ok {
		eval.ReportError("invalid use of RecoveryGrace: must appear in Pool")
		return
	}
	pool.RecoveryGrace = duration
}

// resolvePayloadRef extracts a canonical payload type name from either a Goa
// UserType or a non-empty draft string name, reporting a DSL error otherwise.
func resolvePayloadRef(caller string, payload any) (string, goaexpr.UserType, bool) {
	switch p := payload.(type) {
	case goaexpr.UserType:
		if p == nil || strings.TrimSpace(p.Name()) == "" {
			eval.ReportError("invalid %s payload: Goa UserType must not be nil or unnamed", caller)
			return "", nil, false
		}
		return p.Name(), p, true
	case string:
		if strings.TrimSpace(p) == "" {
			eval.ReportError("invalid %s payload: draft type name string must not be empty", caller)
			return "", nil, false
		}
		return p, nil, true
	default:
		eval.ReportError("invalid %s payload %T: expected a Goa UserType or non-empty type name string", caller, payload)
		return "", nil, false
	}
}

// optionalNestedDSL accepts zero or one nested DSL function.
func optionalNestedDSL(fn []func()) (eval.DSLFunc, bool) {
	if len(fn) > 1 {
		eval.ReportError("too many arguments: expected at most one nested DSL function")
		return nil, false
	}
	if len(fn) == 0 {
		return nil, true
	}
	return fn[0], true
}
