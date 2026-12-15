// This file verifies the Builder and Tester's waiting outcomes and the
// shared wait's deadline and server shutdown behavior.
package controlplane

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestBuilderWorkReadWaitsForItsOwnDrop checks that a Builder waiting for
// accepted tests sees its withdrawn assignment without opening the checkout.
func TestBuilderWorkReadWaitsForItsOwnDrop(t *testing.T) {
	cp := newBuildControlPlane(t, Options{})
	agreed := confirmAgreedTerms(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, agreed)
	makeBuildFixtureBuilderCopy(t, cp)
	principal := Principal{ID: agreedOwner, CallerID: "builder", Kind: CallerBuilder}
	builder := WithPrincipal(t.Context(), principal)
	material, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	require.Equal(t, "chg", material.ChangeID)
	started := mustStartedBuild(t, cp, agreedUser, "chg").StartedAt
	editBuildFile(t, cp, "chg", func(f map[string]any) map[string]any {
		state := f["builder"].(map[string]any)
		state["last_check_passed"] = true
		state["last_check_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		return f
	})
	waiting, err := cp.deriveBuilderWork(t.Context(), principal)
	require.NoError(t, err)
	require.Equal(t, "accepted_tests", waiting.reason)
	require.True(t, waiting.waiting())

	cp.assignmentWait = time.Second
	start := time.Now()
	outcome, err := cp.GetBuilderAssignment(builder)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, time.Since(start), cp.assignmentWait)
	idle, ok := outcome.Work.AsWaiting()
	require.True(t, ok, "Builder outcome: %s", outcome.Work.Kind())
	assert.Equal(t, "accepted_tests", idle.Reason)
	require.NotNil(t, outcome.NextActions)
	assert.Empty(t, outcome.NextActions)

	cp.assignmentWait, cp.assignmentPoll = time.Minute, 5*time.Millisecond
	read := make(chan *genhighbay.BuilderAssignmentOutcome, 1)
	failed := make(chan error, 1)
	go func() {
		out, err := cp.GetBuilderAssignment(builder)
		if err != nil {
			failed <- err
			return
		}
		read <- out
	}()
	_, err = cp.DropBuild(agreedUser, &genhighbay.DropBuildPayload{ChangeID: "chg", StartedAt: started})
	require.NoError(t, err)
	select {
	case out := <-read:
		dropped, ok := out.Work.AsDropped()
		require.True(t, ok, "Builder outcome: %s", out.Work.Kind())
		assert.Equal(t, "chg", dropped.ChangeID)
		assert.Empty(t, out.NextActions)
	case err := <-failed:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the Builder did not receive the drop")
	}
}

// TestBuilderVerificationIsOwedWhenLegacyTestsAreAccepted checks that the
// report owner makes verification a new unread assignment after the check.
func TestBuilderVerificationIsOwedWhenLegacyTestsAreAccepted(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{Team: &TeamBinding{Owner: agreedOwner, Service: &teamServiceFixture{}}})
	card := confirmAgreedTerms(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, card)
	makeBuildFixtureBuilderCopy(t, cp)
	_, err := getBuilderMaterial(cp, agreedBuilder)
	require.NoError(t, err)

	editBuildFile(t, cp, "chg", func(f map[string]any) map[string]any {
		builder := f["builder"].(map[string]any)
		builder["last_check_passed"], builder["last_check_at"] = true, time.Now().UTC().Format(time.RFC3339Nano)
		writer := f["test_writer"].(map[string]any)
		writer["state"], writer["read"] = testsReported, true
		return reportedOnce(f)
	})
	before, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, before.BuilderHasWork)

	report := newReportChecker(cp)
	id := reportIdentityOf(mustOpenBuildFile(t, cp))
	cp.reportMu.Lock()
	_, saved, err := report.saveVerdict(id, testWriterAssignment{
		State: testsAccepted, Commit: "cccccccccccccccccccccccccccccccccccccccc",
	})
	cp.reportMu.Unlock()
	require.NoError(t, err)
	require.True(t, saved)

	after, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.True(t, after.BuilderHasWork)
	hasBuilderNotice := func(notice AssignmentGeneration) bool {
		return notice.Role == "builder" && notice.Generation != ""
	}
	assert.True(t, slices.ContainsFunc(after.Unread, hasBuilderNotice))
	outcome, err := cp.GetBuilderAssignment(agreedBuilder)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuilderWorkKindVerifyNow, outcome.Work.Kind())
	assert.Equal(t, []genhighbay.BuilderNextAction{"verify_change"}, outcome.NextActions)
	seen, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, slices.ContainsFunc(seen.Unread, hasBuilderNotice))
}

// TestTestWriterWorkReadWaitsForWorkAndVerdicts follows the test writer's
// one read through its waiting states: with no build it waits for work to
// start, a needs_changes verdict arrives as findings material, and the
// first accepted verdict arrives before later reads wait for news.
func TestTestWriterWorkReadWaitsForWorkAndVerdicts(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	agreed := confirmAgreedTerms(t, cp, "chg")
	cp.assignmentWait, cp.assignmentPoll = time.Minute, 5*time.Millisecond

	read := func() (*genhighbay.TestWriterAssignmentOutcome, error) {
		return cp.GetTestWriterAssignment(agreedTestWriter)
	}
	waitEstablished := func(what string, edit func()) *genhighbay.TestWriterAssignmentOutcome {
		t.Helper()
		done := make(chan *genhighbay.TestWriterAssignmentOutcome, 1)
		failed := make(chan error, 1)
		go func() {
			got, err := read()
			if err != nil {
				failed <- err
				return
			}
			done <- got
		}()
		// Let the read reach its poll before the state change lands.
		time.Sleep(50 * time.Millisecond)
		edit()
		select {
		case got := <-done:
			return got
		case err := <-failed:
			require.NoError(t, err, what)
			return nil
		case <-time.After(10 * time.Second):
			t.Fatalf("the work read did not return %s", what)
			return nil
		}
	}

	// No build needs the test writer yet: the read waits for work to start.
	work := waitEstablished("the assignment when the build starts", func() {
		saveAssignedBuildFixture(t, cp, agreed)
	})
	assert.Equal(t, genhighbay.TestWriterWorkKindAssigned, work.Work.Kind())

	// A needs_changes verdict arrives at once as findings material.
	at := "2026-11-13T09:30:00Z"
	editBuildFile(t, cp, "chg", savedTestWriter(map[string]any{
		"state": "needs_changes", "read": false,
		"findings": []string{"RefundOverLimit is not implemented"}, "checked_at": at,
	}))
	material := testWriterMaterial(t, cp, agreedTestWriter)
	assert.Equal(t, []string{"RefundOverLimit is not implemented"}, material.Findings)
	needs, ok := material.Progress.Tests.AsNeedsChanges()
	require.True(t, ok, "the material progress is needs_changes")
	assert.Equal(t, 1, needs.FindingCount)

	// A read report awaiting its verdict waits until the verdict lands. The
	// reported state carries no verdict fields, so clear the findings
	// verdict's time and fields rather than merging over them.
	editBuildFile(t, cp, "chg", func(f map[string]any) map[string]any {
		tw := f["test_writer"].(map[string]any)
		tw["state"], tw["read"], tw["findings"] = "reported", true, []string{}
		delete(tw, "checked_at")
		delete(tw, "commit")
		delete(tw, "reason")
		delete(tw, "step")
		return reportedOnce(f)
	})
	commit := "cccccccccccccccccccccccccccccccccccccccc"
	accepted := waitEstablished("the accepted outcome when the verdict lands", func() {
		editBuildFile(t, cp, "chg", savedTestWriter(map[string]any{
			"state": "accepted", "read": false, "findings": []string{},
			"commit": commit, "checked_at": at,
		}))
	})
	assert.Equal(t, genhighbay.TestWriterWorkKindAccepted, accepted.Work.Kind())
	acceptedWork, ok := accepted.Work.AsAccepted()
	require.True(t, ok)
	assert.Equal(t, commit, acceptedWork.Commit)
	assert.Equal(t, []genhighbay.TestWriterNextAction{nextReportProgress}, accepted.NextActions)

	// A repeat read of the accepted verdict stays open until the client
	// deadline when there is no new work or answer.
	const clientWait = 200 * time.Millisecond
	started := time.Now()
	waiting, cancelWait := context.WithTimeout(agreedTestWriter, clientWait)
	defer cancelWait()
	_, err := cp.GetTestWriterAssignment(waiting)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.GreaterOrEqual(t, time.Since(started), clientWait)

	// A person answer still ends that wait and the Tester can report progress.
	answer := fixturePersonAnswer("q-1", "Which queue?", "Use the refunds queue.")
	seedPersonAnswers(t, cp, "tests", answer)
	ready, cancelReady := context.WithTimeout(agreedTestWriter, 2*time.Second)
	defer cancelReady()
	withAnswer, err := cp.GetTestWriterAssignment(ready)
	require.NoError(t, err)
	assert.Equal(t, accepted.Work, withAnswer.Work)
	assert.Equal(t, []*genhighbay.PersonQuestionAnswer{answer}, withAnswer.Answers)
	progress, err := cp.ReportProgress(ready, &genhighbay.ReportProgressPayload{
		Stage: "building", Headline: "Acceptance tests passed",
	})
	require.NoError(t, err)
	assert.Equal(t, "Acceptance tests passed", progress.Headline)
}

// TestAssignmentWaitEndsWhenTheServerStops keeps highbay stop from waiting on a
// worker's open call: when the host signals that the stop has begun, or the
// server's own lifetime ends, an open wait returns its most recent outcome at
// once, without its bounded wait or another read.
func TestAssignmentWaitEndsWhenTheServerStops(t *testing.T) {
	t.Parallel()
	for _, signal := range []string{"the host begins to stop", "the server's lifetime ends"} {
		t.Run(signal, func(t *testing.T) {
			stopping, stop := context.WithCancel(context.Background())
			defer stop()
			cp := newBuildControlPlane(t, Options{Stopping: stopping})
			agreed := confirmAgreedTerms(t, cp, "chg")
			saveAssignedBuildFixture(t, cp, agreed)
			makeBuildFixtureBuilderCopy(t, cp)
			cp.assignmentWait, cp.assignmentPoll = time.Minute, time.Minute
			// Signal the stop after the first read reaches the waiter. Bound the
			// call below its ordinary wait so ignoring the stop fails the test.
			ctx, cancel := context.WithTimeout(agreedBuilder, 10*time.Second)
			defer cancel()
			// Signal the stop from the ready check, which runs in the
			// waiter's own goroutine after a result has been consumed: the
			// stop then ends the wait with that result in hand instead of
			// racing the reader goroutine's send.
			signalled := false
			outcome, ready, err := waitForOutcome(
				ctx, cp,
				func(ctx context.Context) (string, error) { return "waiting", nil },
				func(string) bool {
					if !signalled {
						signalled = true
						if signal == "the host begins to stop" {
							stop()
						} else {
							cp.cancelServer()
						}
					}
					return false
				},
			)
			require.NoError(t, err)
			assert.False(t, ready)
			assert.Equal(t, "waiting", outcome)
		})
	}
}

// TestAssignmentWaitBoundsASlowRead verifies the deadline shared by the
// waiting reads. When a read is still running at the deadline, the waiter
// cancels it and returns the previous outcome if available, or a retryable
// error if the first read never finished.
func TestAssignmentWaitBoundsASlowRead(t *testing.T) {
	const wait = 40 * time.Millisecond
	const assignment = "waiting"
	for _, scenario := range []struct {
		// name describes whether there is an outcome to return at the deadline.
		name string
		// firstRead lets the first read finish before holding the next one open.
		firstRead bool
		// readCount is the number of reads started by the deadline.
		readCount int
	}{
		{name: "first read finishes", firstRead: true, readCount: 2},
		{name: "first read stalls", readCount: 1},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cp := &ControlPlane{
					serverCtx:      t.Context(),
					assignmentWait: wait,
					assignmentPoll: 5 * time.Millisecond,
				}
				ctx, cancel := context.WithTimeout(t.Context(), 2*wait)
				defer cancel()
				reads := 0
				var readErr error
				begun := time.Now()
				list, changed, err := waitForOutcome(ctx, cp,
					func(ctx context.Context) (string, error) {
						reads++
						if scenario.firstRead && reads == 1 {
							return assignment, nil
						}
						<-ctx.Done()
						readErr = ctx.Err()
						return "", readErr
					},
					func(outcome string) bool { return outcome != assignment },
				)
				assert.Equal(t, wait, time.Since(begun))
				assert.False(t, changed)
				synctest.Wait()
				assert.Equal(t, scenario.readCount, reads)
				assert.ErrorIs(t, readErr, context.Canceled)
				if scenario.firstRead {
					require.NoError(t, err)
					assert.Equal(t, assignment, list)
					return
				}
				require.ErrorContains(t, err, "the read did not finish in time")
				assert.Empty(t, list)
			})
		})
	}
}

// TestAssignmentWaitRefusesCancelledCaller proves a caller whose context
// has ended never receives ready work from the shared wait: cancelled
// before the call, the derivation does not run at all; cancelled while
// the ready outcome is being judged, the wait returns the context error
// instead of the ready hit.
func TestAssignmentWaitRefusesCancelledCaller(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})

	// A waiter without the entry check races the ready result against
	// ctx.Done, so repeat the pre-cancelled call: every iteration must
	// refuse before deriving.
	for range 25 {
		cancelled, cancel := context.WithCancel(t.Context())
		cancel()
		var reads atomic.Int32
		_, readyHit, err := waitForOutcome(cancelled, cp,
			func(context.Context) (string, error) { reads.Add(1); return "ready", nil },
			func(string) bool { return true })
		require.ErrorIs(t, err, context.Canceled)
		assert.False(t, readyHit)
		assert.Zero(t, reads.Load(), "a pre-cancelled caller must not derive work")
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	value, readyHit, err := waitForOutcome(ctx, cp,
		func(context.Context) (string, error) { return "ready", nil },
		func(string) bool { cancel(); return true })
	require.ErrorIs(t, err, context.Canceled)
	assert.False(t, readyHit)
	assert.Equal(t, "ready", value)
}

// TestCancelledTestWriterReadNeverMarksWorkRead proves the marking side of
// the same invariant: a cancelled Tester read returns the context error
// and leaves the accepted verdict unread, so the next live read receives
// the verdict at once and any pending person answer with it.
func TestCancelledTestWriterReadNeverMarksWorkRead(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	agreed := confirmAgreedTerms(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, agreed)
	editBuildFile(t, cp, "chg", savedTestWriter(map[string]any{
		"state": "accepted", "read": false, "findings": []string{},
		"commit": "cccccccccccccccccccccccccccccccccccccccc", "checked_at": "2026-11-13T09:30:00Z",
	}))
	answer := fixturePersonAnswer("q-1", "Which queue?", "Use the refunds queue.")
	seedPersonAnswers(t, cp, "tests", answer)

	cancelled, cancel := context.WithCancel(agreedTestWriter)
	cancel()
	_, err := cp.GetTestWriterAssignment(cancelled)
	require.ErrorIs(t, err, context.Canceled)

	principal, _ := PrincipalFromContext(agreedTestWriter)
	snap, err := cp.deriveTestWriterWork(principal)
	require.NoError(t, err)
	require.Equal(t, genhighbay.TestWriterWorkKindAccepted, snap.kind)
	require.False(t, snap.cycle.read, "the cancelled read marked the verdict read")

	_, err = cp.serveTestWriterWork(cancelled, principal, snap)
	require.ErrorIs(t, err, context.Canceled)
	after, err := cp.deriveTestWriterWork(principal)
	require.NoError(t, err)
	require.False(t, after.cycle.read, "serving a cancelled caller marked the verdict read")

	live, cancelLive := context.WithTimeout(agreedTestWriter, 2*time.Second)
	defer cancelLive()
	outcome, err := cp.GetTestWriterAssignment(live)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindAccepted, outcome.Work.Kind())
	assert.Equal(t, []*genhighbay.PersonQuestionAnswer{answer}, outcome.Answers)
}

// TestCancelledBuilderReadNeverMarksClosureRead proves the Builder's
// closure marking obeys the same invariant: serving a dropped outcome to
// a cancelled caller fails with the context error and records nothing.
func TestCancelledBuilderReadNeverMarksClosureRead(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	agreed := confirmAgreedTerms(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, agreed)
	makeBuildFixtureBuilderCopy(t, cp)
	principal := Principal{ID: agreedOwner, CallerID: "builder", Kind: CallerBuilder}
	builder := WithPrincipal(t.Context(), principal)
	_, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	started := mustStartedBuild(t, cp, agreedUser, "chg").StartedAt
	_, err = cp.DropBuild(agreedUser, &genhighbay.DropBuildPayload{ChangeID: "chg", StartedAt: started})
	require.NoError(t, err)

	work, err := cp.deriveBuilderWork(builder, principal)
	require.NoError(t, err)
	require.Equal(t, genhighbay.BuilderWorkKindDropped, work.kind)
	require.False(t, work.closure.read)

	cancelled, cancel := context.WithCancel(builder)
	cancel()
	_, err = cp.serveBuilderWork(cancelled, principal, work)
	require.ErrorIs(t, err, context.Canceled)
	after, err := cp.deriveBuilderWork(builder, principal)
	require.NoError(t, err)
	require.False(t, after.closure.read, "serving a cancelled caller marked the closure read")

	outcome, err := cp.serveBuilderWork(builder, principal, after)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuilderWorkKindDropped, outcome.Work.Kind())
}

// TestCancelledTestWriterMaterialReadNeverMarksRead proves the material
// read obeys the same invariant: joining the working copy and serving an
// assigned outcome to a cancelled caller fails with the context error
// and records no read. The preparation runs under a server-owned context,
// so without the recheck at the marking write this call succeeds and
// consumes the assignment for a caller that never stayed to receive it.
func TestCancelledTestWriterMaterialReadNeverMarksRead(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	agreed := confirmAgreedTerms(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, agreed)
	principal, _ := PrincipalFromContext(agreedTestWriter)
	snap, err := cp.deriveTestWriterWork(principal)
	require.NoError(t, err)
	require.True(t, snap.carriesAssignment())
	require.False(t, snap.cycle.read)

	cancelled, cancel := context.WithCancel(agreedTestWriter)
	cancel()
	_, err = cp.serveTestWriterWork(cancelled, principal, snap)
	require.ErrorIs(t, err, context.Canceled)
	after, err := cp.deriveTestWriterWork(principal)
	require.NoError(t, err)
	require.False(t, after.cycle.read, "a cancelled material read marked the assignment read")
}

// TestCancelledBuilderMaterialReadNeverMarksRead proves the Builder's
// material read records no delivery for a caller cancelled after its
// join finished: the serving read parks on the server lock, the caller
// goes away, and releasing the lock must not let the marking write land
// for the gone caller.
func TestCancelledBuilderMaterialReadNeverMarksRead(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	agreed := confirmAgreedTerms(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, agreed)
	makeBuildFixtureBuilderCopy(t, cp)
	principal := Principal{ID: agreedOwner, CallerID: "builder", Kind: CallerBuilder}
	builder := WithPrincipal(t.Context(), principal)
	work, err := cp.deriveBuilderWork(builder, principal)
	require.NoError(t, err)
	require.Equal(t, genhighbay.BuilderWorkKindAssigned, work.kind)
	require.False(t, work.held.file.Builder.Read)

	// Hold a read lock: the serving read passes its join under it and
	// parks on the marking write lock. The copy is already joined, so
	// the join only re-verifies it and the settle below is generous.
	cp.mu.RLock()
	live, cancel := context.WithCancel(builder)
	done := make(chan error, 1)
	go func() {
		_, err := cp.serveBuilderWork(live, principal, work)
		done <- err
	}()
	time.Sleep(500 * time.Millisecond)
	cancel()
	cp.mu.RUnlock()

	require.ErrorIs(t, <-done, context.Canceled)
	after, err := cp.deriveBuilderWork(builder, principal)
	require.NoError(t, err)
	require.False(t, after.held.file.Builder.Read, "a cancelled material read marked the assignment read")
}

// TestCancelledBuilderReadIsNotASpanFailure proves a gone Builder caller
// is classified like the other roles' reads: the context error returns
// without recording a span failure.
func TestCancelledBuilderReadIsNotASpanFailure(t *testing.T) {
	t.Parallel()
	spans := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	t.Cleanup(func() { assert.NoError(t, tracer.Shutdown(context.Background())) })
	cp := newBuildControlPlane(t, Options{TracerProvider: tracer})
	confirmAgreedTerms(t, cp, "chg")

	cancelled, cancel := context.WithCancel(WithPrincipal(t.Context(), Principal{ID: agreedOwner, CallerID: "builder", Kind: CallerBuilder}))
	cancel()
	_, err := cp.GetBuilderAssignment(cancelled)
	require.ErrorIs(t, err, context.Canceled)

	var readSpan sdktrace.ReadOnlySpan
	for _, span := range spans.Ended() {
		if span.Name() == "highbay.controlplane.get_builder_work" {
			readSpan = span
		}
	}
	require.NotNil(t, readSpan, "the Builder read span was recorded")
	assert.NotEqual(t, codes.Error, readSpan.Status().Code)
	for _, event := range readSpan.Events() {
		assert.NotEqual(t, "exception", event.Name)
	}
}

// pendingDeadlineTeam fails the pending-answers lookup with an internal
// deadline, as a slow team read would.
type pendingDeadlineTeam struct{ Team }

func (pendingDeadlineTeam) PendingPersonAnswers(context.Context, string) ([]*genhighbay.PersonQuestionAnswer, error) {
	return nil, context.DeadlineExceeded
}

// TestInternalDeadlineInTestWriterDerivationIsASpanFailure proves the
// classification distinguishes a gone caller from a failed read: the
// caller's context is live, the derivation's own deadline is returned,
// and the read span records the failure.
func TestInternalDeadlineInTestWriterDerivationIsASpanFailure(t *testing.T) {
	t.Parallel()
	spans := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	t.Cleanup(func() { assert.NoError(t, tracer.Shutdown(context.Background())) })
	cp := newBuildControlPlane(t, Options{
		TracerProvider: tracer,
		Team:           &TeamBinding{Owner: agreedOwner, Service: pendingDeadlineTeam{&teamServiceFixture{}}},
	})
	confirmAgreedTerms(t, cp, "chg")

	_, err := cp.GetTestWriterAssignment(agreedTestWriter)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	var readSpan sdktrace.ReadOnlySpan
	for _, span := range spans.Ended() {
		if span.Name() == "highbay.controlplane.get_test_writer_assignment_work" {
			readSpan = span
		}
	}
	require.NotNil(t, readSpan, "the Tester read span was recorded")
	assert.Equal(t, codes.Error, readSpan.Status().Code)
	exceptions := 0
	for _, event := range readSpan.Events() {
		if event.Name == "exception" {
			exceptions++
		}
	}
	assert.Equal(t, 1, exceptions, "the internal deadline was recorded as a failure")
}

// TestInternalDeadlineInSkepticDerivationIsASpanFailure is the Skeptic
// getter's case of the same classification: its wait derivation reaches
// the same pending-answers deadline while the caller stays live.
func TestInternalDeadlineInSkepticDerivationIsASpanFailure(t *testing.T) {
	t.Parallel()
	spans := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	t.Cleanup(func() { assert.NoError(t, tracer.Shutdown(context.Background())) })
	cp := newBuildControlPlane(t, Options{
		TracerProvider: tracer,
		Team:           &TeamBinding{Owner: agreedOwner, Service: pendingDeadlineTeam{&teamServiceFixture{}}},
	})

	_, err := cp.GetSkepticAssignment(asCaller(agreedOwner, CallerSkeptic))
	require.ErrorIs(t, err, context.DeadlineExceeded)

	var readSpan sdktrace.ReadOnlySpan
	for _, span := range spans.Ended() {
		if span.Name() == getSkepticAssignmentSpan {
			readSpan = span
		}
	}
	require.NotNil(t, readSpan, "the Skeptic read span was recorded")
	assert.Equal(t, codes.Error, readSpan.Status().Code)
	exceptions := 0
	for _, event := range readSpan.Events() {
		if event.Name == "exception" {
			exceptions++
		}
	}
	assert.Equal(t, 1, exceptions, "the internal deadline was recorded as a failure")
}
