// This file primes the Go module, checksum-database, and candidate-build
// package caches for the committed testdata modules and synthetic modules
// constructed by ordinary-partition tests at runtime.
//
// Real starter-template initialization (scaffold.Init and scaffold.Prepare with
// scaffold.RunCommand on internal/scaffold/templates/{blank,example}) is
// intentionally out of scope: those paths exercise a user's real networked
// first run and belong to the non-PR Full / starter (-tags=scaffold
// ./internal/scaffold) and Full / generation (-tags=e2e ./cmd/highbay) jobs in
// .github/workflows/integration.yml, while ordinary-partition tests in
// internal/scaffold and internal/controlplane substitute fake runners and
// generators.
package testmodule

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/abspath"
	"golang.org/x/mod/modfile"
)

type (
	// PrimeProfile describes one synthetic module fixture whose go mod tidy closure,
	// sum.golang.org verification tiles, and offline candidate-build packages must
	// be present in GOMODCACHE and GOCACHE.
	PrimeProfile struct {
		// Name identifies the fixture closure in diagnostics.
		Name string
		// Files maps slash-separated module-relative paths to their initial contents
		// before go mod tidy runs without a go.sum file.
		Files map[string]string
		// ExtraCommands lists additional go subcommands to run in the tidied module
		// directory with GOWORK=off, GOFLAGS=-mod=mod, and GOTOOLCHAIN=local.
		ExtraCommands [][]string
	}

	// primeToolchain holds the physical toolchain and cache directories that
	// match verify/candidate.Build's offline compilation environment.
	primeToolchain struct {
		// goroot is the symlink-free GOROOT path.
		goroot string
		// modCache is the symlink-free GOMODCACHE path.
		modCache string
		// buildCache is the symlink-free GOCACHE path, or empty when disabled.
		buildCache string
		// workDir is the symlink-free temporary scratch directory for TMPDIR.
		workDir string
	}
)

var (
	// controlplaneFixtureDirs holds the complete Goa and Goa-AI graphs the
	// controlplane compiler tests load.
	controlplaneFixtureDirs = []string{
		"internal/testmodule/testdata/goa-goaai-dsl",
		"internal/testmodule/testdata/goa-goaai-evaluator",
	}
	// projectFixtureDirs holds the complete Story compiler graphs.
	projectFixtureDirs = []string{
		"internal/project/testdata/story-fixture",
		"internal/project/testdata/story-evaluator",
	}
)

// PrimeCache downloads the committed test module profiles, runs go mod tidy in
// temporary directories without go.sum for every synthetic test module profile
// in PrimeProfiles (populating both $GOMODCACHE/cache/download and
// $GOMODCACHE/cache/download/sumdb/sum.golang.org), and compiles each profile
// with verify/candidate.Build's exact offline -trimpath flags into $GOCACHE.
func PrimeCache() (err error) {
	root, err := repoRoot()
	if err != nil {
		return err
	}

	fullGraphs := slices.Concat(controlplaneFixtureDirs, projectFixtureDirs)
	if err := primeFixtureArchives(root, true, fullGraphs); err != nil {
		return err
	}
	profiles, err := PrimeProfiles()
	if err != nil {
		return err
	}
	tmpRoot, err := os.MkdirTemp("", "highbay-testmodule-prime-*")
	if err != nil {
		return fmt.Errorf("create module-primer temp dir: %w", err)
	}
	defer func() {
		err = errors.Join(err, os.RemoveAll(tmpRoot))
	}()
	tc, err := resolvePrimeToolchain(tmpRoot)
	if err != nil {
		return err
	}
	for i, profile := range profiles {
		dir := filepath.Join(tmpRoot, fmt.Sprintf("%02d-%s", i, profile.Name))
		if _, err := tidyInDir(dir, profile.Files); err != nil {
			return fmt.Errorf("prime %s: %w", profile.Name, err)
		}
		for _, args := range profile.ExtraCommands {
			if err := runGoMod(dir, "-mod=mod", args...); err != nil {
				return fmt.Errorf("prime %s (%s): %w", profile.Name, strings.Join(args, " "), err)
			}
		}
		if err := runGoMod(dir, "-mod=readonly", "mod", "download", "all"); err != nil {
			return fmt.Errorf("download all for %s: %w", profile.Name, err)
		}
		if tc.buildCache != "" {
			if err := tc.buildCandidateClosure(dir); err != nil {
				return fmt.Errorf("compile candidate closure for %s: %w", profile.Name, err)
			}
		}
	}
	return nil
}

// PrimeRootTestModules downloads the fixture archives needed by one group
// of root CI jobs when the exact module archive is missing.
func PrimeRootTestModules(profile string) error {
	root, err := repoRoot()
	if err != nil {
		return err
	}
	switch profile {
	case "declared":
		return primeFixtureArchives(root, true, nil)
	case "controlplane":
		return primeFixtureArchives(root, true, controlplaneFixtureDirs)
	case "project":
		return primeFixtureArchives(root, false, projectFixtureDirs)
	default:
		return fmt.Errorf("unknown root test module profile %q", profile)
	}
}

// primeFixtureArchives keeps local replacements at their repository-relative
// paths and gives Go private copies of the checksum files it updates.
func primeFixtureArchives(root string, includeDeclared bool, fullGraphs []string) (retErr error) {
	source, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("open the fixture checkout: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, source.Close()) }()

	var declared []string
	if includeDeclared {
		declaration, err := source.ReadFile("go.test.modules")
		if err != nil {
			return fmt.Errorf("read go.test.modules: %w", err)
		}
		for line := range strings.SplitSeq(string(declaration), "\n") {
			dir := strings.TrimSuffix(line, "\r")
			if dir == "" {
				continue
			}
			if dir == "." || !fs.ValidPath(dir) || strings.ContainsAny(dir, `\:`) {
				return fmt.Errorf("go.test.modules contains an invalid directory %q", dir)
			}
			if !slices.Contains(fullGraphs, dir) {
				declared = append(declared, dir)
			}
		}
	}
	stage, err := os.MkdirTemp("", "highbay-ci-test-modules-*")
	if err != nil {
		return fmt.Errorf("create declared module staging directory: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(stage)) }()
	for _, dir := range slices.Concat([]string{"."}, fullGraphs, declared) {
		stagedModule := filepath.Join(stage, filepath.FromSlash(dir))
		if err := os.MkdirAll(stagedModule, 0o700); err != nil {
			return fmt.Errorf("stage fixture directory %s: %w", dir, err)
		}
		for _, name := range []string{"go.mod", "go.sum"} {
			rel := filepath.Join(filepath.FromSlash(dir), name)
			contents, err := source.ReadFile(rel)
			if name == "go.sum" && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return fmt.Errorf("read fixture manifest %s: %w", rel, err)
			}
			if name == "go.mod" {
				if err := checkFixtureReplacementPaths(dir, rel, contents); err != nil {
					return err
				}
			}
			if err := os.WriteFile(filepath.Join(stagedModule, name), contents, 0o600); err != nil {
				return fmt.Errorf("stage fixture manifest %s: %w", rel, err)
			}
		}
	}
	if len(fullGraphs) != 0 {
		if err := runGoMod(stage, "", "mod", "download"); err != nil {
			return fmt.Errorf("download root module: %w", err)
		}
	}
	for _, dir := range fullGraphs {
		if err := runGoMod(filepath.Join(stage, filepath.FromSlash(dir)), "", "mod", "download", "all"); err != nil {
			return fmt.Errorf("download complete fixture graph %s: %w", dir, err)
		}
	}
	for _, dir := range declared {
		if err := runGoMod(filepath.Join(stage, filepath.FromSlash(dir)), "", "mod", "download"); err != nil {
			return fmt.Errorf("download declared fixture %s: %w", dir, err)
		}
	}
	return nil
}

// PrimeProfiles returns the synthetic module definitions covering every
// pinned test module version and package import closure used across the suite.
func PrimeProfiles() ([]PrimeProfile, error) {
	goaVer, err := highbayVersion("goa.design/goa/v3")
	if err != nil {
		return nil, err
	}
	goaAIVer, err := highbayVersion("goa.design/goa-ai")
	if err != nil {
		return nil, err
	}
	modelVer, err := highbayVersion("goa.design/model")
	if err != nil {
		return nil, err
	}
	storyVer, err := highbayVersion("github.com/goadesign/highbay/story")
	if err != nil {
		return nil, err
	}
	modelPlugin, err := ModelPluginFixture()
	if err != nil {
		return nil, err
	}
	// Resolve checksums into the primer's cache using the fixture's actual
	// requirements and sources. The binding test uses the committed sums.
	delete(modelPlugin, "go.sum")

	profiles := []PrimeProfile{
		{
			Name:  "legacy-model-plugin",
			Files: modelPlugin,
		},
		{
			Name: "current-core-and-starter",
			Files: map[string]string{
				"go.mod": "module example.com/design\n\ngo 1.24\n\nrequire (\n" +
					"\tgithub.com/goadesign/highbay/story " + storyVer + "\n" +
					"\tgoa.design/goa/v3 " + goaVer + "\n" +
					"\tgoa.design/goa-ai " + goaAIVer + "\n" +
					"\tgoa.design/model " + modelVer + "\n" +
					"\tgithub.com/kr/text " + KRTextVersion + "\n)\n",
				"design/design.go": blankImports(
					"github.com/goadesign/highbay/story/dsl",
					"github.com/goadesign/highbay/story/expr",
					"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp",
					"go.opentelemetry.io/otel/codes",
					"go.opentelemetry.io/otel/trace",
					"goa.design/goa-ai/codegen/agent",
					"goa.design/goa-ai/codegen/ir",
					"goa.design/goa-ai/codegen/jsonschema",
					"goa.design/goa-ai/codegen/mcp",
					"goa.design/goa-ai/dsl",
					"goa.design/goa-ai/eval",
					"goa.design/goa-ai/eval/codegen",
					"goa.design/goa-ai/eval/dsl",
					"goa.design/goa-ai/eval/expr",
					"goa.design/goa-ai/expr/agent",
					"goa.design/goa-ai/expr/mcp",
					"goa.design/goa-ai/features/model/anthropic",
					"goa.design/goa-ai/features/model/gateway",
					"goa.design/goa-ai/features/model/openai",
					"goa.design/goa-ai/runtime/agent/model",
					"goa.design/goa-ai/runtime/agent/planner",
					"goa.design/goa-ai/runtime/agent/prompt",
					"goa.design/goa-ai/runtime/agent/runtime",
					"goa.design/goa-ai/runtime/agent/storage/inmem",
					"goa.design/goa-ai/runtime/agent/tools",
					"goa.design/goa/v3/codegen",
					"goa.design/goa/v3/codegen/generator",
					"goa.design/goa/v3/dsl",
					"goa.design/goa/v3/eval",
					"goa.design/goa/v3/expr",
					"goa.design/goa/v3/grpc",
					"goa.design/goa/v3/grpc/pb",
					"goa.design/goa/v3/http",
					"goa.design/goa/v3/security",
					"goa.design/model/dsl",
					"goa.design/model/expr",
					"goa.design/model/mdl",
					"google.golang.org/grpc",
					"google.golang.org/grpc/credentials/insecure",
				),
			},
		},
		{
			// The starter pins the published runtime before generating either
			// module. The service and evaluator each use part of this closure.
			Name: "published-studio-starter",
			Files: map[string]string{
				"go.mod": "module example.com/shop\n\ngo 1.24\n\nrequire (\n" +
					"\tgithub.com/goadesign/highbay " + StudioHighbayVersion + "\n" +
					"\tgithub.com/goadesign/highbay/story " + storyVer + "\n" +
					"\tgoa.design/goa/v3 " + goaVer + "\n" +
					"\tgoa.design/goa-ai " + goaAIVer + "\n" +
					"\tgoa.design/model " + modelVer + "\n" +
					"\tgithub.com/kr/text " + KRTextVersion + "\n)\n",
				"design/design.go": blankImports(
					"github.com/goadesign/highbay/story/dsl",
					"github.com/goadesign/highbay/verify/candidate",
					"github.com/goadesign/highbay/verify/service",
					"github.com/goadesign/highbay/verify/suite",
					"github.com/goadesign/highbay/verify/targetprompt",
					"go.temporal.io/sdk/client",
					"goa.design/clue/clue",
					"goa.design/clue/health",
					"goa.design/goa-ai/dsl",
					"goa.design/goa-ai/eval",
					"goa.design/goa-ai/eval/dsl",
					"goa.design/goa-ai/features/model/anthropic",
					"goa.design/goa-ai/features/model/gateway",
					"goa.design/goa-ai/features/model/openai",
					"goa.design/goa-ai/runtime/agent/engine/temporal",
					"goa.design/goa-ai/runtime/agent/runtime",
					"goa.design/goa-ai/runtime/agent/storage/inmem",
					"goa.design/goa/v3/dsl",
					"goa.design/model/dsl",
					"goa.design/pulse/pool",
					"goa.design/pulse/streaming",
				),
			},
			ExtraCommands: [][]string{
				{"get", "github.com/goadesign/highbay@" + StudioHighbayVersion},
				{"mod", "tidy"},
			},
		},
		{
			Name: "published-highbay-suite",
			Files: map[string]string{
				"go.mod": "module example.com/shop/eval\n\ngo 1.24\n\nrequire (\n" +
					"\tgithub.com/goadesign/highbay " + PublishedHighbayVersion + "\n" +
					"\tgithub.com/goadesign/highbay/story " + storyVer + "\n" +
					"\tgoa.design/goa/v3 " + goaVer + "\n" +
					"\tgoa.design/goa-ai " + goaAIVer + "\n" +
					"\tgoa.design/model " + modelVer + "\n" +
					"\tgithub.com/kr/text " + KRTextVersion + "\n)\n",
				"design/design.go": blankImports(
					"github.com/goadesign/highbay/story/dsl",
					"github.com/goadesign/highbay/verify/candidate",
					"github.com/goadesign/highbay/verify/suite",
					"goa.design/goa-ai/codegen/agent",
					"goa.design/goa-ai/codegen/jsonschema",
					"goa.design/goa-ai/codegen/mcp",
					"goa.design/goa-ai/dsl",
					"goa.design/goa-ai/eval",
					"goa.design/goa-ai/eval/codegen",
					"goa.design/goa-ai/eval/dsl",
					"goa.design/goa-ai/eval/expr",
					"goa.design/goa-ai/expr/agent",
					"goa.design/goa-ai/expr/mcp",
					"goa.design/goa-ai/features/model/anthropic",
					"goa.design/goa-ai/features/model/gateway",
					"goa.design/goa-ai/features/model/openai",
					"goa.design/goa-ai/runtime/agent/model",
					"goa.design/goa-ai/runtime/agent/tools",
					"goa.design/goa/v3/codegen",
					"goa.design/goa/v3/codegen/generator",
					"goa.design/goa/v3/dsl",
					"goa.design/goa/v3/eval",
					"goa.design/goa/v3/expr",
					"goa.design/goa/v3/http",
					"goa.design/model/dsl",
					"google.golang.org/grpc",
				),
			},
			ExtraCommands: [][]string{
				{"get", "github.com/goadesign/highbay@" + PublishedHighbayVersion},
				{"mod", "tidy"},
			},
		},
	}

	// A design that does not require goa-ai is evaluated with the evaluator's
	// generator packages at MinimumGoaAIVersion, the oldest goa-ai Highbay
	// supports, and the design's own goa: prime that closure for each goa
	// version such a design selects.
	harnessFiles := map[string]string{
		"design/design.go": blankImports(
			"goa.design/goa-ai/codegen/agent",
			"goa.design/goa-ai/codegen/jsonschema",
			"goa.design/goa-ai/codegen/mcp",
			"goa.design/goa-ai/eval/codegen",
			"goa.design/goa-ai/eval/expr",
			"goa.design/goa-ai/expr/agent",
			"goa.design/goa-ai/expr/mcp",
			"goa.design/goa/v3/codegen",
			"goa.design/goa/v3/codegen/generator",
			"goa.design/goa/v3/dsl",
			"goa.design/goa/v3/eval",
			"goa.design/goa/v3/expr",
		),
	}
	for _, historicalGoa := range []struct {
		label      string
		version    string
		withGoaCmd bool
	}{
		{label: "complete-sources-goa", version: CompleteSourcesGoaVersion, withGoaCmd: true},
		{label: "minimum-goa-ai-goa", version: MinimumGoaAIGoaVersion},
	} {
		var extra [][]string
		if historicalGoa.withGoaCmd {
			extra = [][]string{{"list", "-deps", "goa.design/goa/v3/cmd/goa"}}
		}
		profiles = append(profiles,
			PrimeProfile{
				Name: "snapshot-" + historicalGoa.label,
				Files: map[string]string{
					"go.mod":           moduleGoMod("example.com/design", historicalGoa.version, MinimumGoaAIVersion, modelVer, harnessFiles),
					"design/design.go": harnessFiles["design/design.go"],
				},
				ExtraCommands: extra,
			},
			PrimeProfile{
				Name: "story-and-goa-" + historicalGoa.label,
				Files: map[string]string{
					"go.mod": "module example.com/story-design\n\ngo 1.24\n\nrequire (\n" +
						"\tgithub.com/goadesign/highbay/story " + storyVer + "\n" +
						"\tgoa.design/goa/v3 " + historicalGoa.version + "\n)\n",
					"design/design.go": blankImports(
						"github.com/goadesign/highbay/story/dsl",
						"github.com/goadesign/highbay/story/expr",
						"goa.design/goa/v3/codegen",
						"goa.design/goa/v3/dsl",
						"goa.design/goa/v3/eval",
						"goa.design/goa/v3/expr",
						"goa.design/goa/v3/grpc",
						"goa.design/goa/v3/grpc/pb",
						"goa.design/goa/v3/http",
					),
				},
			},
		)
	}

	profiles = append(profiles,
		PrimeProfile{
			Name: "snapshot-current-goa",
			Files: map[string]string{
				"go.mod":           moduleGoMod("example.com/design", goaVer, MinimumGoaAIVersion, modelVer, harnessFiles),
				"design/design.go": harnessFiles["design/design.go"],
			},
		},
		PrimeProfile{
			Name: "starter-pre-complete-sources-goa",
			Files: map[string]string{
				"go.mod": "module example.com/design\n\ngo 1.24\n\nrequire goa.design/goa/v3 " +
					StarterPreCompleteSourcesGoaVersion + "\n",
				"design/design.go": blankImports("goa.design/goa/v3/dsl"),
			},
		},
		PrimeProfile{
			Name: "dependency-repair-fixtures",
			Files: map[string]string{
				"go.mod": "module example.com/deps\n\ngo 1.24\n\nrequire (\n" +
					"\trsc.io/binaryregexp " + BinaryRegexpVersion + "\n" +
					"\trsc.io/qr " + QRVersion + "\n)\n",
				"design/design.go": blankImports(
					"rsc.io/binaryregexp",
					"rsc.io/qr",
				),
			},
		},
	)
	return profiles, nil
}

// blankImports returns a Go source file in package design that blank-imports
// each package in pkgs.
func blankImports(pkgs ...string) string {
	var b strings.Builder
	b.WriteString("package design\n\nimport (\n")
	for _, pkg := range pkgs {
		b.WriteString("\t_ \"")
		b.WriteString(pkg)
		b.WriteString("\"\n")
	}
	b.WriteString(")\n")
	return b.String()
}

// resolvePrimeToolchain reads the active toolchain's GOROOT, GOMODCACHE, and
// GOCACHE and resolves them to physical paths matching verify/candidate.Build.
func resolvePrimeToolchain(tmpRoot string) (primeToolchain, error) {
	gorootRaw, err := goEnvValue("GOROOT")
	if err != nil {
		return primeToolchain{}, err
	}
	modCacheRaw, err := goEnvValue("GOMODCACHE")
	if err != nil {
		return primeToolchain{}, err
	}
	buildCacheRaw, err := goEnvValue("GOCACHE")
	if err != nil {
		return primeToolchain{}, err
	}
	goroot, err := abspath.Eval(gorootRaw)
	if err != nil {
		return primeToolchain{}, fmt.Errorf("resolve GOROOT: %w", err)
	}
	modCache, err := abspath.Eval(modCacheRaw)
	if err != nil {
		return primeToolchain{}, fmt.Errorf("resolve GOMODCACHE: %w", err)
	}
	workDir := filepath.Join(tmpRoot, "work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		return primeToolchain{}, fmt.Errorf("create primer work dir: %w", err)
	}
	workDir, err = abspath.Eval(workDir)
	if err != nil {
		return primeToolchain{}, fmt.Errorf("resolve primer work dir: %w", err)
	}
	var buildCache string
	if buildCacheRaw != "" && buildCacheRaw != "off" {
		resolvedCache, err := abspath.EvalMissing(buildCacheRaw)
		if err != nil {
			return primeToolchain{}, fmt.Errorf("resolve GOCACHE: %w", err)
		}
		if err := os.MkdirAll(resolvedCache, 0o700); err != nil {
			return primeToolchain{}, fmt.Errorf("create GOCACHE: %w", err)
		}
		buildCache, err = abspath.Eval(resolvedCache)
		if err != nil {
			return primeToolchain{}, fmt.Errorf("resolve GOCACHE: %w", err)
		}
	}
	return primeToolchain{
		goroot:     goroot,
		modCache:   modCache,
		buildCache: buildCache,
		workDir:    workDir,
	}, nil
}

// goEnvValue queries one Go environment setting with GOTOOLCHAIN=local and GOWORK=off.
func goEnvValue(name string) (string, error) {
	cmd := exec.Command("go", "env", name)
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("go env %s: %w\n%s", name, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// checkFixtureReplacementPaths keeps Go's manifest reads inside the mirror,
// including for a child fixture that legitimately replaces its parent with "..".
func checkFixtureReplacementPaths(dir, manifest string, contents []byte) error {
	mod, err := modfile.Parse(manifest, contents, nil)
	if err != nil {
		return err
	}
	for _, replacement := range mod.Replace {
		if replacement.New.Version != "" {
			continue
		}
		name := replacement.New.Path
		if filepath.IsAbs(name) || strings.ContainsAny(name, `\:`) ||
			!filepath.IsLocal(filepath.Join(dir, name)) {
			return fmt.Errorf("%s replaces %s with %q outside the fixture mirror",
				manifest, replacement.Old.Path, name)
		}
	}
	return nil
}

// runGoMod runs a go command in dir with GOWORK=off, GOTOOLCHAIN=local, and
// the given GOFLAGS value.
func runGoMod(dir, goflags string, args ...string) error {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS="+goflags, "GOTOOLCHAIN=local")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	return nil
}

// buildCandidateClosure compiles every package in dir into tc.buildCache with
// the exact environment and -trimpath/-buildvcs=false flags used by
// verify/candidate.Build and BuildModule.
func (tc primeToolchain) buildCandidateClosure(dir string) error {
	moduleDir, err := abspath.Eval(dir)
	if err != nil {
		return fmt.Errorf("resolve module dir: %w", err)
	}
	cmd := exec.Command(filepath.Join(tc.goroot, "bin", "go"), "build", "-trimpath", "-buildvcs=false", "./...")
	cmd.Dir = moduleDir
	cmd.Env = []string{
		"PATH=" + filepath.Join(tc.goroot, "bin") + ":/usr/bin:/bin",
		"TMPDIR=" + tc.workDir,
		"GOROOT=" + tc.goroot,
		"GOCACHE=" + tc.buildCache,
		"GOMODCACHE=" + tc.modCache,
		"GOTOOLCHAIN=local",
		"GOWORK=off",
		"GOFLAGS=-mod=readonly",
		"GOPROXY=off",
		"GONOSUMDB=*",
		"CGO_ENABLED=0",
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build -trimpath -buildvcs=false ./...: %w\n%s", err, out)
	}
	return nil
}
