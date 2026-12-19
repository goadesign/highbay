// This file checks the short temporary folder native checks give Go commands.
package controlplane

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCheckTempLinkFitsAUnixSocket proves that a test which binds a socket in
// a fresh temporary folder runs even when the operation folder is too deep for
// a socket path, that its files stay in the operation folder, and that cleanup
// removes the link and the private folder holding it.
func TestCheckTempLinkFitsAUnixSocket(t *testing.T) {
	setShortTempRoot(t)
	op := newDeepCheckOperation(t)
	require.NoError(t, op.createTempLink())

	tmpdir := checkEnvValue(op.goEnv(op.dir, "test"), "TMPDIR")
	dir, err := os.MkdirTemp(tmpdir, "reg-")
	require.NoError(t, err)
	listener, err := net.Listen("unix", filepath.Join(dir, "s"))
	require.NoError(t, err)
	require.NoError(t, listener.Close())
	assert.DirExists(t, filepath.Join(op.path("tmp"), filepath.Base(dir)), "test files stay in the operation folder")

	holder := filepath.Dir(tmpdir)
	require.NoError(t, removeOperationScratch(op.dir))
	assert.NoDirExists(t, holder)
	assert.NoDirExists(t, op.dir)
}

// TestRemoveTempLinkLeavesWhatItDidNotMake proves cleanup removes nothing but
// the link and folder its own operation created, whatever the record names
// or the link has become.
func TestRemoveTempLinkLeavesWhatItDidNotMake(t *testing.T) {
	cases := []struct {
		name string
		// change alters the created folder or record and returns the path
		// that must survive cleanup.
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
			name: "record naming a regular file",
			change: func(t *testing.T, op *checkOperation, holder string) string {
				file := filepath.Join(filepath.Dir(holder), "highbay-1")
				require.NoError(t, os.WriteFile(file, []byte("someone else's"), 0o600))
				writeTempLinkRecord(t, op, tempLinkRecord{Path: file})
				return file
			},
		},
		{
			name: "record naming another folder",
			change: func(t *testing.T, op *checkOperation, holder string) string {
				other := filepath.Join(filepath.Dir(holder), "highbay-2")
				require.NoError(t, os.Mkdir(other, 0o700))
				link := filepath.Join(other, tempLinkName)
				require.NoError(t, os.Symlink(op.path("tmp"), link))
				record := readTempLinkRecord(t, op)
				record.Path = other
				writeTempLinkRecord(t, op, record)
				return link
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setShortTempRoot(t)
			op := newDeepCheckOperation(t)
			require.NoError(t, op.createTempLink())
			survivor := tc.change(t, op, filepath.Dir(op.tempLink))
			require.NoError(t, removeOperationScratch(op.dir))
			_, err := os.Lstat(survivor)
			assert.NoError(t, err, "cleanup must leave %s", survivor)
			assert.NoDirExists(t, op.dir)
		})
	}
}

// setShortTempRoot points TMPDIR at a new folder short enough that the link
// path plus a test's socket name fits on macOS and Linux.
func setShortTempRoot(t *testing.T) {
	t.Helper()
	root, err := os.MkdirTemp("", "")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, os.RemoveAll(root)) })
	t.Setenv("TMPDIR", root)
}

// newDeepCheckOperation returns an operation whose tmp folder path alone is
// longer than any Unix socket path.
func newDeepCheckOperation(t *testing.T) *checkOperation {
	t.Helper()
	op := &checkOperation{dir: filepath.Join(t.TempDir(), strings.Repeat("d", 120))}
	require.NoError(t, os.MkdirAll(op.path("tmp"), 0o700))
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

// readTempLinkRecord reads the operation's saved temporary folder record.
func readTempLinkRecord(t *testing.T, op *checkOperation) tempLinkRecord {
	t.Helper()
	raw, err := os.ReadFile(op.path(tempLinkFile))
	require.NoError(t, err)
	var record tempLinkRecord
	require.NoError(t, json.Unmarshal(raw, &record))
	return record
}

// writeTempLinkRecord replaces the operation's saved temporary folder record.
func writeTempLinkRecord(t *testing.T, op *checkOperation, record tempLinkRecord) {
	t.Helper()
	raw, err := json.Marshal(record)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(op.path(tempLinkFile), raw, 0o600))
}
