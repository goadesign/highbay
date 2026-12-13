// This file holds the one bounded poll behind every role's waiting work
// read: a worker whose outcome needs no action yet keeps one read open
// instead of polling the server itself, and the read depends on no Chorus
// reminder. Each role supplies its own outcome derivation; the test
// writer's lives in testwriter_work.go.
package controlplane

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel/attribute"
)

const (
	// defaultAssignmentWait bounds one waiting assignment read when the
	// outcome does not change. It stays under the tool-call limits of the
	// coding clients, which end a call that runs for about a minute.
	defaultAssignmentWait = 30 * time.Second
	// defaultAssignmentPoll is how often a waiting call derives the outcome
	// again. A worker learns of an accepted report or a dropped build
	// within it.
	defaultAssignmentPoll = time.Second
	// waitForBuilderAssignmentSpan names the waiting read's span, which the
	// diagnostics history never saves.
	waitForBuilderAssignmentSpan = "highbay.controlplane.wait_for_builder_assignment"
)

// versionedBuilderList is one builder assignment list read with the version
// naming it: the SHA-256 of the list's generated encoding.
type versionedBuilderList struct {
	// list is the builder assignment list as the plain list read returns it.
	list *genhighbay.BuilderAssignmentList
	// version names list for the waiting read's since_version comparison.
	version string
}

// WaitForBuilderAssignment returns the builder's assignment list with the
// version that names it: at once when since_version is absent or differs
// from it, otherwise when the list changes, the bounded wait ends or the
// server stops. It records nothing and marks no assignment read.
func (c *ControlPlane) WaitForBuilderAssignment(
	ctx context.Context, p *genhighbay.WaitForBuilderAssignmentPayload,
) (*genhighbay.BuilderAssignmentWait, error) {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, waitForBuilderAssignmentSpan)
	defer span.End()
	got, changed, err := waitForOutcome(ctx, c,
		func(ctx context.Context) (versionedBuilderList, error) {
			list, err := c.ListBuilderAssignments(ctx)
			if err != nil {
				return versionedBuilderList{}, err
			}
			raw, err := genhighbay.EncodeBuilderAssignmentList(list)
			if err != nil {
				return versionedBuilderList{}, fmt.Errorf("encode assignment list version: %w", err)
			}
			sum := sha256.Sum256(raw)
			return versionedBuilderList{list: list, version: hex.EncodeToString(sum[:])}, nil
		},
		func(got versionedBuilderList) bool {
			return p.SinceVersion == nil || *p.SinceVersion == "" || *p.SinceVersion != got.version
		})
	if err != nil {
		return nil, err
	}
	span.SetAttributes(attribute.Bool("highbay.changed", changed))
	return &genhighbay.BuilderAssignmentWait{Assignments: got.list.Assignments, Version: got.version}, nil
}

// waitForOutcome derives one role's work outcome until ready reports it
// needs action or carries unread news, the bounded wait ends, or the
// server begins to stop. It returns the newest outcome with readyHit false
// when the bounded wait ends or the server begins to stop first, so
// neither a stopping server nor a slow read holds a worker's call, and the
// context's error when the caller went away. Without any outcome to
// return, the wait fails.
//
// ready decides from each derived outcome alone whether the caller must
// act on it now. The caller carries no cursor beyond what its own contract
// states (the builder's since_version, hashed by its read closure): whether
// an outcome is news is decided from server-held read state inside the
// derivation itself.
//
// Each derivation runs beside the wait, not inside it: a read can wait for
// the workspace or for Git, and the bounded wait covers that time too. A
// derivation still running when the wait ends is abandoned with its
// context canceled.
func waitForOutcome[T any](
	ctx context.Context, c *ControlPlane,
	read func(context.Context) (T, error),
	ready func(T) bool,
) (value T, readyHit bool, err error) {
	type result struct {
		// value and err are one derivation's outcome.
		value T
		err   error
	}
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	start := func() <-chan result {
		done := make(chan result, 1)
		go func() {
			value, err := read(readCtx)
			done <- result{value, err}
		}()
		return done
	}
	deadline := time.NewTimer(cmp.Or(c.assignmentWait, defaultAssignmentWait))
	defer deadline.Stop()
	ticker := time.NewTicker(cmp.Or(c.assignmentPoll, defaultAssignmentPoll))
	defer ticker.Stop()
	var (
		have    bool
		tick    <-chan time.Time
		pending = start()
	)
	// unfinished ends the wait with the newest outcome derived, or fails
	// when no derivation has finished yet.
	unfinished := func(why string) (T, bool, error) {
		if !have {
			var none T
			return none, false, errors.New("the assignment outcome could not be read: " + why + "; call again")
		}
		return value, false, nil
	}
	for {
		select {
		case got := <-pending:
			if got.err != nil {
				return value, false, got.err
			}
			value, have = got.value, true
			if ready(value) {
				return value, true, nil
			}
			pending, tick = nil, ticker.C
		case <-tick:
			pending, tick = start(), nil
		case <-ctx.Done():
			// The worker's client ended the call; nobody reads a result.
			return value, false, ctx.Err()
		case <-c.stopping:
			return unfinished("the server is stopping")
		case <-c.serverCtx.Done():
			return unfinished("the server is stopping")
		case <-deadline.C:
			return unfinished("the read did not finish in time")
		}
	}
}
