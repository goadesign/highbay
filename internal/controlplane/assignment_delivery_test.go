// This file proves that a caller leaving before publication cannot consume
// its assignment or a verdict prepared on its behalf.
package controlplane

import (
	"context"
	"errors"
	"sync"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cancelAtPublication ends a live read after its delivery has been staged,
// at the check immediately before publishing the project record.
type cancelAtPublication struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

// Err cancels after the delivery commit's preflight has passed.
func (c *cancelAtPublication) Err() error {
	c.checks++
	if c.checks == 2 {
		c.cancel()
	}
	return c.Context.Err()
}

// TestBuilderDeliveryCancelsBeforePublishing exercises both Builder material
// paths after their target has been reloaded and their material is ready.
// A canceled Studio delivery must also preserve the unread repair notice.
func TestBuilderDeliveryCancelsBeforePublishing(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"legacy", "studio"} {
		t.Run(kind, func(t *testing.T) {
			cp := newBuildControlPlane(t, Options{})
			agreed := confirmAgreedTerms(t, cp, "chg")
			const notice = "verification_failed"
			if kind == "studio" {
				saved := saveStudioWorkerBuildFixture(t, cp, agreed)
				saved.Slices[0].RepairNoticeKind = notice
				cp.mu.Lock()
				err := cp.cards.saveOpenBuild(saved)
				cp.mu.Unlock()
				require.NoError(t, err)
			} else {
				saveAssignedBuildFixture(t, cp, agreed)
				makeBuildFixtureBuilderCopy(t, cp)
			}
			principal := Principal{ID: agreedOwner, CallerID: "builder", Kind: CallerBuilder}
			builder := WithPrincipal(t.Context(), principal)
			live, cancel := context.WithCancel(builder)
			defer cancel()
			ctx := &cancelAtPublication{Context: live, cancel: cancel}

			cp.mu.Lock()
			held, state, err := cp.loadWorkerBuild(principal, "chg")
			if err == nil {
				var delivery assignmentDelivery = legacyBuilderDelivery{
					build: state.Current, before: held.file, handle: principal.CallerID,
				}
				if kind == "studio" {
					delivery = studioBuilderDelivery{build: state.Current, before: held.file}
				}
				_, err = cp.commitAssignmentDelivery(ctx, state, delivery)
			}
			cp.mu.Unlock()
			require.ErrorIs(t, err, context.Canceled)
			saved := mustOpenBuildFile(t, cp)
			assert.False(t, saved.Builder.Read)
			assert.Empty(t, saved.Builder.LegacyHandle)
			if kind == "studio" {
				assert.False(t, saved.Slices[0].Read)
				assert.Equal(t, notice, saved.Slices[0].RepairNoticeKind)
			}

			_, err = getBuilderMaterial(cp, builder)
			require.NoError(t, err)
			saved = mustOpenBuildFile(t, cp)
			assert.True(t, saved.Builder.Read)
			if kind == "studio" {
				assert.True(t, saved.Slices[0].Read)
				assert.Empty(t, saved.Slices[0].RepairNoticeKind)
			}
		})
	}
}

// TestBuilderClosureReadRejectsASupersededOutcome proves a dropped build
// captured by the wait cannot be served after a different build takes over.
func TestBuilderClosureReadRejectsASupersededOutcome(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	card := confirmAgreedTerms(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, card)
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

	next := confirmAgreedTerms(t, cp, "next")
	saveAssignedBuildFixture(t, cp, next)
	_, err = cp.serveBuilderWork(builder, principal, work)
	assertRefused(t, err, "working_copy_busy")
	assert.Empty(t, mustOpenBuildFile(t, cp).Builder.TerminalRead)
}

// TestTesterLeavesDuringPreparation proves that a failed preparation saves
// an unread verdict when the Tester leaves while generation is in flight.
func TestTesterLeavesDuringPreparation(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	agreed := confirmAgreedTerms(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, agreed)
	prepareStarted, releasePrepare := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(releasePrepare) })
	defer unblock()
	copy := &buildCopyFixture{folder: fixtureTestWriterFolder(t, cp)}
	copy.prepare = func(context.Context, []designeval.StorySummary) error {
		close(prepareStarted)
		<-releasePrepare
		return errors.New("the generator stopped unexpectedly")
	}
	cp.buildCopyFactory = func(context.Context, string, scaffold.Layout) (buildCopy, error) {
		return copy, nil
	}
	live, cancel := context.WithCancel(agreedTestWriter)
	defer cancel()
	errs := make(chan error, 1)
	go func() {
		_, err := cp.GetTestWriterAssignment(live)
		errs <- err
	}()
	select {
	case <-prepareStarted:
	case err := <-errs:
		t.Fatalf("read stopped before preparation: %v", err)
	}
	cancel()
	unblock()
	require.ErrorIs(t, <-errs, context.Canceled)
	saved := mustOpenBuildFile(t, cp)
	assert.False(t, saved.TestWriter.Read)
	assert.False(t, saved.TestWriter.OutcomeRead)
	assert.Equal(t, testsCouldNotRun, saved.TestWriter.State)

	outcome, err := cp.GetTestWriterAssignment(agreedTestWriter)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindCouldNotRun, outcome.Work.Kind())
	saved = mustOpenBuildFile(t, cp)
	assert.True(t, saved.TestWriter.Read)
	assert.True(t, saved.TestWriter.OutcomeRead)
}
