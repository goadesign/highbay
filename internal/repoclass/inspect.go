// This file implements deterministic repository inspection and classification
// over a committed Git tree (when HEAD exists) or a physical working tree.
package repoclass

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/mod/modfile"

	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/gomod"
)

type (
	// serviceDirFacts tracks Go source evidence inside one services/<key>/
	// directory during repository inspection.
	serviceDirFacts struct {
		// hasGoFiles is true when any .go file exists beneath services/<key>/.
		hasGoFiles bool
	}

	// workspaceIndex groups file entries discovered during traversal by manifest,
	// module ownership, and service directory before reading file contents.
	workspaceIndex struct {
		// byPath maps each clean relative path to its discovered fileEntry.
		byPath map[string]fileEntry
		// nestedModDirs maps each nested module directory to its go.mod entry.
		nestedModDirs map[string]fileEntry
		// goWorkSet maps workspace paths to whether they are regular files.
		goWorkSet map[string]bool
		// nonGoEcoSet holds detected root or standalone non-Go ecosystems.
		nonGoEcoSet map[string]bool
		// nonGoSiblingEcoSet holds non-Go ecosystems detected in sibling folders.
		nonGoSiblingEcoSet map[string]bool
		// nonGoSiblingSet holds top-level non-Go sibling folder names.
		nonGoSiblingSet map[string]bool
		// hasHugoConfig is true when a Hugo configuration file sits at root.
		hasHugoConfig bool
		// hasDocsDesignIndex is true when docs/design/index.md exists.
		hasDocsDesignIndex bool
		// hasDiagramJSON is true when diagram/design.json exists.
		hasDiagramJSON bool
		// hasGenDir is true when any file sits under gen/.
		hasGenDir bool
		// evalFiles counts discovered entries under eval/.
		evalFiles int
		// rootNonTestGo holds priority-ordered non-test .go files owned by root.
		rootNonTestGo []fileEntry
		// rootTestGoCount counts *_test.go files owned by root outside gen/.
		rootTestGoCount int
		// genGoFiles holds .go files under gen/ owned by root.
		genGoFiles []fileEntry
		// nestedGoFiles maps each nested module directory to its non-test .go files.
		nestedGoFiles map[string][]fileEntry
		// serviceDirs summarizes each services/<key>/ directory.
		serviceDirs map[string]*serviceDirFacts
		// rootGoModEntry is the root go.mod entry when hasRootGoMod is true.
		rootGoModEntry fileEntry
		// hasRootGoMod is true when go.mod exists directly at the inspected root.
		hasRootGoMod bool
	}

	// goAnalysisResult holds the root-module AST findings and any read/parse
	// failures that prevented complete classification.
	goAnalysisResult struct {
		// v3DesignPkgs maps package directories declaring Goa v3 API or Service.
		v3DesignPkgs map[string]bool
		// unreadablePaths holds every source whose read or parse failed.
		unreadablePaths []FindingPath
		// unreadableExample preserves the first concrete failure.
		unreadableExample string
		// customProtocFiles names sources that set Meta("protoc:cmd").
		customProtocFiles []string
		// legacyGoaFiles names sources that import the older Goa DSL.
		legacyGoaFiles []string
		// pluginFiles names sources that import third-party Goa plugins.
		pluginFiles []string
		// limitHit is true when MaxGoParseFiles stopped Go or gen/ scanning early.
		limitHit bool
	}
)

// Inspect classifies dir using DefaultLimits. It never mutates files, creates
// project state, or runs Go toolchains.
func Inspect(ctx context.Context, dir string) (Inspection, error) {
	return InspectWithLimits(ctx, dir, DefaultLimits())
}

// InspectWithLimits classifies dir using the provided bounded Limits. Any
// traversal bound or unreadable/unparsable root Go source file sets
// ScanComplete to false and returns ClassScanIncomplete rather than guessing a
// repository class.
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

	// Step 1: Probe Git state and load bounded file entries from HEAD or disk.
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
	entries, err := loadWorkspaceEntries(ctx, physDir, gitSnap, limits, &insp)
	if err != nil {
		return Inspection{}, err
	}

	// Step 2: Partition entries by manifest, root/nested module, and service dir.
	// Ancestor workspace files are Git-root-relative. Give committed
	// workspace files under the module the same origin for finding details.
	var goWorkPrefix string
	if insp.Source == SourceCommittedTree {
		goWorkPrefix = gitSnap.Prefix
	}
	idx := indexWorkspaceEntries(entries, gitSnap.AncestorGoWorks, goWorkPrefix)
	insp.Goa.HasGenDir = idx.hasGenDir
	insp.GoldenPath.HasDesignDocs = idx.hasDocsDesignIndex
	insp.GoldenPath.HasDiagramJSON = idx.hasDiagramJSON
	insp.Backend.NonGoSiblings = sortedKeys(idx.nonGoSiblingSet)

	// Step 3: Build bounded file readers over batched Git blobs or os.Root.
	readFile, readHeader, closeReader, err := openEntryReader(ctx, physDir, gitSnap, idx, limits)
	if err != nil {
		return Inspection{}, err
	}
	defer func() {
		if closeReader != nil {
			err = errors.Join(err, closeReader())
		}
	}()

	// Step 4: Parse root go.mod and inspect nested modules.
	rootModFile, rootModUnreadableErr := parseRootModule(idx, readFile, &insp)
	rootIsValidGo := rootModFile != nil && len(idx.rootNonTestGo) > 0
	inspectNestedModules(idx, rootModFile, rootIsValidGo, readFile, limits, &insp)

	// Step 5: Handle incomplete traversal, non-Go folders, and empty/new folders.
	if !rootIsValidGo {
		classifyNonGoOrNew(physDir, idx, gitSnap, rootModUnreadableErr, &insp)
		return insp, nil
	}

	// Step 6: Parse root Go source and gen/ headers, refusing to guess on gaps.
	analysis := analyzeRootGoSources(idx, readFile, readHeader, limits, &insp)

	// Step 7: Determine immutable Class; any incomplete scan stays scan_incomplete.
	switch {
	case !insp.ScanComplete:
		insp.Class = ClassScanIncomplete
	case len(insp.Goa.V3DesignPackages) == 0:
		insp.Class = ClassGo
	case len(insp.Goa.ServiceDesignKeys) > 0 &&
		len(insp.Goa.OutsideServiceDesignPackages) == 0 &&
		(insp.Goa.RootDeclaresAPI || analysis.v3DesignPkgs["design"]):
		insp.Class = ClassGoaGoldenPath
	default:
		insp.Class = ClassGoaOffPath
	}

	// Step 8: Populate orthogonal readiness findings.
	populateFindings(&insp, idx, analysis)
	return insp, nil
}

// loadWorkspaceEntries returns bounded entries from HEAD (when committed) or
// the symlink-safe working-tree walker, setting Source and traversal bounds on insp.
func loadWorkspaceEntries(
	ctx context.Context, physDir string, gitSnap gitSnapshot, limits Limits, insp *Inspection,
) ([]fileEntry, error) {
	if gitSnap.Baseline.HasHead {
		insp.Source = SourceCommittedTree
		insp.ScanComplete = gitSnap.ScanComplete
		insp.IncompleteAt = gitSnap.IncompleteAt
		entries := make([]fileEntry, 0, len(gitSnap.Entries))
		for _, e := range gitSnap.Entries {
			entries = append(entries, fileEntry{
				RelPath:     e.RelPath,
				Regular:     e.regular(),
				Symlink:     e.Mode == "120000",
				GitObjectID: e.ObjectID,
			})
		}
		return entries, nil
	}
	insp.Source = SourceWorkingTree
	walkSnap, err := walkWorkingTree(ctx, physDir, limits)
	if err != nil {
		return nil, err
	}
	insp.ScanComplete = walkSnap.ScanComplete
	insp.IncompleteAt = walkSnap.IncompleteAt
	return walkSnap.Entries, nil
}

// indexWorkspaceEntries partitions discovered paths into manifests, root/nested
// Go source files, service directories, and non-Go ecosystem signals without
// reading any file contents. Only Go workspace finding paths use goWorkPrefix;
// module lookups keep each entry's original path.
func indexWorkspaceEntries(
	entries []fileEntry, ancestorGoWorks []gitEntry, goWorkPrefix string,
) workspaceIndex {
	idx := workspaceIndex{
		byPath:             make(map[string]fileEntry, len(entries)),
		nestedModDirs:      make(map[string]fileEntry),
		goWorkSet:          make(map[string]bool),
		nonGoEcoSet:        make(map[string]bool),
		nonGoSiblingEcoSet: make(map[string]bool),
		nonGoSiblingSet:    make(map[string]bool),
		rootNonTestGo:      make([]fileEntry, 0, 64),
		genGoFiles:         make([]fileEntry, 0, 32),
		serviceDirs:        make(map[string]*serviceDirFacts),
	}
	for _, anc := range ancestorGoWorks {
		idx.goWorkSet[anc.RelPath] = anc.regular()
	}

	for _, e := range entries {
		idx.byPath[e.RelPath] = e
		base := path.Base(e.RelPath)
		dirRel := path.Dir(e.RelPath)
		if dirRel == "." {
			dirRel = ""
		}

		if base == "go.work" || base == "go.work.sum" {
			idx.goWorkSet[path.Join(goWorkPrefix, e.RelPath)] = e.Regular
		}
		if base == "go.mod" && dirRel != "" {
			idx.nestedModDirs[dirRel] = e
		}
		if dirRel == "" {
			if eco, ok := nonGoManifestEcosystem[base]; ok {
				idx.nonGoEcoSet[eco] = true
			}
			if base == "hugo.toml" || base == "hugo.yaml" || base == "hugo.json" || base == "config.toml" {
				idx.hasHugoConfig = true
			}
			if strings.HasSuffix(base, ".csproj") || strings.HasSuffix(base, ".sln") {
				idx.nonGoEcoSet["dotnet"] = true
			}
		} else {
			top := topDir(e.RelPath)
			if eco, ok := nonGoManifestEcosystem[base]; ok && top != "services" && !strings.HasPrefix(top, ".") {
				idx.nonGoSiblingSet[top] = true
				idx.nonGoSiblingEcoSet[eco] = true
			}
		}
		if eco, ok := nonGoSourceExts[path.Ext(base)]; ok {
			if dirRel == "" || !strings.HasPrefix(topDir(e.RelPath), ".") {
				idx.nonGoEcoSet[eco] = true
			}
		}
		if e.RelPath == "docs/design/index.md" {
			idx.hasDocsDesignIndex = true
		}
		if e.RelPath == "diagram/design.json" {
			idx.hasDiagramJSON = true
		}
		if strings.HasPrefix(e.RelPath, "gen/") {
			idx.hasGenDir = true
		}
		if strings.HasPrefix(e.RelPath, "eval/") {
			idx.evalFiles++
		}
	}

	idx.nestedGoFiles = make(map[string][]fileEntry, len(idx.nestedModDirs))
	for _, e := range entries {
		if strings.HasPrefix(e.RelPath, "services/") {
			parts := strings.Split(e.RelPath, "/")
			if len(parts) >= 3 && parts[1] != "" {
				svcKey := parts[1]
				sf := idx.serviceDirs[svcKey]
				if sf == nil {
					sf = &serviceDirFacts{}
					idx.serviceDirs[svcKey] = sf
				}
				if strings.HasSuffix(e.RelPath, ".go") {
					sf.hasGoFiles = true
				}
			}
		}
		if !strings.HasSuffix(e.RelPath, ".go") {
			continue
		}
		owner := owningNestedModule(e.RelPath, idx.nestedModDirs)
		if owner != "" {
			if !strings.HasSuffix(e.RelPath, "_test.go") {
				idx.nestedGoFiles[owner] = append(idx.nestedGoFiles[owner], e)
			}
			continue
		}
		if strings.HasPrefix(e.RelPath, "gen/") {
			idx.genGoFiles = append(idx.genGoFiles, e)
			continue
		}
		if strings.HasSuffix(e.RelPath, "_test.go") {
			idx.rootTestGoCount++
			continue
		}
		idx.rootNonTestGo = append(idx.rootNonTestGo, e)
	}
	sortGoEntriesByPriority(idx.rootNonTestGo)
	idx.rootGoModEntry, idx.hasRootGoMod = idx.byPath["go.mod"]
	return idx
}

// openEntryReader returns bounded regular-file readers backed by one batched
// `git cat-file --batch` call (for HEAD) or `os.OpenRoot` (for working trees).
// readFile enforces MaxFileBytes for full source/manifest reads; readHeader
// reads only the leading generatedHeaderReadBytes prefix for header checks.
func openEntryReader(
	ctx context.Context, physDir string, gitSnap gitSnapshot, idx workspaceIndex, limits Limits,
) (readFile, readHeader func(fileEntry) ([]byte, error), closeFn func() error, err error) {
	if !gitSnap.Baseline.HasHead {
		osRoot, err := os.OpenRoot(physDir)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("open workspace root %s: %w", physDir, err)
		}
		readFile = func(entry fileEntry) ([]byte, error) {
			if !entry.Regular {
				return nil, errFileNotRegular
			}
			return readBoundedRegularFile(osRoot, entry.RelPath, limits.MaxFileBytes)
		}
		readHeader = func(entry fileEntry) ([]byte, error) {
			if !entry.Regular {
				return nil, errFileNotRegular
			}
			return readRegularFilePrefix(osRoot, entry.RelPath, generatedHeaderReadBytes)
		}
		return readFile, readHeader, osRoot.Close, nil
	}

	ids := make([]string, 0,
		1+len(idx.nestedModDirs)+min(len(idx.rootNonTestGo), limits.MaxGoParseFiles)+min(len(idx.genGoFiles), limits.MaxGoParseFiles))
	fullIDs := make(map[string]bool)
	headerOnly := make(map[string]bool)
	addFullBlob := func(e fileEntry) {
		if e.Regular && e.GitObjectID != "" {
			ids = append(ids, e.GitObjectID)
			fullIDs[e.GitObjectID] = true
			delete(headerOnly, e.GitObjectID)
		}
	}
	addHeaderBlob := func(e fileEntry) {
		if e.Regular && e.GitObjectID != "" {
			ids = append(ids, e.GitObjectID)
			if !fullIDs[e.GitObjectID] {
				headerOnly[e.GitObjectID] = true
			}
		}
	}
	if idx.hasRootGoMod {
		addFullBlob(idx.rootGoModEntry)
	}
	for _, modEntry := range idx.nestedModDirs {
		addFullBlob(modEntry)
	}
	for i := 0; i < len(idx.rootNonTestGo) && i < limits.MaxGoParseFiles; i++ {
		addFullBlob(idx.rootNonTestGo[i])
	}
	// Fetch nested module Go blobs only when root cannot be a valid Go module, so
	// candidate ranking works without reading unrelated nested blobs on Go roots.
	if !idx.hasRootGoMod || !idx.rootGoModEntry.Regular || len(idx.rootNonTestGo) == 0 {
		for _, files := range idx.nestedGoFiles {
			for i := 0; i < len(files) && i < limits.MaxGoParseFiles; i++ {
				addFullBlob(files[i])
			}
		}
	}
	for i := 0; i < len(idx.genGoFiles) && i < limits.MaxGoParseFiles; i++ {
		addHeaderBlob(idx.genGoFiles[i])
	}
	blobCache, oversized, err := readGitBlobs(
		ctx, gitSnap.GitRoot, limits.GitTimeout, ids, limits.MaxFileBytes, headerOnly, generatedHeaderReadBytes,
	)
	if err != nil {
		return nil, nil, nil, err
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
	return readFile, readFile, nil, nil
}

// parseRootModule parses root go.mod (preserving replace directives), populates
// insp.Module, and detects Hugo-only root go.mod files.
func parseRootModule(
	idx workspaceIndex, readFile func(fileEntry) ([]byte, error), insp *Inspection,
) (*modfile.File, error) {
	var rootModFile *modfile.File
	var rootModUnreadableErr error
	if idx.hasRootGoMod {
		raw, rErr := readFile(idx.rootGoModEntry)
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
	if rootModUnreadableErr != nil {
		addFinding(insp, FindingUnreadableGoMod, SeverityBlocker,
			"Root go.mod cannot be read",
			fmt.Sprintf("Highbay could not read the module manifest: %v.", findingFileError(rootModUnreadableErr)),
			findingEntryPath(insp, idx.rootGoModEntry))
	}
	if rootModFile != nil {
		mf := &ModuleFacts{
			Path:            rootModFile.Module.Mod.Path,
			RootGoFileCount: len(idx.rootNonTestGo),
			GoWorkPaths:     sortedKeys(idx.goWorkSet),
		}
		if rootModFile.Go != nil {
			mf.GoVersion = rootModFile.Go.Version
		}
		for _, req := range rootModFile.Require {
			if req.Mod.Path == goaV3ModulePath && !req.Indirect {
				mf.DirectGoaV3Version = req.Mod.Version
			}
			if strings.Contains(req.Mod.Path, "docsy") || strings.Contains(req.Mod.Path, "hugo") {
				if len(idx.rootNonTestGo) == 0 {
					idx.nonGoEcoSet["hugo"] = true
				}
			}
		}
		for _, rep := range rootModFile.Replace {
			if rep.New.Version != "" {
				continue
			}
			dir, inside := gomod.LocalReplacementDir(rep.New.Path)
			if !inside || !idx.nestedModDirs[dir].Regular {
				mf.InvalidLocalReplacements = append(mf.InvalidLocalReplacements, fmt.Sprintf("%s => %s", rep.Old.Path, rep.New.Path))
			}
		}
		slices.Sort(mf.InvalidLocalReplacements)
		insp.Module = mf
	} else if idx.hasHugoConfig && len(idx.rootNonTestGo) == 0 {
		idx.nonGoEcoSet["hugo"] = true
	}
	return rootModFile, rootModUnreadableErr
}

// inspectNestedModules separates Highbay's eval/ module from foreign nested Go
// modules and ranks candidate nested backends when the root is not a Go module.
func inspectNestedModules(
	idx workspaceIndex, rootModFile *modfile.File, rootIsValidGo bool,
	readFile func(fileEntry) ([]byte, error), limits Limits, insp *Inspection,
) {
	for modDir, modEntry := range idx.nestedModDirs {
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
		if !rootIsValidGo {
			goFiles := idx.nestedGoFiles[modDir]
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
	sort.Slice(insp.CandidateModules, func(i, j int) bool {
		if insp.CandidateModules[i].HasServingSignal != insp.CandidateModules[j].HasServingSignal {
			return insp.CandidateModules[i].HasServingSignal
		}
		return insp.CandidateModules[i].RelDir < insp.CandidateModules[j].RelDir
	})
	if idx.evalFiles > 0 && !insp.GoldenPath.HasEvalModule {
		insp.GoldenPath.HasNonHighbayEvalDir = true
	}
	if !rootIsValidGo {
		for eco := range idx.nonGoSiblingEcoSet {
			idx.nonGoEcoSet[eco] = true
		}
		insp.NonGoEcosystems = sortedKeys(idx.nonGoEcoSet)
	}
}

// classifyNonGoOrNew classifies a workspace without a valid root Go module into
// ClassScanIncomplete, ClassNew, or ClassNotGo with exact readiness findings.
func classifyNonGoOrNew(
	physDir string, idx workspaceIndex, gitSnap gitSnapshot, rootModUnreadableErr error, insp *Inspection,
) {
	if !insp.ScanComplete {
		insp.Class = ClassScanIncomplete
		addFinding(insp, FindingScanIncomplete, SeverityBlocker,
			"Repository scan reached its bound",
			fmt.Sprintf("Stopped scanning at %s before establishing a Go module at %s.", insp.IncompleteAt, physDir))
		return
	}
	if rootModUnreadableErr != nil {
		insp.Class = ClassNotGo
		return
	}
	rootAnyGoCount := len(idx.rootNonTestGo) + idx.rootTestGoCount + len(idx.genGoFiles)
	if !idx.hasRootGoMod && rootAnyGoCount > 0 {
		if gitSnap.AncestorGoModDir != "" {
			insp.EnclosingModuleDir = gitSnap.AncestorGoModDir
			addFinding(insp, FindingMissingGoMod, SeverityBlocker,
				"Folder is inside an enclosing Go module",
				fmt.Sprintf("This folder has Go source but no local go.mod. Open Highbay at the enclosing Go module root, %s.", gitSnap.AncestorGoModDir),
				gitSnap.AncestorGoModFile)
		} else {
			addFinding(insp, FindingMissingGoMod, SeverityBlocker,
				"Go source files found without go.mod",
				"Found Go source files without a root go.mod; initialize and commit go.mod before opening Highbay here.")
		}
	}
	if !idx.hasRootGoMod && rootAnyGoCount == 0 && len(idx.nestedModDirs) == 0 &&
		len(insp.NonGoEcosystems) == 0 && len(insp.CandidateModules) == 0 && len(insp.Backend.NonGoSiblings) == 0 {
		insp.Class = ClassNew
		if insp.Git.HasHead {
			addFinding(insp, FindingExistingGitHeadOnNew, SeverityInfo,
				"Start from the existing files",
				"Highbay adds the starter to your current branch and keeps your existing commits.")
		}
		if insp.Git.UncommittedGoMod {
			addFinding(insp, FindingUncommittedGoMod, SeverityWarning,
				"Uncommitted go.mod in working tree",
				"Commit your initial go.mod and Go source files so Highbay classifies your Go module from HEAD.")
		}
		if insp.UnbornRoot() && insp.Git.Dirty {
			addFinding(insp, FindingUncommittedChanges, SeverityBlocker,
				"Files staged for the first commit",
				"Commit or unstage the staged files before initializing this Git repository.")
		} else if insp.Git.Dirty {
			addFinding(insp, FindingUncommittedChanges, SeverityWarning,
				"Uncommitted changes in working tree",
				"Commit or stash local working-tree changes before starting a Build.")
		}
		return
	}
	insp.Class = ClassNotGo
	if insp.Git.UncommittedGoMod {
		addFinding(insp, FindingUncommittedGoMod, SeverityWarning,
			"Uncommitted go.mod in working tree",
			"Commit go.mod and your Go source files before opening Highbay here.")
	}
}

// analyzeRootGoSources parses prioritized root Go files and gen/ headers. Any
// read failure, parse failure, or file-budget truncation marks insp.ScanComplete
// false so InspectWithLimits reports ClassScanIncomplete instead of guessing.
func analyzeRootGoSources(
	idx workspaceIndex, readFile, readHeader func(fileEntry) ([]byte, error), limits Limits, insp *Inspection,
) goAnalysisResult {
	res := goAnalysisResult{v3DesignPkgs: make(map[string]bool)}
	serviceDesignKeys := make(map[string]bool)
	var serviceDesignCalls []goaServiceCall
	var rootServiceCalls []goaServiceCall
	outsideSvcDesignPkgs := make(map[string]bool)
	legacyGoaPkgs := make(map[string]bool)
	thirdPartyPlugins := make(map[string]bool)
	mainPkgs := make(map[string]bool)
	servingPkgs := make(map[string]bool)
	modulePath := ""
	if insp.Module != nil {
		modulePath = insp.Module.Path
	}

	recordUnreadable := func(entry fileEntry, err error) {
		insp.ScanComplete = false
		if insp.IncompleteAt == "" {
			insp.IncompleteAt = entry.RelPath
		}
		name := findingPath(insp, entry.RelPath)
		if res.unreadableExample == "" {
			res.unreadableExample = fmt.Sprintf("For %s, Highbay first reported %s.", name, findingFileError(err))
		}
		res.unreadablePaths = append(res.unreadablePaths, FindingPath{
			Path: name, Regular: entry.Regular,
		})
	}

	fset := token.NewFileSet()
	parsedCount := 0
	for _, entry := range idx.rootNonTestGo {
		if parsedCount >= limits.MaxGoParseFiles {
			insp.ScanComplete = false
			res.limitHit = true
			if insp.IncompleteAt == "" {
				insp.IncompleteAt = entry.RelPath
			}
			break
		}
		src, rErr := readFile(entry)
		if rErr != nil {
			recordUnreadable(entry, rErr)
			continue
		}
		parsedCount++
		impFile, pErr := parser.ParseFile(fset, entry.RelPath, src, parser.ImportsOnly)
		if pErr != nil {
			recordUnreadable(entry, pErr)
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
				res.pluginFiles = append(res.pluginFiles, findingEntryPath(insp, entry))
			case isLegacyGoaDSLImport(impPath):
				legacyGoaPkgs[pkgDir] = true
				res.legacyGoaFiles = append(res.legacyGoaFiles, findingEntryPath(insp, entry))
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
				recordUnreadable(entry, fullErr)
				continue
			}
			if importsGoaV3 {
				facts := inspectGoaDSLFile(fullFile, pkgDir, modulePath)
				if facts.customProtoc {
					insp.Goa.CustomProtocCmd = true
					res.customProtocFiles = append(res.customProtocFiles, findingEntryPath(insp, entry))
				}
				if facts.declAPI || facts.declService {
					res.v3DesignPkgs[pkgDir] = true
				}
				if facts.declAPI && pkgDir == "design" {
					insp.Goa.RootDeclaresAPI = true
				}
				if facts.declService {
					if svcKey, ok := serviceDesignKeyForPkg(pkgDir); ok {
						serviceDesignKeys[svcKey] = true
						serviceDesignCalls = append(serviceDesignCalls, facts.services...)
					} else if pkgDir == "design" {
						rootServiceCalls = append(rootServiceCalls, facts.services...)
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
	if len(rootServiceCalls) > 0 {
		constCache := resolveReferencedStringConsts(fset, idx.rootNonTestGo, readFile, serviceDesignCalls, rootServiceCalls)
		declaredServiceNames := make(map[string]bool, len(serviceDesignCalls))
		for _, sc := range serviceDesignCalls {
			if resolved := resolveServiceCallName(sc, constCache); resolved != "" {
				declaredServiceNames[resolved] = true
			}
		}
		for _, sc := range rootServiceCalls {
			resolved := resolveServiceCallName(sc, constCache)
			if !sc.annotationOnly || resolved == "" || !declaredServiceNames[resolved] {
				outsideSvcDesignPkgs["design"] = true
				break
			}
		}
	}

	genChecked := 0
	for _, entry := range idx.genGoFiles {
		if genChecked >= limits.MaxGoParseFiles {
			insp.ScanComplete = false
			res.limitHit = true
			if insp.IncompleteAt == "" {
				insp.IncompleteAt = entry.RelPath
			}
			break
		}
		src, rErr := readHeader(entry)
		if rErr != nil {
			recordUnreadable(entry, rErr)
			continue
		}
		genChecked++
		if !hasGeneratedGoHeader(src) {
			insp.Goa.UnmarkedGenFiles = append(insp.Goa.UnmarkedGenFiles, entry.RelPath)
		}
	}
	slices.Sort(insp.Goa.UnmarkedGenFiles)

	insp.Goa.V3DesignPackages = sortedKeys(res.v3DesignPkgs)
	insp.Goa.ServiceDesignKeys = sortedKeys(serviceDesignKeys)
	insp.Goa.OutsideServiceDesignPackages = sortedKeys(outsideSvcDesignPkgs)
	insp.Goa.LegacyV1V2Packages = sortedKeys(legacyGoaPkgs)
	insp.Goa.ThirdPartyPlugins = sortedKeys(thirdPartyPlugins)
	insp.Backend.MainPackages = sortedKeys(mainPkgs)
	insp.Backend.ServingPackages = sortedKeys(servingPkgs)

	for svcKey, sf := range idx.serviceDirs {
		switch {
		case !sf.hasGoFiles:
			insp.Backend.NonGoServices = append(insp.Backend.NonGoServices, svcKey)
		case serviceDesignKeys[svcKey]:
		default:
			insp.Backend.UnadoptedGoServices = append(insp.Backend.UnadoptedGoServices, svcKey)
		}
	}
	slices.Sort(insp.Backend.NonGoServices)
	slices.Sort(insp.Backend.UnadoptedGoServices)
	return res
}

// populateFindings appends all orthogonal readiness findings for a Go module.
func populateFindings(insp *Inspection, idx workspaceIndex, analysis goAnalysisResult) {
	if analysis.unreadableExample != "" {
		remedy := "Fix or remove the affected files before checking again."
		if insp.Source == SourceCommittedTree {
			remedy = "Fix or remove the affected files and commit before checking again."
		}
		addFindingWithPaths(insp, FindingUnreadableGoFile, SeverityBlocker,
			"Go source files could not be read or parsed",
			remedy+" "+analysis.unreadableExample,
			analysis.unreadablePaths)
	}
	if !insp.ScanComplete && (analysis.limitHit || analysis.unreadableExample == "") {
		addFinding(insp, FindingScanIncomplete, SeverityBlocker,
			"Repository scan reached its bound",
			fmt.Sprintf("Stopped scanning additional files at %s before establishing the full module layout.", insp.IncompleteAt))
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
		paths := make([]FindingPath, 0, len(insp.Module.GoWorkPaths))
		for _, name := range insp.Module.GoWorkPaths {
			paths = append(paths, FindingPath{Path: name, Regular: idx.goWorkSet[name]})
		}
		title := "Go workspace file present"
		detail := "Highbay tests this module on its own. Leave these paths out of the first commit. You can keep local copies."
		if insp.Source == SourceCommittedTree {
			title = "Committed Go workspace file present"
			detail = "Highbay tests this module on its own. Stop tracking these files in Git, then commit. You can keep local copies."
		}
		addFindingWithPaths(insp, FindingGoWorkPresent, SeverityBlocker, title, detail, paths)
	}
	if insp.Module != nil && len(insp.Module.InvalidLocalReplacements) > 0 {
		addFinding(insp, FindingLocalReplace, SeverityBlocker,
			"Local replacement cannot be read inside this module",
			fmt.Sprintf("These go.mod replacements need a clean relative directory with its own go.mod inside the selected module: %s.", formatBoundedList(insp.Module.InvalidLocalReplacements, 5)),
			findingEntryPath(insp, idx.rootGoModEntry))
	}
	if insp.Class == ClassGo && len(insp.Backend.ServingPackages) == 0 {
		addFinding(insp, FindingNoServingEntrypoint, SeverityWarning,
			"No serving entrypoint detected",
			"Found Go source files without an auto-detected HTTP, gRPC, MCP, or worker server. Confirm in Discover whether to adopt or wrap this codebase as a backend service.")
	}
	if len(insp.Goa.LegacyV1V2Packages) > 0 {
		addFinding(insp, FindingLegacyGoa, SeverityInfo,
			"Legacy Goa v1/v2 design detected",
			fmt.Sprintf("Found pre-v3 Goa DSL imports in %s. Highbay requires Goa v3 designs; use these packages as reference when planning how to adopt this repository.", formatBoundedList(insp.Goa.LegacyV1V2Packages, 5)),
			analysis.legacyGoaFiles...)
	}
	if insp.Goa.CustomProtocCmd {
		addFinding(insp, FindingCustomProtocCmd, SeverityBlocker,
			"Design sets custom protoc:cmd",
			`Highbay uses its own pinned protobuf toolchain. Remove Meta("protoc:cmd", ...) before generating.`,
			analysis.customProtocFiles...)
	}
	if len(insp.Goa.ThirdPartyPlugins) > 0 {
		addFinding(insp, FindingThirdPartyGoaPlugin, SeverityWarning,
			"Third-party Goa DSL plugins imported",
			fmt.Sprintf("Design imports %s; verify plugin compatibility with Highbay's generator before Build.", formatBoundedList(insp.Goa.ThirdPartyPlugins, 5)),
			analysis.pluginFiles...)
	}
	if len(insp.Goa.UnmarkedGenFiles) > 0 {
		files := make([]string, 0, len(insp.Goa.UnmarkedGenFiles))
		for _, name := range insp.Goa.UnmarkedGenFiles {
			files = append(files, findingEntryPath(insp, idx.byPath[name]))
		}
		addFinding(insp, FindingUnmarkedGenFiles, SeverityWarning,
			"Unmarked Go files inside gen/",
			"Highbay replaces gen/ during generation. Review these Go files, which lack a generated header.", files...)
	}
	if insp.GoldenPath.HasNonHighbayEvalDir {
		addFinding(insp, FindingNonHighbayEvalDir, SeverityWarning,
			"Existing eval/ directory is not a Highbay test module",
			"Found files under eval/ without an eval/go.mod matching <module>/eval. Configure highbay verification set or move the existing eval/ package before adopting Highbay's evaluator layout.",
			findingEntryPath(insp, idx.nestedModDirs["eval"]))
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
				fmt.Sprintf("Highbay can create or update %s as part of your request.", strings.Join(missing, ", ")))
		}
	}
}

// addFinding records a finding whose named paths are regular files.
func addFinding(
	insp *Inspection, code FindingCode, severity Severity, title, detail string, files ...string,
) {
	var paths []FindingPath
	for _, name := range files {
		paths = append(paths, FindingPath{Path: name, Regular: true})
	}
	addFindingWithPaths(insp, code, severity, title, detail, paths)
}

// addFindingWithPaths keeps the scanner's entry kind attached to each unique API path.
func addFindingWithPaths(
	insp *Inspection, code FindingCode, severity Severity, title, detail string, paths []FindingPath,
) {
	paths = slices.DeleteFunc(paths, func(item FindingPath) bool {
		return item.Path == "" || len(item.Path) > 4096 || !utf8.ValidString(item.Path)
	})
	slices.SortFunc(paths, func(a, b FindingPath) int { return strings.Compare(a.Path, b.Path) })
	paths = slices.CompactFunc(paths, func(a, b FindingPath) bool {
		return a.Path == b.Path
	})
	insp.Findings = append(insp.Findings, ReadinessFinding{
		Code:     code,
		Severity: severity,
		Title:    title,
		Detail:   detail,
		Paths:    paths,
	})
}

// findingEntryPath returns the regular entry's path from the scan's file root.
func findingEntryPath(insp *Inspection, entry fileEntry) string {
	if !entry.Regular {
		return ""
	}
	return findingPath(insp, entry.RelPath)
}

// findingPath expresses a scan entry relative to its committed or local root.
func findingPath(insp *Inspection, name string) string {
	if insp.Source == SourceCommittedTree {
		return path.Join(insp.ModulePrefix, name)
	}
	return name
}

// findingFileError keeps the diagnostic without repeating the file list.
func findingFileError(err error) string {
	var parsed scanner.ErrorList
	if errors.As(err, &parsed) && len(parsed) > 0 {
		first := parsed[0]
		if first.Pos.IsValid() {
			return fmt.Sprintf("line %d, column %d, %s", first.Pos.Line, first.Pos.Column, first.Msg)
		}
		return first.Msg
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err.Error()
	}
	return err.Error()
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
