// This file checks the physical builder-copy boundary.
package controlplane

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBuilderWorkingFolderMustStayInsideCopy guards the source root even
// when a directory inside the copy has a symlink to a folder outside it.
func TestBuilderWorkingFolderMustStayInsideCopy(t *testing.T) {
	t.Parallel()
	outer := realTempDir(t)
	root := filepath.Join(outer, "copy")
	module := filepath.Join(root, "app")
	require.NoError(t, os.MkdirAll(module, 0o700))
	link := filepath.Join(root, "linked")
	require.NoError(t, os.Symlink(outer, link))
	assert.NoError(t, validateBuilderFolder(module, root))
	assert.ErrorContains(t, validateBuilderFolder(link, root), "outside source directory")
	assert.EqualError(t, validateBuilderFolder("", root), "no builder working folder is bound")
}
