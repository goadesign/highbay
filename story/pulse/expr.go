// Package pulse declares typed Pulse event streams and distributed worker pools
// as portable Goa DSL expressions. It depends only on goa.design/goa/v3 so
// Story and event designs evaluate standalone before service implementations or
// runtime infrastructure exist.
package pulse

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"goa.design/goa/v3/eval"
	goaexpr "goa.design/goa/v3/expr"
)

type (
	// RetentionPolicy identifies how a Pulse stream retains published events.
	RetentionPolicy string

	// RootExpr collects all Pulse streams and worker pools declared in a design.
	RootExpr struct {
		// Streams preserves stream declaration order.
		Streams []*StreamExpr
		// Pools preserves worker-pool declaration order.
		Pools []*PoolExpr
	}

	// StreamExpr describes a named Pulse event stream and its typed event topics.
	StreamExpr struct {
		eval.DSLFunc
		// Key is the stable identifier of the stream (for example "order_events").
		Key string
		// Description explains the domain purpose of the stream.
		Description string
		// Events lists the typed event topics published to this stream in declaration order.
		Events []*EventExpr
		// Retention selects unbounded or bounded-length stream retention.
		Retention RetentionPolicy
		// MaxLen is the positive maximum event count when Retention is RetentionMaxLen.
		MaxLen int
		// retentionSet tracks explicit Unbounded/MaxLen calls inside the Stream DSL.
		retentionSet bool
	}

	// EventExpr binds a Pulse topic pattern to its payload schema on a StreamExpr.
	EventExpr struct {
		eval.DSLFunc
		// Stream is the owning Pulse stream expression.
		Stream *StreamExpr
		// Topic is the non-empty topic name (for example "order.placed").
		Topic string
		// PayloadTypeName is the Goa UserType name or draft type name for event payloads.
		PayloadTypeName string
		// PayloadType holds the evaluated Goa UserType when supplied directly, or nil in string-named drafts.
		PayloadType goaexpr.UserType
		// Description explains when the event is published and what consumers observe.
		Description string
	}

	// PoolExpr describes a named Pulse consistent-hash worker pool and its job types.
	PoolExpr struct {
		eval.DSLFunc
		// Key is the stable identifier of the worker pool (for example "refund_jobs").
		Key string
		// Description explains the domain work coordinated by this pool.
		Description string
		// Jobs lists the typed job kinds dispatched through this pool in declaration order.
		Jobs []*JobExpr
		// MaxQueuedJobs caps the pending queue depth when positive.
		MaxQueuedJobs int
		// RecoveryGrace is the positive Go duration string passed to pool.WithRecoveryGrace
		// for sink idle recovery and orphan job convergence when a worker disappears.
		RecoveryGrace string
	}

	// JobExpr binds a job kind key to its payload schema on a PoolExpr.
	JobExpr struct {
		eval.DSLFunc
		// Pool is the owning Pulse worker pool expression.
		Pool *PoolExpr
		// Key is the stable job type identifier (for example "issue_refund").
		Key string
		// PayloadTypeName is the Goa UserType name or draft type name for job payloads.
		PayloadTypeName string
		// PayloadType holds the evaluated Goa UserType when supplied directly, or nil in string-named drafts.
		PayloadType goaexpr.UserType
		// Description explains the work performed and idempotency contract for the job.
		Description string
	}
)

const (
	// RetentionUnbounded retains all published stream events without automatic trimming.
	RetentionUnbounded RetentionPolicy = "unbounded"
	// RetentionMaxLen caps stream length to StreamExpr.MaxLen entries.
	RetentionMaxLen RetentionPolicy = "max_len"
)

var (
	// Root is the process-wide Goa evaluation root for Pulse streams and pools.
	Root = new(RootExpr)
	// streamPoolKeyPattern enforces stable lowercase snake/kebab identifiers.
	streamPoolKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(?:[-_][a-z0-9]+)*$`)
	// topicKeyPattern allows dot-separated hierarchical event and job names such as "order.placed".
	topicKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(?:[._-][a-z0-9]+)*$`)
)

func init() {
	if err := eval.Register(Root); err != nil {
		panic(err)
	}
}

// Reset reinitializes the global Pulse root for isolated in-process tests.
func Reset() error {
	Root = new(RootExpr)
	return eval.Register(Root)
}

// EvalName identifies the Pulse DSL root in Goa diagnostics.
func (*RootExpr) EvalName() string {
	return "Pulse streams and worker pools"
}

// DependsOn returns nil so Pulse declarations evaluate standalone or alongside Goa services.
func (*RootExpr) DependsOn() []eval.Root {
	return nil
}

// Packages lists the Pulse DSL package path for Goa diagnostic source attribution.
func (*RootExpr) Packages() []string {
	return []string{"github.com/goadesign/highbay/story/pulse"}
}

// WalkSets visits streams, stream events, worker pools, and pool jobs in top-down order.
func (r *RootExpr) WalkSets(walk eval.SetWalker) {
	walk(eval.ToExpressionSet(r.Streams))
	for _, stream := range r.Streams {
		walk(eval.ToExpressionSet(stream.Events))
	}
	walk(eval.ToExpressionSet(r.Pools))
	for _, pool := range r.Pools {
		walk(eval.ToExpressionSet(pool.Jobs))
	}
}

// Validate checks uniqueness and key syntax across all declared streams and pools.
func (r *RootExpr) Validate() error {
	var verr eval.ValidationErrors
	streams := make(map[string]struct{}, len(r.Streams))
	for _, stream := range r.Streams {
		validateIdentifier(&verr, stream, stream.Key, streamPoolKeyPattern, streams)
	}
	pools := make(map[string]struct{}, len(r.Pools))
	for _, pool := range r.Pools {
		validateIdentifier(&verr, pool, pool.Key, streamPoolKeyPattern, pools)
	}
	return &verr
}

// EvalName identifies a Pulse stream in Goa diagnostics.
func (s *StreamExpr) EvalName() string {
	return fmt.Sprintf("Pulse stream %q", s.Key)
}

// SetDescription implements goa.design/goa/v3/expr.DescriptionHolder so Goa's
// Description(...) DSL works inside Stream without symbol collisions.
func (s *StreamExpr) SetDescription(d string) {
	s.Description = d
}

// Prepare defaults unset stream retention to RetentionUnbounded.
func (s *StreamExpr) Prepare() {
	if s.Retention == "" {
		s.Retention = RetentionUnbounded
	}
}

// Validate enforces unique valid event topics and positive MaxLen bounds.
func (s *StreamExpr) Validate() error {
	var verr eval.ValidationErrors
	if s.Retention == RetentionMaxLen && s.MaxLen < 1 {
		verr.Add(s, "MaxLen must be at least 1, got %d", s.MaxLen)
	}
	topics := make(map[string]struct{}, len(s.Events))
	for _, ev := range s.Events {
		validateIdentifier(&verr, ev, ev.Topic, topicKeyPattern, topics)
		if strings.TrimSpace(ev.PayloadTypeName) == "" {
			verr.Add(ev, "event %q payload type name must not be empty", ev.Topic)
		}
	}
	return &verr
}

// EvalName identifies a stream event in Goa diagnostics.
func (e *EventExpr) EvalName() string {
	return fmt.Sprintf("event %q in %s", e.Topic, e.Stream.EvalName())
}

// SetDescription implements goa.design/goa/v3/expr.DescriptionHolder.
func (e *EventExpr) SetDescription(d string) {
	e.Description = d
}

// EvalName identifies a Pulse worker pool in Goa diagnostics.
func (p *PoolExpr) EvalName() string {
	return fmt.Sprintf("Pulse pool %q", p.Key)
}

// SetDescription implements goa.design/goa/v3/expr.DescriptionHolder.
func (p *PoolExpr) SetDescription(d string) {
	p.Description = d
}

// Validate enforces unique job keys, valid queue bounds, and positive RecoveryGrace duration syntax.
func (p *PoolExpr) Validate() error {
	var verr eval.ValidationErrors
	if p.MaxQueuedJobs < 0 {
		verr.Add(p, "MaxQueuedJobs must be >= 1, got %d", p.MaxQueuedJobs)
	}
	if p.RecoveryGrace != "" {
		dur, err := time.ParseDuration(p.RecoveryGrace)
		if err != nil || dur <= 0 {
			verr.Add(p, "invalid RecoveryGrace %q: must be a positive Go duration such as \"30s\"", p.RecoveryGrace)
		}
	}
	jobs := make(map[string]struct{}, len(p.Jobs))
	for _, job := range p.Jobs {
		validateIdentifier(&verr, job, job.Key, topicKeyPattern, jobs)
		if strings.TrimSpace(job.PayloadTypeName) == "" {
			verr.Add(job, "job %q payload type name must not be empty", job.Key)
		}
	}
	return &verr
}

// EvalName identifies a worker-pool job in Goa diagnostics.
func (j *JobExpr) EvalName() string {
	return fmt.Sprintf("job %q in %s", j.Key, j.Pool.EvalName())
}

// SetDescription implements goa.design/goa/v3/expr.DescriptionHolder.
func (j *JobExpr) SetDescription(d string) {
	j.Description = d
}

// validateIdentifier checks regex conformance and uniqueness in the owning scope.
func validateIdentifier(
	verr *eval.ValidationErrors,
	expression eval.Expression,
	key string,
	pattern *regexp.Regexp,
	seen map[string]struct{},
) {
	if !pattern.MatchString(key) {
		verr.Add(expression, "invalid key %q: must match %s", key, pattern.String())
	}
	if _, ok := seen[key]; ok {
		verr.Add(expression, "duplicate key %q", key)
	}
	seen[key] = struct{}{}
}
