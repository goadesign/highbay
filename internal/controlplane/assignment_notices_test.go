// These tests prove which saved assignment states retain a notice identity.
package controlplane

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStudioSliceNoticeKeepsIdentityThroughBaseAdoption checks that a new
// base gets one generation both before and after the Builder adopts it.
func TestStudioSliceNoticeKeepsIdentityThroughBaseAdoption(t *testing.T) {
	saved := buildFile{ChangeID: "change", RequestRevision: "revision"}
	slice := sliceAssignment{ServiceKey: "orders", BaseGeneration: 1, Read: true}
	original, err := studioSliceNotice(saved, slice, "builder-orders")
	require.NoError(t, err)
	assert.False(t, original.Unread())

	slice.PendingBaseGen = new(2)
	pending, err := studioSliceNotice(saved, slice, "builder-orders")
	require.NoError(t, err)
	assert.True(t, pending.Unread())
	assert.NotEqual(t, original.Generation, pending.Generation)

	slice.BaseGeneration, slice.PendingBaseGen = 2, nil
	opened, err := studioSliceNotice(saved, slice, "builder-orders")
	require.NoError(t, err)
	assert.Equal(t, pending.Generation, opened.Generation)
	assert.True(t, opened.Owed())
	assert.False(t, opened.Unread())
}
