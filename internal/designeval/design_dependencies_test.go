// These tests check that a design dependency must identify the archive loaded
// by the compiler before callers can bind it to a revision.
package designeval

import (
	"os"
	"path/filepath"
	"strings"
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

// TestSuiteDependenciesComparesTheCompletedTestModule reads the listing of
// the whole design that Go writes last. The test command can raise a version,
// and a replacement counts as the code Go loads in its place.
func TestSuiteDependenciesComparesTheCompletedTestModule(t *testing.T) {
	t.Parallel()
	platformFiles := map[string]string{"contract.go": "contract-hash"}
	stage := &projectPackageStage{dir: "/stage", fileHashes: map[string]map[string]string{"platform": platformFiles}}
	platform := "local:example.com/platform@v0.0.0#" + SnapshotDigest(platformFiles)
	agreed := map[string]string{
		"./internal/limits":    "sha256:project-package",
		"example.com/shared":   "v1.0.0#h1:shared",
		"example.com/contract": "example.com/fork@v1.2.4#h1:fork",
		"example.com/platform": platform,
	}
	const listing = `{}
{"Module":{"Path":"example.com/shared","Version":"v1.0.0","Sum":"h1:shared"}}
{"Module":{"Path":"example.com/contract","Version":"v1.2.3","Replace":{"Path":"example.com/fork","Version":"v1.2.4","Sum":"h1:fork"}}}
{"Module":{"Path":"example.com/platform","Version":"v0.0.0","Replace":{"Path":"../platform","Dir":"/stage/platform"}}}
`
	for _, tc := range []struct {
		name, old, new string
		want           []suiteDependencyDifference
	}{
		{name: "same selections"},
		{"the command raises a shared module", `"v1.0.0","Sum":"h1:shared"`, `"v1.1.0","Sum":"h1:raised"`,
			[]suiteDependencyDifference{{"example.com/shared", "v1.0.0#h1:shared", "v1.1.0#h1:raised"}}},
		{"another fork version", `"v1.2.4","Sum":"h1:fork"`, `"v1.2.5","Sum":"h1:other"`,
			[]suiteDependencyDifference{{"example.com/contract", "example.com/fork@v1.2.4#h1:fork", "example.com/fork@v1.2.5#h1:other"}}},
		{"the local replacement no longer applies", `,"Replace":{"Path":"../platform","Dir":"/stage/platform"}`, `,"Sum":"h1:archive"`,
			[]suiteDependencyDifference{{"example.com/platform", platform, "v0.0.0#h1:archive"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "load.json")
			require.NoError(t, os.WriteFile(file, []byte(strings.Replace(listing, tc.old, tc.new, 1)), 0o600))
			selected, err := readPackageModules(file)
			require.NoError(t, err)
			_, err = verifySuiteDependencies(loadedSuiteDesign(selected, agreed), harnessTarget{
				agreedDeps: agreed, packageStage: stage,
			}, selected)
			if tc.want == nil {
				assert.NoError(t, err)
				return
			}
			var difference *suiteDependencyError
			require.ErrorAs(t, err, &difference)
			assert.Equal(t, tc.want, difference.differences)
		})
	}
}
