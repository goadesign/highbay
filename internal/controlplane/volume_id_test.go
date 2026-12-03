// This file verifies persistent OS volume identity reads and volume matching
// rules used by workspace.json recovery.
package controlplane

import (
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestVolumeIDForFDAndMatchingRules checks live descriptor volume IDs, schema
// validation, and samePersistedVolume across APFS durable volume IDs and
// strict st_dev fallback when neither side has a durable volume ID.
func TestVolumeIDForFDAndMatchingRules(t *testing.T) {
	t.Parallel()

	dir := realTempDir(t)
	f, err := os.Open(dir)
	require.NoError(t, err)
	defer func() { assert.NoError(t, f.Close()) }()
	volID, err := volumeIDForFD(int(f.Fd()))
	require.NoError(t, err)
	assert.True(t, validVolumeID(volID), "live volume ID %q must match schema", volID)
	switch runtime.GOOS {
	case "darwin":
		assert.True(t, strings.HasPrefix(volID, "apfs:"), "Darwin APFS temp dir should report ATTR_VOL_UUID, got %q", volID)
		if preboot, openErr := os.Open("/System/Volumes/Preboot"); openErr == nil {
			defer func() { assert.NoError(t, preboot.Close()) }()
			prebootID, idErr := volumeIDForFD(int(preboot.Fd()))
			require.NoError(t, idErr)
			if prebootID != "" {
				assert.NotEqual(t, volID, prebootID, "distinct APFS volumes must report distinct volume UUIDs")
			}
		}
	case "linux":
		assert.Empty(t, volID, "Linux keeps strict (dev, ino) without relying on fstatfs f_fsid")
	}

	assert.True(t, validVolumeID(""))
	assert.True(t, validVolumeID("apfs:0eecaa56605240928a9e79ce1aba7703"))
	assert.False(t, validVolumeID("apfs:nothex"))
	assert.False(t, validVolumeID("apfs:0EECAA56605240928A9E79CE1ABA7703"))
	assert.False(t, validVolumeID("vol:0eecaa56605240928a9e79ce1aba7703"))
	assert.False(t, validVolumeID("fsid:0123456789abcdef"))

	const volA = "apfs:0eecaa56605240928a9e79ce1aba7703"
	const volB = "apfs:2c2cdae3677a476c90fe5b048ad08759"
	assert.True(t, samePersistedVolume(16777234, volA, 16777230, volA), "matching durable volume ID survives st_dev shift")
	assert.False(t, samePersistedVolume(16777230, volA, 16777230, volB), "distinct durable volume IDs must never match even with same st_dev")
	assert.False(t, samePersistedVolume(16777230, volA, 16777230, ""), "recorded durable volume ID fails closed if live FS reports none")
	assert.False(t, samePersistedVolume(16777230, "", 16777230, volA), "record without volume ID fails closed when live FS reports an APFS volume ID")
	assert.True(t, samePersistedVolume(16777230, "", 16777230, ""), "filesystems without durable volume IDs match on exact st_dev")
	assert.False(t, samePersistedVolume(16777234, "", 16777230, ""), "filesystems without durable volume IDs fail closed on changed st_dev")
}
