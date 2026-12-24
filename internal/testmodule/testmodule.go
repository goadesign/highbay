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
	"golang.org/x/sys/unix"
)

const (
	// PublishedHighbayVersion is the published github.com/goadesign/highbay
	// module version that starter, test-writer, and build-report fixtures
	// require on the module proxy.
	PublishedHighbayVersion = "v0.0.0-20261125231720-7e4be2233e61"

	// StudioHighbayVersion is the published runtime used by fixtures that
	// launch services and evaluator suites from the Studio C4 design.
	StudioHighbayVersion = "v0.0.0-20261203012238-3b14587740ab"

	// adoptedSuiteRuntimeFixture owns the published Highbay release the adopted
	// suite and UX fixtures use. Baseline preparation also reads its manifest.
	adoptedSuiteRuntimeFixture = "internal/testmodule/testdata/adopted-suite-runtime"

	// CompleteSourcesGoaVersion is the first goa.design/goa/v3 version
	// with generator.CompleteSources.
	CompleteSourcesGoaVersion = "v3.35.1-0.20261103205041-35e789e8f9b1"

	// StarterPreCompleteSourcesGoaVersion is the goa.design/goa/v3 version
	// that starters created before generator.CompleteSources require.
	StarterPreCompleteSourcesGoaVersion = "v3.35.1-0.20261030163856-3e08a6128171"

	// MinimumGoaAIVersion is the oldest goa.design/goa-ai release Highbay
	// supports, the evaluator's own minimum. The evaluator compiles a design
	// that does not require goa-ai with this release, so goa-ai never raises
	// the design's goa version.
	MinimumGoaAIVersion = "v0.91.0"

	// MinimumGoaAIGoaVersion is the goa.design/goa/v3 version that
	// MinimumGoaAIVersion requires, which lacks generator.CompleteSources.
	MinimumGoaAIGoaVersion = "v3.35.1-0.20261102054348-8481e49a6c89"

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

// Snapshot returns a module named example.com/design whose design package
// contains design, with the committed requirements selected by Module.
func Snapshot(t testing.TB, goaVersion, design string) map[string]string {
	t.Helper()
	return Module(t, "example.com/design", goaVersion, map[string]string{"design/design.go": design})
}

// Module adds the committed Goa design manifests to a set of test sources.
// Tests with extra dependencies use their own declared fixture manifests.
func Module(t testing.TB, modulePath, goaVersion string, files map[string]string) map[string]string {
	t.Helper()
	fixture := designFixture(t, goaVersion, files)
	out := maps.Clone(files)
	maps.Copy(out, FixtureManifests(t, fixture))
	out["go.mod"] = strings.Replace(out["go.mod"], "module example.com/design\n", "module "+modulePath+"\n", 1)
	return out
}

// ModuleSeed copies the fixture files and adds its initial go.mod. The
// manifest uses goaVersion (or Highbay's version when empty), the evaluator's
// minimum Goa-AI release for designs without Goa-AI imports, and Highbay's
// Goa-AI and model versions when the files import those modules.
func ModuleSeed(t testing.TB, modulePath, goaVersion string, files map[string]string) map[string]string {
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
	return out
}

// FixtureManifests reads a committed test module's go.mod and go.sum. The
// caller can load its design separately or construct test-specific sources.
func FixtureManifests(t testing.TB, dir string) map[string]string {
	t.Helper()
	files := make(map[string]string, 2)
	for _, name := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read fixture %s: %v", filepath.Join(dir, name), err)
		}
		files[name] = string(data)
	}
	return files
}

// ModelPluginFixture reads the module that exercises legacy Model plugin
// bindings. The binding test and the compiler primer use the same inputs.
func ModelPluginFixture() (map[string]string, error) {
	root, err := repoRoot()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, "internal", "testmodule", "testdata", "legacy-model-plugin")
	files := make(map[string]string)
	for _, name := range []string{
		"go.mod", "go.sum", "design/design.go", "services/orders/design/design.go", "diagram/architecture/model.go",
	} {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			return nil, fmt.Errorf("read Model plugin fixture %s: %w", name, err)
		}
		files[name] = string(data)
	}
	return files, nil
}

// AdoptedSuiteRuntimeVersion reads the pinned published runtime from the
// fixture in source. Adoption tests and the UX player use this version to
// generate a new test module for their isolated projects.
func AdoptedSuiteRuntimeVersion(source string) (string, error) {
	return requiredModuleVersion(filepath.Join(source, filepath.FromSlash(adoptedSuiteRuntimeFixture), "go.mod"),
		"github.com/goadesign/highbay")
}

// Tidy writes files, which must include go.mod, to a new module directory,
// runs go mod tidy, and returns the files with the resulting go.mod and
// go.sum.
func Tidy(t testing.TB, files map[string]string) map[string]string {
	t.Helper()
	out, err := tidyInDir(t.TempDir(), files)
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

// syntheticVersionFileExts are the cache/download file suffixes one
// module version owns. The owner-lock file is deliberately not in this
// list: it is this package's liveness marker, handled separately.
var syntheticVersionFileExts = []string{".info", ".lock", ".mod", ".zip", ".ziphash"}

// syntheticVersionMatches reports whether version is exactly a version
// UniqueSyntheticVersion generates under prefix: "<prefix>.<pid>-<16 hex
// digits>". A neighboring cached version that merely shares the prefix
// (for example "v0.99.0-test-cp-tools") never matches, so the sweep cannot
// delete a version these helpers did not create.
func syntheticVersionMatches(version, prefix string) bool {
	rest, ok := strings.CutPrefix(version, prefix+".")
	if !ok {
		return false
	}
	pid, hexPart, ok := strings.Cut(rest, "-")
	if !ok || pid == "" || len(hexPart) != 16 {
		return false
	}
	for _, r := range pid {
		if r < '0' || r > '9' {
			return false
		}
	}
	for _, r := range hexPart {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// syntheticLockPath returns the owner-lock file for one synthetic version
// in the download cache. The helper that published the version holds an
// exclusive flock on it for its lifetime; acquiring that lock is how the
// sweep proves the owner is gone (a dead process releases it), which age
// alone cannot prove — Go's own download lock keeps its old mtime while a
// long run is live.
func syntheticLockPath(cacheDir, version string) string {
	return filepath.Join(cacheDir, "cache", "download", "github.com", "goadesign", "highbay", "@v", version+".ownerlock")
}

// LockSyntheticVersion creates the version's owner file exclusively and
// flocks it for the publisher's lifetime, returning the release function.
// Exclusive creation makes the file itself proof of ownership: the sweep
// never creates one, so a grammar-shaped version with no owner file is
// unproven residue it must leave alone. Release unlocks and, when told
// the version's files are gone, deletes the owner file; when removal
// failed it retains the file so the residue stays visible and sweepable.
func LockSyntheticVersion(cacheDir, version string) (func(bool) error, error) {
	lockPath := syntheticLockPath(cacheDir, version)
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create synthetic version owner file for %s: %w", version, err)
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if closeErr := file.Close(); closeErr != nil {
			return nil, errors.Join(fmt.Errorf("lock synthetic version %s: %w", version, err), closeErr)
		}
		if removeErr := os.Remove(lockPath); removeErr != nil {
			return nil, errors.Join(fmt.Errorf("lock synthetic version %s: %w", version, err), removeErr)
		}
		return nil, fmt.Errorf("lock synthetic version %s: %w", version, err)
	}
	return syntheticLockRelease(lockPath, file), nil
}

// syntheticLockRelease unlocks and closes the owner file, deleting it
// only when removeOwnerFile is set.
func syntheticLockRelease(lockPath string, file *os.File) func(bool) error {
	released := false
	return func(removeOwnerFile bool) error {
		if released {
			return nil
		}
		released = true
		var errs []error
		if err := unix.Flock(int(file.Fd()), unix.LOCK_UN); err != nil {
			errs = append(errs, err)
		}
		if err := file.Close(); err != nil {
			errs = append(errs, err)
		}
		if removeOwnerFile {
			if err := os.Remove(lockPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	}
}

// trySweepLock is the sweep's side of the owner lock: it opens the
// existing owner file without creating one (a version with no owner file
// carries no proof its helper is gone, so the sweep skips it), takes the
// flock non-blocking (held means the owner is live — skip however old the
// files are), and rechecks that the locked file is still the live
// pathname (a replaced or unlinked owner file means the race was lost —
// skip without touching the path). acquired reports a proven-dead owner.
func trySweepLock(cacheDir, version string) (release func(bool) error, acquired bool, err error) {
	lockPath := syntheticLockPath(cacheDir, version)
	file, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if closeErr := file.Close(); closeErr != nil {
			return nil, false, errors.Join(fmt.Errorf("lock synthetic version owner file: %w", err), closeErr)
		}
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("lock synthetic version owner file: %w", err)
	}
	pathInfo, statErr := os.Stat(lockPath)
	fileInfo, infoErr := file.Stat()
	if statErr != nil || infoErr != nil || !os.SameFile(pathInfo, fileInfo) {
		release := syntheticLockRelease(lockPath, file)
		if relErr := release(false); relErr != nil {
			return nil, false, errors.Join(relErr, statErr, infoErr)
		}
		return nil, false, nil
	}
	return syntheticLockRelease(lockPath, file), true, nil
}

// RemoveSyntheticVersion removes exactly one synthetic version's download
// files and extracted tree from the shared cache (chmod first: extracted
// trees are read-only). The owner's lock file is not removed here; the
// lock holder deletes it on release. Missing entries are not an error.
func RemoveSyntheticVersion(cacheDir, version string) error {
	var errs []error
	modVerDir := filepath.Join(cacheDir, "cache", "download", "github.com", "goadesign", "highbay", "@v")
	for _, ext := range syntheticVersionFileExts {
		if err := os.Remove(filepath.Join(modVerDir, version+ext)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	extracted := filepath.Join(cacheDir, "github.com", "goadesign", "highbay@"+version)
	if err := filepath.WalkDir(extracted, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			if chErr := os.Chmod(p, 0o700); chErr != nil {
				errs = append(errs, chErr)
			}
		}
		return nil
	}); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	if err := os.RemoveAll(extracted); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// SweepStaleSyntheticVersions removes whole synthetic versions under
// prefix whose owner file and cache files are all older than maxAge and
// whose lifetime owner lock is free, so a killed run's residue does not
// accumulate in the shared cache. Discovery reads only owner files whose
// names match UniqueSyntheticVersion's exact grammar: a version with no
// owner file carries no proof its helper is gone and is never a
// candidate. Age is read under the verified lock from the current marker
// and the version's known cache paths, taking the newest of them — a
// fresh owner file protects stale data from an older publication, and a
// fresh data file protects an old marker. A version whose owner is still
// live (lock held) stays however old its files are, and an unexpected
// stat error skips that version untouched. It is best-effort: callers log
// the returned error and continue.
func SweepStaleSyntheticVersions(cacheDir, prefix string, maxAge time.Duration) error {
	cutoff := time.Now().Add(-maxAge)
	var errs []error
	modVerDir := filepath.Join(cacheDir, "cache", "download", "github.com", "goadesign", "highbay", "@v")
	entries, err := os.ReadDir(modVerDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".ownerlock") {
			continue
		}
		version := strings.TrimSuffix(entry.Name(), ".ownerlock")
		if !syntheticVersionMatches(version, prefix) {
			continue
		}
		release, acquired, err := trySweepLock(cacheDir, version)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !acquired {
			continue
		}
		newest, statErr := syntheticVersionNewestModTime(cacheDir, version)
		if statErr != nil {
			errs = append(errs, statErr)
		}
		if statErr == nil && newest.Before(cutoff) {
			removeErr := RemoveSyntheticVersion(cacheDir, version)
			if removeErr != nil {
				errs = append(errs, removeErr)
			}
			// Retain the owner file when removal failed so the residue
			// stays visible to the next sweep.
			if releaseErr := release(removeErr == nil); releaseErr != nil {
				errs = append(errs, releaseErr)
			}
			continue
		}
		if releaseErr := release(false); releaseErr != nil {
			errs = append(errs, releaseErr)
		}
	}
	return errors.Join(errs...)
}

// syntheticVersionNewestModTime stats one version's current cache paths —
// its owner file, download files, and extracted tree — and returns the
// newest mtime among those present. Missing paths do not count; any
// other stat error is returned so the caller skips the version untouched.
func syntheticVersionNewestModTime(cacheDir, version string) (time.Time, error) {
	var newest time.Time
	modVerDir := filepath.Join(cacheDir, "cache", "download", "github.com", "goadesign", "highbay", "@v")
	paths := []string{syntheticLockPath(cacheDir, version)}
	for _, ext := range syntheticVersionFileExts {
		paths = append(paths, filepath.Join(modVerDir, version+ext))
	}
	paths = append(paths, filepath.Join(cacheDir, "github.com", "goadesign", "highbay@"+version))
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return newest, fmt.Errorf("stat synthetic version %s path %s: %w", version, path, err)
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	return newest, nil
}

// designFixture matches the design's selected version and imports to the
// manifests Baseline prepares before turning off module downloads.
func designFixture(t testing.TB, goaVersion string, files map[string]string) string {
	t.Helper()
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	fixtures := filepath.Join(root, "internal", "testmodule", "testdata")
	switch goaVersion {
	case CompleteSourcesGoaVersion:
		return filepath.Join(fixtures, "goa-design-complete-sources")
	case MinimumGoaAIGoaVersion:
		return filepath.Join(fixtures, "goa-design-minimum")
	case StarterPreCompleteSourcesGoaVersion:
		return filepath.Join(root, "internal", "designeval", "testdata", "starter-pre-complete-sources")
	case "", HighbayVersion(t, "goa.design/goa/v3"):
		if importsModule(files, "goa.design/model") {
			if importsModule(files, "goa.design/goa-ai") {
				return filepath.Join(fixtures, "goa-ai-model-design")
			}
			return filepath.Join(fixtures, "goa-model-design")
		}
		if importsModule(files, "goa.design/goa-ai") {
			return filepath.Join(fixtures, "goa-goaai-dsl")
		}
		return filepath.Join(fixtures, "goa-design")
	default:
		t.Fatalf("no declared design fixture for Goa %s", goaVersion)
		return ""
	}
}

// moduleGoMod returns the initial go.mod content for Module. It always
// requires goa and goa-ai, as the evaluator's build does: goa-ai at
// goaAIVersion when a Go file in files imports it, and otherwise at
// MinimumGoaAIVersion, the release the evaluator adds for a design without
// goa-ai. It requires model only when files import it, so model's newer
// x/tools requirement never raises a historical snapshot that does not use it.
func moduleGoMod(modulePath, goaVersion, goaAIVersion, modelVersion string, files map[string]string) string {
	if !importsModule(files, "goa.design/goa-ai") {
		goaAIVersion = MinimumGoaAIVersion
	}
	usesModel := importsModule(files, "goa.design/model")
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

// importsModule reports whether a Go file in files imports a package of the
// module at path.
func importsModule(files map[string]string, path string) bool {
	for name, src := range files {
		if strings.HasSuffix(name, ".go") && strings.Contains(src, `"`+path+`/`) {
			return true
		}
	}
	return false
}

// tidyInDir writes files into dir, runs go mod tidy with the isolated test
// module environment, and returns files updated with the resulting go.mod and
// go.sum.
func tidyInDir(dir string, files map[string]string) (map[string]string, error) {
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
	if b, err := tidy.CombinedOutput(); err != nil {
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

// highbayVersion returns the version Highbay's own go.mod requires of path.
func highbayVersion(path string) (string, error) {
	root, err := repoRoot()
	if err != nil {
		return "", err
	}
	return requiredModuleVersion(filepath.Join(root, "go.mod"), path)
}

// requiredModuleVersion reads the version selected by a fixture or repository
// manifest. A missing requirement means that source cannot supply the version.
func requiredModuleVersion(manifest, modulePath string) (string, error) {
	raw, err := os.ReadFile(manifest)
	if err != nil {
		return "", err
	}
	mod, err := modfile.Parse(manifest, raw, nil)
	if err != nil {
		return "", err
	}
	for _, r := range mod.Require {
		if r.Mod.Path == modulePath {
			return r.Mod.Version, nil
		}
	}
	return "", fmt.Errorf("%s does not require %s", manifest, modulePath)
}

// repoRoot locates the repository root from this source file's path.
func repoRoot() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", fmt.Errorf("resolve internal/testmodule source path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..")), nil
}
