// This file proves shutdown drains generation after cancellation is observed.
package controlplane

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStartBuildCloseDrainsAfterCancellation holds the owner inside generation
// after it acknowledges cancellation. Once every goroutine is durably blocked,
// Close waits for release and the completed read survives the store closing.
func TestStartBuildCloseDrainsAfterCancellation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cards := t.TempDir()
		cp := newBuildControlPlane(t, Options{CardsDir: cards})
		saveMarkingReadBuild(t, cp, buildableChange(t, cp, "chg"))
		cycle := cycleFromBuild(mustOpenBuildFile(t, cp))
		writer := asCaller("alice@example.com", CallerTestWriter)
		principal, ok := PrincipalFromContext(writer)
		require.True(t, ok)
		entered, canceled := make(chan struct{}), make(chan struct{})
		release := make(chan struct{})
		releaseGeneration := sync.OnceFunc(func() { close(release) })
		defer releaseGeneration()
		copy := &buildCopyFixture{folder: fixtureTestWriterFolder(t, cp)}
		copy.prepare = func(ctx context.Context, _ []designeval.StorySummary) error {
			close(entered)
			<-ctx.Done()
			close(canceled)
			<-release
			return errors.New("generation subprocess exited after cancellation")
		}
		cp.buildCopyFactory = func(context.Context, string, scaffold.Layout) (buildCopy, error) { return copy, nil }
		type outcome struct {
			result *testWriterAssignmentRead
			err    error
		}
		started := make(chan outcome, 1)
		go func() {
			result, err := cp.readTestWriterAssignment(writer, cycle)
			started <- outcome{result: result, err: err}
		}()
		<-entered
		closed := make(chan error, 1)
		go func() { closed <- cp.Close() }()
		<-canceled
		synctest.Wait()
		returned := false
		select {
		case err := <-closed:
			returned = true
			t.Errorf("Close returned while canceled generation was still held: %v", err)
		default:
		}
		releaseGeneration()
		got := <-started
		require.NoError(t, got.err)
		if !returned {
			assert.NoError(t, <-closed)
		}
		// Finish the reply after Close has released the card store. Serving
		// the captured verdict must not need another write.
		reply, err := cp.serveTestWriterWork(writer, principal, got.result.work)
		require.NoError(t, err)
		failure, ok := reply.Work.AsCouldNotRun()
		require.True(t, ok)
		assert.Equal(t, "The server stopped before the required tests could be prepared.", failure.Reason)
		reopened := newBuildControlPlane(t, Options{CardsDir: cards, WorkspaceDir: cp.currentWorkspaceDir()})
		persisted := mustStartedBuild(t, reopened, asCaller("alice@example.com", CallerUser), "chg")
		saved, ok := persisted.TestWriter.Tests.AsCouldNotRun()
		require.True(t, ok)
		assert.Equal(t, failure.Reason, saved.Reason)
		assert.Equal(t, failure.CheckedAt, saved.CheckedAt)
		assert.True(t, mustOpenBuildFile(t, reopened).TestWriter.OutcomeRead)
	})
}
