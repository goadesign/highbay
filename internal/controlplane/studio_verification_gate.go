// This file enforces candidate-vs-base contract integrity for Studio
// verification and live target launches and derives multi-binary Studio service
// plans from the immutable build base's generated import inventory.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"go/scanner"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/gomod"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testwriter"
)

const (
	// maxGateFindingsShown bounds how many contract gate diffs or importguard
	// findings a single Conflict refusal names in full.
	maxGateFindingsShown = 10
	// studioGateCompileTimeout bounds candidate design dependency re-evaluation
	// and import boundary inspection independently of fast Git metadata reads.
	studioGateCompileTimeout = 2 * time.Minute
)

// studioServiceBinariesAt derives the multi-binary service command map for a
// Studio build from the immutable baseCommit's gen/highbay_imports.json.
func studioServiceBinariesAt(
	ctx context.Context, repoRoot, prefix, baseCommit string,
) (map[string]string, error) {
	invPath := path.Join(prefix, importguard.InventoryPath)
	raw, found, err := readGitBlob(ctx, repoRoot, baseCommit, invPath)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, &layoutRefusal{
			reason:  refusedNoLayout,
			commit:  baseCommit,
			actor:   builderActs,
			missing: "Studio build base has no regular file " + invPath,
		}
	}
	inv, err := importguard.ParseInventory(raw)
	if err != nil {
		return nil, &layoutRefusal{
			reason:  refusedNoLayout,
			commit:  baseCommit,
			actor:   builderActs,
			missing: fmt.Sprintf("Studio build base %s is invalid: %v", invPath, err),
		}
	}
	if len(inv) == 0 {
		return nil, &layoutRefusal{
			reason:  refusedNoLayout,
			commit:  baseCommit,
			actor:   builderActs,
			missing: invPath + " declares no services",
		}
	}
	binaries := serviceBinaries(inv)
	if len(binaries) == 0 {
		return nil, &layoutRefusal{
			reason: refusedNoLayout, commit: baseCommit, actor: builderActs,
			missing: invPath + " declares no service commands for the tests",
		}
	}
	return binaries, nil
}

// serviceBinaries derives the candidate build packages from the exact service
// locations. Library implementations have no command to build.
func serviceBinaries(inventory importguard.Inventory) map[string]string {
	binaries := make(map[string]string, len(inventory))
	for key, service := range inventory {
		if service.Composition != importguard.ProjectServiceWithoutCommand {
			binaries[key] = "./" + service.Command
		}
	}
	return binaries
}

// ancestorDirs returns every repository-relative ancestor directory strictly
// above cleanPrefix (for example, "a/b" -> ["", "a"]).
func ancestorDirs(cleanPrefix string) []string {
	if cleanPrefix == "" || cleanPrefix == "." {
		return nil
	}
	parts := strings.Split(cleanPrefix, "/")
	out := make([]string, 0, len(parts))
	out = append(out, "")
	for i := 0; i < len(parts)-1; i++ {
		out = append(out, strings.Join(parts[:i+1], "/"))
	}
	return out
}

// lsCommittedTreeEntries lists every committed file under prefix in commit,
// keyed by module-relative slash path.
func lsCommittedTreeEntries(
	ctx context.Context, repo, commit, prefix string,
) (map[string]committedTreeEntry, error) {
	directory := strings.TrimSuffix(prefix, "/")
	if directory == "." {
		directory = ""
	}
	entries := make(map[string]committedTreeEntry)
	err := gitread.WalkTree(ctx, repo, commit, directory, func(entry gitread.TreeEntry) {
		entries[entry.Path] = committedTreeEntry{mode: entry.Mode, oid: entry.ObjectID}
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// diffContractClosureEntries enforces full directory-tree immutability across
// design/, diagram/, gen/, services/<svc>/design/, and docs/design/ between
// base and candidate, and forbids non-regular entries
// (symlinks or submodules) at those closure ancestor roots.
func diffContractClosureEntries(base, cand map[string]committedTreeEntry, entryDir string) []string {
	isImmutableTreePath := func(rel string) bool {
		for dir := path.Dir(rel); dir != "."; dir = path.Dir(dir) {
			if base[path.Join(dir, "go.mod")].regular() {
				return false
			}
		}
		if designeval.IsGoaEntryGoFile(rel, entryDir) ||
			strings.HasPrefix(rel, "design/") ||
			strings.HasPrefix(rel, "diagram/") ||
			strings.HasPrefix(rel, "gen/") ||
			strings.HasPrefix(rel, "docs/design/") {
			return true
		}
		parts := strings.Split(rel, "/")
		return len(parts) >= 4 && parts[0] == "services" && parts[1] != "" && parts[2] == "design"
	}
	isProtectedDir := func(rel string) bool {
		return designeval.IsContractClosureDirPath(rel, entryDir) ||
			rel == "docs" ||
			rel == "docs/design" ||
			strings.HasPrefix(rel, "docs/design/")
	}
	var diffs []string
	seen := make(map[string]bool)
	for rel, bEntry := range base {
		if !isImmutableTreePath(rel) {
			continue
		}
		seen[rel] = true
		cEntry, ok := cand[rel]
		if !ok || cEntry != bEntry || !cEntry.regular() {
			diffs = append(diffs, rel)
		}
	}
	for rel, cEntry := range cand {
		if seen[rel] || cEntry.mode == "" {
			continue
		}
		if isImmutableTreePath(rel) {
			diffs = append(diffs, rel)
			continue
		}
		if !cEntry.regular() && isProtectedDir(rel) {
			diffs = append(diffs, rel)
		}
	}
	slices.Sort(diffs)
	return diffs
}

// nestedModuleDirs finds committed module roots below the selected module.
func nestedModuleDirs(entries map[string]committedTreeEntry) []string {
	var dirs []string
	for name, file := range entries {
		if name != "go.mod" && path.Base(name) == "go.mod" && file.regular() {
			dirs = append(dirs, path.Dir(name))
		}
	}
	slices.Sort(dirs)
	return dirs
}

// diffDesignDeps returns sorted package directories and module paths whose effective DesignDeps digest
// differs between want and got.
func diffDesignDeps(want, got map[string]string) []string {
	var diffs []string
	for mod, digest := range want {
		if got[mod] != digest {
			diffs = append(diffs, mod)
		}
	}
	for mod := range got {
		if _, ok := want[mod]; !ok {
			diffs = append(diffs, mod)
		}
	}
	slices.Sort(diffs)
	return diffs
}

// formatBoundedPaths formats up to maxGateFindingsShown quoted file names.
func formatBoundedPaths(paths []string) string {
	shown := paths[:min(len(paths), maxGateFindingsShown)]
	names := make([]string, len(shown))
	for i, p := range shown {
		names[i] = testwriter.ShownName(p)
	}
	list := strings.Join(names, ", ")
	if rest := len(paths) - len(shown); rest > 0 {
		list = fmt.Sprintf("%s (and %d more)", list, rest)
	}
	return list
}

// checkStudioCandidateContracts enforces full candidate-vs-base contract
// integrity before VerifyChange or StartLiveTarget builds a Studio candidate:
//   - forbids committed go.work and go.work.sum at repo root, prefix ancestors,
//     and anywhere under the module;
//   - verifies authored files (including docs/design/**) match
//     both the agreed saved design and the immutable base generation byte-for-byte
//     and preserves outside-edit provenance via checkDesignBase;
//   - verifies every ContractFilesClosure entry (mode + blob OID) matches the
//     immutable base generation byte-for-byte;
//   - re-evaluates DesignDeps against the candidate's go.mod/go.sum under
//     GOWORK=off so runtime-only dependencies pass while any design dependency
//     drift is refused; and
//   - runs importguard.Check on an immutable export of candidateCommit against
//     the base generation's gen/highbay_imports.json.
func (c *ControlPlane) checkStudioCandidateContracts(
	ctx context.Context, workspace string, saved buildFile, candidateCommit string,
) (retErr error) {
	expected, entryDir, err := c.cards.readAuthoredDesignInputs(ctx, saved.DesignCommit)
	if err != nil {
		return err
	}
	if len(expected) == 0 {
		return genhighbay.MakeConflict(errors.New(
			"The open Studio build records no agreed design. Ask the guide to propose a revision from its draft, adopt it, then build.",
		))
	}
	baseCommit := saved.CurrentBaseCommit()
	if baseCommit == "" {
		return genhighbay.MakeConflict(errors.New(
			"The open Studio build records no base generation commit; start the build again from the views page.",
		))
	}

	gateCtx, gateCancel := context.WithCancel(ctx)
	stopOnClose := context.AfterFunc(c.serverCtx, gateCancel)
	defer func() {
		stopOnClose()
		gateCancel()
	}()
	if err := errors.Join(gateCtx.Err(), c.serverCtx.Err()); err != nil {
		return err
	}
	work, cancel := context.WithTimeout(gateCtx, layoutReadTimeout)
	defer cancel()
	repo, prefix, project, err := currentProjectCommit(work, workspace)
	if err != nil {
		return err
	}
	if project == "" {
		return genhighbay.MakeConflict(errors.New(
			"The project has no current Git commit. Commit the project, then build the change again and read its new assignment.",
		))
	}
	exists, err := commitExists(work, repo, candidateCommit)
	if err != nil {
		return err
	}
	if !exists {
		return genhighbay.MakeConflict(&layoutRefusal{reason: refusedUnknownCommit, commit: candidateCommit})
	}

	// 1. Refuse committed go.work / go.work.sum above or within the module.
	for _, anc := range ancestorDirs(path.Clean(prefix)) {
		for _, name := range []string{"go.work", "go.work.sum"} {
			p := name
			if anc != "" {
				p = anc + "/" + name
			}
			kind, gErr := gitEntry(work, repo, candidateCommit, p)
			if gErr != nil {
				return gErr
			}
			if kind != gitMissing {
				return genhighbay.MakeConflict(fmt.Errorf(
					"candidate commit %s contains %s; Studio builds forbid committed Go workspace files so module isolation holds: remove %s, commit, and try again",
					candidateCommit, testwriter.ShownName(p), testwriter.ShownName(p),
				))
			}
		}
	}
	candEntries, err := lsCommittedTreeEntries(work, repo, candidateCommit, prefix)
	if err != nil {
		return err
	}
	var goWorkFiles []string
	for rel := range candEntries {
		if base := path.Base(rel); base == "go.work" || base == "go.work.sum" {
			goWorkFiles = append(goWorkFiles, rel)
		}
	}
	if len(goWorkFiles) > 0 {
		slices.Sort(goWorkFiles)
		return genhighbay.MakeConflict(fmt.Errorf(
			"candidate commit %s contains Go workspace files (%s); Studio builds forbid committed go.work/go.work.sum files: remove them, commit, and try again",
			candidateCommit, formatBoundedPaths(goWorkFiles),
		))
	}

	// 2. Verify authored files match the agreed design and baseCommit,
	// and verify full ContractFilesClosure + authored design raw byte/mode parity.
	actualCanonical, actualEntry, err := committedDesignAt(work, workspace, repo, prefix, candidateCommit)
	if err != nil {
		var syntax scanner.ErrorList
		var source *committedDesignCanonicalError
		if errors.As(err, &source) && (errors.As(err, &syntax) || errors.Is(err, designversion.ErrInvalidGeneratedMarkdown)) {
			return studioCandidateContractRefusal(candidateCommit, baseCommit, []string{source.file})
		}
		if errors.Is(err, errCommittedDesignNotRegular) {
			return genhighbay.MakeConflict(fmt.Errorf(
				"candidate commit %s contains a non-regular authored design file (such as a symbolic link); replace it with a regular file matching base %s and try again",
				candidateCommit, baseCommit,
			))
		}
		return err
	}
	if actualEntry != entryDir {
		return genhighbay.MakeConflict(fmt.Errorf(
			"candidate commit %s changed the agreed Goa package from %q to %q; restore the design from base %s and try again",
			candidateCommit, entryDir, actualEntry, baseCommit,
		))
	}
	if changedDesign := changedAuthoredDesignPaths(expected, actualCanonical); len(changedDesign) > 0 {
		return studioCandidateContractRefusal(candidateCommit, baseCommit, changedDesign)
	}
	mergeBase, found, err := mergeBaseCommit(work, repo, candidateCommit, project)
	if err != nil {
		return err
	}
	if !found {
		return genhighbay.MakeConflict(fmt.Errorf(
			"candidate commit %s shares no history with the project's current commit %s: ask the user to Drop the current build on the views page; ask the guide to call update_draft, refresh_story and revise_change from the current project, adopt the revision, then start a new build",
			candidateCommit, project,
		))
	}
	if err := checkDesignBase(work, workspace, mergeBase, &saved.MadeFrom); err != nil {
		return err
	}

	// 3. Verify full ContractFilesClosure + authored design (including docs/design/**)
	// raw byte-for-byte and regular-file mode parity vs baseCommit in one ls-tree pass.
	baseEntries, err := lsCommittedTreeEntries(work, repo, baseCommit, prefix)
	if err != nil {
		return err
	}
	if closureDiffs := diffContractClosureEntries(baseEntries, candEntries, entryDir); len(closureDiffs) > 0 {
		return studioCandidateContractRefusal(candidateCommit, baseCommit, closureDiffs)
	}
	if entryDir != "design" {
		baseSource := gitread.NewModuleSource(work, repo, prefix, baseCommit)
		candidateSource := gitread.NewModuleSource(work, repo, prefix, candidateCommit)
		changedAssets, err := changedEmbeddedDesignPaths(work, expected, baseSource, expected, candidateSource, entryDir)
		if err := errors.Join(err, baseSource.Close(), candidateSource.Close()); err != nil {
			return err
		}
		if len(changedAssets) > 0 {
			return studioCandidateContractRefusal(candidateCommit, baseCommit, changedAssets)
		}
	}

	// 4. Read immutable manifests and base import inventory under fast Git
	// timeout BEFORE running heavy 4-layer compilation so work never expires.
	goModBytes, hasMod, err := readGitBlob(work, repo, candidateCommit, path.Join(prefix, "go.mod"))
	if err != nil {
		return err
	}
	if !hasMod {
		return genhighbay.MakeConflict(fmt.Errorf(
			"candidate commit %s has no regular go.mod file; restore go.mod from base %s and try again",
			candidateCommit, baseCommit,
		))
	}
	var nestedChanges []string
	baseNested := nestedModuleDirs(baseEntries)
	for _, dir := range nestedModuleDirs(candEntries) {
		if dir != gomod.TestModuleDir && !slices.Contains(baseNested, dir) {
			return genhighbay.MakeConflict(fmt.Errorf("candidate commit %s adds %s/go.mod; remove the new nested module and check the slice again", candidateCommit, dir))
		}
	}
	for rel, entry := range candEntries {
		if baseEntries[rel] != entry {
			nestedChanges = append(nestedChanges, rel)
		}
	}
	for rel := range baseEntries {
		if _, present := candEntries[rel]; !present {
			nestedChanges = append(nestedChanges, rel)
		}
	}
	replacementPackages, refusal, err := studioNestedChanges(goModBytes, baseNested, nestedChanges)
	if err != nil {
		return err
	}
	if refusal != "" {
		return genhighbay.MakeConflict(errors.New(refusal))
	}
	goSumBytes, hasSum, sumErr := readGitBlob(work, repo, candidateCommit, path.Join(prefix, "go.sum"))
	if sumErr != nil {
		return sumErr
	}
	if !hasSum {
		return genhighbay.MakeConflict(fmt.Errorf(
			"candidate commit %s has no regular go.sum file; restore go.sum from base %s and try again",
			candidateCommit, baseCommit,
		))
	}
	invPath := path.Join(prefix, importguard.InventoryPath)
	invBytes, hasInv, err := readGitBlob(work, repo, baseCommit, invPath)
	if err != nil {
		return err
	}
	if !hasInv {
		return genhighbay.MakeConflict(fmt.Errorf(
			"Studio build base %s is missing %s; start the build again from the views page",
			baseCommit, invPath,
		))
	}
	inv, err := importguard.ParseInventory(invBytes)
	if err != nil {
		return fmt.Errorf("parse Studio base %s at %s: %w", invPath, baseCommit, err)
	}

	// 5. Verify DesignDeps identity against the candidate under GOWORK=off.
	compileCtx, compileCancel := context.WithTimeout(gateCtx, studioGateCompileTimeout)
	defer compileCancel()
	evalRes, evalErr := c.evaluateSystemAt(compileCtx, repo, prefix, candidateCommit, "", designeval.SystemSnapshot{
		Authored: expected, EntryDir: entryDir,
		Manifests: map[string]string{"go.mod": string(goModBytes), "go.sum": string(goSumBytes)},
	})
	if evalErr != nil {
		return studioDependencyVerificationError(
			compileCtx, c.serverCtx.Err() != nil, candidateCommit, evalErr,
		)
	}
	if evalRes.Outcome == designeval.OutcomeFailed {
		return genhighbay.MakeConflict(fmt.Errorf(
			"candidate commit %s broke system design compilation with its go.mod/go.sum; restore design dependencies to base %s and try again",
			candidateCommit, baseCommit,
		))
	}
	if depDiffs := diffDesignDeps(saved.DesignDeps, evalRes.DesignDeps); len(depDiffs) > 0 {
		return genhighbay.MakeConflict(fmt.Errorf(
			"candidate commit %s altered agreed design dependencies (%s); Ask the Architect to revise the agreement before changing an imported project package or design module",
			candidateCommit, formatBoundedPaths(depDiffs),
		))
	}

	// 6. Check package boundaries, leaving out the issues the owner approved
	// for the build's starting commit. The candidate never supplies them.
	known, _, err := c.buildServiceImportDecisions(compileCtx, repo, prefix, saved.Base, saved.sliceCheckTarget().buildTarget)
	if err != nil {
		return err
	}
	return c.checkStudioCandidateImports(compileCtx, repo, prefix, candidateCommit, entryDir, inv, replacementPackages, known)
}

// studioDependencyVerificationError separates a worker whose stop is still
// unconfirmed from an interruption or a dependency refusal the caller can fix.
func studioDependencyVerificationError(ctx context.Context, shuttingDown bool, commit string, err error) error {
	if fault, stopped := unconfirmedStopFault(trace.SpanFromContext(ctx), err, "dependency verification"); stopped {
		return fault
	}
	if ctx.Err() != nil || shuttingDown {
		return fmt.Errorf("system design dependency verification interrupted: %w", err)
	}
	return genhighbay.MakeConflict(fmt.Errorf(
		"candidate commit %s failed system design dependency verification under GOWORK=off: %s",
		commit, testwriter.WithoutAbsolutePaths(err.Error()),
	))
}

// checkStudioCandidateImports runs importguard.Check on an immutable export
// of candidateCommit against the base generation's inventory. A service-source
// finding matched by known is left out; nil known reports every finding.
func (c *ControlPlane) checkStudioCandidateImports(
	compileCtx context.Context, repo, prefix, candidateCommit, entryDir string, inv importguard.Inventory,
	replacementPackages []importguard.ReplacementPackage, known []importguard.SourceIssue,
) (retErr error) {
	stageDir, err := os.MkdirTemp(c.cards.dir, "studio-verify-gate-*")
	if err != nil {
		return fmt.Errorf("create Studio verification gate directory: %w", err)
	}
	defer func() {
		retErr = errors.Join(retErr, os.RemoveAll(stageDir))
	}()
	treeDir := filepath.Join(stageDir, "tree")
	if err := os.MkdirAll(treeDir, 0o700); err != nil {
		return fmt.Errorf("prepare Studio verification gate tree: %w", err)
	}
	if err := exportCommitToDir(compileCtx, repo, candidateCommit, treeDir); err != nil {
		return fmt.Errorf("export candidate commit %s for import boundary check: %w", candidateCommit, err)
	}
	modDir := filepath.Join(treeDir, filepath.FromSlash(prefix))
	replacementPackages, err = presentReplacementPackages(modDir, replacementPackages)
	if err != nil {
		return fmt.Errorf("list changed replacement packages in candidate commit: %w", err)
	}
	findings, err := importguard.Check(compileCtx, modDir, entryDir, inv, replacementPackages, known)
	if err != nil {
		if compileCtx.Err() != nil || c.serverCtx.Err() != nil {
			return fmt.Errorf("Studio import boundary inspection interrupted: %w", err)
		}
		return genhighbay.MakeConflict(fmt.Errorf(
			"candidate commit %s failed Studio import boundary inspection: %s",
			candidateCommit, testwriter.WithoutAbsolutePaths(err.Error()),
		))
	}
	if len(findings) > 0 {
		shown := findings[:min(len(findings), maxGateFindingsShown)]
		lines := make([]string, len(shown))
		for i, f := range shown {
			loc := f.Package
			if f.File != "" {
				loc = f.File
			}
			if f.Symbol != "" {
				loc += "." + f.Symbol
			}
			lines[i] = fmt.Sprintf("%s: %s", loc, testwriter.WithoutAbsolutePaths(f.Message))
		}
		summary := strings.Join(lines, "; ")
		if rest := len(findings) - len(shown); rest > 0 {
			summary = fmt.Sprintf("%s (and %d more)", summary, rest)
		}
		return genhighbay.MakeConflict(fmt.Errorf(
			"candidate commit %s violates Studio package boundaries (%s): fix the forbidden imports or external client mocks and verify again",
			candidateCommit, summary,
		))
	}
	return nil
}

// studioCandidateContractRefusal identifies the build base that owns the
// rejected files. A Builder restores those files and checks the slice again.
func studioCandidateContractRefusal(candidate, base string, files []string) error {
	return genhighbay.MakeConflict(fmt.Errorf(
		"candidate commit %s differs from the build base in immutable design or contract files (%s). Restore those files from %s, then check the corrected slices and use the assembled commit",
		candidate, formatBoundedPaths(files), base,
	))
}
