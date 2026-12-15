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

// syntheticDownloadExts are the cache/download file suffixes one module
// version owns, plus this package's own owner-lock suffix.
var syntheticDownloadExts = []string{".info", ".lock", ".mod", ".zip", ".ziphash", ".ownerlock"}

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

// LockSyntheticVersion takes the lifetime owner lock for one synthetic
// version and returns the release function. The caller holds it from
// publication until its cleanup has removed the version; release unlocks
// and deletes the lock file. trySyntheticLock is the sweep's non-blocking
// form: it reports whether the lock was acquired (owner gone).
func LockSyntheticVersion(cacheDir, version string) (func() error, error) {
	release, acquired, err := trySyntheticLock(cacheDir, version)
	if err != nil {
		return nil, err
	}
	if !acquired {
		return nil, fmt.Errorf("synthetic version %s is already owned by a live helper", version)
	}
	return release, nil
}

func trySyntheticLock(cacheDir, version string) (release func() error, acquired bool, err error) {
	lockPath := syntheticLockPath(cacheDir, version)
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, false, err
	}
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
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
	released := false
	release = func() error {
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
		if err := os.Remove(lockPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	}
	return release, true, nil
}

// RemoveSyntheticVersion removes exactly one synthetic version's download
// files and extracted tree from the shared cache (chmod first: extracted
// trees are read-only). The owner's lock file is not removed here; the
// lock holder deletes it on release. Missing entries are not an error.
func RemoveSyntheticVersion(cacheDir, version string) error {
	var errs []error
	modVerDir := filepath.Join(cacheDir, "cache", "download", "github.com", "goadesign", "highbay", "@v")
	for _, ext := range []string{".info", ".lock", ".mod", ".zip", ".ziphash"} {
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
// prefix whose cache files are all older than maxAge and whose lifetime
// owner lock is free, so a killed run's residue does not accumulate in the
// shared cache. Only versions matching UniqueSyntheticVersion's exact
// grammar are candidates, fresh entries stay, and a version whose owner
// is still live (lock held) stays however old its files are. It is
// best-effort: callers log the returned error and continue.
func SweepStaleSyntheticVersions(cacheDir, prefix string, maxAge time.Duration) error {
	cutoff := time.Now().Add(-maxAge)
	var errs []error
	// Candidate versions and their newest data-file time, from both the
	// download cache and the extracted trees. The owner-lock file's mtime
	// never counts: it is the liveness proof below, not age evidence.
	newest := map[string]time.Time{}
	note := func(version string, at time.Time) {
		if syntheticVersionMatches(version, prefix) && at.After(newest[version]) {
			newest[version] = at
		}
	}
	modVerDir := filepath.Join(cacheDir, "cache", "download", "github.com", "goadesign", "highbay", "@v")
	if entries, err := os.ReadDir(modVerDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if strings.HasSuffix(name, ".ownerlock") {
				// Register the version as a candidate (zero time) so a
				// lock-only residue is still considered; age below uses
				// its data files and tree.
				version := strings.TrimSuffix(name, ".ownerlock")
				if syntheticVersionMatches(version, prefix) {
					if _, ok := newest[version]; !ok {
						newest[version] = time.Time{}
					}
				}
				continue
			}
			version := name
			for _, ext := range syntheticDownloadExts {
				version = strings.TrimSuffix(version, ext)
			}
			if info, err := entry.Info(); err == nil {
				note(version, info.ModTime())
			} else {
				errs = append(errs, err)
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	extractedParent := filepath.Join(cacheDir, "github.com", "goadesign")
	if entries, err := os.ReadDir(extractedParent); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			version, ok := strings.CutPrefix(entry.Name(), "highbay@")
			if !ok {
				continue
			}
			if info, err := entry.Info(); err == nil {
				note(version, info.ModTime())
			} else {
				errs = append(errs, err)
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	for version, at := range newest {
		if !at.Before(cutoff) {
			continue
		}
		release, acquired, err := trySyntheticLock(cacheDir, version)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !acquired {
			continue
		}
		if err := RemoveSyntheticVersion(cacheDir, version); err != nil {
			errs = append(errs, err)
		}
		if err := release(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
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
