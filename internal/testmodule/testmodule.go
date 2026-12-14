// Package testmodule builds real Go module snapshots of Goa designs for tests
// of the design evaluator and its callers.
package testmodule

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/modfile"
)

const (
	// PublishedHighbayVersion is the published github.com/goadesign/highbay
	// module version that starter, test-writer, and build-report fixtures
	// require on the module proxy.
	PublishedHighbayVersion = "v0.0.0-20261125231720-7e4be2233e61"

	// StudioHighbayVersion is the published runtime used by fixtures that
	// launch services and evaluator suites from the Studio C4 design.
	StudioHighbayVersion = "v0.0.0-20261203012238-3b14587740ab"

	// UXPreviewHighbayVersion pins the runtime dependencies of the example
	// services and their acceptance suite to the release under UX review.
	UXPreviewHighbayVersion = "v0.3.0"

	// CompleteSourcesGoaVersion is the first goa.design/goa/v3 version
	// with generator.CompleteSources.
	CompleteSourcesGoaVersion = "v3.35.1-0.20261103205041-35e789e8f9b1"

	// StarterPreCompleteSourcesGoaVersion is the goa.design/goa/v3 version
	// that starters created before generator.CompleteSources require.
	StarterPreCompleteSourcesGoaVersion = "v3.35.1-0.20261030163856-3e08a6128171"

	// MinimumGoaAIGoaVersion is goa-ai's minimum goa.design/goa/v3 version,
	// which lacks generator.CompleteSources.
	MinimumGoaAIGoaVersion = "v3.35.1-0.20261102054348-8481e49a6c89"

	// OlderThanGoaAIGoaVersion is a goa.design/goa/v3 version older than
	// the evaluator's goa-ai requirement, used to verify upgrade refusal.
	OlderThanGoaAIGoaVersion = "v3.21.0"

	// ModelPluginVersion is the Goa Model plugin release the evaluator fixture
	// uses to verify that Highbay keeps an existing project's selected version.
	ModelPluginVersion = "v3.36.0"

	// BinaryRegexpVersion is the rsc.io/binaryregexp version used by the
	// dependency-repair end-to-end journey.
	BinaryRegexpVersion = "v0.2.0"

	// QRVersion is the rsc.io/qr version used by the workspace checksum
	// and container dependency-repair end-to-end tests.
	QRVersion = "v0.2.0"

	// KRTextVersion is the github.com/kr/text version that go mod tidy
	// resolves through gopkg.in/yaml.v3 -> gopkg.in/check.v1 ->
	// github.com/kr/pretty when a design imports both Goa and Goa-AI.
	// Including it in Module's initial require block prevents go mod tidy
	// from querying the module proxy for @latest on every synthetic module.
	KRTextVersion = "v0.2.0"
)

// Snapshot returns the files of a tidy module named example.com/design whose
// design/ package holds design (as design/design.go), with Module's
// requirements.
func Snapshot(t testing.TB, goaVersion, design string) map[string]string {
	t.Helper()
	return Module(t, "example.com/design", goaVersion, map[string]string{"design/design.go": design})
}

// Module returns the files of a tidy module at modulePath holding files. It
// requires goa.design/goa/v3 at goaVersion (Highbay's own version when empty)
// plus goa.design/goa-ai and goa.design/model at Highbay's versions only when
// files import them, so unused newer generator dependencies never raise
// indirect module versions in historical target snapshots before go mod tidy.
func Module(t testing.TB, modulePath, goaVersion string, files map[string]string) map[string]string {
	t.Helper()
	if goaVersion == "" {
		goaVersion = HighbayVersion(t, "goa.design/goa/v3")
	}
	out := maps.Clone(files)
	out["go.mod"] = moduleGoMod(
		modulePath,
		goaVersion,
		HighbayVersion(t, "goa.design/goa-ai"),
		HighbayVersion(t, "goa.design/model"),
		files,
	)
	return Tidy(t, out)
}

// Tidy writes files, which must include go.mod, to a new module directory,
// runs go mod tidy offline against the primed module cache (see PrimeCache;
// CI restores the primed archive, locally `go run ./.github/scripts/modprime`
// fills it), and returns the files with the resulting go.mod and go.sum. A
// cache miss fails the test instead of downloading: synthetic fixtures must
// never depend on the network.
func Tidy(t testing.TB, files map[string]string) map[string]string {
	t.Helper()
	out, err := tidyInDir(t.TempDir(), files, true)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// HighbayVersion returns the version Highbay's own go.mod requires of path.
func HighbayVersion(t testing.TB, path string) string {
	t.Helper()
	v, err := highbayVersion(path)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// WithFile returns a copy of files with name set to content.
func WithFile(files map[string]string, name, content string) map[string]string {
	out := maps.Clone(files)
	out[name] = content
	return out
}

// Replace returns files with old replaced by new in the named file.
func Replace(t testing.TB, files map[string]string, name, old, replacement string) map[string]string {
	t.Helper()
	if !strings.Contains(files[name], old) {
		t.Fatalf("%s does not contain %q", name, old)
	}
	return WithFile(files, name, strings.Replace(files[name], old, replacement, 1))
}

// moduleGoMod returns the initial go.mod content for Module, always including
// goa and goa-ai (matching the evaluator harness) and requiring model only when
// referenced in files so model's newer x/tools requirement never contaminates
// historical target snapshots that do not import goa.design/model.
func moduleGoMod(modulePath, goaVersion, goaAIVersion, modelVersion string, files map[string]string) string {
	var usesModel bool
	for name, src := range files {
		if strings.HasSuffix(name, ".go") && strings.Contains(src, `"goa.design/model/`) {
			usesModel = true
			break
		}
	}
	var b strings.Builder
	b.WriteString("module " + modulePath + "\n\ngo 1.24\n\nrequire (\n")
	b.WriteString("\tgoa.design/goa/v3 " + goaVersion + "\n")
	b.WriteString("\tgoa.design/goa-ai " + goaAIVersion + "\n")
	if usesModel {
		b.WriteString("\tgoa.design/model " + modelVersion + "\n")
	}
	b.WriteString("\tgithub.com/kr/text " + KRTextVersion + "\n")
	b.WriteString(")\n")
	return b.String()
}

// tidyInDir writes files into dir, runs go mod tidy with the isolated test
// module environment, and returns files updated with the resulting go.mod and
// go.sum. Offline tidies resolve only from the module cache (network
// GOPROXY entries — http or direct — become a proxy over the cache's
// download directory, sumdb verification is skipped, and version-control
// fetches are refused; a caller-installed file-only proxy chain over the
// cache is kept — see offlineTidyEnv); the primer passes offline=false so
// a cold cache can be filled.
func tidyInDir(dir string, files map[string]string, offline bool) (map[string]string, error) {
	out := maps.Clone(files)
	for name, content := range out {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			return nil, err
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			return nil, err
		}
	}
	tidy := exec.Command("go", "mod", "tidy")
	tidy.Dir = dir
	tidy.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
	if offline {
		env, err := offlineTidyEnv(tidy.Env)
		if err != nil {
			return nil, err
		}
		tidy.Env = env
	}
	if b, err := tidy.CombinedOutput(); err != nil {
		if offline {
			return nil, fmt.Errorf("go mod tidy: %w\n%s\na required module may be missing from the primed module cache; run `go run ./.github/scripts/modprime` to prime it, then retry", err, b)
		}
		return nil, fmt.Errorf("go mod tidy: %w\n%s", err, b)
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		out[name] = string(b)
	}
	return out, nil
}

// offlineTidyEnv makes an offline tidy cache-only in env: a GOPROXY that
// consults the network (empty, any http entry, or a direct entry) becomes a
// file proxy over the primed cache's download directory, while a
// caller-installed file-only proxy chain (the testwriter's synthetic-module
// proxy over the primed cache) is preserved. The download-cache proxy (not
// GOPROXY=off) is load-bearing: tidy still issues version queries for
// packages no require pins (test dependencies of imported packages), and
// only a proxy can answer those from the cache — GOPROXY=off refuses the
// query even when the zip is present. Sumdb verification is always skipped:
// offline resolution trusts the primed cache and the go.sum lines the caller
// already wrote. GOPRIVATE and GONOPROXY are cleared: a private-pattern
// match would bypass even a file-only proxy chain and fetch directly.
// GOVCS=*:off is the backstop — it refuses every version-control fetch
// whatever the other settings say. Locating the download directory returns
// an error (see DownloadCacheProxy); there is no GOPROXY=off fallback.
func offlineTidyEnv(env []string) ([]string, error) {
	proxySeen, sumSeen, vcsSeen, privateSeen, noProxySeen := false, false, false, false, false
	proxyEntry := ""
	for i, entry := range env {
		switch {
		case strings.HasPrefix(entry, "GOPROXY="):
			proxySeen = true
			value := strings.TrimPrefix(entry, "GOPROXY=")
			if value == "" || value == "off" || proxyValueIsNetwork(value) {
				// Keep any file-proxy entries a caller installed (a
				// synthetic-module proxy ahead of the cache download
				// directory) and drop only the network entries; fall
				// back to the download-cache proxy when none remain.
				var files []string
				for _, token := range strings.Split(value, ",") {
					if strings.HasPrefix(strings.TrimSpace(token), "file://") {
						files = append(files, strings.TrimSpace(token))
					}
				}
				if len(files) > 0 {
					env[i] = "GOPROXY=" + strings.Join(files, ",")
				} else {
					if proxyEntry == "" {
						proxy, err := DownloadCacheProxy()
						if err != nil {
							return nil, err
						}
						proxyEntry = "GOPROXY=" + proxy
					}
					env[i] = proxyEntry
				}
			}
		case strings.HasPrefix(entry, "GONOSUMDB="):
			sumSeen = true
			env[i] = "GONOSUMDB=*"
		case strings.HasPrefix(entry, "GOVCS="):
			vcsSeen = true
			env[i] = "GOVCS=*:off"
		case strings.HasPrefix(entry, "GOPRIVATE="):
			privateSeen = true
			env[i] = "GOPRIVATE="
		case strings.HasPrefix(entry, "GONOPROXY="):
			noProxySeen = true
			env[i] = "GONOPROXY="
		}
	}
	if !proxySeen {
		if proxyEntry == "" {
			proxy, err := DownloadCacheProxy()
			if err != nil {
				return nil, err
			}
			proxyEntry = "GOPROXY=" + proxy
		}
		env = append(env, proxyEntry)
	}
	if !sumSeen {
		env = append(env, "GONOSUMDB=*")
	}
	if !vcsSeen {
		env = append(env, "GOVCS=*:off")
	}
	if !privateSeen {
		env = append(env, "GOPRIVATE=")
	}
	if !noProxySeen {
		env = append(env, "GONOPROXY=")
	}
	return env, nil
}

// DownloadCacheProxy returns the GOPROXY value that serves the primed module
// cache's download directory as a file proxy, so offline fixture tidies
// resolve exact versions and version queries from the cache only. It is the
// one owner of the download-cache proxy for testmodule tidies and the
// uxplayer fixture commands; callers return its error instead of falling
// back to GOPROXY=off, which would refuse the version queries tidy issues
// behind a misleading cache-miss error.
func DownloadCacheProxy() (string, error) {
	cache, err := goEnvValue("GOMODCACHE")
	if err != nil {
		return "", err
	}
	if cache == "" {
		return "", fmt.Errorf("go env GOMODCACHE returned an empty path")
	}
	return "file://" + filepath.Join(cache, "cache", "download"), nil
}

// UniqueSyntheticVersion returns prefix made unique to this call and
// process (for example "v0.99.0-test-cp.4213-9f2ab1c4d5e60718"). Hermetic
// fixtures publish a synthetic Highbay module into the shared host module
// cache, which is keyed by version: a fixed synthetic version would let
// concurrent runs from different working trees read each other's source
// (and let one run's cleanup delete a version another run is reading).
// A unique version per helper call makes each publication private to its
// run; cleanup removes exactly that version.
func UniqueSyntheticVersion(prefix string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate synthetic module version: %w", err)
	}
	return fmt.Sprintf("%s.%d-%x", prefix, os.Getpid(), b), nil
}

// SweepStaleSyntheticVersions removes downloaded and extracted cache
// entries for synthetic Highbay versions starting with prefix whose files
// are older than maxAge, so a killed run's residue does not accumulate in
// the shared cache. Fresh entries and unrelated versions are kept. It is
// best-effort: callers log the returned error and continue.
func SweepStaleSyntheticVersions(cacheDir, prefix string, maxAge time.Duration) error {
	cutoff := time.Now().Add(-maxAge)
	var errs []error
	modVerDir := filepath.Join(cacheDir, "cache", "download", "github.com", "goadesign", "highbay", "@v")
	if entries, err := os.ReadDir(modVerDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if info.ModTime().Before(cutoff) {
				if err := os.Remove(filepath.Join(modVerDir, entry.Name())); err != nil {
					errs = append(errs, err)
				}
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	extractedParent := filepath.Join(cacheDir, "github.com", "goadesign")
	if entries, err := os.ReadDir(extractedParent); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "highbay@"+prefix) {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if !info.ModTime().Before(cutoff) {
				continue
			}
			tree := filepath.Join(extractedParent, entry.Name())
			if err := filepath.WalkDir(tree, func(p string, d fs.DirEntry, err error) error {
				if err == nil && d.IsDir() {
					return os.Chmod(p, 0o700)
				}
				return nil
			}); err != nil {
				errs = append(errs, err)
			}
			if err := os.RemoveAll(tree); err != nil {
				errs = append(errs, err)
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// proxyValueIsNetwork reports whether any entry of a GOPROXY value consults
// the network: an http(s) proxy URL or a direct (version-control) fetch.
func proxyValueIsNetwork(value string) bool {
	for _, token := range strings.Split(value, ",") {
		token = strings.TrimSpace(token)
		if token == "direct" || strings.HasPrefix(token, "http://") || strings.HasPrefix(token, "https://") {
			return true
		}
	}
	return false
}

// highbayVersion returns the version Highbay's own go.mod requires of path.
func highbayVersion(path string) (string, error) {
	root, err := repoRoot()
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", err
	}
	mod, err := modfile.Parse("go.mod", raw, nil)
	if err != nil {
		return "", err
	}
	for _, r := range mod.Require {
		if r.Mod.Path == path {
			return r.Mod.Version, nil
		}
	}
	return "", fmt.Errorf("Highbay's go.mod does not require %s", path)
}

// repoRoot locates the repository root from this source file's path.
func repoRoot() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", fmt.Errorf("resolve internal/testmodule source path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..")), nil
}
