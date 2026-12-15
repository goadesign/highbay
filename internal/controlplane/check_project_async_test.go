// These tests own the persistent Linux GOCACHE mount and server-owned async
// check_project contract: slow checks return state="running", survive caller
// disconnects, complete on the server, deliver their verdict once on reattach,
// and discard stale detached verdicts after working-copy edits.
package controlplane

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/verify/candidate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCheckProjectMountsPersistentBuildCache verifies that a configured
// CheckBuildCacheDir is mounted read-write at /gocache with GOCACHE=/gocache,
// while leaving it unconfigured keeps the per-container scratch cache.
func TestCheckProjectMountsPersistentBuildCache(t *testing.T) {
	installFakeDocker(t)
	builder := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder})

	t.Run("configured build cache mounts at /gocache", func(t *testing.T) {
		daemon := newFakeDockerDaemon(t)
		t.Setenv("DOCKER_HOST", daemon.hostURI)
		modCache := newCheckModuleCache(t)
		buildCache := newCheckModuleCache(t)
		cp := openCheckCPWithCaches(t, filepath.Join(realTempDir(t), "cards"), newShopModule(t, nil), modCache, buildCache)
		defer func() { assert.NoError(t, cp.Close()) }()
		readAsyncCheckSlice(t, cp)

		res, err := cp.CheckProject(builder)
		require.NoError(t, err)
		assert.True(t, requireCheckCompleted(t, res).Passed)

		created := daemon.createdContainers()
		require.NotEmpty(t, created)
		last := created[len(created)-1]
		assert.Contains(t, last.Env, "GOCACHE="+containerBuildCache)
		assert.True(t, slices.ContainsFunc(last.Mounts, func(m candidate.Mount) bool {
			return m.Target == containerBuildCache && m.Source == buildCache && !m.ReadOnly
		}), "expected rw mount of CheckBuildCacheDir at /gocache, got %+v", last.Mounts)
	})

	t.Run("unconfigured build cache keeps container-local GOCACHE", func(t *testing.T) {
		daemon := newFakeDockerDaemon(t)
		t.Setenv("DOCKER_HOST", daemon.hostURI)
		cp := openCheckCPWithCaches(t, filepath.Join(realTempDir(t), "cards"), newShopModule(t, nil), newCheckModuleCache(t), "")
		defer func() { assert.NoError(t, cp.Close()) }()
		readAsyncCheckSlice(t, cp)

		res, err := cp.CheckProject(builder)
		require.NoError(t, err)
		assert.True(t, requireCheckCompleted(t, res).Passed)

		created := daemon.createdContainers()
		require.NotEmpty(t, created)
		last := created[len(created)-1]
		assert.Contains(t, last.Env, "GOCACHE=/work/gocache")
		assert.False(t, slices.ContainsFunc(last.Mounts, func(m candidate.Mount) bool {
			return m.Target == containerBuildCache
		}), "unexpected /gocache mount when CheckBuildCacheDir is empty")
	})
}

// TestCheckProjectReturnsRunningWhenSlowAndDeliversOnce verifies that a check
// exceeding checkWait returns state="running" without canceling the container,
// a follow-up call reattaches and receives the completed verdict once, and a
// third call starts a fresh check operation.
func TestCheckProjectReturnsRunningWhenSlowAndDeliversOnce(t *testing.T) {
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	cp := openCheckCPWithCaches(t, filepath.Join(realTempDir(t), "cards"), newShopModule(t, nil), newCheckModuleCache(t), newCheckModuleCache(t))
	cp.checkWait = 80 * time.Millisecond
	defer func() { assert.NoError(t, cp.Close()) }()
	readAsyncCheckSlice(t, cp)

	blocked, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce()
	var first atomic.Bool
	daemon.setBeforeCall(func(reqCtx context.Context, verb string) {
		if verb != "create" || !first.CompareAndSwap(false, true) {
			return
		}
		close(blocked)
		select {
		case <-release:
		case <-reqCtx.Done():
		}
	})

	builder := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder})
	running, err := cp.CheckProject(builder)
	require.NoError(t, err)
	runningOutcome := requireCheckRunning(t, running)
	require.NotEmpty(t, running.OpID)
	assert.Contains(t, runningOutcome.Message, running.OpID)
	assert.Equal(t, []genhighbay.BuilderNextAction{"check_project"}, runningOutcome.NextActions)

	// Reattaching while still running and releasing Docker delivers the exact completed check.
	cp.checkWait = 10 * time.Second
	var completedErr error
	completedCh := make(chan string, 1)
	go func() {
		res, callErr := cp.CheckProject(builder)
		completedErr = callErr
		if res != nil {
			completed, ok := res.Outcome.AsCompleted()
			assert.True(t, ok, "expected completed outcome, got %q", res.Outcome.Kind())
			if ok {
				assert.True(t, completed.Passed)
				assert.Equal(t, []genhighbay.BuilderNextAction{"check_project"}, completed.NextActions,
					"the Builder can commit the slice and check again")
			}
			completedCh <- res.OpID
		} else {
			completedCh <- ""
		}
	}()
	waitForCheckContainer(t, blocked)
	releaseOnce()
	select {
	case gotOpID := <-completedCh:
		require.NoError(t, completedErr)
		assert.Equal(t, running.OpID, gotOpID, "follow-up check_project must reattach to the exact running operation")
	case <-time.After(10 * time.Second):
		require.FailNow(t, "reattached check_project did not complete")
	}

	// A subsequent check_project starts a fresh operation with a new op_id.
	fresh, err := cp.CheckProject(builder)
	require.NoError(t, err)
	assert.True(t, requireCheckCompleted(t, fresh).Passed)
	assert.NotEqual(t, running.OpID, fresh.OpID)
}

// TestCheckProjectSurvivesCallerDisconnectAndReattaches simulates a 60s MCP
// client canceling check_project mid-flight. The server-owned check must finish
// without killing the container and return its completed verdict on retry.
func TestCheckProjectSurvivesCallerDisconnectAndReattaches(t *testing.T) {
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	cp := openCheckCPWithCaches(t, filepath.Join(realTempDir(t), "cards"), newShopModule(t, nil), newCheckModuleCache(t), newCheckModuleCache(t))
	defer func() { assert.NoError(t, cp.Close()) }()
	readAsyncCheckSlice(t, cp)

	blocked, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce()
	var first atomic.Bool
	daemon.setBeforeCall(func(reqCtx context.Context, verb string) {
		if verb != "create" || !first.CompareAndSwap(false, true) {
			return
		}
		close(blocked)
		select {
		case <-release:
		case <-reqCtx.Done():
		}
	})

	reqCtx, reqCancel := context.WithCancel(WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder}))
	defer reqCancel()
	errCh := make(chan error, 1)
	go func() {
		_, err := cp.CheckProject(reqCtx)
		errCh <- err
	}()
	select {
	case <-blocked:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "check_project never reached docker create")
	}

	// Cancel only the caller request (like an MCP client 60s timeout).
	reqCancel()
	select {
	case err := <-errCh:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "canceled caller did not return promptly")
	}

	// Release Docker; the server-owned check finishes in the background.
	releaseOnce()
	builder := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder})
	res, err := cp.CheckProject(builder)
	require.NoError(t, err)
	assert.True(t, requireCheckCompleted(t, res).Passed)
	created := daemon.createdContainers()
	require.Len(t, created, 3, "one slice check prepares dependencies, validates the project, and tests offline")
	for _, c := range created {
		assert.Equal(t, "highbay.check="+res.OpID, c.Label, "caller disconnect must reuse the completed server-owned run")
	}
}

// TestCheckProjectDiscardsDetachedResultAfterWorkingCopyEdit ensures that if a
// Builder edits files after a detached check completes, the next check_project
// runs a fresh container instead of delivering the stale completed verdict.
func TestCheckProjectDiscardsDetachedResultAfterWorkingCopyEdit(t *testing.T) {
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	workspace := newShopModule(t, nil)
	cp := openCheckCPWithCaches(t, filepath.Join(realTempDir(t), "cards"), workspace, newCheckModuleCache(t), newCheckModuleCache(t))
	cp.checkWait = 80 * time.Millisecond
	defer func() { assert.NoError(t, cp.Close()) }()
	builderCopy := readAsyncCheckSlice(t, cp)

	blocked, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce()
	var first atomic.Bool
	daemon.setBeforeCall(func(reqCtx context.Context, verb string) {
		if verb != "create" || !first.CompareAndSwap(false, true) {
			return
		}
		close(blocked)
		select {
		case <-release:
		case <-reqCtx.Done():
		}
	})

	builder := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder})
	running, err := cp.CheckProject(builder)
	require.NoError(t, err)
	requireCheckRunning(t, running)

	waitForCheckContainer(t, blocked)
	releaseOnce()
	require.Eventually(t, func() bool {
		cp.activeChecksMu.Lock()
		active := cp.activeChecks[0]
		cp.activeChecksMu.Unlock()
		if active == nil {
			return false
		}
		select {
		case <-active.done:
			return true
		default:
			return false
		}
	}, 10*time.Second, 10*time.Millisecond)

	// Modify a Go file in the builder's copy before calling check_project again.
	require.NoError(t, os.WriteFile(filepath.Join(builderCopy, "services", "shop", "edited.go"), []byte("package shop\n"), 0o600))

	cp.checkWait = 10 * time.Second
	fresh, err := cp.CheckProject(builder)
	require.NoError(t, err)
	assert.True(t, requireCheckCompleted(t, fresh).Passed)
	assert.NotEqual(t, running.OpID, fresh.OpID, "editing the builder copy must invalidate an unconsumed detached result")
	assert.Len(t, daemon.createdContainers(), 6, "second fresh check_project run must execute after working-copy edit")
}

// TestCheckProjectDiscardsInFlightResultAfterWorkingCopyEdit proves that when a
// Builder receives state="running", edits files while that check is STILL
// running, and calls check_project again before the first check finishes, the
// reattached call discards the stale pre-edit verdict and runs a fresh check.
func TestCheckProjectDiscardsInFlightResultAfterWorkingCopyEdit(t *testing.T) {
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	workspace := newShopModule(t, nil)
	cp := openCheckCPWithCaches(t, filepath.Join(realTempDir(t), "cards"), workspace, newCheckModuleCache(t), newCheckModuleCache(t))
	cp.checkWait = 80 * time.Millisecond
	defer func() { assert.NoError(t, cp.Close()) }()
	builderCopy := readAsyncCheckSlice(t, cp)

	blocked, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce()
	var first atomic.Bool
	daemon.setBeforeCall(func(reqCtx context.Context, verb string) {
		if verb != "create" || !first.CompareAndSwap(false, true) {
			return
		}
		close(blocked)
		select {
		case <-release:
		case <-reqCtx.Done():
		}
	})

	builder := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder})
	running, err := cp.CheckProject(builder)
	require.NoError(t, err)
	requireCheckRunning(t, running)

	// Wait until the first check is actively paused in Docker create, then edit
	// the working copy WHILE the first check is still running.
	waitForCheckContainer(t, blocked)
	require.NoError(t, os.WriteFile(filepath.Join(builderCopy, "services", "shop", "edited_in_flight.go"), []byte("package shop\n"), 0o600))

	// Join while check #1 is still running, then release Docker: the second call
	// must discard check #1's stale verdict and run a fresh check #2.
	cp.checkWait = 10 * time.Second
	type checkReply struct {
		res *genhighbay.CheckProjectResult
		err error
	}
	replyCh := make(chan checkReply, 1)
	go func() {
		res, callErr := cp.CheckProject(builder)
		replyCh <- checkReply{res: res, err: callErr}
	}()
	// Give the second call a moment to attach while check #1 is still blocked,
	// then release check #1.
	time.Sleep(50 * time.Millisecond)
	releaseOnce()

	var reply checkReply
	select {
	case reply = <-replyCh:
	case <-time.After(15 * time.Second):
		require.FailNow(t, "reattached check_project after in-flight edit did not finish")
	}
	require.NoError(t, reply.err)
	assert.True(t, requireCheckCompleted(t, reply.res).Passed)
	assert.NotEqual(t, running.OpID, reply.res.OpID, "editing while a check runs must discard the stale in-flight verdict and start a fresh check")
	assert.Len(t, daemon.createdContainers(), 6, "discarding the stale in-flight check must execute a fresh second run")
}

// TestCheckProjectDiscardsDetachedResultAfterGitCommit verifies that committing
// an already-existing uncommitted file in the Builder copy (which leaves file
// sizes and mtimes unchanged) invalidates an unconsumed detached check result.
func TestCheckProjectDiscardsDetachedResultAfterGitCommit(t *testing.T) {
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	workspace := newShopModule(t, nil)
	cp := openCheckCPWithCaches(t, filepath.Join(realTempDir(t), "cards"), workspace, newCheckModuleCache(t), newCheckModuleCache(t))
	cp.checkWait = 80 * time.Millisecond
	defer func() { assert.NoError(t, cp.Close()) }()
	builderCopy := readAsyncCheckSlice(t, cp)

	require.NoError(t, os.WriteFile(filepath.Join(builderCopy, "services", "shop", "pending.go"), []byte("package shop\n"), 0o600))

	blocked, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce()
	var first atomic.Bool
	daemon.setBeforeCall(func(reqCtx context.Context, verb string) {
		if verb != "create" || !first.CompareAndSwap(false, true) {
			return
		}
		close(blocked)
		select {
		case <-release:
		case <-reqCtx.Done():
		}
	})

	builder := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder})
	running, err := cp.CheckProject(builder)
	require.NoError(t, err)
	requireCheckRunning(t, running)

	waitForCheckContainer(t, blocked)
	releaseOnce()
	require.Eventually(t, func() bool {
		cp.activeChecksMu.Lock()
		active := cp.activeChecks[0]
		cp.activeChecksMu.Unlock()
		if active == nil {
			return false
		}
		select {
		case <-active.done:
			return true
		default:
			return false
		}
	}, 10*time.Second, 10*time.Millisecond)

	// Commit pending.go without modifying its working-tree content, size, or mtime.
	gitForLayoutTest(t, builderCopy, "add", "services/shop/pending.go")
	gitForLayoutTest(t, builderCopy, "-c", "user.name=Builder", "-c", "user.email=builder@example.com", "commit", "-qm", "Seal pending.go")

	cp.checkWait = 10 * time.Second
	fresh, err := cp.CheckProject(builder)
	require.NoError(t, err)
	assert.True(t, requireCheckCompleted(t, fresh).Passed)
	assert.NotEqual(t, running.OpID, fresh.OpID, "committing inside the builder copy must invalidate an unconsumed detached result")
	assert.Len(t, daemon.createdContainers(), 6, "committing must trigger a fresh check_project run")
}

// TestCheckProjectReturnsNoBuildWhileTargetPreparing verifies that a Studio
// Builder calling check_project while TargetSetup is still preparing receives
// no_build rather than forbidden before WorkerSlots are populated.
func TestCheckProjectReturnsNoBuildWhileTargetPreparing(t *testing.T) {
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	repo, _, cp := newStudioBuildHarness(t)
	cp.checker = candidate.NewContainerRunner()
	cp.checkHelper = testCheckHelper(t)
	cp.checkWorkDir = filepath.Join(cp.cards.dir, "check-work")
	require.NoError(t, os.MkdirAll(cp.checkWorkDir, 0o700))

	project := productionBuildGit(t, repo, "rev-parse", "HEAD")
	files, evaluated, deps, module := studioTwoServiceDesign(t)
	card := confirmStudioChange(t, cp, "chg-prep-check", project, files, module, deps, evaluated)

	entered, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce()
	cp.studioGenerate = func(ctx context.Context, snapshot designeval.ModuleSnapshot) (map[string][]byte, error) {
		close(entered)
		select {
		case <-release:
			return cp.evaluator.Generate(ctx, snapshot)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	user := asCaller(studioOwner, CallerUser)
	_, err := cp.AddToBuild(user, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}},
		Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	})
	require.NoError(t, err)
	select {
	case <-entered:
	case <-time.After(time.Minute):
		require.FailNow(t, "build preparation did not reach synthesis")
	}

	builder := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})
	_, err = cp.CheckProject(builder)
	assertServiceError(t, err, "no_build")
	releaseOnce()
}

// TestCheckProjectReattachStaleSharesSingleWaitDeadline verifies that when a
// reattached check finishes stale after consuming part of checkWait, the fresh
// check shares the remaining entry deadline rather than waiting another full
// checkWait window.
func TestCheckProjectReattachStaleSharesSingleWaitDeadline(t *testing.T) {
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	workspace := newShopModule(t, nil)
	cp := openCheckCPWithCaches(t, filepath.Join(realTempDir(t), "cards"), workspace, newCheckModuleCache(t), newCheckModuleCache(t))
	cp.checkWait = 80 * time.Millisecond
	defer func() { assert.NoError(t, cp.Close()) }()
	builderCopy := readAsyncCheckSlice(t, cp)

	firstBlocked, releaseFirst := make(chan struct{}), make(chan struct{})
	releaseFirstOnce := sync.OnceFunc(func() { close(releaseFirst) })
	defer releaseFirstOnce()
	secondBlocked, releaseSecond := make(chan struct{}), make(chan struct{})
	releaseSecondOnce := sync.OnceFunc(func() { close(releaseSecond) })
	defer releaseSecondOnce()
	var creates atomic.Int32
	daemon.setBeforeCall(func(reqCtx context.Context, verb string) {
		if verb != "create" {
			return
		}
		switch creates.Add(1) {
		case 1:
			close(firstBlocked)
			select {
			case <-releaseFirst:
			case <-reqCtx.Done():
			}
		case 4:
			close(secondBlocked)
			select {
			case <-releaseSecond:
			case <-reqCtx.Done():
			}
		}
	})

	builder := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder})
	running, err := cp.CheckProject(builder)
	require.NoError(t, err)
	requireCheckRunning(t, running)
	waitForCheckContainer(t, firstBlocked)

	// Mutate the working copy so the first check becomes stale on completion.
	require.NoError(t, os.WriteFile(filepath.Join(builderCopy, "services", "shop", "stale.go"), []byte("package shop\n"), 0o600))

	// Give the retry a 2.5s single deadline and release the stale first check
	// after 400ms; once the first check finishes (~600ms), CheckProject discards
	// it and starts a fresh second check that blocks on secondBlocked. The call
	// must return running at the shared 2.5s deadline rather than waiting another
	// full 2.5s (5s total).
	cp.checkWait = 2500 * time.Millisecond
	go func() {
		time.Sleep(400 * time.Millisecond)
		releaseFirstOnce()
	}()

	start := time.Now()
	res, err := cp.CheckProject(builder)
	elapsed := time.Since(start)
	require.NoError(t, err)
	requireCheckRunning(t, res)
	require.NotEqual(t, running.OpID, res.OpID, "stale reattach must start a fresh check")
	assert.Less(t, elapsed, 3800*time.Millisecond, "stale reattach plus fresh check must share one checkWait deadline")
	select {
	case <-secondBlocked:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "fresh second check never reached docker create")
	}
	releaseSecondOnce()
}

// TestCheckProjectDetachedRefusesStopWhileIdle proves that a detached
// check_project running in the background after the caller received
// state="running" still holds checkWork and refuses StopWhileIdle until the
// server-owned check completes.
func TestCheckProjectDetachedRefusesStopWhileIdle(t *testing.T) {
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	workspace := newShopModule(t, nil)
	cp := openCheckCPWithCaches(t, filepath.Join(realTempDir(t), "cards"), workspace, newCheckModuleCache(t), newCheckModuleCache(t))
	cp.checkWait = 80 * time.Millisecond
	defer func() { assert.NoError(t, cp.Close()) }()
	readAsyncCheckSlice(t, cp)

	blocked, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce()
	var held atomic.Bool
	daemon.setBeforeCall(func(reqCtx context.Context, verb string) {
		if verb != "create" || !held.CompareAndSwap(false, true) {
			return
		}
		close(blocked)
		select {
		case <-release:
		case <-reqCtx.Done():
		}
	})

	builder := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder})
	running, err := cp.CheckProject(builder)
	require.NoError(t, err)
	requireCheckRunning(t, running)
	waitForCheckContainer(t, blocked)

	// Caller returned state="running", but the server-owned check still holds checkWork.
	stopCalled := false
	stopped, _, err := cp.StopWhileIdle(t.Context(), func() bool {
		stopCalled = true
		return true
	})
	require.NoError(t, err)
	assert.False(t, stopCalled, "StopWhileIdle must not invoke stop while a detached check runs")
	assert.False(t, stopped, "StopWhileIdle must refuse while a detached check runs")

	releaseOnce()
	require.Eventually(t, func() bool {
		cp.activeChecksMu.Lock()
		active := cp.activeChecks[0]
		cp.activeChecksMu.Unlock()
		if active == nil {
			return true
		}
		select {
		case <-active.done:
			return true
		default:
			return false
		}
	}, 10*time.Second, 10*time.Millisecond)

	// Once the detached check finishes and releases checkWork, StopWhileIdle succeeds.
	require.Eventually(t, func() bool {
		called := false
		ok, _, stopErr := cp.StopWhileIdle(t.Context(), func() bool {
			called = true
			return true
		})
		return stopErr == nil && called && ok
	}, 5*time.Second, 10*time.Millisecond, "StopWhileIdle must succeed once the detached check finishes")
}

// TestCheckProjectConcurrentWaitersBothReceiveVerdict proves that when two
// check_project calls from the same Builder wait concurrently on the same
// unchanged working copy, both receive the completed verdict (never (nil, nil)
// and never triggering an unnecessary duplicate run), while any subsequent call
// after delivery starts fresh.
func TestCheckProjectConcurrentWaitersBothReceiveVerdict(t *testing.T) {
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	workspace := newShopModule(t, nil)
	cp := openCheckCPWithCaches(t, filepath.Join(realTempDir(t), "cards"), workspace, newCheckModuleCache(t), newCheckModuleCache(t))
	cp.checkWait = 10 * time.Second
	defer func() { assert.NoError(t, cp.Close()) }()
	builderCopy := readAsyncCheckSlice(t, cp)

	blocked, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce()
	var first atomic.Bool
	daemon.setBeforeCall(func(reqCtx context.Context, verb string) {
		if verb != "create" || !first.CompareAndSwap(false, true) {
			return
		}
		close(blocked)
		select {
		case <-release:
		case <-reqCtx.Done():
		}
	})

	builder := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder})
	type reply struct {
		res *genhighbay.CheckProjectResult
		err error
	}
	firstCh := make(chan reply, 1)
	go func() {
		res, err := cp.CheckProject(builder)
		firstCh <- reply{res: res, err: err}
	}()
	waitForCheckContainer(t, blocked)

	// Start a concurrent second check_project on the same slot while check #1 is
	// still blocked and wait until it attaches (marking active.detached = true).
	secondCh := make(chan reply, 1)
	go func() {
		res, err := cp.CheckProject(builder)
		secondCh <- reply{res: res, err: err}
	}()
	require.Eventually(t, func() bool {
		cp.activeChecksMu.Lock()
		active := cp.activeChecks[0]
		cp.activeChecksMu.Unlock()
		if active == nil {
			return false
		}
		active.mu.Lock()
		detached := active.detached
		active.mu.Unlock()
		return detached
	}, 5*time.Second, 10*time.Millisecond)

	releaseOnce()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var r1, r2 reply
	select {
	case r1 = <-firstCh:
	case <-ctx.Done():
		t.Fatal("the original check did not return")
	}
	select {
	case r2 = <-secondCh:
	case <-ctx.Done():
		t.Fatal("the reattached check did not return")
	}
	require.NoError(t, r1.err)
	require.NoError(t, r2.err)
	assert.True(t, requireCheckCompleted(t, r1.res).Passed)
	assert.True(t, requireCheckCompleted(t, r2.res).Passed)
	assert.Equal(t, r1.res.OpID, r2.res.OpID, "both concurrent waiters must receive the same operation verdict")
	assert.Len(t, daemon.createdContainers(), 3, "concurrent waiters on an unchanged folder must not start a duplicate run")

	// Deterministically verify reverse completion order: if the reattached waiter
	// consumes first, the original waiter still receives its completed verdict
	// rather than (nil, nil).
	id, err := cp.resolveBuilderCallerSlot(Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder})
	require.NoError(t, err)

	expected := &genhighbay.CheckProjectResult{
		OpID:    "op-reverse",
		Outcome: genhighbay.NewProjectCheckOutcomeCompleted(&genhighbay.ProjectCheckCompleted{Passed: true}),
	}
	active := &activeProjectCheck{
		opID:       "op-reverse",
		slot:       id.slot,
		owner:      "alice@example.com",
		callerID:   "builder",
		buildStart: id.buildStart,
		baseGen:    id.baseGen,
		serviceKey: id.serviceKey,
		done:       make(chan struct{}),
		detached:   true,
	}
	active.recordCopyDir(t.Context(), builderCopy)
	active.finish(expected, nil, "")
	close(active.done)
	cp.activeChecksMu.Lock()
	cp.activeChecks[id.slot] = active
	cp.activeChecksMu.Unlock()

	_, span := cp.tracer("highbay/controlplane").Start(t.Context(), "test")
	defer span.End()
	reattachRes, reattachErr, reattachStale := cp.consumeFinishedCheck(t.Context(), span, active, id, true)
	require.NoError(t, reattachErr)
	assert.False(t, reattachStale)
	assert.Equal(t, expected, reattachRes)

	origRes, origErr, origStale := cp.consumeFinishedCheck(t.Context(), span, active, id, false)
	require.NoError(t, origErr)
	assert.False(t, origStale)
	assert.Equal(t, expected, origRes, "original waiter must still receive its verdict even when a reattached waiter consumed first")
}

// readAsyncCheckSlice keeps the Builder's slice open across repeated checks.
// A clean checkout can finish the slice on the first passing check.
func readAsyncCheckSlice(t *testing.T, cp *ControlPlane) string {
	t.Helper()
	folder := readCheckBuilderFixture(t, cp)
	writeTree(t, folder, map[string]string{"services/shop/work.go": "package shop\n"})
	return folder
}

// waitForCheckContainer bounds the rendezvous with the check helper.
func waitForCheckContainer(t *testing.T, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the Builder's check did not reach Docker create")
	}
}

// requireCheckCompleted asserts res is a completed CheckProjectResult and
// returns its completed verdict.
func requireCheckCompleted(t *testing.T, res *genhighbay.CheckProjectResult) *genhighbay.ProjectCheckCompleted {
	t.Helper()
	require.NotNil(t, res)
	completed, ok := res.Outcome.AsCompleted()
	require.True(t, ok, "expected completed check_project outcome, got %q", res.Outcome.Kind())
	return completed
}

// requireCheckRunning asserts res is a running CheckProjectResult and returns
// its running notice.
func requireCheckRunning(t *testing.T, res *genhighbay.CheckProjectResult) *genhighbay.ProjectCheckRunning {
	t.Helper()
	require.NotNil(t, res)
	running, ok := res.Outcome.AsRunning()
	require.True(t, ok, "expected running check_project outcome, got %q", res.Outcome.Kind())
	return running
}

// openCheckCPWithCaches opens a check-helper control plane with explicit
// module and Linux build caches.
func openCheckCPWithCaches(t *testing.T, cards, workspace, moduleCache, buildCache string) *ControlPlane {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	cp, err := newControlPlaneFixture(Options{
		Team: testTeamBinding(), CardsDir: cards, WorkspaceDir: workspace,
		Checker:             candidate.NewContainerRunner(),
		CheckHelper:         func() *exec.Cmd { return exec.Command(self, "check-run") },
		CheckModuleCacheDir: moduleCache,
		CheckBuildCacheDir:  buildCache,
		CheckTimeout:        time.Minute,
	})
	require.NoError(t, err)
	return cp
}
