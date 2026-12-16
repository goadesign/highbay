//go:build e2e && docker

// This test exercises real Docker bind mounts and Go's file proxy reader.
package controlplane

import (
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb/dirhash"
	modzip "golang.org/x/mod/zip"

	"github.com/goadesign/highbay/verify/candidate"
)

// TestCheckWithLocalModuleProxy proves an uncached private download can
// succeed with no other proxy or direct fetch, then the offline Go test
// imports that module without access to the operator's proxy. Test Repair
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
	cp := newControlPlane(t, Options{
		CardsDir: filepath.Join(realTempDir(t), "project data, one"),
		Checker:  candidate.NewContainerRunner(), CheckHelper: testCheckHelper(t), CheckTimeout: 3 * time.Minute,
		GoProxyEnv: []string{
			"GOPROXY=" + strings.ReplaceAll(fileURL, ",", "%2C"),
			"GOPRIVATE=example.test", "GONOPROXY=none", "GONOSUMDB=example.test",
		},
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
	"os"
	"testing"

	"example.test/labels"
	"example.test/local"
)

func TestPrivateModule(t *testing.T) {
	dir, err := os.Getwd()
	if err != nil || dir != "/src/api" && dir != "/src/hybrid/api" {
		t.Fatalf("unexpected test directory %q: %v", dir, err)
	}
	if labels.Name != local.Name || os.Getenv("GOPROXY") != "off" {
		t.Fatal("expected the cached module with downloads disabled")
	}
	if _, err := os.Stat("/highbay-goproxy/0"); !os.IsNotExist(err) {
		t.Fatal("the offline test can see the file proxy")
	}
}
`,
		})
		return nil
	}
	// A failed download must leave the same source checkable by a new
	// helper once the operator supplies the missing version.
	exportBaseline := func(dir string) (map[string]checkToolSource, error) { return nil, export(dir) }
	first, err := cp.runExportedModuleCheck(t.Context(), newOperationID(), checkToolBaseline, exportBaseline)
	require.NoError(t, err)
	require.NotNil(t, first.Baseline)
	require.Equal(t, "setup_failed", first.Baseline.State)
	require.Contains(t, first.Baseline.Message, version+".zip")
	require.NotContains(t, first.Baseline.Message, proxy)
	require.NoError(t, os.Rename(archive.Name(), filepath.Join(versions, version+".zip")))
	result, err := cp.runExportedModuleCheck(t.Context(), newOperationID(), checkToolBaseline, exportBaseline)
	require.NoError(t, err)
	require.NotNil(t, result.Baseline)
	require.Equal(t, "passed", result.Baseline.State, result.Baseline.Message)

	proof, err := cp.runExportedModuleCheck(t.Context(), newOperationID(), checkToolOriginalTests, func(dir string) (map[string]checkToolSource, error) {
		if err := export(filepath.Join(dir, "base")); err != nil {
			return nil, err
		}
		return nil, export(filepath.Join(dir, "hybrid"))
	})
	require.NoError(t, err)
	require.NotNil(t, proof.Repair)
	require.Equal(t, "passed", proof.Repair.State, proof.Repair.Message)
}
