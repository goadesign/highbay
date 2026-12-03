// This file exercises project state cleanup and its storage and process guards.
package project

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSweepRemovedProjects exercises the first observation, retention boundary,
// recovery, and every lock that can protect a project after its folder disappears.
func TestSweepRemovedProjects(t *testing.T) {
	root := physicalTempDir(t)
	require.NoError(t, os.Chmod(root, 0o700))
	workspace := filepath.Join(physicalTempDir(t), "workspace")
	require.NoError(t, os.Mkdir(workspace, 0o700))
	state := initializedState(t, root, workspace)
	marker := filepath.Join(state.Dir, missingSinceFile)
	record := filepath.Join(state.Dir, "project.json")
	original, err := os.ReadFile(record)
	require.NoError(t, err)
	cache := filepath.Join(root, "build-cache")
	require.NoError(t, os.Mkdir(cache, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(cache, "entry"), []byte("retained"), 0o600))

	now := time.Date(2026, 1, 2, 3, 4, 5, 6789, time.UTC)
	sweep := func(t *testing.T, at time.Time) []string {
		t.Helper()
		removed, err := SweepRemovedProjects(t.Context(), root, at, nil)
		require.NoError(t, err)
		return removed
	}
	assert.Empty(t, sweep(t, now))
	assert.NoDirExists(t, state.CardsDir(), "observing a present workspace needs no card store")
	require.NoError(t, os.Remove(workspace))
	assert.Empty(t, sweep(t, now))
	raw, err := readPrivate(marker)
	require.NoError(t, err)
	assert.Equal(t, now.Format(time.RFC3339Nano), string(raw))
	current, err := os.ReadFile(record)
	require.NoError(t, err)
	assert.Equal(t, original, current, "older readers still recognize the record")
	const retention = 7 * 24 * time.Hour
	assert.Empty(t, sweep(t, now.Add(retention-time.Nanosecond)))
	assert.FileExists(t, record)

	require.NoError(t, os.Mkdir(workspace, 0o700))
	assert.Empty(t, sweep(t, now.Add(MissingProjectTTL)))
	assert.NoFileExists(t, marker, "an observed return resets the waiting period")
	require.NoError(t, os.Remove(workspace))
	now = now.Add(2 * MissingProjectTTL)
	assert.Empty(t, sweep(t, now))
	expires := now.Add(retention)

	t.Run("another launcher holds the start lock", func(t *testing.T) {
		lock, err := state.StartLock(t.Context())
		require.NoError(t, err)
		defer func() { assert.NoError(t, lock.Close()) }()
		assert.Empty(t, sweep(t, expires))
		assert.FileExists(t, record)
	})

	t.Run("the project server still owns its store", func(t *testing.T) {
		holdSweepTestLock(t, filepath.Join(state.CardsDir(), "lock"))
		assert.Empty(t, sweep(t, expires))
		assert.FileExists(t, record)
	})

	t.Run("an accepted verification outlives the project server", func(t *testing.T) {
		holdSweepTestLock(t, filepath.Join(state.Dir, "runs", strings.Repeat("a", 32), "lock"))
		assert.Empty(t, sweep(t, expires))
		assert.FileExists(t, record)
	})

	t.Run("a detached check helper owns operation state", func(t *testing.T) {
		operation := filepath.Join(state.CardsDir(), "check-work", strings.Repeat("a", 32))
		require.NoError(t, os.MkdirAll(operation, 0o700))
		dir, err := os.Open(operation)
		require.NoError(t, err)
		defer func() { assert.NoError(t, dir.Close()) }()
		require.NoError(t, syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
		assert.Empty(t, sweep(t, expires))
		assert.FileExists(t, record)
	})

	t.Run("live target cleanup is unverified", func(t *testing.T) {
		leftover := filepath.Join(state.CardsDir(), "live", "live-kept")
		require.NoError(t, os.MkdirAll(leftover, 0o700))
		assert.Empty(t, sweep(t, expires))
		assert.FileExists(t, record)
		require.NoError(t, os.Remove(leftover))
	})

	external := physicalTempDir(t)
	externalInfo, err := os.Stat(external)
	require.NoError(t, err)
	externalFile := filepath.Join(external, "keep")
	require.NoError(t, os.WriteFile(externalFile, []byte("outside"), 0o600))
	for _, name := range []string{"check-modcache", "runs"} {
		contents := filepath.Join(state.Dir, name, "readonly")
		require.NoError(t, os.MkdirAll(contents, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(contents, "entry"), []byte("cache"), 0o600))
		mode := os.FileMode(0o555)
		if name == "runs" {
			mode = 0o500
		}
		require.NoError(t, os.Chmod(contents, mode))
		// A failing implementation may already have moved the directory.
		t.Cleanup(func() {
			retired := filepath.Join(root, retiredProjectPrefix+state.Record.ID, name, "readonly")
			for _, path := range []string{contents, retired} {
				if err := os.Chmod(path, 0o700); err != nil {
					assert.ErrorIs(t, err, os.ErrNotExist)
				}
			}
		})
	}
	require.NoError(t, os.Symlink(external, filepath.Join(state.Dir, "external-link")))
	require.NoError(t, os.MkdirAll(state.AttachmentsDir(), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(state.AttachmentsDir(), "pasted.png"), []byte("img"), 0o600))

	assert.Equal(t, []string{workspace}, sweep(t, expires))
	assert.NoDirExists(t, state.Dir)
	assert.NoDirExists(t, state.AttachmentsDir(), "project retirement removes sibling chat attachments")
	assert.FileExists(t, externalFile, "retirement never follows the symlink")
	infoAfter, err := os.Stat(external)
	require.NoError(t, err)
	assert.Equal(t, externalInfo.Mode(), infoAfter.Mode())
	assert.FileExists(t, filepath.Join(cache, "entry"))
	assert.Empty(t, sweep(t, expires), "retrying a completed removal is harmless")
	require.NoError(t, os.Mkdir(workspace, 0o700))
	recreated := initializedState(t, root, workspace)
	assert.NotEqual(t, state.Record.ID, recreated.Record.ID)
	assert.NoFileExists(t, marker)
}

// TestSweepRemovedProjectsPreservesUnknownTargets exercises the conservative
// mount check and prevents reserved-looking folders from authorizing removal.
func TestSweepRemovedProjectsPreservesUnknownTargets(t *testing.T) {
	root := physicalTempDir(t)
	require.NoError(t, os.Chmod(root, 0o700))
	workspace := filepath.Join("/Volumes", "missing-highbay-"+filepath.Base(physicalTempDir(t)), "repo")
	state := &State{Dir: projectDirectory(root, workspace), Record: Record{Directory: workspace}}
	lock, err := state.StartLock(t.Context())
	require.NoError(t, err)
	_, initErr := state.Initialize("uid:test")
	require.NoError(t, lock.Close())
	require.NoError(t, initErr)

	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	removed, err := SweepRemovedProjects(t.Context(), root, now, nil)
	require.NoError(t, err)
	assert.Empty(t, removed)
	marker := filepath.Join(state.Dir, missingSinceFile)
	assert.NoFileExists(t, marker)
	require.NoError(t, writePrivate(marker, []byte(now.Add(-2*MissingProjectTTL).Format(time.RFC3339Nano))))
	removed, err = SweepRemovedProjects(t.Context(), root, now, nil)
	require.NoError(t, err)
	assert.Empty(t, removed)
	assert.DirExists(t, state.Dir)

	unknown := filepath.Join(root, retiredProjectPrefix+strings.Repeat("b", 64))
	require.NoError(t, os.Mkdir(unknown, 0o700))
	sentinel := filepath.Join(unknown, "unrelated")
	require.NoError(t, os.WriteFile(sentinel, []byte("keep"), 0o600))
	removed, err = SweepRemovedProjects(t.Context(), root, now, nil)
	require.ErrorContains(t, err, "missing private absence marker")
	assert.Empty(t, removed)
	assert.FileExists(t, sentinel)

	require.NoError(t, writePrivate(filepath.Join(unknown, "another-file"),
		[]byte(now.Add(-MissingProjectTTL).Format(time.RFC3339Nano))))
	require.NoError(t, os.Symlink("another-file", filepath.Join(unknown, missingSinceFile)))
	removed, err = SweepRemovedProjects(t.Context(), root, now, nil)
	require.ErrorIs(t, err, syscall.ELOOP)
	assert.Empty(t, removed)
	assert.FileExists(t, sentinel, "a relative symlink cannot authorize retirement")
}

// TestReopeningProjectResetsAbsence verifies launches that see a workspace
// between sweeps protect the state when it disappears again.
func TestReopeningProjectResetsAbsence(t *testing.T) {
	for _, actor := range []string{"initialize", "serve"} {
		t.Run(actor, func(t *testing.T) {
			root := physicalTempDir(t)
			require.NoError(t, os.Chmod(root, 0o700))
			workspace := filepath.Join(physicalTempDir(t), "workspace")
			require.NoError(t, os.Mkdir(workspace, 0o700))
			state := initializedState(t, root, workspace)
			marker := filepath.Join(state.Dir, missingSinceFile)
			now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
			require.NoError(t, os.Remove(workspace))
			_, err := SweepRemovedProjects(t.Context(), root, now, nil)
			require.NoError(t, err)
			require.FileExists(t, marker)
			require.NoError(t, os.Mkdir(workspace, 0o700))
			if actor == "initialize" {
				lock, err := state.StartLock(t.Context())
				require.NoError(t, err)
				_, initErr := state.Initialize(state.Record.Owner)
				require.NoError(t, lock.Close())
				require.NoError(t, initErr)
			} else {
				require.NoError(t, state.SaveRunning(Running{}))
			}
			assert.NoFileExists(t, marker)
			require.NoError(t, os.Remove(workspace))
			removed, err := SweepRemovedProjects(t.Context(), root, now.Add(MissingProjectTTL), nil)
			require.NoError(t, err)
			assert.Empty(t, removed)
			assert.FileExists(t, marker)
		})
	}
}

// TestSweepRemovedProjectsFinishesRetiredState exercises a stopped removal
// that already moved its state out of project discovery.
func TestSweepRemovedProjectsFinishesRetiredState(t *testing.T) {
	root := physicalTempDir(t)
	require.NoError(t, os.Chmod(root, 0o700))
	workspace := physicalTempDir(t)
	state := initializedState(t, root, workspace)
	now := time.Date(2026, 1, 12, 0, 0, 0, 0, time.UTC)
	since := now.Add(-MissingProjectTTL).Format(time.RFC3339Nano)
	require.NoError(t, writePrivate(filepath.Join(state.Dir, missingSinceFile), []byte(since)))
	retired := filepath.Join(root, retiredProjectPrefix+state.Record.ID)
	require.NoError(t, os.Rename(state.Dir, retired))

	held, err := os.Open(retired)
	require.NoError(t, err)
	require.NoError(t, syscall.Flock(int(held.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	_, sweepErr := SweepRemovedProjects(t.Context(), root, now, nil)
	assert.DirExists(t, retired, "a concurrent removal owns the retired directory")
	require.NoError(t, held.Close())
	require.NoError(t, sweepErr)

	empty := filepath.Join(root, retiredProjectPrefix+strings.Repeat("b", 64))
	require.NoError(t, os.Mkdir(empty, 0o700))
	removed, err := SweepRemovedProjects(t.Context(), root, now, nil)
	assert.NoDirExists(t, empty, "resume the interval after unlinking the marker")
	require.NoError(t, err)
	assert.Empty(t, removed)
	assert.NoDirExists(t, retired)
	assert.DirExists(t, workspace)
}

// TestWorkspaceMountAvailability covers the common per-user removable
// volume layouts without modifying the host's mount table.
func TestWorkspaceMountAvailability(t *testing.T) {
	for _, test := range []struct {
		path        string
		devices     map[string]uint64
		unavailable bool
	}{
		{
			path:    "/media/alex/volume/project",
			devices: map[string]uint64{"/media": 1, "/media/alex": 1, "/media/alex/volume": 2},
		},
		{
			path:        "/run/media/alex/volume/project",
			devices:     map[string]uint64{"/run/media": 1, "/run/media/alex": 1, "/run/media/alex/volume": 1},
			unavailable: true,
		},
		{
			path:        "/run/media/alex/volume/project",
			devices:     map[string]uint64{"/run/media": 1, "/run/media/alex": 1},
			unavailable: true,
		},
	} {
		device := func(path string) (uint64, error) {
			if value, ok := test.devices[path]; ok {
				return value, nil
			}
			return 0, os.ErrNotExist
		}
		assert.Equal(t, test.unavailable, workspaceMountUnavailable(test.path, device), "%v", test.devices)
	}

	prefix := filepath.Join(physicalTempDir(t), "replaced-by-file")
	require.NoError(t, os.WriteFile(prefix, nil, 0o600))
	present, missing, err := observeWorkspace(filepath.Join(prefix, "workspace"))
	require.NoError(t, err)
	assert.False(t, present)
	assert.True(t, missing, "a non-directory prefix prevents the workspace from existing")

	t.Run("inaccessible parent leaves workspace availability unknown", func(t *testing.T) {
		parent := physicalTempDir(t)
		closeFolder(t, parent, 0o000)
		present, missing, err := observeWorkspace(filepath.Join(parent, "workspace"))
		require.NoError(t, err)
		assert.False(t, present)
		assert.False(t, missing)
	})
}

// TestStartLockChecksThePublishedInode ensures a descriptor opened before
// retirement cannot authorize work in a new state directory at the old path.
func TestStartLockChecksThePublishedInode(t *testing.T) {
	root := physicalTempDir(t)
	require.NoError(t, os.Chmod(root, 0o700))
	state := initializedState(t, root, physicalTempDir(t))
	lock, err := state.StartLock(t.Context())
	require.NoError(t, err)
	defer func() { assert.NoError(t, lock.Close()) }()
	path := filepath.Join(state.Dir, "start.lock")
	current, err := lockNamesCurrentFile(lock.file, path)
	require.NoError(t, err)
	assert.True(t, current)

	require.NoError(t, os.Rename(state.Dir, filepath.Join(root, "retired-fixture")))
	next, err := state.StartLock(t.Context())
	require.NoError(t, err)
	defer func() { assert.NoError(t, next.Close()) }()
	current, err = lockNamesCurrentFile(lock.file, path)
	require.NoError(t, err)
	assert.False(t, current)
}

// holdSweepTestLock simulates a long-lived owner with a real advisory lock.
func holdSweepTestLock(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, file.Close()) })
	require.NoError(t, syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	t.Cleanup(func() { assert.NoError(t, syscall.Flock(int(file.Fd()), syscall.LOCK_UN)) })
}

// TestRetireIfReplacedEmpty verifies automatic retirement of stale stopped
// project state when a workspace is deleted and recreated empty, while
// preserving non-empty folders, pending WALs, matching inodes, and active work.
func TestRetireIfReplacedEmpty(t *testing.T) {
	writeWorkspaceJSON := func(t *testing.T, state *State, body string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(state.CardsDir(), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(state.CardsDir(), "workspace.json"), []byte(body), 0o600))
	}
	dirIno := func(t *testing.T, dir string) uint64 {
		t.Helper()
		info, err := os.Lstat(dir)
		require.NoError(t, err)
		st, ok := info.Sys().(*syscall.Stat_t)
		require.True(t, ok)
		return st.Ino
	}
	setupStaleInPlace := func(t *testing.T) (root, workspace string, state *State) {
		t.Helper()
		root = physicalTempDir(t)
		require.NoError(t, os.Chmod(root, 0o700))
		workspace = filepath.Join(physicalTempDir(t), "workspace")
		require.NoError(t, os.Mkdir(workspace, 0o700))
		state = initializedState(t, root, workspace)
		oldIno := dirIno(t, workspace)
		writeWorkspaceJSON(t, state, fmt.Sprintf(`{"dir":".","in_place":true,"ws_dev":16777234,"ws_ino":%d}`, oldIno))
		require.NoError(t, os.Remove(workspace))
		require.NoError(t, os.Mkdir(workspace, 0o700))
		require.NotEqual(t, oldIno, dirIno(t, workspace))
		return root, workspace, state
	}

	t.Run("recreated_empty_folder_after_in_place_init_retires_state_and_siblings", func(t *testing.T) {
		root, workspace, state := setupStaleInPlace(t)
		oldID := state.Record.ID
		attDir := state.AttachmentsDir()
		skepticParent := filepath.Dir(state.SkepticDir())
		require.NoError(t, os.MkdirAll(attDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(attDir, "att.txt"), []byte("old"), 0o600))
		require.NoError(t, os.MkdirAll(state.SkepticDir(), 0o700))
		// Read-only cache entry inside state.Dir must still be cleaned cleanly.
		roDir := filepath.Join(state.Dir, "check-modcache", "ro")
		require.NoError(t, os.MkdirAll(roDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(roDir, "mod"), []byte("cached"), 0o600))
		require.NoError(t, os.Chmod(roDir, 0o555))
		t.Cleanup(func() {
			for _, p := range []string{roDir, filepath.Join(root, retiredProjectPrefix+oldID, "check-modcache", "ro")} {
				if err := os.Chmod(p, 0o700); err != nil {
					assert.ErrorIs(t, err, os.ErrNotExist)
				}
			}
		})

		lock, err := state.StartLock(t.Context())
		require.NoError(t, err)
		retired, err := state.RetireIfReplacedEmpty(t.Context(), lock)
		require.NoError(t, lock.Close())
		require.NoError(t, err)
		assert.True(t, retired)
		assert.NoDirExists(t, state.Dir)
		assert.NoDirExists(t, attDir)
		assert.NoDirExists(t, skepticParent)
		assert.Empty(t, state.Record.ID)
		assert.Equal(t, workspace, state.Record.Directory)

		// Re-locking and initializing creates a fresh project cleanly.
		freshLock, err := state.StartLock(t.Context())
		require.NoError(t, err)
		created, initErr := state.Initialize("uid:test")
		require.NoError(t, freshLock.Close())
		require.NoError(t, initErr)
		assert.True(t, created)
		assert.NotEqual(t, oldID, state.Record.ID)
	})

	t.Run("recreated_empty_folder_after_child_init_retires_state", func(t *testing.T) {
		root := physicalTempDir(t)
		require.NoError(t, os.Chmod(root, 0o700))
		workspace := filepath.Join(physicalTempDir(t), "workspace")
		require.NoError(t, os.Mkdir(workspace, 0o700))
		state := initializedState(t, root, workspace)
		writeWorkspaceJSON(t, state, `{"dir":"shop","dev":16777234,"ino":4242}`)

		lock, err := state.StartLock(t.Context())
		require.NoError(t, err)
		retired, err := state.RetireIfReplacedEmpty(t.Context(), lock)
		require.NoError(t, lock.Close())
		require.NoError(t, err)
		assert.True(t, retired)
		assert.NoDirExists(t, state.Dir)
	})

	t.Run("non_empty_replaced_folder_preserves_state", func(t *testing.T) {
		_, workspace, state := setupStaleInPlace(t)
		require.NoError(t, os.WriteFile(filepath.Join(workspace, "README.md"), []byte("keep"), 0o600))

		lock, err := state.StartLock(t.Context())
		require.NoError(t, err)
		retired, err := state.RetireIfReplacedEmpty(t.Context(), lock)
		require.NoError(t, lock.Close())
		require.NoError(t, err)
		assert.False(t, retired)
		assert.FileExists(t, filepath.Join(state.Dir, "project.json"))
	})

	t.Run("same_inode_empty_folder_after_device_shift_preserves_state", func(t *testing.T) {
		root := physicalTempDir(t)
		require.NoError(t, os.Chmod(root, 0o700))
		workspace := filepath.Join(physicalTempDir(t), "workspace")
		require.NoError(t, os.Mkdir(workspace, 0o700))
		state := initializedState(t, root, workspace)
		writeWorkspaceJSON(t, state, fmt.Sprintf(`{"dir":".","in_place":true,"ws_dev":16777234,"ws_ino":%d}`, dirIno(t, workspace)))

		lock, err := state.StartLock(t.Context())
		require.NoError(t, err)
		retired, err := state.RetireIfReplacedEmpty(t.Context(), lock)
		require.NoError(t, lock.Close())
		require.NoError(t, err)
		assert.False(t, retired)
		assert.FileExists(t, filepath.Join(state.Dir, "project.json"))
	})

	t.Run("pending_init_wal_preserves_state", func(t *testing.T) {
		_, _, state := setupStaleInPlace(t)
		writeWorkspaceJSON(t, state, `{"dir":".","in_place":true,"stage_dir":"/tmp/stage","staging":".highbay-init-1","ws_dev":16777234,"ws_ino":1,"stage_dev":16777234,"stage_ino":2}`)

		lock, err := state.StartLock(t.Context())
		require.NoError(t, err)
		retired, err := state.RetireIfReplacedEmpty(t.Context(), lock)
		require.NoError(t, lock.Close())
		require.NoError(t, err)
		assert.False(t, retired)
		assert.FileExists(t, filepath.Join(state.Dir, "project.json"))
	})

	for _, guard := range []struct {
		name string
		arm  func(t *testing.T, state *State)
	}{
		{
			name: "running_server_holds_card_store",
			arm:  func(t *testing.T, state *State) { holdSweepTestLock(t, filepath.Join(state.CardsDir(), "lock")) },
		},
		{
			name: "active_verification_run",
			arm: func(t *testing.T, state *State) {
				holdSweepTestLock(t, filepath.Join(state.Dir, "runs", strings.Repeat("a", 32), "lock"))
			},
		},
		{
			name: "active_check_operation",
			arm: func(t *testing.T, state *State) {
				op := filepath.Join(state.CardsDir(), "check-work", strings.Repeat("a", 32))
				require.NoError(t, os.MkdirAll(op, 0o700))
				dir, err := os.Open(op)
				require.NoError(t, err)
				t.Cleanup(func() { assert.NoError(t, dir.Close()) })
				require.NoError(t, syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
				t.Cleanup(func() { assert.NoError(t, syscall.Flock(int(dir.Fd()), syscall.LOCK_UN)) })
			},
		},
		{
			name: "leftover_live_target",
			arm: func(t *testing.T, state *State) {
				require.NoError(t, os.MkdirAll(filepath.Join(state.CardsDir(), "live", "live-kept"), 0o700))
			},
		},
	} {
		t.Run(guard.name, func(t *testing.T) {
			_, _, state := setupStaleInPlace(t)
			guard.arm(t, state)
			lock, err := state.StartLock(t.Context())
			require.NoError(t, err)
			retired, err := state.RetireIfReplacedEmpty(t.Context(), lock)
			require.NoError(t, lock.Close())
			require.NoError(t, err)
			assert.False(t, retired)
			assert.FileExists(t, filepath.Join(state.Dir, "project.json"))
		})
	}
}
