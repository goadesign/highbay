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

	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/verify/candidate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCheckProjectMountsPersistentBuildCache verifies that a configured
// CheckBuildCacheDir is mounted read-write at /gocache with GOCACHE=/gocache,
// while leaving it unconfigured keeps the per-container scratch cache.
func TestCheckProjectMountsPersistentBuildCache(t *testing.T) {
	installFakeDocker(t)
	alice := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})

	t.Run("configured build cache mounts at /gocache", func(t *testing.T) {
		daemon := newFakeDockerDaemon(t)
		t.Setenv("DOCKER_HOST", daemon.hostURI)
		modCache := newCheckModuleCache(t)
		buildCache := newCheckModuleCache(t)
		cp := openCheckCPWithCaches(t, filepath.Join(realTempDir(t), "cards"), newShopModule(t, nil), modCache, buildCache)
		defer func() { assert.NoError(t, cp.Close()) }()
		readCheckBuilderFixture(t, cp)

		res, err := cp.CheckProject(alice)
		require.NoError(t, err)
		assert.Equal(t, "completed", res.State)
		assert.True(t, res.Passed)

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
		readCheckBuilderFixture(t, cp)

		res, err := cp.CheckProject(alice)
		require.NoError(t, err)
		assert.Equal(t, "completed", res.State)
		assert.True(t, res.Passed)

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
	readCheckBuilderFixture(t, cp)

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

	alice := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	running, err := cp.CheckProject(alice)
	require.NoError(t, err)
	assert.Equal(t, "running", running.State)
	require.NotEmpty(t, running.OpID)
	assert.Contains(t, running.Message, running.OpID)

	// Reattaching while still running and releasing Docker delivers the exact completed check.
	cp.checkWait = 10 * time.Second
	var completedErr error
	completedCh := make(chan string, 1)
	go func() {
		res, callErr := cp.CheckProject(alice)
		completedErr = callErr
		if res != nil {
			assert.Equal(t, "completed", res.State)
			assert.True(t, res.Passed)
			completedCh <- res.OpID
		} else {
			completedCh <- ""
		}
	}()
	<-blocked
	releaseOnce()
	select {
	case gotOpID := <-completedCh:
		require.NoError(t, completedErr)
		assert.Equal(t, running.OpID, gotOpID, "follow-up check_project must reattach to the exact running operation")
	case <-time.After(10 * time.Second):
		require.FailNow(t, "reattached check_project did not complete")
	}

	// A subsequent check_project starts a fresh operation with a new op_id.
	fresh, err := cp.CheckProject(alice)
	require.NoError(t, err)
	assert.Equal(t, "completed", fresh.State)
	assert.True(t, fresh.Passed)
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
	readCheckBuilderFixture(t, cp)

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

	reqCtx, reqCancel := context.WithCancel(WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser}))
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
	alice := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	res, err := cp.CheckProject(alice)
	require.NoError(t, err)
	assert.Equal(t, "completed", res.State)
	assert.True(t, res.Passed)
	created := daemon.createdContainers()
	require.Len(t, created, 2, "one check_project run creates two containers (deps list + offline go test), never a second run")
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
	readCheckBuilderFixture(t, cp)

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

	alice := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	running, err := cp.CheckProject(alice)
	require.NoError(t, err)
	assert.Equal(t, "running", running.State)

	<-blocked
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
	builderCopy := filepath.Join(workspace, testwriter.BuilderRole.Folder)
	require.NoError(t, os.WriteFile(filepath.Join(builderCopy, "edited.go"), []byte("package shop\n"), 0o600))

	cp.checkWait = 10 * time.Second
	fresh, err := cp.CheckProject(alice)
	require.NoError(t, err)
	assert.Equal(t, "completed", fresh.State)
	assert.NotEqual(t, running.OpID, fresh.OpID, "editing the builder copy must invalidate an unconsumed detached result")
	assert.Len(t, daemon.createdContainers(), 4, "second fresh check_project run must execute after working-copy edit")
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
