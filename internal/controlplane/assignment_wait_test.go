// This file verifies the workers' waiting reads: the builder's waiting
// list read and the test writer's waiting work read, when they return,
// what they return, and that the history does not save them. Both roles
// wait on the one bounded poll in assignment_wait.go.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestAssignmentWaitReturnsTheListAndItsVersion follows the builder's wait
// through an open build: the first call returns the list at once with the
// hash of its encoding, and dropping the build ends a wait with the empty list.
func TestAssignmentWaitReturnsTheListAndItsVersion(t *testing.T) {
	cp := newBuildControlPlane(t, Options{})
	agreed := confirmAgreedTerms(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, agreed)
	makeBuildFixtureBuilderCopy(t, cp)
	started := mustStartedBuild(t, cp, agreedUser, "chg").StartedAt
	cp.assignmentPoll = 5 * time.Millisecond

	wait := func(ctx context.Context, since *string) (int, string, error) {
		got, err := cp.WaitForBuilderAssignment(WithPrincipal(ctx, Principal{ID: agreedOwner, CallerID: "builder", Kind: CallerBuilder}),
			&genhighbay.WaitForBuilderAssignmentPayload{SinceVersion: since})
		if err != nil {
			return 0, "", err
		}
		return len(got.Assignments), got.Version, nil
	}
	listVersion := func() string {
		list, err := cp.ListBuilderAssignments(agreedBuilder)
		require.NoError(t, err)
		raw, err := genhighbay.EncodeBuilderAssignmentList(list)
		require.NoError(t, err)
		sum := sha256.Sum256(raw)
		return hex.EncodeToString(sum[:])
	}

	// No since_version, and an empty one, return at once.
	cp.assignmentWait = time.Minute
	count, version, err := wait(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	assert.Equal(t, listVersion(), version)
	empty := ""
	againCount, againVersion, err := wait(t.Context(), &empty)
	require.NoError(t, err)
	assert.Equal(t, count, againCount)
	assert.Equal(t, version, againVersion)
	stale := "an earlier version"
	againCount, againVersion, err = wait(t.Context(), &stale)
	require.NoError(t, err)
	assert.Equal(t, count, againCount)
	assert.Equal(t, version, againVersion)

	// A caller that goes away ends its wait with its context's error.
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err = wait(gone, &version)
	require.ErrorIs(t, err, context.Canceled)

	// Dropping the build ends an open wait with the list it left.
	type waited struct {
		// count is how many assignments the wait returned.
		count int
		// version names the returned list.
		version string
	}
	done := make(chan waited, 1)
	failed := make(chan error, 1)
	go func() {
		count, version, err := wait(t.Context(), &version)
		if err != nil {
			failed <- err
			return
		}
		done <- waited{count, version}
	}()
	_, err = cp.DropBuild(agreedUser, &genhighbay.DropBuildPayload{ChangeID: "chg", StartedAt: started})
	require.NoError(t, err)
	select {
	case got := <-done:
		assert.Zero(t, got.count)
		assert.NotEqual(t, version, got.version)
		assert.Equal(t, listVersion(), got.version)
	case err := <-failed:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the wait did not end when the build was dropped")
	}
}

// TestTestWriterWorkReadWaitsForWorkAndVerdicts follows the test writer's
// one read through its waiting states: with no build it waits for work to
// start, a needs_changes verdict arrives as findings material, and a read
// report awaiting its verdict waits until the acceptance lands.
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

	// A caller that goes away ends its wait with its context's error. The
	// accepted outcome is consumed by the read above, so the read waits.
	gone, cancel := context.WithCancel(agreedTestWriter)
	cancel()
	_, err := cp.GetTestWriterAssignment(gone)
	require.ErrorIs(t, err, context.Canceled)
}

// TestAssignmentWaitEndsWhenTheServerStops keeps highbay stop from waiting on a
// worker's open call: when the host signals that the stop has begun, or the
// server's own lifetime ends, an open wait returns the unchanged list at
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
			first, err := cp.WaitForBuilderAssignment(agreedBuilder, &genhighbay.WaitForBuilderAssignmentPayload{})
			require.NoError(t, err)

			// Signal the stop after the first read reaches the waiter. Bound the
			// call below its ordinary wait so ignoring the stop fails the test.
			ctx, cancel := context.WithTimeout(agreedBuilder, 10*time.Second)
			defer cancel()
			// Signal the stop from the ready check, which runs in the
			// waiter's own goroutine after a result has been consumed: the
			// stop then ends the wait with that result in hand instead of
			// racing the reader goroutine's send.
			signalled := false
			list, changed, err := waitForOutcome(
				ctx, cp,
				func(ctx context.Context) (*genhighbay.BuilderAssignmentList, error) {
					return cp.ListBuilderAssignments(ctx)
				},
				func(list *genhighbay.BuilderAssignmentList) bool {
					raw, err := genhighbay.EncodeBuilderAssignmentList(list)
					assert.NoError(t, err)
					if !signalled {
						signalled = true
						if signal == "the host begins to stop" {
							stop()
						} else {
							cp.cancelServer()
						}
					}
					sum := sha256.Sum256(raw)
					return hex.EncodeToString(sum[:]) != first.Version
				},
			)
			require.NoError(t, err)
			assert.False(t, changed)
			assert.Len(t, list.Assignments, 1)
		})
	}
}

// TestAssignmentWaitBoundsASlowRead verifies the deadline shared by the
// waiting reads. When a read is still running at the deadline, the waiter
// cancels it and returns the previous outcome if available, or a retryable
// error if the first read never finished.
func TestAssignmentWaitBoundsASlowRead(t *testing.T) {
	const wait = 40 * time.Millisecond
	const assignment = "the current assignment list"
	sum := sha256.Sum256([]byte(assignment))
	since := hex.EncodeToString(sum[:])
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
					func(list string) bool {
						sum := sha256.Sum256([]byte(list))
						return hex.EncodeToString(sum[:]) != since
					},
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
