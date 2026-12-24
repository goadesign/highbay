//go:build e2e

// This test exercises the native check helper and Go's file proxy reader.
package controlplane

import (
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb/dirhash"
	modzip "golang.org/x/mod/zip"
)

// TestCheckWithLocalModuleProxy proves an uncached private download can
// succeed with no other proxy or direct fetch, then the offline Go test
// imports that module with Go module fetching disabled. Test Repair
// must find and run the same package under its two snapshot directories.
func TestCheckWithLocalModuleProxy(t *testing.T) {
	const dependency = "example.test/labels"
	const version = "v1.0.0"
	const manifest = "module " + dependency + "\n\ngo 1.24\n"
	proxy := filepath.Join(realTempDir(t), "local modules, one")
	require.NoError(t, os.Mkdir(proxy, 0o700))
	versions := filepath.Join(proxy, dependency, "@v")
	writeTree(t, versions, map[string]string{
		version + ".mod":  manifest,
		version + ".info": `{"Version":"v1.0.0","Time":"2025-01-01T00:00:00Z"}`,
	})
	source := t.TempDir()
	writeTree(t, source, map[string]string{
		"go.mod": manifest, "labels.go": "package labels\nconst Name = \"local\"\n",
	})
	archive, err := os.Create(filepath.Join(filepath.Dir(proxy), "pending.zip"))
	require.NoError(t, err)
	zipErr := modzip.CreateFromDir(archive, module.Version{Path: dependency, Version: version}, source)
	require.NoError(t, archive.Close())
	require.NoError(t, zipErr)
	zipSum, err := dirhash.HashZip(archive.Name(), dirhash.DefaultHash)
	require.NoError(t, err)
	modSum, err := dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) {
		return os.Open(filepath.Join(source, "go.mod"))
	})
	require.NoError(t, err)

	fileURL := (&url.URL{Scheme: "file", Path: proxy}).String()
	t.Setenv("GOPROXY", strings.ReplaceAll(fileURL, ",", "%2C"))
	t.Setenv("GOPRIVATE", "example.test")
	t.Setenv("GONOPROXY", "none")
	t.Setenv("GONOSUMDB", "example.test")
	setFileProxyCache(t)
	cp := newControlPlane(t, Options{
		CardsDir:    filepath.Join(realTempDir(t), "project data, one"),
		CheckHelper: testCheckHelper(t), CheckTimeout: 3 * time.Minute,
	})
	export := func(dir string) error {
		writeTree(t, dir, map[string]string{
			"go.mod": "module example.test/shop\n\ngo 1.24\n\nrequire " + dependency + " " + version + "\n" +
				"require example.test/local v0.0.0\nreplace example.test/local => ./local\n",
			"local/go.mod":  "module example.test/local\n\ngo 1.24\n",
			"local/name.go": "package local\nconst Name = \"local\"\n",
			"go.sum": dependency + " " + version + " " + zipSum + "\n" +
				dependency + " " + version + "/go.mod " + modSum + "\n",
			"api/shop_test.go": `package shop
import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"example.test/labels"
	"example.test/local"
)

func TestPrivateModule(t *testing.T) {
	dir, err := os.Getwd()
	parent := filepath.Base(filepath.Dir(dir))
	if err != nil || filepath.Base(dir) != "api" || parent != "src" && parent != "hybrid" {
		t.Fatalf("unexpected test directory %q: %v", dir, err)
	}
	if strings.Contains(dir, "project data, one") {
		t.Errorf("the project data path reached the test working directory: %q", dir)
	}
	t.Run("worker", func(t *testing.T) {
		tmp := t.TempDir()
		if err := os.WriteFile(filepath.Join(tmp, "go.mod"), []byte("module example.test/worker\n\ngo 1.24\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		list, err := exec.Command("go", "-C", tmp, "list", "-m", "-f", "{{.Dir}}").CombinedOutput()
		if err != nil || strings.TrimSpace(string(list)) != tmp {
			t.Errorf("go list reported %q (%v), want %q from t.TempDir", list, err, tmp)
		}
		listener, err := net.Listen("unix", filepath.Join(tmp, "worker.sock"))
		if err != nil {
			t.Fatal(err)
		}
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
	})
	if labels.Name != local.Name || os.Getenv("GOPROXY") != "off" {
		t.Fatal("expected the cached module with downloads disabled")
	}
	if os.Getenv("GOPRIVATE") != "" {
		t.Fatal("the test received the developer's private module settings")
	}
	mode, err := exec.Command("go", "env", "GOTELEMETRY").CombinedOutput()
	if err != nil || strings.TrimSpace(string(mode)) != "off" {
		t.Fatalf("private Go telemetry mode = %q (%v), want off", mode, err)
	}
}
`,
		})
		return nil
	}
	// A failed download must leave the same source checkable by a new
	// helper once the operator supplies the missing version.
	exportBaseline := func(dir string, _ *os.Root) (string, error) { return "", export(dir) }
	first, err := cp.runExportedModuleCheck(t.Context(), newOperationID(), checkToolBaseline, nil, exportBaseline)
	require.NoError(t, err)
	require.NotNil(t, first.Baseline)
	require.Equal(t, "setup_failed", first.Baseline.State)
	require.Contains(t, first.Baseline.Message, version+".zip")
	require.NoError(t, os.Rename(archive.Name(), filepath.Join(versions, version+".zip")))
	result, err := cp.runExportedModuleCheck(t.Context(), newOperationID(), checkToolBaseline, nil, exportBaseline)
	require.NoError(t, err)
	require.NotNil(t, result.Baseline)
	require.Equal(t, "passed", result.Baseline.State, result.Baseline.Message)

	proof, err := cp.runExportedModuleCheck(t.Context(), newOperationID(), checkToolOriginalTests, nil, func(dir string, _ *os.Root) (string, error) {
		if err := export(filepath.Join(dir, "base")); err != nil {
			return "", err
		}
		return "", export(filepath.Join(dir, repairHybridModule))
	})
	require.NoError(t, err)
	require.NotNil(t, proof.Repair)
	require.Equal(t, "passed", proof.Repair.State, proof.Repair.Message)

	t.Run("committed test module warms a cold cache", func(t *testing.T) {
		cache := setFileProxyCache(t)
		repo := realTempDir(t)
		const fixtureDir = "testdata/fixture"
		// The root uses its local copy of labels. The fixture imports the root
		// and selects the proxy version of labels in its own module graph.
		writeTree(t, repo, map[string]string{
			"go.mod": "module example.test/shop\n\ngo 1.24\n\nrequire " + dependency + " " + version + "\n" +
				"replace " + dependency + " => ./local\n",
			"shop.go":         "package shop\nconst Name = \"shop\"\n",
			"local/go.mod":    manifest,
			"local/labels.go": "package labels\nconst Name = \"root replacement\"\n",
			"shop_test.go": `package shop
import (
	"os"
	"os/exec"
	"testing"

	"example.test/labels"
)
func TestFixture(t *testing.T) {
	if os.Getenv("GOPROXY") != "off" || os.Getenv("GOPRIVATE") != "" {
		t.Fatal("expected offline Go without private module settings")
	}
	if labels.Name != "root replacement" {
		t.Fatalf("root loaded labels from %q", labels.Name)
	}
	output, err := exec.Command("go", "-C", "testdata/fixture", "test", "./...").CombinedOutput()
	if err != nil {
		t.Fatalf("run fixture tests: %v\n%s", err, output)
	}
}
`,
			fixtureDir + "/go.mod": "module example.test/fixture\n\ngo 1.24\n\nrequire " + dependency + " " + version + "\n" +
				"require example.test/shop v0.0.0\nreplace example.test/shop => ../..\n",
			fixtureDir + "/go.sum": dependency + " " + version + " " + zipSum + "\n" +
				dependency + " " + version + "/go.mod " + modSum + "\n",
			fixtureDir + "/fixture_test.go": `package fixture
import (
	"testing"

	"example.test/labels"
	"example.test/shop"
)
func TestFixtureModules(t *testing.T) {
	if shop.Name != "shop" || labels.Name != "local" {
		t.Fatalf("fixture loaded shop %q and labels %q", shop.Name, labels.Name)
	}
}
`,
		})
		require.NoError(t, initCommittedFixtureGit(repo))
		check := func() *baselineOutcome {
			commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
			result, err := cp.runBaselineHelper(t.Context(), genhighbay.BaselineCheck{
				OpID: newOperationID(), Commit: commit,
			}, repo, "")
			require.NoError(t, err)
			return result
		}
		cold := check()
		require.Equal(t, "tests_failed", cold.State, cold.Message)
		require.Contains(t, cold.Message, "module lookup disabled by GOPROXY=off")
		zipPath := filepath.Join(cache, "cache", "download", dependency, "@v", version+".zip")
		require.NoFileExists(t, zipPath)

		writeTree(t, repo, map[string]string{testModuleList: fixtureDir + "\n"})
		adoptionTestGit(t, repo, "add", testModuleList)
		adoptionTestGit(t, repo, "commit", "-m", "Declare the test fixture module")
		prepared := check()
		require.Equal(t, "passed", prepared.State, prepared.Message)
		require.FileExists(t, zipPath)
	})
}

// setFileProxyCache gives a native check a fresh module cache. Go makes
// downloaded directories read-only, so restore permissions before cleanup.
func setFileProxyCache(t *testing.T) string {
	t.Helper()
	cache := t.TempDir()
	t.Setenv("GOMODCACHE", cache)
	t.Cleanup(func() {
		require.NoError(t, filepath.WalkDir(cache, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return os.Chmod(path, 0o700)
			}
			return nil
		}))
	})
	return cache
}
