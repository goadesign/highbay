package designeval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/goadesign/highbay/internal/gitenv"
	"github.com/goadesign/highbay/internal/gomod"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/goadesign/highbay/verify/candidate"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

type (
	// goCommand runs the go command of one toolchain: the toolchain the
	// build compiles with, so resolving a design's modules and
	// compiling it agree on the Go version. A design whose go.mod needs a
	// newer Go than that toolchain fails explicitly instead of switching.
	goCommand struct {
		// bin is the toolchain's go binary.
		bin string
		// modCache identifies which Go error locations belong to archives.
		modCache string
	}

	// harnessTarget identifies the validated module inside compiler-owned
	// scratch. Suites compile from eval beside the staged system contract.
	harnessTarget struct {
		// designDir names the staged package the harness imports.
		designDir string
		// module is the parsed manifest of the compiled module.
		module *modfile.File
		// moduleDir is the module directory relative to the compiler build directory.
		moduleDir string
		// suiteParent is the staged system module a suite compiles beside.
		suiteParent string
		// suiteParentEntry is the Goa package selected in the staged system module.
		suiteParentEntry string
		// contractPatterns select the authored Go packages for the system dependency graph.
		contractPatterns []string
		// agreedDeps records the design dependencies bound to the saved system contract.
		agreedDeps map[string]string
		// packageStage owns the repository inputs selected for the target.
		packageStage *projectPackageStage
	}

	// designLoad records the code selected by Go and the authored diagram
	// packages a legacy Model plugin may load by name.
	designLoad struct {
		modules map[string]bool
		// projectPackages binds the staged main-module packages the Go loader selected.
		projectPackages map[string]string
		diagram         []string
		modelPlugin     bool
	}

	// preparedHarness tells the runner which Go setup the compiled program needs.
	preparedHarness struct {
		goa         listedModule
		designDeps  map[string]string
		modelPlugin bool
	}

	// listedModule is one module from Go's module listing.
	listedModule struct {
		// Path is the module path.
		Path string
		// Dir is the resolved directory of a local replacement.
		Dir string
		// Version is the selected version; empty for the main module.
		Version string
		// Sum is the h1 checksum of the loaded module archive.
		Sum string
		// Main marks the main module.
		Main bool
		// Replace is the module's replacement, if any.
		Replace *listedModule
	}
)

const (
	// harnessModulePath is the evaluator program's module path.
	harnessModulePath = "highbay.local/designeval"
	// harnessGoaModule and harnessGoaAIModule are the generator modules the
	// harness always imports. Their versions come from the target when it
	// requires them; otherwise from the evaluator's own go.mod.
	harnessGoaModule, harnessGoaAIModule = "goa.design/goa/v3", "goa.design/goa-ai"
	// harnessModelModule is the C4 architecture DSL module. Highbay's go.mod
	// pins the version scaffolded starters use, while the harness imports and
	// requires it only when the target's design packages load it, using the
	// exact version the target selects so goa.design/model's own transitive
	// dependencies never alter targets that do not import it.
	harnessModelModule = "goa.design/model"
	// The legacy Model plugin registers a generator that invokes Go again.
	harnessModelPlugin = "goa.design/plugins/v3/model"
	// harnessStoryModule is the portable Story DSL module. The harness imports
	// and requires it only when the target's design packages load it, using
	// the exact version the target selects.
	harnessStoryModule = "github.com/goadesign/highbay/story"
)

// ModuleCommandStop gives a Go module command and any Git children time to
// release their fetch locks before a forced stop. The design evaluator and
// test writer send it to the command's process group on cancellation.
const ModuleCommandStop = syscall.SIGTERM

// prepareHarnessModule makes buildDir a module that builds the evaluator
// program against the target module staged in buildDir/target, using exactly
// the dependency versions the target selects.
//
// With the operator's Go settings, and without running target code, it:
//  1. checks the target is a complete module: its design packages load with
//     -mod=readonly, so a go.mod or go.sum that is missing a dependency or a
//     checksum fails here instead of being filled in, and records which
//     modules provide the code the design loads;
//  2. stages the harness program files for that loaded module set and writes
//     the harness go.mod requiring the target (replaced by the staged copy),
//     the generator modules, each at the target's required version or, when
//     the target does not require it, the evaluator's goa or the oldest
//     supported goa-ai (minimumGoaAIVersion), and the portable Story
//     module at the target's selected version when the design loads it, then
//     resolves it, which may write only the harness's own go.mod and go.sum;
//  3. requires each of those modules, and each generator module (goa,
//     goa-ai, model) the target requires, to keep exactly the target's version
//     in the harness build: an evaluator that would upgrade one, such as an
//     older target goa, is an error naming the module, never a silent
//     evaluation of a different contract.
//
// Modules are downloaded through the operator's Go proxy settings. evalMod is
// the evaluator's own go.mod, which supplies the goa version a target that
// does not require goa is built with. For Studio it returns the actual loaded
// design dependency identities and checksums separately from the harness-only
// dependencies, alongside the Goa module selected by the harness.
func prepareHarnessModule(
	ctx context.Context, gocmd goCommand, buildDir, logDir string,
	input harnessTarget, evalMod *modfile.File, program harnessProgram, requireSystemMatrix bool,
) (preparedHarness, error) {
	target := input.module
	targetDir := filepath.Join(buildDir, input.moduleDir)
	designModule := target.Module.Mod.Path
	designImport := path.Join(designModule, input.designDir)
	diagramModule := designModule
	diagramPattern := "./diagram/..."
	if input.suiteParent != "" {
		diagramModule = input.suiteParent
		diagramPattern = input.suiteParent + "/diagram/..."
	}
	patterns := []string{designPackagePattern(input.designDir)}
	if input.suiteParent == "" && requireSystemMatrix && len(input.contractPatterns) > 0 {
		patterns = input.contractPatterns
	}
	loaded, err := gocmd.loadDesign(ctx, targetDir, filepath.Join(logDir, "target-load.log"),
		designImport, diagramModule, input.packageStage, patterns...)
	if err != nil {
		return preparedHarness{}, fmt.Errorf("target module is incomplete or unresolvable: %w", err)
	}
	targetSumPath := filepath.Join(targetDir, "go.sum")
	targetSum, err := os.ReadFile(targetSumPath)
	if err != nil {
		return preparedHarness{}, fmt.Errorf("read staged go.sum: %w", err)
	}
	if input.suiteParent != "" {
		// The suite's own imports have loaded with its original go.sum. The
		// remaining parent packages may use archives go mod tidy omits from
		// eval/go.sum because eval does not import them. Fill those entries
		// from the agreed parent in compiler-owned scratch before the check.
		agreedSum, err := os.ReadFile(filepath.Join(buildDir, "target", "go.sum"))
		if err != nil {
			return preparedHarness{}, fmt.Errorf("read agreed go.sum: %w", err)
		}
		targetSum = suiteDependencyChecksums(targetSum, agreedSum)
		if err := os.WriteFile(targetSumPath, targetSum, 0o600); err != nil {
			return preparedHarness{}, fmt.Errorf("stage agreed checksums for eval: %w", err)
		}
	}
	if loaded.modelPlugin && slices.Contains(input.contractPatterns, diagramPattern) &&
		!slices.Contains(patterns, diagramPattern) {
		// A Model call names the diagram package without importing it.
		// Resolve those packages with the same toolchain and module graph.
		loaded, err = gocmd.loadDesign(ctx, targetDir, filepath.Join(logDir, "target-model.log"),
			designImport, diagramModule, input.packageStage, append(patterns, diagramPattern)...)
		if err != nil {
			return preparedHarness{}, fmt.Errorf("load the authored Model packages: %w", err)
		}
	}
	files, err := program(loaded)
	if err != nil {
		return preparedHarness{}, err
	}
	for name, src := range files {
		src = strings.ReplaceAll(src, "{{DESIGN_IMPORT}}", strconv.Quote(designImport))
		src = strings.ReplaceAll(src, "{{GEN_IMPORT}}", strconv.Quote(target.Module.Mod.Path+"/gen"))
		if err := os.WriteFile(filepath.Join(buildDir, name), []byte(src), 0o600); err != nil {
			return preparedHarness{}, fmt.Errorf("write evaluator %s: %w", name, err)
		}
	}
	// Resolve only module metadata the package loads and generator checks use.
	// The suite may not import every package in its agreed system design.
	targetPaths := slices.Collect(maps.Keys(loaded.modules))
	var suiteDesign designLoad
	if input.suiteParent != "" {
		suiteDesign, err = gocmd.loadDesign(ctx, targetDir, filepath.Join(logDir, "suite-design-deps.log"),
			path.Join(input.suiteParent, input.suiteParentEntry), input.suiteParent, input.packageStage, input.contractPatterns...)
		if err != nil {
			return preparedHarness{}, fmt.Errorf("load the agreed system design from eval: %w", err)
		}
		delete(suiteDesign.modules, input.suiteParent)
		targetPaths = slices.AppendSeq(targetPaths, maps.Keys(suiteDesign.modules))
	} else if requireSystemMatrix {
		targetPaths = append(targetPaths, declaredModuleFloorPaths(target)...)
	}
	var declaredCore []string
	for _, core := range []string{harnessGoaModule, harnessGoaAIModule} {
		if _, ok := requiredVersion(target, core); ok {
			declaredCore = append(declaredCore, core)
		}
	}
	targetPaths = append(targetPaths, declaredCore...)
	targetModules, err := gocmd.listModulePaths(ctx, targetDir, filepath.Join(logDir, "target-modules.log"),
		designModule, targetPaths...)
	if err != nil {
		return preparedHarness{}, fmt.Errorf("list target modules: %w", err)
	}
	if requireSystemMatrix && input.suiteParent == "" {
		if err := checkSystemModuleFloors(evalMod, target, targetModules); err != nil {
			return preparedHarness{}, err
		}
	}

	var designDeps map[string]string
	if input.suiteParent != "" {
		designDeps, err = verifySuiteDependencies(suiteDesign, input, targetModules)
		if err != nil {
			return preparedHarness{}, err
		}
		if loaded.modelPlugin {
			// The plugin builds the diagram from the test module, which does not
			// import it.
			if err := requireDesignModules(target, targetDir, suiteDesign.modules, targetModules); err != nil {
				return preparedHarness{}, err
			}
		}
		// The two module files locate the same staged parent via different
		// relative paths. Its external dependencies are still version-checked.
		delete(loaded.modules, input.suiteParent)
	} else if requireSystemMatrix {
		designDeps, err = designDependencyDigests(loaded, targetModules, input.packageStage.replacementDigests())
		if err != nil {
			return preparedHarness{}, err
		}
	}
	for _, core := range declaredCore {
		loaded.modules[core] = true
	}

	harness := &modfile.File{}
	targetPath := target.Module.Mod.Path
	major, err := gomod.LocalModuleMajor(targetPath)
	if err != nil {
		return preparedHarness{}, err
	}
	targetVersion := module.ZeroPseudoVersion(major)
	for _, step := range []func() error{
		func() error { return harness.AddModuleStmt(harnessModulePath) },
		func() error { return harness.AddGoStmt(evalMod.Go.Version) },
		func() error { return harness.AddRequire(targetPath, targetVersion) },
		func() error { return harness.AddReplace(targetPath, "", "./"+filepath.ToSlash(input.moduleDir), "") },
	} {
		if err := step(); err != nil {
			return preparedHarness{}, fmt.Errorf("write harness go.mod: %w", err)
		}
	}
	for _, core := range []string{harnessGoaModule, harnessGoaAIModule} {
		// The target's own requirement wins, so evaluating a module never
		// changes the versions it builds with. A target that does not require
		// goa-ai is built with the oldest goa-ai Highbay supports: a newer
		// release can require a newer goa than the target selects. Only goa
		// falls back to the evaluator's own version. sameVersions still
		// rejects a graph in which the evaluator's code raises any of them.
		version, ok := requiredVersion(target, core)
		switch {
		case ok:
		case core == harnessGoaAIModule:
			version = minimumGoaAIVersion
		default:
			version, ok = requiredVersion(evalMod, core)
			if !ok {
				return preparedHarness{}, fmt.Errorf("evaluator go.mod does not require %s", core)
			}
		}
		if err := harness.AddRequire(core, version); err != nil {
			return preparedHarness{}, fmt.Errorf("write harness go.mod: %w", err)
		}
	}
	for _, optional := range []string{harnessModelModule, harnessStoryModule} {
		if !loaded.modules[optional] {
			continue
		}
		selected, ok := targetModules[optional]
		if !ok || (!selected.Main && selected.Version == "") {
			return preparedHarness{}, fmt.Errorf("target module loads %s without a selected version", optional)
		}
		if !selected.Main {
			if err := harness.AddRequire(optional, selected.Version); err != nil {
				return preparedHarness{}, fmt.Errorf("write harness go.mod: %w", err)
			}
		}
	}
	for _, r := range target.Replace {
		// Filesystem replacements are relative to the staged target, including
		// the suite's parent. Versioned replacements name module paths.
		newPath := r.New.Path
		if r.New.Version == "" {
			newPath = "./" + path.Join(filepath.ToSlash(input.moduleDir), newPath)
		}
		if err := harness.AddReplace(r.Old.Path, r.Old.Version, newPath, r.New.Version); err != nil {
			return preparedHarness{}, fmt.Errorf("write harness go.mod: %w", err)
		}
	}
	formatted, err := harness.Format()
	if err != nil {
		return preparedHarness{}, fmt.Errorf("format harness go.mod: %w", err)
	}
	if err := os.WriteFile(filepath.Join(buildDir, "go.mod"), formatted, 0o600); err != nil {
		return preparedHarness{}, fmt.Errorf("write harness go.mod: %w", err)
	}
	if err := os.WriteFile(filepath.Join(buildDir, "go.sum"), targetSum, 0o600); err != nil {
		return preparedHarness{}, fmt.Errorf("write harness go.sum: %w", err)
	}
	if err := gocmd.run(ctx, buildDir, filepath.Join(logDir, "harness-load.log"), "list", "-mod=mod", "-deps", "."); err != nil {
		return preparedHarness{}, fmt.Errorf("resolve evaluator dependencies: %w", err)
	}
	// The harness always needs the two core generators, even when the target
	// doesn't declare or load them. Model and Story enter by the loaded set.
	harnessPaths := slices.AppendSeq([]string{harnessGoaAIModule}, maps.Keys(loaded.modules))
	harnessModules, err := gocmd.listModulePaths(ctx, buildDir, filepath.Join(logDir, "harness-modules.log"),
		harnessGoaModule, harnessPaths...)
	if err != nil {
		return preparedHarness{}, fmt.Errorf("list evaluator modules: %w", err)
	}
	if err := sameVersions(loaded.modules, targetModules, harnessModules); err != nil {
		return preparedHarness{}, err
	}
	if requireSystemMatrix {
		if err := CheckSystemModuleCompatibility(ctx, gocmd, buildDir, logDir, evalMod, harness, harnessModules); err != nil {
			return preparedHarness{}, err
		}
	}
	return preparedHarness{
		goa:         harnessModules[harnessGoaModule],
		designDeps:  designDeps,
		modelPlugin: loaded.modelPlugin,
	}, nil
}

// requireDesignModules lists every module the agreed design loads in the
// staged go.mod of its test module, at the version selected already names. The
// Goa Model plugin runs a read-only Go build of the diagram there. It changes
// only the compiler's copy: the saved eval/go.mod keeps what its own packages
// import, and follows the project for the rest.
func requireDesignModules(
	suite *modfile.File, suiteDir string, design map[string]bool, selected map[string]listedModule,
) error {
	staged, err := modfile.Parse("go.mod", modfile.Format(suite.Syntax), nil)
	if err != nil {
		return fmt.Errorf("read the staged eval/go.mod: %w", err)
	}
	for _, name := range slices.Sorted(maps.Keys(design)) {
		if _, ok := requiredVersion(staged, name); ok {
			continue
		}
		if err := staged.AddRequire(name, selected[name].Version); err != nil {
			return fmt.Errorf("list %s in the staged eval/go.mod: %w", name, err)
		}
	}
	manifest, err := staged.Format()
	if err != nil {
		return fmt.Errorf("format the staged eval/go.mod: %w", err)
	}
	if err := os.WriteFile(filepath.Join(suiteDir, "go.mod"), manifest, 0o600); err != nil {
		return fmt.Errorf("write the staged eval/go.mod: %w", err)
	}
	return nil
}

// designPackagePattern selects the entry package. Conventional designs also
// load their authored subpackages, as they did before entry selection.
func designPackagePattern(designDir string) string {
	if designDir == repoclass.StandardDesignDir {
		return "./" + designDir + "/..."
	}
	if designDir == "." {
		return "."
	}
	return "./" + designDir
}

// loadDesign returns the modules that provide a package the target's
// design packages load, directly or transitively. Loading uses -mod=readonly,
// so a go.mod or go.sum missing a dependency or a checksum is an error. It
// parses source and resolves imports but compiles and runs nothing.
func (g goCommand) loadDesign(
	ctx context.Context, targetDir, logPath, designImport, diagramModule string,
	packageStage *projectPackageStage, patterns ...string,
) (designLoad, error) {
	out := logPath + ".txt"
	// Only the root design's transitive imports can register the validator.
	// The other authored packages still contribute to the dependency graph.
	const template = "{{if .Module}}{{.Module.Path}} {{.ImportPath}} {{.Name}}" +
		"{{if eq .ImportPath %q}}{{range .Deps}}{{if eq . %q}} model{{end}}{{end}}{{end}}{{end}}"
	row := fmt.Sprintf(template, designImport, harnessModelPlugin)
	args := []string{"list", "-mod=readonly", "-deps", "-f", row}
	if err := g.runTo(ctx, targetDir, logPath, out, append(args, patterns...)...); err != nil {
		if ctx.Err() == nil && packageStage != nil {
			err = errors.Join(err, packageStage.archiveImportDiagnostic(g.modCache, targetDir, tail(logPath)))
		}
		return designLoad{}, err
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		return designLoad{}, err
	}
	loaded := designLoad{modules: map[string]bool{}, projectPackages: map[string]string{}}
	for line := range strings.SplitSeq(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		module, pkg, name := fields[0], fields[1], fields[2]
		loaded.modules[module] = true
		if packageStage != nil && module == packageStage.module {
			dir, inProject := moduleSubdir(pkg, module)
			if files, staged := packageStage.mainPackages[dir]; inProject && staged {
				loaded.projectPackages["./"+dir] = SnapshotDigest(files)
			}
		}
		if len(fields) == 4 {
			loaded.modelPlugin = true
		}
		diagram := diagramModule + "/diagram"
		if module == diagramModule && name != "main" &&
			(pkg == diagram || strings.HasPrefix(pkg, diagram+"/")) &&
			!strings.Contains(pkg+"/", "/internal/") {
			loaded.diagram = append(loaded.diagram, pkg)
		}
	}
	slices.Sort(loaded.diagram)
	return loaded, nil
}

// sameVersions requires every module in loaded, other than the target
// itself, to have the version and replacement the target selects in the
// harness build too. Modules only the evaluator program uses may differ: they
// provide none of the code the design runs.
func sameVersions(loaded map[string]bool, target, harness map[string]listedModule) error {
	var changed []string
	for p := range loaded {
		want, ok := target[p]
		if !ok {
			changed = append(changed, fmt.Sprintf("loaded module %s is missing from the target's selection", p))
			continue
		}
		if want.Main {
			continue
		}
		got, ok := harness[p]
		if !ok {
			changed = append(changed, fmt.Sprintf("%s %s is not in the evaluator build", p, want.Version))
			continue
		}
		if got.Version != want.Version || !sameReplacement(got, want) {
			changed = append(changed, fmt.Sprintf("%s: target selects %s, evaluator build selects %s",
				p, describe(want), describe(got)))
		}
	}
	if len(changed) > 0 {
		return fmt.Errorf("evaluating this design would change its dependency versions, so the result would not "+
			"describe the target's contract: %s", strings.Join(slices.Sorted(slices.Values(changed)), "; "))
	}
	return nil
}

// sameReplacement compares paths written relative to different staged modules
// by the directory Go resolves. Archive replacements use module and version.
func sameReplacement(a, b listedModule) bool {
	if a.Replace != nil && b.Replace != nil && a.Replace.Version == "" && b.Replace.Version == "" {
		return a.Replace.Dir != "" && a.Replace.Dir == b.Replace.Dir
	}
	return replacement(a) == replacement(b)
}

// listModulePaths reads the selected versions for the supplied module paths.
// Each path is queried as a pattern, so Go loads the module graph in
// read-only mode and still rejects missing required module checksums and
// inconsistent version selections. Go reads version information for every
// module a pattern matches. That includes a module nested under a queried
// path, such as example.com/orders/integration under example.com/orders,
// even when no loaded package uses it. When Go cannot fetch that
// information, for example offline, the listing fails. Callers look up
// exact paths.
func (g goCommand) listModulePaths(
	ctx context.Context, dir, logPath, firstPath string, otherPaths ...string,
) (map[string]listedModule, error) {
	paths := append([]string{firstPath}, otherPaths...)
	slices.Sort(paths)
	queries := slices.Compact(paths)
	for i, modulePath := range queries {
		queries[i] = modulePath + "/..."
	}
	return g.listModules(ctx, dir, logPath, queries[0], queries[1:]...)
}

// listModules returns Go's selected modules for the requested paths or
// patterns without allowing changes to the module requirements.
func (g goCommand) listModules(
	ctx context.Context, dir, logPath, query string, additionalQueries ...string,
) (map[string]listedModule, error) {
	out := logPath + ".json"
	args := append([]string{"list", "-mod=readonly", "-m", "-json", "--", query}, additionalQueries...)
	if err := g.runTo(ctx, dir, logPath, out, args...); err != nil {
		return nil, err
	}
	f, err := os.Open(out)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	mods := map[string]listedModule{}
	dec := json.NewDecoder(f)
	for {
		var m listedModule
		if err := dec.Decode(&m); errors.Is(err, io.EOF) {
			return mods, nil
		} else if err != nil {
			return nil, fmt.Errorf("decode go list output: %w", err)
		}
		mods[m.Path] = m
	}
}

// run runs one go command in dir with stdout and stderr in logPath.
func (g goCommand) run(ctx context.Context, dir, logPath string, args ...string) error {
	return g.runTo(ctx, dir, logPath, logPath, args...)
}

// runTo runs one go command in dir with stdout in outPath and stderr in
// logPath, in its own process group (runInGroup): a canceled command and the
// git fetches it started stop before runTo returns. The environment is
// replaced (GoEnv): cgo is off, workspaces and toolchain switching are off,
// GOFLAGS is fixed to candidate.CompileGOFLAGS rather than inherited, so no
// caller setting such as -toolexec reaches the command, and only the
// operator's module download settings are passed through.
func (g goCommand) runTo(ctx context.Context, dir, logPath, outPath string, args ...string) error {
	stdout, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer stdout.Close()
	stderr := stdout
	if logPath != outPath {
		if stderr, err = os.Create(logPath); err != nil {
			return err
		}
		defer stderr.Close()
	}
	cmd := exec.CommandContext(ctx, g.bin, args...)
	cmd.Dir = dir
	cmd.Env = GoEnv()
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := runInGroup(cmd, ModuleCommandStop); err != nil {
		return fmt.Errorf("go %s: %w%s", strings.Join(args, " "), err, tail(logPath))
	}
	return nil
}

// GoEnv is the environment of the Go commands Highbay runs on generated
// code outside candidate builds: the design evaluator's module commands
// (go list loads and toolchain queries) and, through testwriter, module
// downloads. Unlike a candidate build's fixed environment it forwards
// the operator's Go settings (GOPATH, GOMODCACHE, GOCACHE, GOPROXY and
// the other download settings) when set, but cgo, workspaces and
// toolchain switching are off, and GOFLAGS is fixed to
// candidate.CompileGOFLAGS instead of inherited: the same compile flags
// candidate builds use, so both select the same build-cache entries. Git keeps
// incoming fetches packed to avoid storing loose objects from an incomplete
// transfer.
func GoEnv() []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"),
		"CGO_ENABLED=0", "GOWORK=off", "GOTOOLCHAIN=local",
		"GOFLAGS=" + candidate.CompileGOFLAGS,
	}
	for _, name := range []string{"GOPATH", "GOMODCACHE", "GOCACHE", "GOPROXY", "GOSUMDB", "GOPRIVATE", "GONOPROXY", "GONOSUMDB"} {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return gitenv.WithPackedFetches(env)
}

// tail returns the end of a log file for an error message.
func tail(logPath string) string {
	b, err := os.ReadFile(logPath)
	if err != nil || len(b) == 0 {
		return ""
	}
	const limit = 4 << 10
	if len(b) > limit {
		b = b[len(b)-limit:]
	}
	return "\n" + strings.TrimSpace(string(b))
}

// withStoryRequirementStep returns err, a failure to load the dependencies of
// the target's design, as a *storyRequirementError when the snapshot shows
// why: a design file imports the Story language while the target's go.mod
// does not require its module, so Go cannot resolve that import. The step it
// carries names the Story version the evaluator's own go.mod (evalMod)
// requires, the language this Highbay is built and tested with. It decides from
// files and target alone, because the module command's output, which holds
// Go's own hint, is withheld from callers. Any other failure is returned
// unchanged, including one whose target already requires the Story module at
// another version: that requirement resolves, and the evaluation uses it.
func withStoryRequirementStep(
	err error, files map[string]string, target, evalMod *modfile.File, designPattern string,
) error {
	if _, ok := requiredVersion(target, harnessStoryModule); ok || !importsStoryLanguage(files, designPattern) {
		return err
	}
	version, ok := requiredVersion(evalMod, harnessStoryModule)
	if !ok {
		return errors.Join(err, fmt.Errorf("evaluator go.mod does not require %s", harnessStoryModule))
	}
	return &storyRequirementError{err: err, version: version}
}

// importsStoryLanguage checks the entry's source packages for imports of the
// Story module. An unparsable file retains its own Go loading diagnostic.
func importsStoryLanguage(files map[string]string, designPattern string) bool {
	fset := token.NewFileSet()
	for name, src := range files {
		if !snapshotGoFile(name) || !matchesPackagePatterns(path.Dir(name), []string{designPattern}) {
			continue
		}
		f, err := parser.ParseFile(fset, name, src, parser.ImportsOnly)
		if err != nil {
			continue
		}
		for _, imp := range f.Imports {
			if p, err := strconv.Unquote(imp.Path.Value); err == nil &&
				(p == harnessStoryModule || strings.HasPrefix(p, harnessStoryModule+"/")) {
				return true
			}
		}
	}
	return false
}

// requiredVersion returns the version mod requires of path.
func requiredVersion(mod *modfile.File, path string) (string, bool) {
	for _, r := range mod.Require {
		if r.Mod.Path == path {
			return r.Mod.Version, true
		}
	}
	return "", false
}

// replacement describes a module's replacement, or "" when it has none.
func replacement(m listedModule) string {
	if m.Replace == nil {
		return ""
	}
	return m.Replace.Path + "@" + m.Replace.Version
}

// describe names a module's selected version and replacement.
func describe(m listedModule) string {
	if r := replacement(m); r != "" {
		return m.Version + " => " + r
	}
	return m.Version
}
