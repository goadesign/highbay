// This file checks the short temporary folder native checks give Go commands.
package controlplane

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/abspath"
)

// TestCheckTempLinkFitsAUnixSocket proves that a test which binds a socket in
// a fresh temporary folder runs even when the operation folder is too deep for
// a socket path, that its files stay in the operation folder, and that
// finishing the operation removes the link and the private folder holding it.
func TestCheckTempLinkFitsAUnixSocket(t *testing.T) {
	op := newDeepCheckOperation(t)
	var err error
	op.out, err = newCapWriter(op.evidenceFiles)
	require.NoError(t, err)
	require.NoError(t, op.createTempLink())
	t.Cleanup(func() { assert.NoError(t, op.removeTempLink()) })

	tmpdir := checkEnvValue(op.goEnv(op.dir, "test"), "TMPDIR")
	dir, err := os.MkdirTemp(tmpdir, "reg-")
	require.NoError(t, err)
	listener, err := net.Listen("unix", filepath.Join(dir, "s"))
	require.NoError(t, err)
	require.NoError(t, listener.Close())
	assert.DirExists(t, filepath.Join(filepath.Join(op.dir, "tmp"), filepath.Base(dir)), "test files stay in the operation folder")

	require.NoError(t, op.finish(nil))
	assert.NoDirExists(t, filepath.Dir(tmpdir))
	assert.NoDirExists(t, filepath.Join(op.dir, "tmp"))
}

// TestCheckTempLinkLifecycle proves the link exists only while the operation
// owns cleanup: a failure before the output file exists creates none, and a
// Go command group that may still run keeps it with the rest of the scratch.
func TestCheckTempLinkLifecycle(t *testing.T) {
	t.Run("output cannot be created", func(t *testing.T) {
		op := newDeepCheckOperation(t)
		require.NoError(t, os.RemoveAll(filepath.Join(op.dir, "tmp")))
		require.NoError(t, os.Mkdir(filepath.Join(op.dir, outputFile), 0o700))
		require.Error(t, op.start(t.Context()))
		assert.Nil(t, op.tempLink, "no link outside the operation folder before finish owns cleanup")
	})
	t.Run("Go command group may still run", func(t *testing.T) {
		op := newDeepCheckOperation(t)
		var err error
		op.out, err = newCapWriter(op.evidenceFiles)
		require.NoError(t, err)
		require.NoError(t, op.createTempLink())
		t.Cleanup(func() { assert.NoError(t, op.removeTempLink()) })
		op.keepScratch = true
		require.Error(t, op.finish(nil))
		_, err = os.Lstat(op.tempLink.path)
		assert.NoError(t, err, "a running Go command can still use its TMPDIR")
	})
}

// TestCheckTempLinkRefusesAGrantHoldingTheSystemTemporaryFolder proves that a
// project folder containing the system temporary folder, which holds other
// operations' links, is refused before any folder is created.
func TestCheckTempLinkRefusesAGrantHoldingTheSystemTemporaryFolder(t *testing.T) {
	root, err := abspath.Eval(tempLinkRoot)
	require.NoError(t, err)
	for _, grant := range []string{"/", root} {
		t.Run(grant, func(t *testing.T) {
			op := newDeepCheckOperation(t)
			op.grantRoot = grant
			assertServiceError(t, op.createTempLink(), "unprocessable")
			assert.Nil(t, op.tempLink)

			live := &checkOperation{id: newOperationID()}
			live.dir = filepath.Join(realTempDir(t), live.id)
			lock, err := lockNewOperationDir(live.dir)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, lock.Close()) })
			assertServiceError(t, live.prepareScratch(lock, grant), "unprocessable")
			assert.Empty(t, live.scratchDir)
			assert.NoFileExists(t, filepath.Join(live.dir, checkScratchFile))
		})
	}
}

// TestRemoveTempLinkLeavesWhatItDidNotMake proves cleanup removes nothing but
// the link and folder its own operation created, whatever the link or the
// folder at that path has become.
func TestRemoveTempLinkLeavesWhatItDidNotMake(t *testing.T) {
	cases := []struct {
		name string
		// change alters the created folder and returns the path that must
		// survive cleanup.
		change func(t *testing.T, op *checkOperation, holder string) string
	}{
		{
			name: "link replaced by a regular file",
			change: func(t *testing.T, _ *checkOperation, holder string) string {
				link := filepath.Join(holder, tempLinkName)
				require.NoError(t, os.Remove(link))
				require.NoError(t, os.WriteFile(link, []byte("not a link"), 0o600))
				return link
			},
		},
		{
			name: "link pointing somewhere else",
			change: func(t *testing.T, _ *checkOperation, holder string) string {
				link := filepath.Join(holder, tempLinkName)
				require.NoError(t, os.Remove(link))
				require.NoError(t, os.Symlink(t.TempDir(), link))
				return link
			},
		},
		{
			name: "folder replaced by another folder",
			change: func(t *testing.T, op *checkOperation, holder string) string {
				moved := holder + "-moved"
				require.NoError(t, os.Rename(holder, moved))
				t.Cleanup(func() { assert.NoError(t, os.RemoveAll(moved)) })
				require.NoError(t, os.Mkdir(holder, 0o700))
				link := filepath.Join(holder, tempLinkName)
				require.NoError(t, os.Symlink(filepath.Join(op.dir, "tmp"), link))
				return link
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			op := newDeepCheckOperation(t)
			require.NoError(t, op.createTempLink())
			holder := filepath.Dir(op.tempLink.path)
			t.Cleanup(func() { assert.NoError(t, os.RemoveAll(holder)) })
			survivor := tc.change(t, op, holder)
			require.NoError(t, op.removeTempLink())
			_, err := os.Lstat(survivor)
			assert.NoError(t, err, "cleanup must leave %s", survivor)
		})
	}
}

// TestCheckKeepsItsTemporaryFolderOutOfTheProject runs a check of the live
// working copy while the developer's TMPDIR is inside it. The check's short
// temporary folder is in the system temporary folder instead, so the copy
// holds only project files, the check passes, and the folder is gone when the
// check returns.
func TestCheckKeepsItsTemporaryFolderOutOfTheProject(t *testing.T) {
	goFixture := newFakeCheckGo(t)
	clients := newCheckTestServer(t, Options{WorkspaceDir: newShopModule(t, nil)}, goFixture.checkHelper(t))
	// An uncommitted file in the Builder's service makes the check copy the
	// live working copy rather than export its last commit.
	service := filepath.Join(clients.workingFolder, "services", "shop")
	workspaceTmp := filepath.Join(service, "tmp")
	require.NoError(t, os.MkdirAll(workspaceTmp, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(service, "notes.txt"), []byte("draft"), 0o600))
	t.Setenv("TMPDIR", workspaceTmp)
	goFixture.setOnRun(func(*checkGoCommand) (string, string, int) { return "", "", 0 })

	result, err := clients.httpClient.CheckProject(t.Context())
	require.NoError(t, err)
	completed := requireCheckCompleted(t, result)
	require.True(t, completed.Passed, completed.Message)
	commands := goFixture.recorded()
	require.NotEmpty(t, commands)
	holder := filepath.Dir(checkEnvValue(commands[len(commands)-1].Env, "TMPDIR"))
	inside, err := abspath.Within(clients.workingFolder, holder)
	require.NoError(t, err)
	assert.False(t, inside, "%s is inside the working copy", holder)
	assert.NoDirExists(t, holder)
}

// newDeepCheckOperation returns an operation whose tmp folder path alone is
// longer than any Unix socket path, with a source grant outside the system
// temporary folder.
func newDeepCheckOperation(t *testing.T) *checkOperation {
	t.Helper()
	op := &checkOperation{
		dir:       filepath.Join(t.TempDir(), strings.Repeat("d", 120)),
		grantRoot: t.TempDir(),
		grantFD:   -1, workspaceFD: -1,
	}
	lock, err := lockNewOperationDir(op.dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, lock.Close()) })
	op.evidenceLock = lock
	op.evidenceFiles, err = openCheckEvidence(lock)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, op.evidenceFiles.Close()) })
	require.NoError(t, os.Mkdir(filepath.Join(op.dir, "tmp"), 0o700))
	return op
}

// checkEnvValue returns name's value in env.
func checkEnvValue(env []string, name string) string {
	for _, entry := range env {
		if value, found := strings.CutPrefix(entry, name+"="); found {
			return value
		}
	}
	return ""
}
