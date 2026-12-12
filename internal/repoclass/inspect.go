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

type (
	// serviceDirFacts tracks Go source and generated-wiring evidence inside one
	// services/<key>/ directory during repository inspection.
	serviceDirFacts struct {
		// hasGoFiles is true when any .go file exists beneath services/<key>/.
		hasGoFiles bool
		// hasGeneratedWiring is true when services/<key>/dependencies_gen.go exists.
		hasGeneratedWiring bool
		// hasMainEntry is true when services/<key>/cmd/<key>/main.go exists.
		hasMainEntry bool
		// mainEntry holds the file entry for services/<key>/cmd/<key>/main.go.
		mainEntry fileEntry
	}

	// workspaceIndex groups file entries discovered during traversal by manifest,
	// module ownership, and service directory before reading file contents.
	workspaceIndex struct {
		// byPath maps each clean relative path to its discovered fileEntry.
		byPath map[string]fileEntry
		// nestedModDirs maps each nested module directory to its go.mod entry.
		nestedModDirs map[string]fileEntry
		// goWorkSet holds committed or local go.work and go.work.sum paths.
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
		// unreadableFiles lists "path: reason" failures encountered during parsing.
		unreadableFiles []string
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
	idx := indexWorkspaceEntries(entries, gitSnap.AncestorGoWorks)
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
	rootModFile, rootModUnreadableErr := parseRootModule(physDir, idx, readFile, &insp)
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
	populateFindings(&insp, analysis)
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
				Regular:     e.Mode == "100644" || e.Mode == "100755",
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
// reading any file contents.
func indexWorkspaceEntries(entries []fileEntry, ancestorGoWorks []string) workspaceIndex {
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
		idx.goWorkSet[anc] = true
	}

	for _, e := range entries {
		idx.byPath[e.RelPath] = e
		base := path.Base(e.RelPath)
		dirRel := path.Dir(e.RelPath)
		if dirRel == "." {
			dirRel = ""
		}

		if base == "go.work" || base == "go.work.sum" {
			idx.goWorkSet[e.RelPath] = true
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
	for _, sf := range idx.serviceDirs {
		if sf.hasMainEntry {
			addFullBlob(sf.mainEntry)
		}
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
	physDir string, idx workspaceIndex, readFile func(fileEntry) ([]byte, error), insp *Inspection,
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
			fmt.Sprintf("Highbay could not parse go.mod at %s: %v", physDir, rootModUnreadableErr))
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
			if rep.New.Version == "" || isLocalReplacePath(rep.New.Path) {
				mf.LocalReplaces = append(mf.LocalReplaces, fmt.Sprintf("%s => %s", rep.Old.Path, rep.New.Path))
			}
		}
		slices.Sort(mf.LocalReplaces)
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
		if insp.Module != nil {
			insp.Module.NestedModules = append(insp.Module.NestedModules, modDir)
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
	if insp.Module != nil {
		slices.Sort(insp.Module.NestedModules)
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
				fmt.Sprintf("Found Go source files here without a local go.mod; open Highbay from the enclosing Go module root at %s.", gitSnap.AncestorGoModDir))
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

	recordUnreadable := func(relPath string, err error) {
		insp.ScanComplete = false
		if insp.IncompleteAt == "" {
			insp.IncompleteAt = relPath
		}
		res.unreadableFiles = append(res.unreadableFiles, fmt.Sprintf("%s (%v)", relPath, err))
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
			recordUnreadable(entry.RelPath, rErr)
			continue
		}
		parsedCount++
		impFile, pErr := parser.ParseFile(fset, entry.RelPath, src, parser.ImportsOnly)
		if pErr != nil {
			recordUnreadable(entry.RelPath, pErr)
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
				recordUnreadable(entry.RelPath, fullErr)
				continue
			}
			if importsGoaV3 {
				facts := inspectGoaDSLFile(fullFile, pkgDir, modulePath)
				if facts.customProtoc {
					insp.Goa.CustomProtocCmd = true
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
			recordUnreadable(entry.RelPath, rErr)
			continue
		}
		genChecked++
		if !hasGeneratedGoHeader(src) {
			insp.Goa.UnmarkedGenFiles = append(insp.Goa.UnmarkedGenFiles, entry.RelPath)
		}
	}
	slices.Sort(insp.Goa.UnmarkedGenFiles)
	slices.Sort(res.unreadableFiles)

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
	return res
}

// populateFindings appends all orthogonal readiness findings for a Go module.
func populateFindings(insp *Inspection, analysis goAnalysisResult) {
	if len(analysis.unreadableFiles) > 0 {
		where := ""
		remedy := "fix or remove those files before Highbay can classify this module."
		if insp.Source == SourceCommittedTree {
			where = " in the committed tree"
			remedy = "fix or remove those files and commit before Highbay can classify this module."
		}
		addFinding(insp, FindingUnreadableGoFile, SeverityBlocker,
			"Go source files could not be read or parsed",
			fmt.Sprintf("Could not read or parse %s%s; %s", formatBoundedList(analysis.unreadableFiles, 5), where, remedy))
	}
	if !insp.ScanComplete && (analysis.limitHit || len(analysis.unreadableFiles) == 0) {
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
				fmt.Sprintf("Highbay can create or update %s as part of your request.", strings.Join(missing, ", ")))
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
