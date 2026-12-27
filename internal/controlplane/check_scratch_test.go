// This file exercises recovery of execution files after a check's server stops.
package controlplane

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// TestCheckCleanupPreservesReplacedEvidence keeps the original directory
// locked while a different directory takes its path. Import evidence, test
// failure evidence and cleanup all stay with the original directory.
func TestCheckCleanupPreservesReplacedEvidence(t *testing.T) {
	work := realTempDir(t)
	id := newOperationID()
	dir := filepath.Join(work, id)
	lock, err := lockNewOperationDir(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, lock.Close()) })
	root, err := openCheckEvidence(lock)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	out, err := newCapWriter(root)
	require.NoError(t, err)
	_, err = out.Write([]byte("recorded before replacement"))
	require.NoError(t, err)
	require.NoError(t, root.WriteFile(activeCheckFile, nil, 0o600))
	require.NoError(t, root.Mkdir("src", 0o700))
	moved := filepath.Join(work, "original")
	require.NoError(t, os.Rename(dir, moved))
	require.NoError(t, os.Mkdir(dir, 0o700))
	replacement := map[string]string{
		activeCheckFile:          "replacement marker",
		outputMetaFile:           "replacement accounting",
		baselineTestFailuresFile: "replacement failure list",
		serviceImportsFile:       "replacement imports",
		"source.go":              "replacement contents",
	}
	for name, content := range replacement {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}

	op := &checkOperation{
		id: id, dir: dir, evidenceLock: lock, evidenceFiles: root, out: out, grantFD: -1, workspaceFD: -1,
	}
	unparsable, err := captureServiceImports(t.Context(), realTempDir(t), root)
	require.NoError(t, err)
	require.NoError(t, unparsable)
	scan, err := readServiceImports(moved)
	require.NoError(t, err)
	assert.Equal(t, noServiceBoundaries, scan.Outcome)
	require.NoError(t, op.reportServiceImports())
	capture := baselineTestCapture{output: out, finished: true}
	require.NoError(t, capture.save(true))
	assert.FileExists(t, filepath.Join(moved, baselineTestFailuresFile))
	require.ErrorContains(t, op.finish(nil), "check evidence directory")
	assert.FileExists(t, filepath.Join(moved, activeCheckFile))
	assert.FileExists(t, filepath.Join(moved, outputMetaFile))
	assert.DirExists(t, filepath.Join(moved, "src"))
	require.NoError(t, root.Remove(activeCheckFile))
	inUse, _, err := settleExitedCheck(lock, true)
	require.ErrorContains(t, err, "check evidence directory")
	assert.True(t, inUse, "a folder whose name moved may still hold running commands")
	for name, want := range replacement {
		got, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		assert.Equal(t, want, string(got), name)
	}
}

// TestCheckRecoversOnlyItsIdleScratch leaves an operation at each lifetime
// boundary and checks that reset/recovery keeps the saved output. A receipt
// cannot nominate an unrelated directory or replace the original ownership.
func TestCheckRecoversOnlyItsIdleScratch(t *testing.T) {
	for _, state := range []string{
		"idle", "active", "replaced", "wrong owner", "lost owner", "ownerless empty", "invalid receipt",
		"remounted absent", "remounted present", "same volume new device",
	} {
		t.Run(state, func(t *testing.T) {
			cards := filepath.Join(realTempDir(t), "project data", "cards")
			work := filepath.Join(cards, checkWorkFolder)
			require.NoError(t, os.MkdirAll(work, 0o700))
			op := &checkOperation{id: newOperationID()}
			op.dir = filepath.Join(work, op.id)
			lock, err := lockNewOperationDir(op.dir)
			require.NoError(t, err)
			require.NoError(t, op.prepareScratch(lock, ""))
			if op.scratchDir == "" {
				require.NoError(t, lock.Close())
				t.Skip("the test host has no short executable directory on the data volume")
			}
			t.Cleanup(func() { assert.NoError(t, os.RemoveAll(op.scratchDir)) })
			require.NoError(t, os.WriteFile(op.workPath("source.go"), []byte("private fixture"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(op.dir, outputFile), []byte("saved result"), 0o600))
			recovered, err := RecoverCheckOperations(cards)
			require.NoError(t, err)
			require.True(t, recovered.InUse)
			require.NoError(t, lock.Close())

			switch state {
			case "active":
				require.NoError(t, os.WriteFile(filepath.Join(op.dir, activeCheckFile), nil, 0o600))
				recovered, err := RecoverCheckOperations(cards)
				require.ErrorContains(t, err, filepath.Join(op.dir, activeCheckFile))
				require.True(t, recovered.InUse)
				assert.FileExists(t, op.workPath("source.go"))
				require.NoError(t, os.RemoveAll(op.scratchDir))
				recovered, err = RecoverCheckOperations(cards)
				require.ErrorContains(t, err, "did not confirm its Go commands stopped")
				require.True(t, recovered.InUse)
				assert.FileExists(t, filepath.Join(op.dir, checkScratchFile))
				require.NoError(t, os.Remove(filepath.Join(op.dir, activeCheckFile)))
			case "replaced":
				old := op.scratchDir + ".old"
				require.NoError(t, os.Rename(op.scratchDir, old))
				t.Cleanup(func() { assert.NoError(t, os.RemoveAll(old)) })
				require.NoError(t, os.Mkdir(op.scratchDir, 0o700))
				require.NoError(t, os.WriteFile(op.workPath("sentinel"), []byte("another directory"), 0o600))
				_, err := RecoverCheckOperations(cards)
				require.ErrorContains(t, err, "no longer matches its receipt")
				assert.FileExists(t, filepath.Join(op.dir, checkScratchFile))
				assert.FileExists(t, op.workPath("sentinel"))
				require.NoError(t, os.Remove(op.workPath("sentinel")))
				require.NoError(t, os.Remove(op.scratchDir))
				require.NoError(t, os.Rename(old, op.scratchDir))
			case "wrong owner":
				require.NoError(t, os.WriteFile(op.workPath(checkScratchOwner), []byte(newOperationID()), 0o600))
				_, err := RecoverCheckOperations(cards)
				require.ErrorContains(t, err, "belongs to another operation")
				assert.FileExists(t, op.workPath("source.go"))
				require.NoError(t, os.WriteFile(op.workPath(checkScratchOwner), []byte(op.id), 0o600))
			case "lost owner":
				require.NoError(t, os.Remove(op.workPath(checkScratchOwner)))
				_, err := RecoverCheckOperations(cards)
				require.ErrorContains(t, err, "lost its owner record")
				assert.FileExists(t, op.workPath("source.go"))
				assert.NoFileExists(t, op.workPath(checkScratchOwner), "recovery never restores an owner by name")
				assert.FileExists(t, filepath.Join(op.dir, checkScratchFile))
				require.NoError(t, os.WriteFile(op.workPath(checkScratchOwner), []byte(op.id), 0o600))
			case "ownerless empty":
				// Cleanup that unlinked the owner record and stopped before
				// removing the emptied folder leaves it for the next sweep.
				entries, err := os.ReadDir(op.scratchDir)
				require.NoError(t, err)
				for _, entry := range entries {
					require.NoError(t, os.RemoveAll(filepath.Join(op.scratchDir, entry.Name())))
				}
			case "invalid receipt":
				record, err := os.ReadFile(filepath.Join(op.dir, checkScratchFile))
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(op.dir, checkScratchFile), []byte("{"), 0o600))
				_, err = RecoverCheckOperations(cards)
				require.Error(t, err)
				assert.FileExists(t, op.workPath("source.go"))
				require.NoError(t, os.WriteFile(filepath.Join(op.dir, checkScratchFile), record, 0o600))
			case "remounted absent", "remounted present", "same volume new device":
				raw, err := os.ReadFile(filepath.Join(op.dir, checkScratchFile))
				require.NoError(t, err)
				var record checkScratchRecord
				require.NoError(t, json.Unmarshal(raw, &record))
				if state != "same volume new device" || record.VolumeID != "" {
					record.Device++
					if state != "same volume new device" && record.VolumeID != "" {
						record.VolumeID = "apfs:" + strings.Repeat("f", 32)
					}
					changed, err := json.Marshal(record)
					require.NoError(t, err)
					require.NoError(t, os.WriteFile(filepath.Join(op.dir, checkScratchFile), changed, 0o600))
				}
				if state != "same volume new device" {
					if state == "remounted absent" {
						require.NoError(t, os.RemoveAll(op.scratchDir))
					}
					_, err = RecoverCheckOperations(cards)
					require.ErrorContains(t, err, "inspect the original volume")
					assert.FileExists(t, filepath.Join(op.dir, checkScratchFile))
					if state == "remounted present" {
						assert.FileExists(t, op.workPath("source.go"))
					}
					require.NoError(t, os.WriteFile(filepath.Join(op.dir, checkScratchFile), raw, 0o600))
				}
			}

			recovered, err = RecoverCheckOperations(cards)
			require.NoError(t, err)
			assert.False(t, recovered.InUse)
			assert.NoDirExists(t, op.scratchDir)
			assert.NoFileExists(t, filepath.Join(op.dir, checkScratchFile))
			saved, err := os.ReadFile(filepath.Join(op.dir, outputFile))
			require.NoError(t, err)
			assert.Equal(t, "saved result", string(saved))
		})
	}
}

// TestCheckScratchKeepsItsOwnerWhenRemovalFails removes a check's emptied
// temporary folder after a late writer added a file to it. The removal fails
// and the folder keeps the owner record the removal unlinked, so once that
// file is gone the next attempt still verifies the folder as the
// operation's and removes it. When the record was already gone, the failed
// removal creates none, so a later attempt cannot claim the late file.
func TestCheckScratchKeepsItsOwnerWhenRemovalFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		owned bool
	}{
		{"owner record unlinked here", true},
		{"owner record already gone", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parent, id := t.TempDir(), newOperationID()
			leaf := checkScratchLeaf(id)
			dir := filepath.Join(parent, leaf)
			require.NoError(t, os.Mkdir(dir, 0o700))
			if tc.owned {
				require.NoError(t, os.WriteFile(filepath.Join(dir, checkScratchOwner), []byte(id), 0o600))
			}
			require.NoError(t, os.WriteFile(filepath.Join(dir, "late"), nil, 0o600))
			parentFD, err := unix.Open(parent, openDirFlags, 0)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, unix.Close(parentFD)) })
			fd, err := unix.Open(dir, openDirFlags, 0)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, unix.Close(fd)) })

			require.ErrorIs(t, removeOwnedCheckScratch(parentFD, fd, leaf, id), unix.ENOTEMPTY)
			assert.FileExists(t, filepath.Join(dir, "late"))
			if tc.owned {
				owner, err := os.ReadFile(filepath.Join(dir, checkScratchOwner))
				require.NoError(t, err, "the owner record is back")
				assert.Equal(t, id, string(owner))
			} else {
				assert.NoFileExists(t, filepath.Join(dir, checkScratchOwner), "no owner record is created")
			}

			require.NoError(t, os.Remove(filepath.Join(dir, "late")))
			require.NoError(t, removeOwnedCheckScratch(parentFD, fd, leaf, id))
			assert.NoDirExists(t, dir)
		})
	}
}

// TestCheckCompleteKeepsAReadyResult finishes operations whose result is
// ready. A failure to remove the operation's own files leaves the result
// standing and is kept for the helper to report, while kept files still
// fail the operation.
func TestCheckCompleteKeepsAReadyResult(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		// arrange leaves the operation in the state complete finds.
		arrange func(t *testing.T, op *checkOperation)
		// cleanup is the failure complete keeps, or empty for none.
		cleanup string
		// refusal is the error complete returns, or empty for none.
		refusal string
	}{
		{"files removed", func(*testing.T, *checkOperation) {}, "", ""},
		{"files remain", func(t *testing.T, op *checkOperation) {
			require.NoError(t, os.Rename(op.dir, op.dir+"-moved"))
		}, "check evidence directory", ""},
		{"files kept for a running command", func(_ *testing.T, op *checkOperation) {
			op.keepScratch = true
		}, "", "the check files were kept"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			op := newDeepCheckOperation(t)
			var err error
			op.out, err = newCapWriter(op.evidenceFiles)
			require.NoError(t, err)
			tc.arrange(t, op)
			err = op.complete()
			if tc.refusal != "" {
				assert.ErrorContains(t, err, tc.refusal)
				assert.NoError(t, op.cleanupErr)
				return
			}
			require.NoError(t, err)
			if tc.cleanup == "" {
				assert.NoError(t, op.cleanupErr)
				assert.NoDirExists(t, filepath.Join(op.dir, "tmp"))
				return
			}
			assert.ErrorContains(t, op.cleanupErr, tc.cleanup)
		})
	}
}
