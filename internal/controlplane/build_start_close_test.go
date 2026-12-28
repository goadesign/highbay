// This file proves shutdown drains generation after cancellation is observed.
package controlplane

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStartBuildCloseDrainsAfterCancellation holds the owner inside generation
// after it acknowledges cancellation. Once every goroutine is durably blocked,
// Close waits for release. The server stopped the preparation and its
// commands ended, so nothing failed: the Tester's read is refused as
// unavailable, Highbay saves no verdict and keeps no operation, and after the
// restart the same unread assignment is owed and its next read prepares it.
func TestStartBuildCloseDrainsAfterCancellation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cards := t.TempDir()
		cp := newBuildControlPlane(t, Options{CardsDir: cards})
		saveMarkingReadBuild(t, cp, buildableChange(t, cp, "chg"))
		cycle := cycleFromBuild(mustOpenBuildFile(t, cp), testerCheckReading{})
		writer := asCaller("alice@example.com", CallerTestWriter)
		owed := unreadTesterGeneration(t, cp)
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
		cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) { return copy, nil }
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
		assertRefused(t, got.err, "unavailable")
		assert.ErrorContains(t, got.err, "after it restarts")
		assert.Nil(t, got.result)
		if !returned {
			assert.NoError(t, <-closed)
		}
		reopened := newBuildControlPlane(t, Options{CardsDir: cards, WorkspaceDir: cp.currentWorkspaceDir()})
		saved := mustOpenBuildFile(t, reopened).TestWriter
		assert.Equal(t, testsAssigned, saved.State)
		assert.False(t, saved.Read)
		assert.True(t, saved.CheckedAt.IsZero(), "nothing failed")
		assert.Zero(t, saved.Attempt)
		state, err := reopened.cards.loadProjectBuilds()
		require.NoError(t, err)
		assert.Nil(t, state.TesterCheck)
		assert.Equal(t, owed, unreadTesterGeneration(t, reopened), "the restarted server owes the same assignment")
		reopened.buildCopyFactory = func(context.Context, string) (buildCopy, error) {
			return &buildCopyFixture{folder: fixtureTestWriterFolder(t, reopened)}, nil
		}
		recovered, err := reopened.GetTestWriterAssignment(writer)
		require.NoError(t, err)
		assert.Equal(t, genhighbay.TestWriterWorkKindAssigned, recovered.Work.Kind())
	})
}
