// These tests exercise the operator's proxy list and filesystem admission.
// The Docker lifecycle tests cover its use by actual check commands.
package controlplane

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/verify/candidate"
)

// TestDockerGoProxy preserves Go's per-entry fallback and privacy settings.
// Only entries before the first direct or off can grant a directory.
func TestDockerGoProxy(t *testing.T) {
	t.Parallel()
	root := realTempDir(t)
	first, second := filepath.Join(root, "one ,|"), filepath.Join(root, "two")
	require.NoError(t, os.Mkdir(first, 0o500))
	require.NoError(t, os.Mkdir(second, 0o700))
	list := "GOPROXY=https://proxy.test, , FILE://" + root + "/one%20%2C%7C/ |file://" + second +
		",https://last.test|direct,file://user:ignored@host/unused"
	env := []string{"GOPRIVATE=example.test", list, "GONOPROXY=none", "GOSUMDB=sum.golang.org", "GONOSUMDB=example.test"}
	want := slices.Clone(env)
	want[1] = "GOPROXY=https://proxy.test, ,file:///highbay-goproxy/0|file:///highbay-goproxy/1,https://last.test|direct,"
	got, mounts, err := dockerGoProxy(env)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.Equal(t, list, env[1], "the next helper still needs the operator's paths")
	assert.Equal(t, []candidate.Mount{
		{Source: first, Target: "/highbay-goproxy/0", ReadOnly: true, NonRecursive: true},
		{Source: second, Target: "/highbay-goproxy/1", ReadOnly: true, NonRecursive: true},
	}, mounts)

	got, mounts, err = dockerGoProxy([]string{"GOPROXY=off|file:///missing"})
	require.NoError(t, err)
	assert.Equal(t, []string{"GOPROXY=off|"}, got)
	assert.Empty(t, mounts)
	_, _, err = dockerGoProxy([]string{"GOPROXY=file://" + second, "GOPROXY=off"})
	assert.ErrorContains(t, err, "duplicate GOPROXY")
}

// TestCheckProxyAdmission refuses unsafe proxy URLs and paths before the
// dependency command runs. Diagnostics must not reproduce the URL or path.
func TestCheckProxyAdmission(t *testing.T) {
	t.Parallel()
	root := newCheckModuleCache(t)
	source := filepath.Join(root, "project")
	private := filepath.Join(root, "cards")
	public := filepath.Join(root, "public")
	regular := filepath.Join(root, "file")
	link := filepath.Join(root, "link")
	other := newCheckModuleCache(t)
	require.NoError(t, os.MkdirAll(filepath.Join(source, "sub"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(private, "check-work"), 0o700))
	require.NoError(t, os.Mkdir(public, 0o700))
	require.NoError(t, os.Chmod(public, 0o755))
	require.NoError(t, os.WriteFile(regular, nil, 0o600))
	require.NoError(t, os.Symlink(other, link))
	require.NoError(t, os.Mkdir(filepath.Join(other, "sub"), 0o700))

	for _, entry := range []string{
		"file:///", "file:/relative", "file:relative", "file://host" + other,
		"file://user:secret@host" + other, "file://" + other + "?secret", "file://" + other + "#secret",
		"file://" + other + "/%zz", "file://" + other + "/../cache", "file://" + other + "/missing",
		"file://" + source + "/sub", "file://" + root, "file://" + private + "/check-work",
		"file://" + regular, "file://" + public, "file://" + link, "file://" + link + "/sub",
	} {
		_, _, err := dockerGoProxy([]string{"GOPROXY=https://proxy.test|" + entry}, private, source)
		require.ErrorContains(t, err, "GOPROXY file entry", entry)
		assert.NotContains(t, err.Error(), "secret")
		assert.NotContains(t, err.Error(), root)
		assert.NotContains(t, err.Error(), other)
	}
}

// TestCheckProxyMountBoundary checks the helper's independently supplied
// state root and the container path where a project can mount its source.
func TestCheckProxyMountBoundary(t *testing.T) {
	t.Parallel()
	private := newCheckModuleCache(t)
	proxy := filepath.Join(private, "other-project")
	require.NoError(t, os.Mkdir(proxy, 0o700))
	log := filepath.Join(t.TempDir(), outputFile)
	out, err := newCapWriter(log)
	require.NoError(t, err)
	op := checkOperation{proxyExclusions: []string{private}, out: out}
	_, _, err = op.runGoContainer(t.Context(), "check", ".", "download", "bridge", "/work", nil,
		[]string{"GOPROXY=file://" + proxy}, "mod", "download")
	require.NoError(t, out.close())
	assert.ErrorContains(t, err, "private state")
	assert.Empty(t, op.owner.Containers)
	saved, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Contains(t, string(saved), "restart the project server")
	assert.NotContains(t, string(saved), private)

	for _, target := range []string{"/", "/highbay-goproxy", "/repo/../highbay-goproxy/0/sub"} {
		err := checkProxyTargets([]candidate.Mount{{Target: target}})
		assert.ErrorContains(t, err, "overlaps", target)
	}
	assert.NoError(t, checkProxyTargets([]candidate.Mount{{Target: "/highbay-goproxy-project"}}))
}
