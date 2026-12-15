// Darwin records access lists outside the permission bits returned by stat.
package genpublish

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Use the native chmod tool to install a real deny entry. Removing it
// would let other users write the file through its mode bits.
func TestPublishRefusesExtendedAccess(t *testing.T) {
	dir, root := moduleRoot(t)
	const name = "gen/orders/labels"
	layout(t, dir, map[string]string{name: "private"})
	require.NoError(t, root.Chmod(name, 0o666))
	cmd := exec.CommandContext(t.Context(), "/bin/chmod", "+a", "everyone deny write", filepath.Join(dir, name))
	require.NoError(t, cmd.Run())
	_, err := Publish(t.Context(), root, generatedFiles)
	require.ErrorContains(t, err, "access control list")
	assert.Equal(t, map[string]string{name: "private"}, files(t, dir, "."))
	assert.Empty(t, leftoverStages(root))
}
