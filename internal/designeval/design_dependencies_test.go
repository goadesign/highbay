package designeval

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDesignDependencyDigestsUsesEffectiveArchive binds the bytes the design
// imported when the target replaces a dependency with a different archive.
func TestDesignDependencyDigestsUsesEffectiveArchive(t *testing.T) {
	loaded := map[string]bool{"example.com/contract": true, "example.com/system": true}
	resolved := map[string]listedModule{
		"example.com/system": {Path: "example.com/system", Main: true},
		"example.com/contract": {
			Path: "example.com/contract", Version: "v1.2.3", Sum: "h1:original",
			Replace: &listedModule{Path: "example.com/fork", Version: "v1.2.4", Sum: "h1:replacement"},
		},
		"example.com/runtime": {Path: "example.com/runtime", Version: "v1.0.0", Sum: "h1:runtime"},
	}
	digests, err := designDependencyDigests(loaded, resolved)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"example.com/contract": "example.com/fork@v1.2.4#h1:replacement",
	}, digests)
}
