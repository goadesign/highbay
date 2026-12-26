// This file isolates written Studio evaluator suite builds: it rejects Go
// workspace files, stages only root {go.mod, go.sum} and ContractFilesClosure
// from the immutable Studio build base beside the accepted suite module, checks
// that the suite loads the agreed design packages with the base's modules
// before compilation, and builds with GOWORK=off.
package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/gitenv"
	"github.com/goadesign/highbay/internal/gomod"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/goadesign/highbay/verify/candidate"
)

type (
	// studioLoadedPackage decodes one package that
	// `go list -deps -json=ImportPath,Module` prints.
	studioLoadedPackage struct {
		// ImportPath is the package's import path.
		ImportPath string
		// Module provides the package; absent for standard library packages.
		Module *studioListedModule
	}

	// studioDesignLoad is what one build loads for the agreed design packages
	// and their dependencies outside the standard library.
	studioDesignLoad struct {
		// providers maps each loaded package's import path to the path of the
		// module that provides it.
		providers map[string]string
		// modules holds one record per providing module, keyed by module path.
		modules map[string]studioListedModule
	}

	// studioListedModule decodes the module Go reports for a loaded package.
	studioListedModule struct {
		// Path is the module import path.
		Path string
		// Dir is the resolved directory of a local replacement.
		Dir string
		// Version is the resolved module version; empty for the main module.
		Version string
		// Sum is the h1 checksum of the resolved module archive.
		Sum string
		// Main marks the main module.
		Main bool
		// Replace is the module's replacement, when present.
		Replace *studioListedModule
	}
)

// rejectGoWorkFiles refuses any go.work or go.work.sum file between rootDir and
// moduleDir (inclusive) or anywhere inside moduleDir.
func rejectGoWorkFiles(rootDir, moduleDir string) error {
	base, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", rootDir, err)
	}
	cur, err := filepath.EvalSymlinks(moduleDir)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", moduleDir, err)
	}
	for {
		for _, name := range []string{"go.work", "go.work.sum"} {
			if _, statErr := os.Lstat(filepath.Join(cur, name)); statErr == nil {
				rel, relErr := filepath.Rel(base, filepath.Join(cur, name))
				if relErr != nil {
					rel = name
				}
				return fmt.Errorf("forbidden Go workspace file %s", filepath.ToSlash(rel))
			} else if !errors.Is(statErr, fs.ErrNotExist) {
				return statErr
			}
		}
		if cur == base {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return filepath.WalkDir(moduleDir, func(full string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == "go.work" || d.Name() == "go.work.sum" {
			rel, relErr := filepath.Rel(base, full)
			if relErr != nil {
				rel = full
			}
			return fmt.Errorf("forbidden Go workspace file %s", filepath.ToSlash(rel))
		}
		return nil
	})
}

// copyRegularFile copies a regular file from src to dst, creating parent
// directories with 0700 and preserving executable permissions.
func copyRegularFile(src, dst string, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	perm := fs.FileMode(0o600)
	if mode&0o111 != 0 {
		perm = 0o700
	}
	return os.WriteFile(dst, data, perm)
}

// stageContractClosureParent copies only root {go.mod, go.sum} and regular files
// matching the pinned module's contract closure into dstDir. It excludes
// suiteRel and application packages. The returned entry is empty only for a
// base that supplies generated contract files without authored Goa source.
func stageContractClosureParent(
	ctx context.Context, baseModuleDir, dstDir, suiteRel string,
) (_ string, retErr error) {
	root, err := os.OpenRoot(baseModuleDir)
	if err != nil {
		return "", err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	entryDir, err := repoclass.GoaDesignEntryFromSource(ctx, designeval.SourceFromRoot(root))
	if err != nil && !errors.Is(err, repoclass.ErrNoGoaDesignEntry) {
		return "", err
	}
	if err := os.MkdirAll(dstDir, 0o700); err != nil {
		return "", err
	}
	for _, manifest := range []string{"go.mod", "go.sum"} {
		src := filepath.Join(baseModuleDir, manifest)
		info, err := os.Lstat(src)
		if errors.Is(err, fs.ErrNotExist) {
			if manifest == "go.mod" {
				return "", errors.New("base commit is missing go.mod")
			}
			continue
		}
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("base commit %s is not a regular file", manifest)
		}
		if err := copyRegularFile(src, filepath.Join(dstDir, manifest), info.Mode()); err != nil {
			return "", err
		}
	}
	err = filepath.WalkDir(baseModuleDir, func(full string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if full == baseModuleDir {
			return nil
		}
		rel, err := filepath.Rel(baseModuleDir, full)
		if err != nil {
			return err
		}
		slashRel := filepath.ToSlash(rel)
		if d.IsDir() {
			if d.Name() == ".git" || slashRel == suiteRel {
				return filepath.SkipDir
			}
			if _, err := os.Lstat(filepath.Join(full, "go.mod")); err == nil {
				return filepath.SkipDir
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		}
		selected := designeval.IsGoaEntrySourcePath(slashRel, entryDir)
		inClosure := selected || designeval.IsContractClosurePath(slashRel)
		if d.Type()&fs.ModeSymlink != 0 {
			if inClosure || designeval.IsContractClosureDirPath(slashRel) {
				return fmt.Errorf("base contract closure path %s cannot be a symbolic link", slashRel)
			}
			return nil
		}
		if !d.Type().IsRegular() || !inClosure {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copyRegularFile(full, filepath.Join(dstDir, filepath.FromSlash(slashRel)), info.Mode())
	})
	return entryDir, err
}

// stageSuiteModuleTree copies regular files from srcModuleDir into dstModuleDir,
// refusing symbolic links and Go workspace files.
func stageSuiteModuleTree(srcModuleDir, dstModuleDir string) error {
	if err := os.MkdirAll(dstModuleDir, 0o700); err != nil {
		return err
	}
	return filepath.WalkDir(srcModuleDir, func(full string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if full == srcModuleDir {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(srcModuleDir, full)
		if err != nil {
			return err
		}
		slashRel := filepath.ToSlash(rel)
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("suite file %s cannot be a symbolic link", slashRel)
		}
		if d.Name() == "go.work" || d.Name() == "go.work.sum" {
			return fmt.Errorf("forbidden Go workspace file %s", slashRel)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copyRegularFile(full, filepath.Join(dstModuleDir, filepath.FromSlash(slashRel)), info.Mode())
	})
}

// validateStudioSuiteManifest admits only directory replacements staged in the
// agreed parent and the path from this suite to that parent.
func validateStudioSuiteManifest(stagedParentDir, suiteModuleDir, expectedParentRel string) error {
	parentRaw, err := os.ReadFile(filepath.Join(stagedParentDir, "go.mod"))
	if err != nil {
		return fmt.Errorf("read stripped parent go.mod: %w", err)
	}
	parentMod, err := modfile.Parse("go.mod", parentRaw, nil)
	if err != nil || parentMod.Module == nil || parentMod.Module.Mod.Path == "" {
		return fmt.Errorf("parse stripped parent go.mod: %w", err)
	}
	parentPath := parentMod.Module.Mod.Path
	for _, rep := range parentMod.Replace {
		if rep.New.Version == "" {
			if _, inside := gomod.LocalReplacementDir(rep.New.Path); !inside {
				return fmt.Errorf("stripped parent go.mod replaces %s with local path %q outside its module",
					rep.Old.Path, rep.New.Path)
			}
		}
	}

	suiteRaw, err := os.ReadFile(filepath.Join(suiteModuleDir, "go.mod"))
	if err != nil {
		return fmt.Errorf("read suite go.mod: %w", err)
	}
	suiteMod, err := modfile.Parse("go.mod", suiteRaw, nil)
	if err != nil || suiteMod.Module == nil || suiteMod.Module.Mod.Path == "" {
		return fmt.Errorf("parse suite go.mod: %w", err)
	}
	hasParentReplace := false
	for _, rep := range suiteMod.Replace {
		if !designeval.AllowsSuiteReplacement(parentMod, rep, expectedParentRel) {
			return fmt.Errorf("suite go.mod replaces %s with %q; only replace %s => %s and the agreed system's mirrored replacements are permitted",
				rep.Old.Path, rep.New.Path, parentPath, expectedParentRel)
		}
		hasParentReplace = hasParentReplace || rep.Old.Path == parentPath
	}
	for _, req := range suiteMod.Require {
		if req.Mod.Path == parentPath && !hasParentReplace {
			return fmt.Errorf("suite go.mod requires %s without replace %s => %s",
				parentPath, parentPath, expectedParentRel)
		}
	}
	return nil
}

// supplementSuiteGoSum fills missing checksum entries in suiteModuleDir/go.sum
// from stagedParentDir/go.sum in compiler-owned scratch so modules declared in
// the stripped parent's go.mod (such as design-only packages not imported by
// eval/) resolve cleanly under -mod=readonly without modifying user files.
func supplementSuiteGoSum(stagedParentDir, suiteModuleDir string) error {
	parentSum, err := os.ReadFile(filepath.Join(stagedParentDir, "go.sum"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read stripped parent go.sum: %w", err)
	}
	suiteSumPath := filepath.Join(suiteModuleDir, "go.sum")
	suiteSum, err := os.ReadFile(suiteSumPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read suite go.sum: %w", err)
	}
	present := make(map[[2]string]bool)
	for line := range bytes.SplitSeq(suiteSum, []byte("\n")) {
		fields := bytes.Fields(line)
		if len(fields) == 3 {
			present[[2]string{string(fields[0]), string(fields[1])}] = true
		}
	}
	merged := slices.Clone(suiteSum)
	changed := false
	for line := range bytes.SplitSeq(parentSum, []byte("\n")) {
		fields := bytes.Fields(line)
		if len(fields) == 0 || (len(fields) == 3 && present[[2]string{string(fields[0]), string(fields[1])}]) {
			continue
		}
		if len(merged) > 0 && merged[len(merged)-1] != '\n' {
			merged = append(merged, '\n')
		}
		merged = append(merged, line...)
		merged = append(merged, '\n')
		changed = true
	}
	if !changed {
		return nil
	}
	return os.WriteFile(suiteSumPath, merged, 0o600)
}

// studioAuthoredDesignPatterns returns buildable Go package patterns for the
// authored design packages present under stagedParentDir.
func studioAuthoredDesignPatterns(stagedParentDir, entryDir string) ([]string, error) {
	roots := make(map[string]bool)
	err := filepath.WalkDir(stagedParentDir, func(full string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		rel, err := filepath.Rel(stagedParentDir, full)
		if err != nil {
			return err
		}
		slashRel := filepath.ToSlash(rel)
		if entryDir != repoclass.StandardDesignDir && designeval.IsGoaEntrySourcePath(slashRel, entryDir) {
			roots["./"+entryDir] = true
			return nil
		}
		if !strings.HasSuffix(slashRel, ".go") || !designeval.IsAuthoredDesignPath(slashRel) {
			return nil
		}
		parts := strings.SplitN(slashRel, "/", 4)
		if parts[0] == "services" && len(parts) >= 3 {
			roots["./"+strings.Join(parts[:3], "/")+"/..."] = true
		} else {
			roots["./"+parts[0]+"/..."] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(roots)), nil
}

// studioGoListEnv builds a workspace-disabled, offline Go environment for
// read-only package loads using tc's resolved toolchain and module cache.
// GOPROXY=off alone still lets Go fetch a module that the operator's
// GOPRIVATE or GONOPROXY names directly with Git, so GONOPROXY=none sends
// every module to the disabled proxy.
func studioGoListEnv(tc buildToolchain) []string {
	env := gitenv.WithoutRedirects(os.Environ(),
		"GOROOT", "GOMODCACHE", "GOPROXY", "GONOPROXY", "GOENV", "GOWORK", "GOFLAGS", "GOTOOLCHAIN", "CGO_ENABLED")
	return append(env,
		"GOROOT="+tc.goroot,
		"GOMODCACHE="+tc.modCache,
		"GOENV=off",
		"GOWORK=off",
		"GOTOOLCHAIN=local",
		"CGO_ENABLED=0",
		"GOFLAGS=-mod=readonly",
		"GOPROXY=off",
		"GONOPROXY=none",
	)
}

// loadStudioDesignPackages loads the packages matching patterns in dir and
// returns, for a build of those packages in dir, the module that provides each
// loaded package and that module's version, replacement and recorded archive
// checksum. It runs offline after dir's own download. Go reads version
// information only for the modules that provide loaded packages. A pattern
// that matches no package adds nothing.
func loadStudioDesignPackages(
	ctx context.Context, tc buildToolchain, dir string, patterns []string,
) (studioDesignLoad, error) {
	args := append([]string{"list", "-mod=readonly", "-deps", "-json=ImportPath,Module"}, patterns...)
	cmd := exec.CommandContext(ctx, filepath.Join(tc.goroot, "bin", "go"), args...)
	cmd.Dir = dir
	cmd.Env = studioGoListEnv(tc)
	out, err := cmd.Output()
	if err != nil {
		return studioDesignLoad{}, fmt.Errorf("list design packages in %s: %w", filepath.Base(dir), err)
	}
	load := studioDesignLoad{providers: make(map[string]string), modules: make(map[string]studioListedModule)}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var pkg studioLoadedPackage
		if err := dec.Decode(&pkg); errors.Is(err, io.EOF) {
			return load, nil
		} else if err != nil {
			return studioDesignLoad{}, fmt.Errorf("decode go list -deps -json=ImportPath,Module: %w", err)
		}
		if pkg.Module != nil {
			load.providers[pkg.ImportPath] = pkg.Module.Path
			load.modules[pkg.Module.Path] = *pkg.Module
		}
	}
}

// studioModuleIdentity formats a module's version, replacement, and archive sum
// for strict cross-module equality checks, refusing missing version or sum on
// external modules.
func studioModuleIdentity(m studioListedModule) (string, error) {
	if m.Replace != nil {
		if m.Replace.Version == "" {
			return "local:" + m.Version + "#" + filepath.ToSlash(m.Replace.Dir), nil
		}
		if m.Replace.Sum == "" {
			return "", fmt.Errorf("module %s replacement %s@%s has no archive checksum", m.Path, m.Replace.Path, m.Replace.Version)
		}
		return m.Replace.Path + "@" + m.Replace.Version + "#" + m.Replace.Sum, nil
	}
	if m.Version == "" || m.Sum == "" {
		return "", fmt.Errorf("module %s resolved without version or archive checksum", m.Path)
	}
	return m.Version + "#" + m.Sum, nil
}

// checkStudioSuiteModuleCompatibility loads the stripped parent's authored
// design packages in the base and, through the suite's replacement of the
// parent, in suiteModuleDir, then compares the two loads with
// compareStudioDesignLoads. Both loads run offline on the modules each
// module's own download fetched.
func checkStudioSuiteModuleCompatibility(
	ctx context.Context, baseTC, suiteTC buildToolchain, stagedParentDir, suiteModuleDir, entryDir string,
) error {
	patterns, err := studioAuthoredDesignPatterns(stagedParentDir, entryDir)
	if err != nil {
		return err
	}
	if len(patterns) == 0 {
		return nil
	}
	base, err := loadStudioDesignPackages(ctx, baseTC, stagedParentDir, patterns)
	if err != nil {
		return fmt.Errorf("load base contract design dependencies: %w", err)
	}
	parentRaw, err := os.ReadFile(filepath.Join(stagedParentDir, "go.mod"))
	if err != nil {
		return fmt.Errorf("read stripped parent go.mod: %w", err)
	}
	parentPath := modfile.ModulePath(parentRaw)
	suitePatterns := make([]string, len(patterns))
	for i, pattern := range patterns {
		suitePatterns[i] = path.Join(parentPath, pattern)
	}
	suite, err := loadStudioDesignPackages(ctx, suiteTC, suiteModuleDir, suitePatterns)
	if err != nil {
		return fmt.Errorf("load suite design dependencies: %w", err)
	}
	return compareStudioDesignLoads(base, suite)
}

// compareStudioDesignLoads refuses a suite build that would compile the
// agreed design packages against different code than the base:
//   - every package both builds load must come from the same module path in
//     both, the stripped parent's own packages included, so a package that
//     moved to another module, or a design package the suite resolves from a
//     module other than the parent, is refused;
//   - every module both builds load, other than the stripped parent, must have
//     the identical version, replacement and archive checksum, even when the
//     two toolchains' build constraints make it provide different packages.
//
// The parent is the base's main module and the suite's local replacement, so
// its own version information is not compared. A suite that loads none of the
// design packages has nothing to compare. Not requiring the parent does not
// prove that: a dependency can add the parent to the suite's build list at a
// published version, and the patterns then load its design packages there.
// The parent's version is exempt, so that load passes; a suite that imports a
// design package must require the parent, and validateStudioSuiteManifest
// then requires the local replacement.
func compareStudioDesignLoads(base, suite studioDesignLoad) error {
	for _, importPath := range slices.Sorted(maps.Keys(base.providers)) {
		got, ok := suite.providers[importPath]
		if !ok {
			continue
		}
		if want := base.providers[importPath]; got != want {
			return fmt.Errorf("suite loads package %s from module %s, base loads it from module %s",
				importPath, got, want)
		}
	}
	for _, modPath := range slices.Sorted(maps.Keys(base.modules)) {
		baseMod := base.modules[modPath]
		if baseMod.Main {
			continue
		}
		suiteMod, ok := suite.modules[modPath]
		if !ok {
			continue
		}
		want, err := studioModuleIdentity(baseMod)
		if err != nil {
			return fmt.Errorf("inspect base design dependency %s: %w", modPath, err)
		}
		got, err := studioModuleIdentity(suiteMod)
		if err != nil {
			return fmt.Errorf("inspect suite design dependency %s: %w", modPath, err)
		}
		if want != got {
			return fmt.Errorf("suite resolves design dependency %s at %q, base requires %q", modPath, got, want)
		}
	}
	return nil
}

// prepareWrittenStudioSuite checks out BaseCommit and SuiteCommit, stages only
// {go.mod, go.sum} + ContractFilesClosure from BaseCommit beside
// <SuiteCommit>/<SuiteModule>, checks that the suite resolves the agreed design
// dependencies identically, and compiles the suite binary offline with
// GOWORK=off.
func (r *runner) prepareWrittenStudioSuite(
	ctx context.Context, p Plan, buildCacheDir, suiteBinDir string,
) (_ string, retErr error) {
	relSuite, err := filepath.Rel(filepath.Clean(p.CandidateModule), filepath.Clean(p.SuiteModule))
	if err != nil || !filepath.IsLocal(relSuite) || relSuite == "." {
		return "", stageError(StageCompile, summaryPlan,
			fmt.Errorf("suite module %q must sit inside candidate module %q", p.SuiteModule, p.CandidateModule))
	}
	slashRelSuite := filepath.ToSlash(relSuite)
	expectedParentRel, err := filepath.Rel(filepath.Clean(p.SuiteModule), filepath.Clean(p.CandidateModule))
	if err != nil {
		return "", stageError(StageCompile, summaryPlan, err)
	}
	expectedParentRel = path.Clean(filepath.ToSlash(expectedParentRel))

	baseRawDir := filepath.Join(p.WorkDir, "base-raw")
	suiteRawDir := filepath.Join(p.WorkDir, "suite-raw")
	defer func() {
		if rmErr := errors.Join(os.RemoveAll(baseRawDir), os.RemoveAll(suiteRawDir)); rmErr != nil && retErr == nil {
			retErr = stageError(StageCompile, "Cleaning raw suite staging directories failed.", rmErr)
		}
	}()

	if err := r.checkout(ctx, "base", p.CandidateRepo, p.BaseCommit, baseRawDir); err != nil {
		return "", stageError(StageCompile, "Checking out the Studio build base commit failed.", err)
	}
	baseModuleDir, err := resolveInside(baseRawDir, p.CandidateModule)
	if err != nil {
		return "", stageError(StageCompile, summaryPlan, fmt.Errorf("base module %q: %w", p.CandidateModule, err))
	}
	if err := rejectGoWorkFiles(baseRawDir, baseModuleDir); err != nil {
		return "", stageError(StageCompile, "The Studio build base contains a Go workspace file (go.work), which is not allowed.", err)
	}

	if err := r.checkout(ctx, "suite", p.SuiteRepo, p.SuiteCommit, suiteRawDir); err != nil {
		return "", stageError(StageCompile, "Checking out the evaluator suite failed.", err)
	}
	suiteRawModuleDir, err := resolveInside(suiteRawDir, p.SuiteModule)
	if err != nil {
		return "", stageError(StageCompile, summaryPlan, fmt.Errorf("suite module %q: %w", p.SuiteModule, err))
	}
	if _, err := resolveInside(suiteRawModuleDir, p.SuiteCommand); err != nil {
		return "", stageError(StageCompile, summaryPlan, fmt.Errorf("suite command %q: %w", p.SuiteCommand, err))
	}
	if err := rejectGoWorkFiles(suiteRawDir, suiteRawModuleDir); err != nil {
		return "", stageError(StageCompile, "The evaluator suite contains a Go workspace file (go.work), which is not allowed.", err)
	}

	suiteDir := filepath.Join(p.WorkDir, "suite")
	stagedParentDir := filepath.Join(suiteDir, filepath.FromSlash(path.Clean(p.CandidateModule)))
	suiteModuleDir := filepath.Join(suiteDir, filepath.FromSlash(path.Clean(p.SuiteModule)))
	entryDir, err := stageContractClosureParent(ctx, baseModuleDir, stagedParentDir, slashRelSuite)
	if err != nil {
		return "", stageError(StageCompile, "Staging the agreed contract closure for the suite failed.", err)
	}
	if err := stageSuiteBaseInputs(ctx, baseModuleDir, stagedParentDir, entryDir); err != nil {
		return "", stageError(StageCompile, "Staging the agreed local design dependencies failed.", err)
	}
	if err := stageSuiteModuleTree(suiteRawModuleDir, suiteModuleDir); err != nil {
		return "", stageError(StageCompile, "Staging the evaluator suite module failed.", err)
	}
	if err := validateStudioSuiteManifest(stagedParentDir, suiteModuleDir, expectedParentRel); err != nil {
		return "", stageError(StageCompile, summarySuiteBuild, err)
	}
	if err := supplementSuiteGoSum(stagedParentDir, suiteModuleDir); err != nil {
		return "", stageError(StageCompile, summarySuiteBuild, err)
	}
	if err := errors.Join(os.RemoveAll(baseRawDir), os.RemoveAll(suiteRawDir)); err != nil {
		return "", stageError(StageCompile, "Cleaning raw suite staging directories failed.", err)
	}

	baseToolchain, err := r.prepareBuild(ctx, "suite-base", stagedParentDir, p.WorkDir)
	if err != nil {
		return "", stageError(StageCompile, summarySuiteBuild, err)
	}
	suiteToolchain, err := r.prepareBuild(ctx, "suite", suiteModuleDir, p.WorkDir)
	if err != nil {
		return "", stageError(StageCompile, summarySuiteBuild, err)
	}
	if err := checkStudioSuiteModuleCompatibility(ctx, baseToolchain, suiteToolchain,
		stagedParentDir, suiteModuleDir, entryDir); err != nil {
		return "", stageError(StageCompile, summarySuiteBuild, err)
	}
	suiteBin := filepath.Join(suiteBinDir, "suite")
	suiteLog := filepath.Join(r.evidenceDir, "build-suite.log")
	if err := candidate.BuildModule(ctx, candidate.BuildSpec{
		SourceDir: suiteDir, ModuleDir: suiteModuleDir, Package: p.SuiteCommand, Out: suiteBin,
		GOROOT: suiteToolchain.goroot, ModCache: suiteToolchain.modCache, WorkDir: suiteToolchain.workDir,
		BuildCacheDir: buildCacheDir, LogFile: suiteLog,
	}, (*exec.Cmd).Run); err != nil {
		return "", stageError(StageCompile, summarySuiteBuild,
			fmt.Errorf("build suite: %w%s", err, excerptFile(suiteLog, "build output")))
	}
	return suiteBin, nil
}

// stageSuiteBaseInputs streams selected packages from the immutable
// base checkout into the stripped parent used by both Go module graphs.
func stageSuiteBaseInputs(ctx context.Context, baseDir, dest, entryDir string) (err error) {
	root, err := os.OpenRoot(baseDir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	files, manifests, err := designeval.ReadSystemDesignFromRoot(root)
	if err != nil {
		return err
	}
	if entryDir != "" && entryDir != repoclass.StandardDesignDir {
		design, err := designeval.ReadDesignFilesFromRoot(baseDir, root, entryDir)
		if err != nil {
			return err
		}
		maps.Copy(files, design)
	}
	return designeval.StageContractPackageInputs(ctx, dest, files, manifests, designeval.SourceFromRoot(root), entryDir)
}
