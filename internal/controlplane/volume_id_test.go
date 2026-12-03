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
// validation, and samePersistedVolume across durable IDs and legacy records.
func TestVolumeIDForFDAndMatchingRules(t *testing.T) {
	t.Parallel()

	dir := realTempDir(t)
	f, err := os.Open(dir)
	require.NoError(t, err)
	defer func() { assert.NoError(t, f.Close()) }()
	volID, err := volumeIDForFD(int(f.Fd()))
	require.NoError(t, err)
	assert.True(t, validVolumeID(volID), "live volume ID %q must match schema", volID)
	if runtime.GOOS == "darwin" {
		assert.True(t, strings.HasPrefix(volID, "vol:"), "Darwin APFS temp dir should report ATTR_VOL_UUID, got %q", volID)
		if preboot, openErr := os.Open("/System/Volumes/Preboot"); openErr == nil {
			defer func() { assert.NoError(t, preboot.Close()) }()
			prebootID, idErr := volumeIDForFD(int(preboot.Fd()))
			require.NoError(t, idErr)
			if prebootID != "" {
				assert.NotEqual(t, volID, prebootID, "distinct APFS volumes must report distinct volume UUIDs")
			}
		}
	}

	assert.True(t, validVolumeID(""))
	assert.True(t, validVolumeID("vol:0eecaa56605240928a9e79ce1aba7703"))
	assert.True(t, validVolumeID("fsid:0123456789abcdef"))
	assert.False(t, validVolumeID("vol:nothex"))
	assert.False(t, validVolumeID("vol:0EECAA56605240928A9E79CE1ABA7703"))
	assert.False(t, validVolumeID("fsid:1234"))
	assert.False(t, validVolumeID("other:0123456789abcdef"))

	const volA = "vol:0eecaa56605240928a9e79ce1aba7703"
	const volB = "vol:2c2cdae3677a476c90fe5b048ad08759"
	assert.True(t, samePersistedVolume(16777234, volA, 16777230, volA), "matching durable volume ID survives st_dev shift")
	assert.False(t, samePersistedVolume(16777230, volA, 16777230, volB), "distinct durable volume IDs must never match even with same st_dev")
	assert.False(t, samePersistedVolume(16777230, volA, 16777230, ""), "recorded durable volume ID fails closed if live FS reports none")
	assert.True(t, samePersistedVolume(16777230, "", 16777230, volA), "legacy record without volume ID matches when st_dev is unchanged")
	assert.False(t, samePersistedVolume(16777234, "", 16777230, volA), "legacy record without volume ID fails closed on changed st_dev")
}
