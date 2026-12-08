// This file implements deterministic repository inspection and classification
// over a committed Git tree (when HEAD exists) or a physical working tree.
package repoclass

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/goadesign/highbay/internal/abspath"
)

// serviceDirFacts tracks Go source and generated-wiring evidence inside one
// services/<key>/ directory during repository inspection.
type serviceDirFacts struct {
	// hasGoFiles is true when any .go file exists beneath services/<key>/.
	hasGoFiles bool
	// hasGeneratedWiring is true when services/<key>/dependencies_gen.go exists.
	hasGeneratedWiring bool
	// hasMainEntry is true when services/<key>/cmd/<key>/main.go exists.
	hasMainEntry bool
	// mainEntry holds the file entry for services/<key>/cmd/<key>/main.go.
	mainEntry fileEntry
}

// Inspect classifies dir using DefaultLimits. It never mutates files, creates
// project state, or runs Go toolchains.
func Inspect(ctx context.Context, dir string) (Inspection, error) {
	return InspectWithLimits(ctx, dir, DefaultLimits())
}

// InspectWithLimits classifies dir using the provided bounded Limits.
func InspectWithLimits(
	ctx context.Context, dir string, limits Limits,
) (insp Inspection, err error) {
	limits = normalizeLimits(limits)
	physDir, err := abspath.Stored(dir)
	if err != nil {
		return Inspection{}, fmt.Errorf("resolve workspace path %q: %w", dir, err)
	}
	info, err := os.Stat(physDir)
	if err != nil {
		return Inspection{}, fmt.Errorf("stat workspace %s: %w", physDir, err)
	}
	if !info.IsDir() {
		return Inspection{}, fmt.Errorf("workspace %s is not a directory", physDir)
	}

	// Step 1: Probe Git state and obtain bounded file listing from either HEAD
	// (when a committed HEAD exists) or the physical working tree.
	gitSnap, err := probeGit(ctx, physDir, limits)
	if err != nil {
		return Inspection{}, err
	}

	insp = Inspection{
		Directory:    physDir,
		GitRoot:      gitSnap.GitRoot,
		ModulePrefix: gitSnap.Prefix,
		Git:          gitSnap.Baseline,
	}

	var entries []fileEntry
	var readFile func(entry fileEntry) ([]byte, error)
	var osRoot *os.Root
	defer func() {
		if osRoot != nil {
			err = errors.Join(err, osRoot.Close())
		}
	}()

	if gitSnap.Baseline.HasHead {
		insp.Source = SourceCommittedTree
		insp.ScanComplete = gitSnap.ScanComplete
		insp.IncompleteAt = gitSnap.IncompleteAt
		entries = make([]fileEntry, 0, len(gitSnap.Entries))
		for _, e := range gitSnap.Entries {
			entries = append(entries, fileEntry{
				RelPath:     e.RelPath,
				Regular:     e.Mode == "100644" || e.Mode == "100755",
				Symlink:     e.Mode == "120000",
				GitObjectID: e.ObjectID,
			})
		}
	} else {
		insp.Source = SourceWorkingTree
		walkSnap, err := walkWorkingTree(ctx, physDir, limits)
		if err != nil {
			return Inspection{}, err
		}
		insp.ScanComplete = walkSnap.ScanComplete
		insp.IncompleteAt = walkSnap.IncompleteAt
		entries = walkSnap.Entries
	}

	// Step 2: Index manifests, nested Go modules, go.work files, and non-Go context.
	byPath := make(map[string]fileEntry, len(entries))
	nestedModDirs := make(map[string]fileEntry)
	goWorkSet := make(map[string]bool)
	for _, anc := range gitSnap.AncestorGoWorks {
		goWorkSet[anc] = true
	}

	nonGoEcoSet := make(map[string]bool)
	nonGoSiblingEcoSet := make(map[string]bool)
	nonGoSiblingSet := make(map[string]bool)
	hasHugoConfig := false
	hasDocsDesignIndex := false
	hasDiagramJSON := false
	hasGenDir := false
	evalFiles := 0

	for _, e := range entries {
		byPath[e.RelPath] = e
		base := path.Base(e.RelPath)
		dirRel := path.Dir(e.RelPath)
		if dirRel == "." {
			dirRel = ""
		}

		if base == "go.work" || base == "go.work.sum" {
			goWorkSet[e.RelPath] = true
		}
		if base == "go.mod" && dirRel != "" {
			nestedModDirs[dirRel] = e
		}
		if dirRel == "" {
			if eco, ok := nonGoManifestEcosystem[base]; ok {
				nonGoEcoSet[eco] = true
			}
			if base == "hugo.toml" || base == "hugo.yaml" || base == "hugo.json" || base == "config.toml" {
				hasHugoConfig = true
			}
			if strings.HasSuffix(base, ".csproj") || strings.HasSuffix(base, ".sln") {
				nonGoEcoSet["dotnet"] = true
			}
		} else {
			top := topDir(e.RelPath)
			if eco, ok := nonGoManifestEcosystem[base]; ok && top != "services" && !strings.HasPrefix(top, ".") {
				nonGoSiblingSet[top] = true
				nonGoSiblingEcoSet[eco] = true
			}
		}
		if eco, ok := nonGoSourceExts[path.Ext(base)]; ok {
			if dirRel == "" || !strings.HasPrefix(topDir(e.RelPath), ".") {
				nonGoEcoSet[eco] = true
			}
		}
		if e.RelPath == "docs/design/index.md" {
			hasDocsDesignIndex = true
		}
		if e.RelPath == "diagram/design.json" {
			hasDiagramJSON = true
		}
		if strings.HasPrefix(e.RelPath, "gen/") {
			hasGenDir = true
		}
		if strings.HasPrefix(e.RelPath, "eval/") {
			evalFiles++
		}
	}

	insp.Goa.HasGenDir = hasGenDir
	insp.GoldenPath.HasDesignDocs = hasDocsDesignIndex
	insp.GoldenPath.HasDiagramJSON = hasDiagramJSON
	insp.Backend.NonGoSiblings = sortedKeys(nonGoSiblingSet)

	// Partition .go files by owning module (root vs. nested modules) and service
	// directories before reading file contents so nested modules cannot starve
	// root module AST parsing.
	rootNonTestGo := make([]fileEntry, 0, 64)
	rootTestGoCount := 0
	genGoFiles := make([]fileEntry, 0, 32)
	nestedGoFiles := make(map[string][]fileEntry, len(nestedModDirs))
	serviceDirs := make(map[string]*serviceDirFacts)

	for _, e := range entries {
		if strings.HasPrefix(e.RelPath, "services/") {
			parts := strings.Split(e.RelPath, "/")
			if len(parts) >= 3 && parts[1] != "" {
				svcKey := parts[1]
				sf := serviceDirs[svcKey]
				if sf == nil {
					sf = &serviceDirFacts{}
					serviceDirs[svcKey] = sf
				}
				if strings.HasSuffix(e.RelPath, ".go") {
					sf.hasGoFiles = true
				}
				if e.RelPath == path.Join("services", svcKey, "dependencies_gen.go") {
					sf.hasGeneratedWiring = true
				}
				if e.RelPath == path.Join("services", svcKey, "cmd", svcKey, "main.go") {
					sf.mainEntry = e
					sf.hasMainEntry = true
				}
			}
		}
		if !strings.HasSuffix(e.RelPath, ".go") {
			continue
		}
		owner := owningNestedModule(e.RelPath, nestedModDirs)
		if owner != "" {
			if !strings.HasSuffix(e.RelPath, "_test.go") {
				nestedGoFiles[owner] = append(nestedGoFiles[owner], e)
			}
			continue
		}
		if strings.HasPrefix(e.RelPath, "gen/") {
			genGoFiles = append(genGoFiles, e)
			continue
		}
		if strings.HasSuffix(e.RelPath, "_test.go") {
			rootTestGoCount++
			continue
		}
		rootNonTestGo = append(rootNonTestGo, e)
	}
	sortGoEntriesByPriority(rootNonTestGo)

	// Step 3: Build bounded file reader over either batched Git blobs or os.Root.
	rootGoModEntry, hasRootGoMod := byPath["go.mod"]
	if gitSnap.Baseline.HasHead {
		ids := make([]string, 0, 1+len(nestedModDirs)+min(len(rootNonTestGo), limits.MaxGoParseFiles)+min(len(genGoFiles), limits.MaxGoParseFiles))
		addBlob := func(e fileEntry) {
			if e.Regular && e.GitObjectID != "" {
				ids = append(ids, e.GitObjectID)
			}
		}
		if hasRootGoMod {
			addBlob(rootGoModEntry)
		}
		for _, modEntry := range nestedModDirs {
			addBlob(modEntry)
		}
		for i := 0; i < len(rootNonTestGo) && i < limits.MaxGoParseFiles; i++ {
			addBlob(rootNonTestGo[i])
		}
		for i := 0; i < len(genGoFiles) && i < limits.MaxGoParseFiles; i++ {
			addBlob(genGoFiles[i])
		}
		for _, sf := range serviceDirs {
			if sf.hasMainEntry {
				addBlob(sf.mainEntry)
			}
		}
		// Only fetch nested module Go blobs when root is not a valid Go module
		// candidate, so candidate ranking works without fetching unrelated blobs
		// for healthy Go roots.
		if !hasRootGoMod || !rootGoModEntry.Regular || len(rootNonTestGo) == 0 {
			for _, files := range nestedGoFiles {
				for i := 0; i < len(files) && i < limits.MaxGoParseFiles; i++ {
					addBlob(files[i])
				}
			}
		}
		blobCache, oversized, bErr := readGitBlobs(ctx, gitSnap.GitRoot, limits.GitTimeout, ids, limits.MaxFileBytes)
		if bErr != nil {
			return Inspection{}, bErr
		}
		readFile = func(entry fileEntry) ([]byte, error) {
			if !entry.Regular {
				return nil, errFileNotRegular
			}
			if oversized[entry.GitObjectID] {
				return nil, errFileOversized
			}
			data, ok := blobCache[entry.GitObjectID]
			if !ok {
				return nil, os.ErrNotExist
			}
			return data, nil
		}
	} else {
		osRoot, err = os.OpenRoot(physDir)
		if err != nil {
			return Inspection{}, fmt.Errorf("open workspace root %s: %w", physDir, err)
		}
		readFile = func(entry fileEntry) ([]byte, error) {
			if !entry.Regular {
				return nil, errFileNotRegular
			}
			return readBoundedRegularFile(osRoot, entry.RelPath, limits.MaxFileBytes)
		}
	}

	// Step 4: Parse root go.mod with full modfile.Parse so replace directives
	// are preserved, falling back to ParseLax only if an unknown future directive
	// fails strict parsing.
	var rootModFile *modfile.File
	var rootModUnreadableErr error
	if hasRootGoMod {
		raw, rErr := readFile(rootGoModEntry)
		if rErr != nil {
			rootModUnreadableErr = rErr
		} else {
			mf, parseErr := modfile.Parse("go.mod", raw, nil)
			if parseErr != nil {
				mf, parseErr = modfile.ParseLax("go.mod", raw, nil)
			}
			if parseErr != nil || mf.Module == nil || mf.Module.Mod.Path == "" {
				if parseErr == nil {
					parseErr = errors.New("go.mod declares no module path")
				}
				rootModUnreadableErr = parseErr
			} else {
				rootModFile = mf
			}
		}
	}

	// Populate root module details and check for Hugo-only go.mod.
	if rootModUnreadableErr != nil {
		addFinding(&insp, FindingUnreadableGoMod, SeverityBlocker,
			"Root go.mod cannot be read",
			fmt.Sprintf("Highbay could not parse go.mod at %s: %v", physDir, rootModUnreadableErr))
	}

	if rootModFile != nil {
		mf := &ModuleFacts{
			Path:            rootModFile.Module.Mod.Path,
			RootGoFileCount: len(rootNonTestGo),
			GoWorkPaths:     sortedKeys(goWorkSet),
		}
		if rootModFile.Go != nil {
			mf.GoVersion = rootModFile.Go.Version
		}
		for _, req := range rootModFile.Require {
			if req.Mod.Path == goaV3ModulePath && !req.Indirect {
				mf.DirectGoaV3Version = req.Mod.Version
			}
			if strings.Contains(req.Mod.Path, "docsy") || strings.Contains(req.Mod.Path, "hugo") {
				if len(rootNonTestGo) == 0 {
					nonGoEcoSet["hugo"] = true
				}
			}
		}
		for _, rep := range rootModFile.Replace {
			if rep.New.Version == "" || isLocalReplacePath(rep.New.Path) {
				mf.LocalReplaces = append(mf.LocalReplaces, fmt.Sprintf("%s => %s", rep.Old.Path, rep.New.Path))
			}
		}
		slices.Sort(mf.LocalReplaces)
		insp.Module = mf
	} else if hasHugoConfig && len(rootNonTestGo) == 0 {
		nonGoEcoSet["hugo"] = true
	}

	// Inspect nested modules: separate Highbay's eval/ module from foreign nested
	// modules and candidate nested backends.
	rootIsValidGo := rootModFile != nil && len(rootNonTestGo) > 0
	for modDir, modEntry := range nestedModDirs {
		raw, rErr := readFile(modEntry)
		var modPath string
		if rErr == nil {
			if parsed, pErr := modfile.ParseLax(modEntry.RelPath, raw, nil); pErr == nil && parsed.Module != nil {
				modPath = parsed.Module.Mod.Path
			}
		}
		if modDir == "eval" && rootModFile != nil && modPath == rootModFile.Module.Mod.Path+"/eval" {
			insp.GoldenPath.HasEvalModule = true
			continue
		}
		if insp.Module != nil {
			insp.Module.NestedModules = append(insp.Module.NestedModules, modDir)
		}
		if !rootIsValidGo {
			goFiles := nestedGoFiles[modDir]
			if len(goFiles) > 0 && modPath != "" {
				hasServing := detectAnyServingSignal(goFiles, readFile, limits.MaxGoParseFiles)
				insp.CandidateModules = append(insp.CandidateModules, CandidateModule{
					RelDir:           modDir,
					ModulePath:       modPath,
					GoFileCount:      len(goFiles),
					HasServingSignal: hasServing,
				})
			}
		}
	}
	if insp.Module != nil {
		slices.Sort(insp.Module.NestedModules)
	}
	sort.Slice(insp.CandidateModules, func(i, j int) bool {
		if insp.CandidateModules[i].HasServingSignal != insp.CandidateModules[j].HasServingSignal {
			return insp.CandidateModules[i].HasServingSignal
		}
		return insp.CandidateModules[i].RelDir < insp.CandidateModules[j].RelDir
	})
	if evalFiles > 0 && !insp.GoldenPath.HasEvalModule {
		insp.GoldenPath.HasNonHighbayEvalDir = true
	}

	if !rootIsValidGo {
		for eco := range nonGoSiblingEcoSet {
			nonGoEcoSet[eco] = true
		}
		insp.NonGoEcosystems = sortedKeys(nonGoEcoSet)
	}

	// Step 5: Handle non-Go, new/empty, and incomplete-scan roots.
	if !rootIsValidGo {
		if !insp.ScanComplete {
			insp.Class = ClassScanIncomplete
			addFinding(&insp, FindingScanIncomplete, SeverityBlocker,
				"Repository scan reached its bound",
				fmt.Sprintf("Stopped scanning at %s before establishing a Go module at %s.", insp.IncompleteAt, physDir))
			return insp, nil
		}
		if rootModUnreadableErr != nil {
			insp.Class = ClassNotGo
			return insp, nil
		}
		rootAnyGoCount := len(rootNonTestGo) + rootTestGoCount + len(genGoFiles)
		if !hasRootGoMod && rootAnyGoCount > 0 {
			if gitSnap.AncestorGoModDir != "" {
				insp.EnclosingModuleDir = gitSnap.AncestorGoModDir
				addFinding(&insp, FindingMissingGoMod, SeverityBlocker,
					"Folder is inside an enclosing Go module",
					fmt.Sprintf("Found Go source files here without a local go.mod; open Highbay from the enclosing Go module root at %s.", gitSnap.AncestorGoModDir))
			} else {
				addFinding(&insp, FindingMissingGoMod, SeverityBlocker,
					"Go source files found without go.mod",
					"Found Go source files without a root go.mod; initialize and commit go.mod before opening Highbay here.")
			}
		}
		if !hasRootGoMod && rootAnyGoCount == 0 && len(nestedModDirs) == 0 && len(insp.NonGoEcosystems) == 0 && len(insp.CandidateModules) == 0 && len(insp.Backend.NonGoSiblings) == 0 {
			insp.Class = ClassNew
			if insp.Git.HasHead {
				addFinding(&insp, FindingExistingGitHeadOnNew, SeverityInfo,
					"Folder already has a Git commit",
					"No application code exists at HEAD yet; Highbay can initialize a new project here once starter initialization supports existing Git histories.")
			}
			if insp.Git.UncommittedGoMod {
				addFinding(&insp, FindingUncommittedGoMod, SeverityWarning,
					"Uncommitted go.mod in working tree",
					"Commit your initial go.mod and Go source files so Highbay classifies your Go module from HEAD.")
			}
			if insp.Git.Dirty {
				addFinding(&insp, FindingUncommittedChanges, SeverityWarning,
					"Uncommitted changes in working tree",
					"Commit or stash local working-tree changes before starting a Build.")
			}
			return insp, nil
		}
		insp.Class = ClassNotGo
		if insp.Git.UncommittedGoMod {
			addFinding(&insp, FindingUncommittedGoMod, SeverityWarning,
				"Uncommitted go.mod in working tree",
				"Commit go.mod and your Go source files before opening Highbay here.")
		}
		return insp, nil
	}

	// Step 6: Parse prioritized root module Go source files via go/parser.
	v3DesignPkgs := make(map[string]bool)
	serviceDesignKeys := make(map[string]bool)
	outsideSvcDesignPkgs := make(map[string]bool)
	legacyGoaPkgs := make(map[string]bool)
	thirdPartyPlugins := make(map[string]bool)
	mainPkgs := make(map[string]bool)
	servingPkgs := make(map[string]bool)

	fset := token.NewFileSet()
	parsedCount := 0
	for _, entry := range rootNonTestGo {
		if parsedCount >= limits.MaxGoParseFiles {
			insp.ScanComplete = false
			if insp.IncompleteAt == "" {
				insp.IncompleteAt = entry.RelPath
			}
			break
		}
		src, rErr := readFile(entry)
		if rErr != nil {
			continue
		}
		parsedCount++
		impFile, pErr := parser.ParseFile(fset, entry.RelPath, src, parser.ImportsOnly)
		if pErr != nil {
			continue
		}
		pkgDir := path.Dir(entry.RelPath)
		if pkgDir == "." {
			pkgDir = ""
		}
		if impFile.Name != nil && impFile.Name.Name == "main" {
			mainPkgs[pkgDir] = true
		}

		importsGoaV3 := false
		importsHTTPOrNet := false
		for _, spec := range impFile.Imports {
			impPath, unqErr := strconv.Unquote(spec.Path.Value)
			if unqErr != nil {
				continue
			}
			switch {
			case impPath == goaV3DSLImport || impPath == goaAIDSLImport:
				importsGoaV3 = true
			case strings.HasPrefix(impPath, goaPluginV3Prefix):
				thirdPartyPlugins[impPath] = true
			case isLegacyGoaDSLImport(impPath):
				legacyGoaPkgs[pkgDir] = true
			case impPath == storyDSLImport && (pkgDir == "design/stories" || strings.HasPrefix(pkgDir, "design/stories/")):
				insp.GoldenPath.HasStories = true
			case impPath == modelDSLImport && (pkgDir == "diagram" || strings.HasPrefix(pkgDir, "diagram/")):
				insp.GoldenPath.HasDiagramModel = true
			case strongServingImports[impPath]:
				servingPkgs[pkgDir] = true
			case impPath == "net/http" || impPath == "net":
				importsHTTPOrNet = true
			}
		}

		if importsGoaV3 || importsHTTPOrNet {
			fullFile, fullErr := parser.ParseFile(fset, entry.RelPath, src, 0)
			if fullErr != nil {
				continue
			}
			if importsGoaV3 {
				declAPI, declService, customProtoc := inspectGoaDSLFile(fullFile)
				if customProtoc {
					insp.Goa.CustomProtocCmd = true
				}
				if declAPI || declService {
					v3DesignPkgs[pkgDir] = true
				}
				if declAPI && pkgDir == "design" {
					insp.Goa.RootDeclaresAPI = true
				}
				if declService {
					if svcKey, ok := serviceDesignKeyForPkg(pkgDir); ok {
						serviceDesignKeys[svcKey] = true
					} else {
						outsideSvcDesignPkgs[pkgDir] = true
					}
				}
			}
			if importsHTTPOrNet && fileHasHTTPServingSignal(fullFile) {
				servingPkgs[pkgDir] = true
			}
		}
	}

	// Check gen/ .go files for unmarked handwritten files (bounded).
	genChecked := 0
	for _, entry := range genGoFiles {
		if genChecked >= limits.MaxGoParseFiles {
			break
		}
		src, rErr := readFile(entry)
		if rErr != nil {
			continue
		}
		genChecked++
		if !hasGeneratedGoHeader(src) {
			insp.Goa.UnmarkedGenFiles = append(insp.Goa.UnmarkedGenFiles, entry.RelPath)
		}
	}
	slices.Sort(insp.Goa.UnmarkedGenFiles)

	insp.Goa.V3DesignPackages = sortedKeys(v3DesignPkgs)
	insp.Goa.ServiceDesignKeys = sortedKeys(serviceDesignKeys)
	insp.Goa.OutsideServiceDesignPackages = sortedKeys(outsideSvcDesignPkgs)
	insp.Goa.LegacyV1V2Packages = sortedKeys(legacyGoaPkgs)
	insp.Goa.ThirdPartyPlugins = sortedKeys(thirdPartyPlugins)
	insp.Backend.MainPackages = sortedKeys(mainPkgs)
	insp.Backend.ServingPackages = sortedKeys(servingPkgs)

	for svcKey, sf := range serviceDirs {
		switch {
		case !sf.hasGoFiles:
			insp.Backend.NonGoServices = append(insp.Backend.NonGoServices, svcKey)
		case serviceDesignKeys[svcKey]:
			if sf.hasGeneratedWiring {
				insp.GoldenPath.HasGeneratedServiceWiring = true
			} else if sf.hasMainEntry {
				if src, rErr := readFile(sf.mainEntry); rErr == nil && hasGeneratedGoHeader(src) {
					insp.GoldenPath.HasGeneratedServiceWiring = true
				}
			}
		default:
			insp.Backend.UnadoptedGoServices = append(insp.Backend.UnadoptedGoServices, svcKey)
		}
	}
	slices.Sort(insp.Backend.NonGoServices)
	slices.Sort(insp.Backend.UnadoptedGoServices)

	// Step 7: Determine immutable Class from observed Go/Goa facts.
	switch {
	case len(insp.Goa.V3DesignPackages) == 0:
		insp.Class = ClassGo
	case len(insp.Goa.ServiceDesignKeys) > 0 &&
		len(insp.Goa.OutsideServiceDesignPackages) == 0 &&
		(insp.Goa.RootDeclaresAPI || v3DesignPkgs["design"]):
		insp.Class = ClassGoaGoldenPath
	default:
		insp.Class = ClassGoaOffPath
	}

	// Step 8: Populate orthogonal readiness findings.
	populateFindings(&insp)
	return insp, nil
}

// populateFindings appends all orthogonal readiness findings for a Go module.
func populateFindings(insp *Inspection) {
	if !insp.ScanComplete {
		addFinding(insp, FindingScanIncomplete, SeverityWarning,
			"Repository scan reached its bound",
			fmt.Sprintf("Stopped scanning additional files at %s; results reflect scanned packages only.", insp.IncompleteAt))
	}
	if !insp.Git.HasHead {
		addFinding(insp, FindingNoGitHead, SeverityBlocker,
			"Repository has no Git commit",
			"Initialize Git and create an initial commit so Highbay has a committed baseline before making changes.")
	} else {
		if insp.Git.UncommittedGoMod {
			addFinding(insp, FindingUncommittedGoMod, SeverityWarning,
				"Uncommitted go.mod changes in working tree",
				"Commit or stash your go.mod changes so Highbay classifies and builds from the intended module manifest.")
		}
		if insp.Git.Dirty {
			addFinding(insp, FindingUncommittedChanges, SeverityWarning,
				"Uncommitted changes in working tree",
				"Discover reads committed HEAD; commit or stash local working-tree changes before starting a Build.")
		}
	}
	if insp.Module != nil && len(insp.Module.GoWorkPaths) > 0 {
		addFinding(insp, FindingGoWorkPresent, SeverityBlocker,
			"Committed Go workspace file present",
			fmt.Sprintf("Found %s; Highbay Studio builds require module isolation without committed go.work files.", strings.Join(insp.Module.GoWorkPaths, ", ")))
	}
	if insp.Module != nil && len(insp.Module.LocalReplaces) > 0 {
		addFinding(insp, FindingLocalReplace, SeverityBlocker,
			"Local filesystem replace directives in go.mod",
			fmt.Sprintf("go.mod declares local replace directive(s) (%s); Highbay's design evaluator only supports versioned replacements—remove or version them before generating designs or building.", strings.Join(insp.Module.LocalReplaces, ", ")))
	}
	if insp.Module != nil && len(insp.Module.NestedModules) > 0 {
		modFiles := make([]string, 0, len(insp.Module.NestedModules))
		for _, modDir := range insp.Module.NestedModules {
			modFiles = append(modFiles, modDir+"/go.mod")
		}
		addFinding(insp, FindingNestedGoModules, SeverityBlocker,
			"Nested non-eval Go modules found",
			fmt.Sprintf("Found nested Go module(s) (%s); Highbay Studio builds allow only root go.mod and eval/go.mod inside the selected module—open Highbay in one module or fold nested modules into root go.mod before Build.", strings.Join(modFiles, ", ")))
	}
	if insp.Class == ClassGo && len(insp.Backend.ServingPackages) == 0 {
		addFinding(insp, FindingNoServingEntrypoint, SeverityWarning,
			"No serving entrypoint detected",
			"Found Go source files without an auto-detected HTTP, gRPC, MCP, or worker server. Confirm in Discover whether to adopt or wrap this codebase as a backend service.")
	}
	if len(insp.Goa.LegacyV1V2Packages) > 0 {
		addFinding(insp, FindingLegacyGoa, SeverityInfo,
			"Legacy Goa v1/v2 design detected",
			fmt.Sprintf("Found pre-v3 Goa DSL imports in %s. Highbay requires Goa v3 designs; use these packages as reference when planning how to adopt this repository.", strings.Join(insp.Goa.LegacyV1V2Packages, ", ")))
	}
	if insp.Goa.CustomProtocCmd {
		addFinding(insp, FindingCustomProtocCmd, SeverityBlocker,
			"Design sets custom protoc:cmd",
			`Highbay uses its own pinned protobuf toolchain and refuses Meta("protoc:cmd", ...); remove that Meta directive before generating.`)
	}
	if len(insp.Goa.ThirdPartyPlugins) > 0 {
		addFinding(insp, FindingThirdPartyGoaPlugin, SeverityWarning,
			"Third-party Goa DSL plugins imported",
			fmt.Sprintf("Design imports %s; verify plugin compatibility with Highbay's generator before Build.", strings.Join(insp.Goa.ThirdPartyPlugins, ", ")))
	}
	if len(insp.Goa.UnmarkedGenFiles) > 0 {
		addFinding(insp, FindingUnmarkedGenFiles, SeverityWarning,
			"Unmarked Go files inside gen/",
			fmt.Sprintf("Found Go files under gen/ without a generated header (%s); Highbay replaces gen/ during generation so review these files first.", formatBoundedList(insp.Goa.UnmarkedGenFiles, 5)))
	}
	if insp.GoldenPath.HasNonHighbayEvalDir {
		addFinding(insp, FindingNonHighbayEvalDir, SeverityWarning,
			"Existing eval/ directory is not a Highbay test module",
			"Found files under eval/ without an eval/go.mod matching <module>/eval; configure highbay verification set or move the existing eval/ package before adopting Highbay's evaluator layout.")
	}
	if len(insp.Backend.UnadoptedGoServices) > 0 {
		addFinding(insp, FindingUnadoptedGoServices, SeverityWarning,
			"Go services under services/ without Goa designs",
			fmt.Sprintf("Found Go code without services/<svc>/design/ in %s; Studio builds require every Go service under services/ to be declared in the system design or moved outside services/ before Build.", strings.Join(insp.Backend.UnadoptedGoServices, ", ")))
	}

	if insp.Class == ClassGoaGoldenPath {
		var missing []string
		if !insp.GoldenPath.HasStories {
			missing = append(missing, "design/stories/")
		}
		if !insp.GoldenPath.HasDiagramModel {
			missing = append(missing, "diagram/model/")
		}
		if !insp.GoldenPath.HasDiagramJSON {
			missing = append(missing, "diagram/design.json")
		}
		if !insp.GoldenPath.HasDesignDocs {
			missing = append(missing, "docs/design/index.md")
		}
		if !insp.GoldenPath.HasEvalModule {
			missing = append(missing, "eval/go.mod (or highbay verification set)")
		}
		insp.GoldenPath.MissingAssets = missing
		if len(missing) > 0 {
			addFinding(insp, FindingMissingGoldenPathAssets, SeverityInfo,
				"Missing Golden Path assets",
				fmt.Sprintf("Highbay can create or update missing assets alongside your change: %s.", strings.Join(missing, ", ")))
		}
		if !insp.GoldenPath.HasGeneratedServiceWiring {
			addFinding(insp, FindingCustomServiceWiring, SeverityInfo,
				"Custom service wiring detected",
				"Service designs follow services/<svc>/design/, while runtime wiring uses custom cmd/ or shared packages rather than Highbay-generated dependencies_gen.go and service main.go.")
		}
	}
}

// addFinding appends a typed ReadinessFinding to insp.
func addFinding(insp *Inspection, code FindingCode, severity Severity, title, detail string) {
	insp.Findings = append(insp.Findings, ReadinessFinding{
		Code:     code,
		Severity: severity,
		Title:    title,
		Detail:   detail,
	})
}

// normalizeLimits fills any zero or negative Limits fields with DefaultLimits.
func normalizeLimits(l Limits) Limits {
	d := DefaultLimits()
	if l.MaxEntries <= 0 {
		l.MaxEntries = d.MaxEntries
	}
	if l.MaxDepth <= 0 {
		l.MaxDepth = d.MaxDepth
	}
	if l.MaxFileBytes <= 0 {
		l.MaxFileBytes = d.MaxFileBytes
	}
	if l.MaxGoParseFiles <= 0 {
		l.MaxGoParseFiles = d.MaxGoParseFiles
	}
	if l.GitTimeout <= 0 {
		l.GitTimeout = d.GitTimeout
	}
	return l
}

// formatBoundedList joins up to limit entries and summarizes any remainder.
func formatBoundedList(items []string, limit int) string {
	if len(items) <= limit {
		return strings.Join(items, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(items[:limit], ", "), len(items)-limit)
}
