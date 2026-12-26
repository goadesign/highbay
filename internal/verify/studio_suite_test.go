// This file tests Studio multi-binary verification preparation and execution:
// GOWORK=off candidate compilation, stripped ContractFilesClosure parent staging
// beside eval/, go.work refusal, local replace restrictions, symlink refusal,
// multi-binary verification binding, and the suite's design dependency
// comparison after each module's own download.
package verify

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb/dirhash"
	modzip "golang.org/x/mod/zip"
)

// TestStageContractClosureParentPreservesNonstandardEntry keeps the entry
// and its declared asset beside the evaluator without staging application code.
func TestStageContractClosureParentPreservesNonstandardEntry(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	const entry = "api/public/design.go"
	const asset = "api/public/title.txt"
	const runtime = "api/private/runtime.go"
	const nested = "tools/design/design.go"
	const design = `package public
import (
	_ "embed"
	. "goa.design/goa/v3/dsl"
)
//go:embed title.txt
var title string
var _ = API("orders", func() { Title(title) })
`
	studioVerifyWriteFile(t, src, "go.mod", "module example.com/orders\n\ngo 1.27.3\n")
	studioVerifyWriteFile(t, src, entry, design)
	studioVerifyWriteFile(t, src, asset, "Orders")
	studioVerifyWriteFile(t, src, runtime, "package private\nfunc run() {}\n")
	studioVerifyWriteFile(t, src, "tools/go.mod", "module example.com/tools\n")
	studioVerifyWriteFile(t, src, nested, design)

	entryDir, err := stageContractClosureParent(t.Context(), src, dst, "eval")
	require.NoError(t, err)
	require.Equal(t, "api/public", entryDir)
	require.NoError(t, stageSuiteBaseInputs(t.Context(), src, dst, entryDir))
	copied, err := os.ReadFile(filepath.Join(dst, entry))
	require.NoError(t, err)
	assert.Equal(t, design, string(copied))
	title, err := os.ReadFile(filepath.Join(dst, asset))
	require.NoError(t, err)
	assert.Equal(t, "Orders", string(title))
	assert.NoFileExists(t, filepath.Join(dst, runtime))
	assert.NoFileExists(t, filepath.Join(dst, nested))
}

// studioVerifyProgram is a self-contained Studio eval program that imports
// example.com/studiov/gen/alpha (allowed inside ContractFilesClosure), reports
// every bound candidate binary digest, and passes when both binaries are present.
const studioVerifyProgram = `package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	genalpha "example.com/studiov/gen/alpha"
)

type artifact struct {
	Name string ` + "`json:\"name\"`" + `
	URI  string ` + "`json:\"uri\"`" + `
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--describe" {
		fmt.Printf(` + "`" + `{"id":%q,"environment":"sim","scenarios":[{"id":"multi_binary","tags":[]}]}` + "`" + `+"\n", genalpha.SuiteTag)
		return
	}
	var artifacts []artifact
	for i := 1; i+1 < len(os.Args); i += 2 {
		if os.Args[i] != "--artifact" {
			continue
		}
		name, p, _ := strings.Cut(os.Args[i+1], "=")
		b, err := os.ReadFile(p)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		sum := sha256.Sum256(b)
		artifacts = append(artifacts, artifact{Name: "candidate:" + name, URI: "sha256:" + hex.EncodeToString(sum[:])})
	}
	now := time.Now().UTC()
	report := map[string]any{
		"suite_id": genalpha.SuiteTag, "started_at": now, "duration": 0, "passed": true,
		"scenarios": []any{map[string]any{
			"id": "multi_binary", "started_at": now, "duration": 0, "passed": true,
			"result": map[string]any{"artifacts": artifacts, "output": genalpha.SuiteTag},
		}},
	}
	if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
		os.Exit(2)
	}
}
`

// TestStudioSuitePrepareIsolationAndMultiBinary exercises Prepare and Run on a
// Studio multi-binary repository with BaseCommit set:
//   - a compliant suite importing gen/alpha passes multi-binary verification
//     and binds both alpha and beta binary digests;
//   - a suite importing services/alpha/secretimpl fails build because stripped
//     parent staging omits service implementations;
//   - a candidate committing go.work is refused;
//   - an eval/go.mod declaring a local replace other than parent ".." is refused;
//   - a symlink inside ContractFilesClosure is refused.
func TestStudioSuitePrepareIsolationAndMultiBinary(t *testing.T) {
	t.Parallel()
	baseFiles := map[string]string{
		"go.mod":                             "module example.com/studiov\n\ngo 1.24\n",
		"design/design.go":                   "package design\n",
		"gen/alpha/types.go":                 "package alpha\n\nconst SuiteTag = \"studiov_acceptance\"\n",
		"services/alpha/secretimpl/sec.go":   "package secretimpl\n\nconst Secret = \"do-not-import\"\n",
		"services/alpha/cmd/alpha/main.go":   "package main\n\nimport _ \"example.com/studiov/services/alpha/secretimpl\"\n\nfunc main() {}\n",
		"services/beta/cmd/beta/main.go":     "package main\n\nfunc main() {}\n",
		"eval/go.mod":                        "module example.com/studiov/eval\n\ngo 1.24\n\nrequire example.com/studiov v0.0.0\n\nreplace example.com/studiov => ..\n",
		"eval/gen/cmd/studiov-evals/main.go": studioVerifyProgram,
	}

	makeRepo := func(t *testing.T, extra map[string]string) (string, string) {
		t.Helper()
		repo, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		for rel, content := range baseFiles {
			studioVerifyWriteFile(t, repo, rel, content)
		}
		for rel, content := range extra {
			studioVerifyWriteFile(t, repo, rel, content)
		}
		studioVerifyGit(t, repo, "init", "-q")
		studioVerifyGit(t, repo, "add", ".")
		studioVerifyGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "-m", "base")
		return repo, strings.TrimSpace(studioVerifyGit(t, repo, "rev-parse", "HEAD"))
	}

	t.Run("multi-binary passes with stripped ContractFilesClosure", func(t *testing.T) {
		t.Parallel()
		repo, base := makeRepo(t, nil)
		work := t.TempDir()
		report, err := Run(t.Context(), Plan{
			CandidateRepo:   repo,
			CandidateCommit: base,
			CandidateModule: ".",
			BaseCommit:      base,
			Binaries: map[string]string{
				"alpha": "./services/alpha/cmd/alpha",
				"beta":  "./services/beta/cmd/beta",
			},
			SuiteRepo:       repo,
			SuiteCommit:     base,
			SuiteModule:     "eval",
			SuiteCommand:    "./gen/cmd/studiov-evals",
			RequestRevision: "rev-studio-1",
			WorkDir:         filepath.Join(work, "work"),
			ReportDir:       filepath.Join(work, "reports"),
			Tests:           TestsWritten,
		}, os.Environ(), t.TempDir(), nil)
		require.NoError(t, err)
		assert.True(t, report.Passed)
		assert.Contains(t, report.Binding.Artifacts, "alpha")
		assert.Contains(t, report.Binding.Artifacts, "beta")
	})

	t.Run("eval importing services implementation fails stripped build", func(t *testing.T) {
		t.Parallel()
		repo, base := makeRepo(t, map[string]string{
			"eval/gen/cmd/studiov-evals/main.go": "package main\n\nimport _ \"example.com/studiov/services/alpha/secretimpl\"\n\nfunc main() {}\n",
		})
		_, err := Prepare(t.Context(), Plan{
			CandidateRepo:   repo,
			CandidateCommit: base,
			CandidateModule: ".",
			BaseCommit:      base,
			Binaries: map[string]string{
				"alpha": "./services/alpha/cmd/alpha",
				"beta":  "./services/beta/cmd/beta",
			},
			SuiteRepo:    repo,
			SuiteCommit:  base,
			SuiteModule:  "eval",
			SuiteCommand: "./gen/cmd/studiov-evals",
			WorkDir:      filepath.Join(t.TempDir(), "work"),
			Tests:        TestsWritten,
		}, t.TempDir())
		var stage *StageError
		require.ErrorAs(t, err, &stage)
		assert.Equal(t, StageCompile, stage.Stage)
	})

	t.Run("candidate with go.work is refused", func(t *testing.T) {
		t.Parallel()
		repo, base := makeRepo(t, nil)
		studioVerifyWriteFile(t, repo, "go.work", "go 1.24\n\nuse .\n")
		studioVerifyGit(t, repo, "add", "go.work")
		studioVerifyGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "-m", "add go.work")
		cand := strings.TrimSpace(studioVerifyGit(t, repo, "rev-parse", "HEAD"))

		_, err := Prepare(t.Context(), Plan{
			CandidateRepo:   repo,
			CandidateCommit: cand,
			CandidateModule: ".",
			BaseCommit:      base,
			Binaries:        map[string]string{"alpha": "./services/alpha/cmd/alpha"},
			SuiteRepo:       repo,
			SuiteCommit:     base,
			SuiteModule:     "eval",
			SuiteCommand:    "./gen/cmd/studiov-evals",
			WorkDir:         filepath.Join(t.TempDir(), "work"),
			Tests:           TestsWritten,
		}, t.TempDir())
		var stage *StageError
		require.ErrorAs(t, err, &stage)
		assert.Equal(t, StageCheckout, stage.Stage)
		assert.ErrorContains(t, err, "go.work")
	})

	t.Run("eval with arbitrary local replace is refused", func(t *testing.T) {
		t.Parallel()
		repo, base := makeRepo(t, map[string]string{
			"eval/go.mod": "module example.com/studiov/eval\n\ngo 1.24\n\nrequire example.com/studiov v0.0.0\n\nreplace example.com/studiov => ..\nreplace example.com/other => /tmp/evil\n",
		})
		_, err := Prepare(t.Context(), Plan{
			CandidateRepo:   repo,
			CandidateCommit: base,
			CandidateModule: ".",
			BaseCommit:      base,
			Binaries:        map[string]string{"alpha": "./services/alpha/cmd/alpha"},
			SuiteRepo:       repo,
			SuiteCommit:     base,
			SuiteModule:     "eval",
			SuiteCommand:    "./gen/cmd/studiov-evals",
			WorkDir:         filepath.Join(t.TempDir(), "work"),
			Tests:           TestsWritten,
		}, t.TempDir())
		var stage *StageError
		require.ErrorAs(t, err, &stage)
		assert.Equal(t, StageCompile, stage.Stage)
		assert.ErrorContains(t, err, "only replace")
	})

	t.Run("symlink inside ContractFilesClosure is refused", func(t *testing.T) {
		t.Parallel()
		src := t.TempDir()
		studioVerifyWriteFile(t, src, "go.mod", "module example.com/studiov\n\ngo 1.24\n")
		require.NoError(t, os.MkdirAll(filepath.Join(src, "gen"), 0o700))
		require.NoError(t, os.Symlink("/etc/hosts", filepath.Join(src, "gen", "leak.go")))
		_, err := stageContractClosureParent(t.Context(), src, t.TempDir(), "eval")
		require.Error(t, err)
		assert.ErrorContains(t, err, "symbolic link")
	})

	t.Run("symlinked services root is refused", func(t *testing.T) {
		t.Parallel()
		src := t.TempDir()
		studioVerifyWriteFile(t, src, "go.mod", "module example.com/studiov\n\ngo 1.24\n")
		require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(src, "services")))
		_, err := stageContractClosureParent(t.Context(), src, t.TempDir(), "eval")
		require.Error(t, err)
		assert.ErrorContains(t, err, "symbolic link")
	})

	t.Run("manifest validation rejects versioned parent replace, missing parent replace, and parent local replace", func(t *testing.T) {
		t.Parallel()
		parentDir := t.TempDir()
		suiteDir := t.TempDir()
		studioVerifyWriteFile(t, parentDir, "go.mod", "module example.com/studiov\n\ngo 1.24\n")
		studioVerifyWriteFile(t, suiteDir, "go.mod", "module example.com/studiov/eval\n\ngo 1.24\n\nrequire example.com/studiov v0.0.0\n\nreplace example.com/studiov => attacker.example/fake v1.0.0\n")
		err := validateStudioSuiteManifest(parentDir, suiteDir, "..")
		require.Error(t, err)
		assert.ErrorContains(t, err, "only replace")

		studioVerifyWriteFile(t, suiteDir, "go.mod", "module example.com/studiov/eval\n\ngo 1.24\n\nrequire example.com/studiov v0.0.0\n")
		err = validateStudioSuiteManifest(parentDir, suiteDir, "..")
		require.Error(t, err)
		assert.ErrorContains(t, err, "without replace")

		badParentDir := t.TempDir()
		studioVerifyWriteFile(t, badParentDir, "go.mod", "module example.com/studiov\n\ngo 1.24\n\nreplace example.com/other => /tmp/evil\n")
		studioVerifyWriteFile(t, suiteDir, "go.mod", "module example.com/studiov/eval\n\ngo 1.24\n\nrequire example.com/studiov v0.0.0\n\nreplace example.com/studiov => ..\n")
		err = validateStudioSuiteManifest(badParentDir, suiteDir, "..")
		require.Error(t, err)
		assert.ErrorContains(t, err, "local path")
	})

	t.Run("supplementSuiteGoSum merges missing parent checksum entries without duplicating existing ones", func(t *testing.T) {
		t.Parallel()
		parentDir := t.TempDir()
		suiteDir := t.TempDir()
		studioVerifyWriteFile(t, parentDir, "go.sum", "example.com/a v1.0.0 h1:aaa=\nexample.com/b v1.0.0 h1:bbb=\n")
		studioVerifyWriteFile(t, suiteDir, "go.sum", "example.com/a v1.0.0 h1:aaa=\n")
		require.NoError(t, supplementSuiteGoSum(parentDir, suiteDir))
		got, err := os.ReadFile(filepath.Join(suiteDir, "go.sum"))
		require.NoError(t, err)
		assert.Equal(t, "example.com/a v1.0.0 h1:aaa=\nexample.com/b v1.0.0 h1:bbb=\n", string(got))
	})

	t.Run("studioModuleIdentity validates version, checksum, and replacements", func(t *testing.T) {
		t.Parallel()
		id, err := studioModuleIdentity(studioListedModule{Path: "example.com/a", Version: "v1.2.3", Sum: "h1:abc="})
		require.NoError(t, err)
		assert.Equal(t, "v1.2.3#h1:abc=", id)

		id, err = studioModuleIdentity(studioListedModule{
			Path:    "example.com/a",
			Version: "v1.2.3",
			Replace: &studioListedModule{Path: "example.com/fork", Version: "v1.2.4", Sum: "h1:def="},
		})
		require.NoError(t, err)
		assert.Equal(t, "example.com/fork@v1.2.4#h1:def=", id)

		id, err = studioModuleIdentity(studioListedModule{
			Path:    "example.com/parent",
			Version: "v0.0.0",
			Replace: &studioListedModule{Path: "..", Dir: "/fixtures/parent"},
		})
		require.NoError(t, err)
		assert.Equal(t, "local:v0.0.0#/fixtures/parent", id)

		_, err = studioModuleIdentity(studioListedModule{Path: "example.com/a", Version: "v1.2.3"})
		require.ErrorContains(t, err, "archive checksum")
		_, err = studioModuleIdentity(studioListedModule{Path: "example.com/a", Sum: "h1:abc="})
		require.ErrorContains(t, err, "version or archive checksum")
		_, err = studioModuleIdentity(studioListedModule{
			Path:    "example.com/a",
			Replace: &studioListedModule{Path: "example.com/fork", Version: "v1.2.4"},
		})
		require.ErrorContains(t, err, "archive checksum")
	})
}

// TestStudioSuiteModuleCompatibilityUsesOwnDownloads compares the suite with
// the base as verification does: each module's own download into a fresh
// module cache, then the offline comparison. The design imports
// example.com/gen/p, which gen v1.0.0 provides in the base. gen requires a
// module that provides no loaded package, so neither download fetches its
// version information.
func TestStudioSuiteModuleCompatibilityUsesOwnDownloads(t *testing.T) {
	t.Parallel()
	proxy := t.TempDir()
	sums := make(map[string]string)
	for _, version := range []string{"v1.0.0", "v1.1.0"} {
		sums["gen "+version] = writeStudioProxyModule(t, proxy, "example.com/gen", version,
			"require example.com/unloaded v1.0.0\n", map[string]string{"p/p.go": "package p\n"})
	}
	// gen v1.2.0 no longer has package p: the module example.com/gen/p does.
	sums["gen v1.2.0"] = writeStudioProxyModule(t, proxy, "example.com/gen", "v1.2.0",
		"require example.com/unloaded v1.0.0\n", map[string]string{"q/q.go": "package q\n"})
	sums["gen/p"] = writeStudioProxyModule(t, proxy, "example.com/gen/p", "v1.0.0", "",
		map[string]string{"p.go": "package p\n"})
	sums["app/design"] = writeStudioProxyModule(t, proxy, "example.com/app/design", "v1.0.0", "",
		map[string]string{"design.go": "package design\n"})
	writeStudioProxyModule(t, proxy, "example.com/unloaded", "v1.0.0", "", nil)

	const withParent = "replace example.com/app => ..\n\nrequire example.com/app v0.0.0\n"
	for _, tt := range []struct {
		name, requires, suiteImport, wantErr string
		sums                                 []string
	}{
		{
			name: "same version", requires: withParent + "require example.com/gen v1.0.0\n",
			suiteImport: "example.com/app/design", sums: []string{"gen v1.0.0"},
		},
		{
			name: "newer suite version", requires: withParent + "require example.com/gen v1.1.0\n",
			suiteImport: "example.com/app/design", sums: []string{"gen v1.0.0", "gen v1.1.0"},
			wantErr: `suite resolves design dependency example.com/gen at "v1.1.0#`,
		},
		{
			name:        "package moved to another module",
			requires:    withParent + "require (\n\texample.com/gen v1.2.0\n\texample.com/gen/p v1.0.0\n)\n",
			suiteImport: "example.com/app/design", sums: []string{"gen v1.0.0", "gen v1.2.0", "gen/p"},
			wantErr: "suite loads package example.com/gen/p from module example.com/gen/p, " +
				"base loads it from module example.com/gen",
		},
		{name: "suite without the parent"},
		{
			name: "design package from another module", requires: "require example.com/app/design v1.0.0\n",
			suiteImport: "example.com/app/design", sums: []string{"app/design"},
			wantErr: "suite loads package example.com/app/design from module example.com/app/design, " +
				"base loads it from module example.com/app",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			parent := t.TempDir()
			suite := filepath.Join(parent, "eval")
			studioVerifyWriteFile(t, parent, "go.mod", "module example.com/app\n\ngo 1.24\n\nrequire example.com/gen v1.0.0\n")
			studioVerifyWriteFile(t, parent, "go.sum", sums["gen v1.0.0"])
			studioVerifyWriteFile(t, parent, "design/design.go", "package design\n\nimport _ \"example.com/gen/p\"\n")
			studioVerifyWriteFile(t, suite, "go.mod", "module example.com/app/eval\n\ngo 1.24\n\n"+tt.requires)
			var suiteSums strings.Builder
			for _, key := range tt.sums {
				suiteSums.WriteString(sums[key])
			}
			studioVerifyWriteFile(t, suite, "go.sum", suiteSums.String())
			program := "package main\n\nfunc main() {}\n"
			if tt.suiteImport != "" {
				program = "package main\n\nimport _ \"" + tt.suiteImport + "\"\n\nfunc main() {}\n"
			}
			studioVerifyWriteFile(t, suite, "main.go", program)

			cache := t.TempDir()
			baseTC := studioProxyDownload(t, proxy, cache, parent)
			suiteTC := studioProxyDownload(t, proxy, cache, suite)
			err := checkStudioSuiteModuleCompatibility(t.Context(), baseTC, suiteTC, parent, suite, "design")
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// TestStudioDesignLoadStaysOfflineForPrivateModules loads a design whose
// dependency is missing from the module cache while the operator's GOPRIVATE
// names it. Under GOPROXY=off alone, Go would still fetch that module directly
// with Git, so the load must refuse it without running Git. It changes PATH
// and GOPRIVATE, so it runs alone.
func TestStudioDesignLoadStaysOfflineForPrivateModules(t *testing.T) {
	stub := t.TempDir()
	calls := filepath.Join(stub, "calls")
	studioVerifyWriteFile(t, stub, "git", "#!/bin/sh\necho \"$*\" >> '"+calls+"'\nexit 1\n")
	require.NoError(t, os.Chmod(filepath.Join(stub, "git"), 0o700))
	goroot, err := exec.CommandContext(t.Context(), "go", "env", "GOROOT").Output()
	require.NoError(t, err)
	t.Setenv("PATH", stub+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GOPRIVATE", "example.invalid")
	const sum = "h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	parent := t.TempDir()
	studioVerifyWriteFile(t, parent, "go.mod",
		"module example.com/app\n\ngo 1.24\n\nrequire example.invalid/dep.git v1.0.0\n")
	studioVerifyWriteFile(t, parent, "go.sum",
		"example.invalid/dep.git v1.0.0 "+sum+"\nexample.invalid/dep.git v1.0.0/go.mod "+sum+"\n")
	studioVerifyWriteFile(t, parent, "design/design.go", "package design\n\nimport _ \"example.invalid/dep.git/p\"\n")

	tc := buildToolchain{goroot: strings.TrimSpace(string(goroot)), modCache: t.TempDir()}
	_, err = loadStudioDesignPackages(t.Context(), tc, parent, []string{"./design/..."})
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Contains(t, string(exitErr.Stderr), "module lookup disabled by GOPROXY=off")
	assert.NoFileExists(t, calls)
}

// TestCompareStudioDesignLoadsAcrossBuildConstraints covers loads that one
// toolchain cannot produce: base and suite toolchains whose build constraints
// load different packages from one module. That module's version must still
// match, and the different packages alone are no reason to refuse.
func TestCompareStudioDesignLoadsAcrossBuildConstraints(t *testing.T) {
	t.Parallel()
	lib := func(version string) studioListedModule {
		return studioListedModule{Path: "example.com/lib", Version: version, Sum: "h1:" + version}
	}
	base := studioDesignLoad{
		providers: map[string]string{
			"example.com/app/design": "example.com/app", "example.com/lib/linuxsupport": "example.com/lib",
		},
		modules: map[string]studioListedModule{
			"example.com/app": {Path: "example.com/app", Main: true}, "example.com/lib": lib("v1.0.0"),
		},
	}
	for _, tt := range []struct {
		name, suiteVersion, wantErr string
	}{
		{name: "same version", suiteVersion: "v1.0.0"},
		{
			name: "newer suite version", suiteVersion: "v1.1.0",
			wantErr: `suite resolves design dependency example.com/lib at "v1.1.0#h1:v1.1.0", base requires "v1.0.0#h1:v1.0.0"`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			suite := studioDesignLoad{
				providers: map[string]string{
					"example.com/app/design": "example.com/app", "example.com/lib/newgo": "example.com/lib",
				},
				modules: map[string]studioListedModule{
					"example.com/app": {
						Path: "example.com/app", Version: "v0.0.0",
						Replace: &studioListedModule{Path: "..", Dir: "/work/suite/app"},
					},
					"example.com/lib": lib(tt.suiteVersion),
				},
			}
			err := compareStudioDesignLoads(base, suite)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, tt.wantErr)
		})
	}
}

// studioVerifyWriteFile writes rel under dir, creating parent directories.
func studioVerifyWriteFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
	require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
}

// studioVerifyGit runs a git command in repo and returns stdout.
func studioVerifyGit(t *testing.T, repo string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo}, args...)...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return string(out)
}

// writeStudioProxyModule publishes one module version in the file proxy: its
// manifest and version information, plus an archive when files are given. It
// returns the go.sum lines that record what it published.
func writeStudioProxyModule(
	t *testing.T, proxy, modulePath, version, requires string, files map[string]string,
) string {
	t.Helper()
	dir := filepath.Join(proxy, filepath.FromSlash(modulePath), "@v")
	manifest := "module " + modulePath + "\n\ngo 1.24\n\n" + requires
	studioVerifyWriteFile(t, dir, version+".mod", manifest)
	studioVerifyWriteFile(t, dir, version+".info", fmt.Sprintf(`{"Version":%q,"Time":"2026-01-01T00:00:00Z"}`, version))
	manifestSum, err := dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(manifest)), nil
	})
	require.NoError(t, err)
	sums := fmt.Sprintf("%s %s/go.mod %s\n", modulePath, version, manifestSum)
	if len(files) == 0 {
		return sums
	}
	source := t.TempDir()
	studioVerifyWriteFile(t, source, "go.mod", manifest)
	for rel, content := range files {
		studioVerifyWriteFile(t, source, rel, content)
	}
	archive, err := os.Create(filepath.Join(dir, version+".zip"))
	require.NoError(t, err)
	zipErr := modzip.CreateFromDir(archive, module.Version{Path: modulePath, Version: version}, source)
	require.NoError(t, errors.Join(zipErr, archive.Close()))
	archiveSum, err := dirhash.HashZip(archive.Name(), dirhash.Hash1)
	require.NoError(t, err)
	return fmt.Sprintf("%s %s %s\n", modulePath, version, archiveSum) + sums
}

// studioProxyDownload runs the module's own download from the file proxy into
// cache, as prepareBuild does with the operator's settings, and returns the
// toolchain the offline comparison uses.
func studioProxyDownload(t *testing.T, proxy, cache, dir string) buildToolchain {
	t.Helper()
	env := append(os.Environ(),
		"GOPROXY="+(&url.URL{Scheme: "file", Path: filepath.ToSlash(proxy)}).String(),
		"GONOPROXY=none", "GOSUMDB=off", "GOMODCACHE="+cache, "GOENV=off", "GOWORK=off", "GOTOOLCHAIN=local",
		// -modcacherw lets the test's folder cleanup remove the module cache.
		"GOFLAGS=-modcacherw",
	)
	download := exec.CommandContext(t.Context(), "go", "mod", "download")
	download.Dir, download.Env = dir, env
	out, err := download.CombinedOutput()
	require.NoError(t, err, "go mod download: %s", out)
	goroot := exec.CommandContext(t.Context(), "go", "env", "GOROOT")
	goroot.Dir, goroot.Env = dir, env
	out, err = goroot.Output()
	require.NoError(t, err)
	return buildToolchain{goroot: strings.TrimSpace(string(out)), modCache: cache}
}
