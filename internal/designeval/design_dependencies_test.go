// These tests check that a design dependency must identify the archive loaded
// by the compiler before callers can bind it to a revision.
package designeval

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSuiteDependencyChecksumsPreservesAuthoredEntries distinguishes archive
// checksums from manifest checksums and leaves conflicts visible to Go.
func TestSuiteDependencyChecksumsPreservesAuthoredEntries(t *testing.T) {
	t.Parallel()

	suite := []byte("example.com/shared v1.0.0 h1:suite")
	agreed := []byte("example.com/shared v1.0.0 h1:parent\n" +
		"example.com/shared v1.0.0/go.mod h1:manifest\n" +
		"example.com/parent-only v1.1.0 h1:parent\n")
	assert.Equal(t, "example.com/shared v1.0.0 h1:suite\n"+
		"example.com/shared v1.0.0/go.mod h1:manifest\n"+
		"example.com/parent-only v1.1.0 h1:parent\n", string(suiteDependencyChecksums(suite, agreed)))
}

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
	digests, err := designDependencyDigests(designLoad{modules: loaded}, resolved, nil)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"example.com/contract": "example.com/fork@v1.2.4#h1:replacement",
	}, digests)
}

func TestDesignDependencyDigestsRefusesUnverifiableArchives(t *testing.T) {
	t.Parallel()

	const dependency = "example.com/contract"
	for _, tc := range []struct {
		name     string
		resolved map[string]listedModule
		message  string
	}{
		{"unresolved", nil, "has no resolved module"},
		{"local replacement", map[string]listedModule{dependency: {
			Version: "v1.2.3", Replace: &listedModule{Path: "../local"},
		}}, "resolves outside the staged replacement files"},
		{"missing checksum", map[string]listedModule{dependency: {Version: "v1.2.3"}},
			"missing its module version or archive checksum"},
		{"missing version", map[string]listedModule{dependency: {Sum: "h1:archive"}},
			"missing its module version or archive checksum"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := designDependencyDigests(designLoad{modules: map[string]bool{dependency: true}}, tc.resolved, nil)
			require.ErrorContains(t, err, tc.message)
		})
	}
}
