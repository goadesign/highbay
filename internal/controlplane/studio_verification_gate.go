// This file enforces candidate-vs-base contract integrity for Studio
// verification and live target launches and derives multi-binary Studio service
// plans from the immutable build base's generated import inventory.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"go/scanner"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

type (
	// committedTreeEntry records the Git mode and object ID of one committed file.
	committedTreeEntry struct {
		// mode is the 6-digit Git tree mode (for example "100644" or "100755").
		mode string
		// oid is the Git blob object ID.
		oid string
	}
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
	invPath := path.Join(cleanPrefixDir(prefix), importguard.InventoryPath)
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
	binaries := make(map[string]string, len(inv))
	for _, svc := range slices.Sorted(maps.Keys(inv)) {
		binaries[svc] = "./services/" + svc + "/cmd/" + svc
	}
	return binaries, nil
}

// cleanPrefixDir converts a git --show-prefix value ("services/shop/" or "")
// into a clean slash-separated directory path ("services/shop" or ".").
func cleanPrefixDir(prefix string) string {
	clean := strings.Trim(path.Clean(strings.ReplaceAll(prefix, "\\", "/")), "/")
	if clean == "" || clean == "." {
		return "."
	}
	return clean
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
	clean := cleanPrefixDir(prefix)
	args := []string{"ls-tree", "-r", "-z", commit}
	if clean != "." {
		args = append(args, "--", clean)
	}
	out, err := runGitRead(ctx, repo, args...)
	if err != nil {
		return nil, err
	}
	entries := make(map[string]committedTreeEntry)
	stripPrefix := ""
	if clean != "." {
		stripPrefix = clean + "/"
	}
	for _, rec := range strings.Split(string(out), "\x00") {
		if rec == "" {
			continue
		}
		meta, name, ok := strings.Cut(rec, "\t")
		if !ok {
			return nil, errors.New("git ls-tree returned an invalid tree entry")
		}
		fields := strings.Fields(meta)
		if len(fields) < 3 {
			return nil, errors.New("git ls-tree returned an incomplete tree entry")
		}
		rel := name
		if stripPrefix != "" {
			var inPrefix bool
			rel, inPrefix = strings.CutPrefix(name, stripPrefix)
			if !inPrefix {
				continue
			}
		}
		entries[rel] = committedTreeEntry{mode: fields[0], oid: fields[2]}
	}
	return entries, nil
}

// diffContractClosureEntries enforces full directory-tree immutability across
// design/, diagram/, gen/, services/<svc>/design/, docs/design/, and
// docs/design.md between base and cand, and forbids non-regular entries
// (symlinks or submodules) at those closure ancestor roots.
func diffContractClosureEntries(base, cand map[string]committedTreeEntry) []string {
	isImmutableTreePath := func(rel string) bool {
		if rel == "docs/design.md" ||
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
		return designeval.IsContractClosureDirPath(rel) ||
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
		if !ok || cEntry != bEntry || (cEntry.mode != "100644" && cEntry.mode != "100755") {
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
		if cEntry.mode != "100644" && cEntry.mode != "100755" && isProtectedDir(rel) {
			diffs = append(diffs, rel)
		}
	}
	slices.Sort(diffs)
	return diffs
}

// diffDesignDeps returns sorted module paths whose effective DesignDeps digest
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

// studioFailedRepairTargets classifies a failed current verification run of an
// assembled Studio build using ONLY run.State.Kind and verify.Report.ForBuilders()
// (never raw holdout scenario names, evidence, or operator diagnostics). It
// returns the fixed wakeup notice kind, the service keys to reopen for repair,
// and the registered Builder slots to wake. Holdout-only failures always reopen
// every slice and wake every Builder slot identically so zero holdout detail or
// failing service leaks.
func studioFailedRepairTargets(
	saved buildFile, run verifyrun.Run,
) (noticeKind string, targetServices []string, targetSlots []savedBuilderWorkerSlot) {
	noticeKind = NoticeVerificationRepair
	allServices := make([]string, 0, len(saved.Slices))
	for _, sl := range saved.Slices {
		if sl.ServiceKey != "" {
			allServices = append(allServices, sl.ServiceKey)
		}
	}
	targetServices = allServices
	targetSlots = saved.WorkerSlots

	if run.State.Kind == verifyrun.StateCompleted {
		builderView := run.State.Report.ForBuilders()
		var nonPassedHoldout, nonPassedPublic int
		for _, s := range builderView.Scenarios {
			if s.Outcome == verify.OutcomePassed {
				continue
			}
			if s.Holdout {
				nonPassedHoldout++
			} else {
				nonPassedPublic++
			}
		}
		// ForBuilders sets SuiteFailed whenever SuiteExit != 0 (including normal
		// ExitFailed == 1 scenario failures), so holdout-only detection checks
		// whether every non-passed scenario visible in BuilderReport is a holdout.
		if nonPassedHoldout > 0 && nonPassedPublic == 0 {
			noticeKind = NoticeVerificationHoldout
		} else if nonPassedPublic > 0 {
			if matchedSvcs, matchedSlots := matchPublicFailureTargets(saved, builderView); len(matchedSvcs) > 0 && len(matchedSlots) > 0 {
				targetServices = matchedSvcs
				targetSlots = matchedSlots
			}
		}
	}
	return noticeKind, targetServices, targetSlots
}

// studioRepairGeneration computes the stable unread-assignment generation for
// one Studio verification repair wakeup so pre-reopen and post-reopen reads
// emit the exact same generation digest and avoid duplicate sibling pings.
func studioRepairGeneration(saved buildFile, runID, noticeKind string, slot int) (string, error) {
	return assignmentGeneration(struct {
		BuildNumber    int
		AttemptID      string
		BaseGeneration int
		RunID          string
		NoticeKind     string
		Slot           int
	}{
		BuildNumber:    saved.Number,
		AttemptID:      saved.AttemptID,
		BaseGeneration: saved.BaseGeneration,
		RunID:          runID,
		NoticeKind:     noticeKind,
		Slot:           slot,
	})
}

// studioVerificationRepairUnread derives Builder wakeup generations for a
// failed current verification run of an assembled Studio build.
func studioVerificationRepairUnread(saved buildFile, run verifyrun.Run) ([]AssignmentGeneration, error) {
	if !saved.StudioBuild || saved.TestWriterOnly || len(saved.WorkerSlots) == 0 || saved.AssembledCommit == "" {
		return nil, nil
	}
	noticeKind, _, targetSlots := studioFailedRepairTargets(saved, run)

	out := make([]AssignmentGeneration, 0, len(targetSlots))
	for _, ws := range targetSlots {
		if ws.Handle == "" {
			continue
		}
		gen, err := studioRepairGeneration(saved, run.Request.RunID, noticeKind, ws.Slot)
		if err != nil {
			return nil, err
		}
		out = append(out, AssignmentGeneration{
			Role:       "builder",
			Handle:     ws.Handle,
			Generation: gen,
			NoticeKind: noticeKind,
		})
	}
	return out, nil
}

// matchPublicFailureTargets matches explicit services/<svc>/ path references in
// non-holdout BuilderReport diagnostics to the owning service keys and Builder
// worker slot(s).
func matchPublicFailureTargets(saved buildFile, report verify.BuilderReport) ([]string, []savedBuilderWorkerSlot) {
	matchedServices := make(map[string]bool)
	scanText := func(text string) {
		if text == "" {
			return
		}
		for _, sl := range saved.Slices {
			if sl.ServiceKey != "" && strings.Contains(text, "services/"+sl.ServiceKey+"/") {
				matchedServices[sl.ServiceKey] = true
			}
		}
	}
	for _, s := range report.Scenarios {
		if s.Outcome == verify.OutcomePassed || s.Holdout {
			continue
		}
		scanText(s.ID)
		scanText(s.Error)
		for _, chk := range s.Checks {
			if chk.Passed {
				continue
			}
			scanText(chk.Name)
			scanText(chk.Diagnostic)
		}
	}
	if len(matchedServices) == 0 {
		return nil, nil
	}
	matchedSlots := make(map[int]bool)
	var svcs []string
	for _, sl := range saved.Slices {
		if matchedServices[sl.ServiceKey] {
			svcs = append(svcs, sl.ServiceKey)
			if sl.WorkerSlot >= 0 {
				matchedSlots[sl.WorkerSlot] = true
			}
		}
	}
	if len(matchedSlots) == 0 {
		return nil, nil
	}
	var slots []savedBuilderWorkerSlot
	for _, ws := range saved.WorkerSlots {
		if matchedSlots[ws.Slot] {
			slots = append(slots, ws)
		}
	}
	return svcs, slots
}

// checkedOutSliceServicesBySlot queries `git worktree list --porcelain` for
// the bound repository and maps each Builder slot (0..MaxParallelBuilders) to
// the slice service key currently checked out in its worktree for buildNumber.
// Returns nil when no workspace or Git repository is present.
func checkedOutSliceServicesBySlot(ctx context.Context, workspace string, buildNumber int) map[int]string {
	if workspace == "" {
		return nil
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, _, err := resolveStarterRepo(work, workspace)
	if err != nil {
		return nil
	}
	out, err := runGitRead(work, repo, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil
	}
	slotPaths := make(map[string]int, testwriter.MaxParallelBuilders+1)
	for slot := 0; slot <= testwriter.MaxParallelBuilders; slot++ {
		cand := filepath.Join(workspace, testwriter.BuilderSlotRole(slot).Folder)
		resolved, rErr := abspath.EvalMissing(cand)
		if rErr != nil {
			resolved = filepath.Clean(cand)
		}
		slotPaths[resolved] = slot
	}
	checkedOut := make(map[int]string)
	var curPath string
	for _, entry := range strings.Split(string(out), "\x00") {
		switch {
		case entry == "":
			curPath = ""
		case strings.HasPrefix(entry, "worktree "):
			wtPath, _ := strings.CutPrefix(entry, "worktree ")
			resolved, rErr := abspath.EvalMissing(wtPath)
			if rErr != nil {
				resolved = filepath.Clean(wtPath)
			}
			curPath = resolved
		case strings.HasPrefix(entry, "branch refs/heads/") && curPath != "":
			branchName, _ := strings.CutPrefix(entry, "branch refs/heads/")
			n, svc, ok := testwriter.ParseSliceBranch(branchName)
			if !ok || n != buildNumber {
				continue
			}
			if slot, match := slotPaths[curPath]; match {
				checkedOut[slot] = svc
			}
		}
	}
	return checkedOut
}

// checkStudioCandidateContracts enforces full candidate-vs-base contract
// integrity before VerifyChange or StartLiveTarget builds a Studio candidate:
//   - forbids committed go.work and go.work.sum at repo root, prefix ancestors,
//     and anywhere under the module;
//   - verifies authored 4-layer DesignSource (including docs/design/**) matches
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
	expected, err := decodeDesignSource(saved.DesignSource)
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

	cleanPrefix := cleanPrefixDir(prefix)
	// 1. Refuse committed go.work / go.work.sum above or within the module.
	for _, anc := range ancestorDirs(cleanPrefix) {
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

	// 2. Verify authored 4-layer DesignSource matches agreed design and baseCommit,
	// and verify full ContractFilesClosure + authored design raw byte/mode parity.
	actualCanonical, err := committedDesignAt(work, workspace, repo, prefix, candidateCommit)
	if err != nil {
		var syntax scanner.ErrorList
		var source *committedDesignCanonicalError
		if errors.As(err, &syntax) && errors.As(err, &source) {
			return candidateDesignRefusal(candidateCommit, []string{source.file})
		}
		if errors.Is(err, errCommittedDesignNotRegular) {
			return genhighbay.MakeConflict(fmt.Errorf(
				"candidate commit %s contains a non-regular authored design file (such as a symbolic link); replace it with a regular file matching base %s and try again",
				candidateCommit, baseCommit,
			))
		}
		return err
	}
	var changedDesign []string
	for _, file := range designPaths(nil, expected, actualCanonical) {
		if expected[file] != actualCanonical[file] {
			changedDesign = append(changedDesign, file)
		}
	}
	if len(changedDesign) > 0 {
		return candidateDesignRefusal(candidateCommit, changedDesign)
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
	if closureDiffs := diffContractClosureEntries(baseEntries, candEntries); len(closureDiffs) > 0 {
		return genhighbay.MakeConflict(fmt.Errorf(
			"candidate commit %s differs from Studio base %s in immutable design or contract files (%s); restore them to base generation %s and try again",
			candidateCommit, baseCommit, formatBoundedPaths(closureDiffs), baseCommit,
		))
	}

	// 4. Read immutable manifests and base import inventory under fast Git
	// timeout BEFORE running heavy 4-layer compilation so work never expires.
	goModBytes, hasMod, err := readGitBlob(work, repo, candidateCommit, path.Join(cleanPrefix, "go.mod"))
	if err != nil {
		return err
	}
	if !hasMod {
		return genhighbay.MakeConflict(fmt.Errorf(
			"candidate commit %s has no regular go.mod file; restore go.mod from base %s and try again",
			candidateCommit, baseCommit,
		))
	}
	goSumBytes, hasSum, sumErr := readGitBlob(work, repo, candidateCommit, path.Join(cleanPrefix, "go.sum"))
	if sumErr != nil {
		return sumErr
	}
	if !hasSum {
		return genhighbay.MakeConflict(fmt.Errorf(
			"candidate commit %s has no regular go.sum file; restore go.sum from base %s and try again",
			candidateCommit, baseCommit,
		))
	}
	invPath := path.Join(cleanPrefix, importguard.InventoryPath)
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

	// 5. Verify go.mod (no local replace) and DesignDeps identity under GOWORK=off.
	compileCtx, compileCancel := context.WithTimeout(gateCtx, studioGateCompileTimeout)
	defer compileCancel()
	evalRes, evalErr := c.evaluator.EvaluateSystem(compileCtx, expected, map[string]string{
		"go.mod": string(goModBytes),
		"go.sum": string(goSumBytes),
	})
	if evalErr != nil {
		if compileCtx.Err() != nil || c.serverCtx.Err() != nil {
			return fmt.Errorf("4-layer design dependency verification interrupted: %w", evalErr)
		}
		return genhighbay.MakeConflict(fmt.Errorf(
			"candidate commit %s failed 4-layer design dependency verification under GOWORK=off: %s",
			candidateCommit, testwriter.WithoutAbsolutePaths(evalErr.Error()),
		))
	}
	if evalRes.Outcome == designeval.OutcomeFailed {
		return genhighbay.MakeConflict(fmt.Errorf(
			"candidate commit %s broke 4-layer design compilation with its go.mod/go.sum; restore design dependencies to base %s and try again",
			candidateCommit, baseCommit,
		))
	}
	if depDiffs := diffDesignDeps(saved.DesignDeps, evalRes.DesignDeps); len(depDiffs) > 0 {
		return genhighbay.MakeConflict(fmt.Errorf(
			"candidate commit %s altered agreed design dependencies (%s); Studio builds allow adding runtime libraries only while preserving design module versions",
			candidateCommit, formatBoundedPaths(depDiffs),
		))
	}

	// 6. Run importguard.Check on an immutable export against baseCommit's inventory.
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
	if err := exportCommitToDir(compileCtx, repo, candidateCommit, filepath.Join(stageDir, "gate.index"), treeDir); err != nil {
		return fmt.Errorf("export candidate commit %s for import boundary check: %w", candidateCommit, err)
	}
	modDir := filepath.Join(treeDir, filepath.FromSlash(prefix))
	findings, err := importguard.Check(compileCtx, modDir, inv)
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

// latestCurrentStudioFailedRun scans all current verification runs for an
// assembled Studio build and returns the newest failed run ONLY when no
// current run is still running and no current run has passed (preserving
// "a later failed run never erases a pass"), and that run has not already
// reopened slices.
func (c *ControlPlane) latestCurrentStudioFailedRun(
	saved buildFile, record storedChangeCard, owner string,
) (*verifyrun.Run, error) {
	if !saved.StudioBuild || saved.TestWriterOnly || saved.AssembledCommit == "" || !allSlicesCheckedAt(saved) || c.runsDir == "" {
		return nil, nil
	}
	runs, err := verifyrun.List(c.runsDir, owner, saved.ChangeID)
	if err != nil {
		return nil, err
	}
	var newestFailed *verifyrun.Run
	for _, run := range runs {
		if run.Request.Plan.RequestRevision != saved.RequestRevision ||
			run.Request.AcceptedAt.Before(saved.StartedAt) ||
			!c.verificationInputsCurrent(record, saved, true, run.Request) {
			continue
		}
		switch run.State.Kind {
		case verifyrun.StateRunning:
			return nil, nil
		case verifyrun.StateCompleted:
			if run.State.Report.Passed {
				return nil, nil
			}
			if newestFailed == nil {
				failed := run
				newestFailed = &failed
			}
		case verifyrun.StateNotCompleted:
			if newestFailed == nil {
				failed := run
				newestFailed = &failed
			}
		}
	}
	if newestFailed == nil || newestFailed.Request.RunID == saved.LastRepairedRunID {
		return nil, nil
	}
	return newestFailed, nil
}

// slotHasUnrepairedStudioFailure reports whether slot is targeted for repair
// by an unrepaired current failed verification run of an assembled Studio build.
func (c *ControlPlane) slotHasUnrepairedStudioFailure(
	saved buildFile, record storedChangeCard, owner string, slot int,
) (bool, error) {
	failed, err := c.latestCurrentStudioFailedRun(saved, record, owner)
	if err != nil || failed == nil {
		return false, err
	}
	_, _, targetSlots := studioFailedRepairTargets(saved, *failed)
	for _, ws := range targetSlots {
		if ws.Slot == slot {
			return true, nil
		}
	}
	return false, nil
}

// maybeReopenStudioSlicesForRepair transitions failing (or all, on holdout-only
// failure) checked Studio slices back to active/queued and clears AssembledCommit
// when a Builder reads its assignment after a failed current verification run,
// preserving every slice's existing branch commits and recording RepairNoticeKind
// on active reopened slices so sibling Builders still receive the exact
// repair/holdout notice while queued slices stay free to generate fresh wakeups.
func (c *ControlPlane) maybeReopenStudioSlicesForRepair(
	ctx context.Context, principal Principal, changeID string,
) error {
	c.mu.RLock()
	owned, err := c.workerOwnedBuild(principal, changeID)
	var rec storedChangeCard
	var recFound bool
	if err == nil {
		rec, recFound, err = c.cards.load(owned.file.ChangeID)
	}
	c.mu.RUnlock()
	if err != nil || !recFound {
		return nil
	}
	failed, err := c.latestCurrentStudioFailedRun(owned.file, rec, principal.ID)
	if err != nil || failed == nil {
		return err
	}
	// Query real Git worktrees BEFORE taking c.mu.Lock so even when
	// update_dependencies equalized LastCheckAt across transplanted slices, we
	// pin each slot's actually checked-out branch to that slot.
	checkedOutBySlot := checkedOutSliceServicesBySlot(ctx, c.activeWorkspaceDir, owned.file.Number)

	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil || !found || saved.ChangeID != changeID || !saved.StudioBuild || saved.TestWriterOnly {
		return err
	}
	lockedRec, lockedFound, err := c.cards.load(saved.ChangeID)
	if err != nil || !lockedFound {
		return err
	}
	// Re-verify under c.mu.Lock so a concurrent run started or passed in the gap
	// cannot be overwritten by an earlier failure.
	failed, err = c.latestCurrentStudioFailedRun(saved, lockedRec, principal.ID)
	if err != nil || failed == nil {
		return err
	}
	noticeKind, targetServices, _ := studioFailedRepairTargets(saved, *failed)
	if len(targetServices) == 0 {
		return nil
	}
	reopenSet := make(map[string]bool, len(targetServices))
	for _, svc := range targetServices {
		reopenSet[svc] = true
	}
	// Identify each slot's currently checked-out slice BEFORE clearing
	// LastCheckAt: prefer authoritative Git worktree state from checkedOutBySlot,
	// falling back to most recently checked slice only when no worktree exists
	// on disk (such as synthetic unit tests).
	slotBusy := make(map[int]bool, len(saved.WorkerSlots))
	slotHandle := make(map[int]string, len(saved.WorkerSlots))
	currentCheckedIdx := make(map[int]int, len(saved.WorkerSlots))
	sliceIdxByService := make(map[string]int, len(saved.Slices))
	for i := range saved.Slices {
		sliceIdxByService[saved.Slices[i].ServiceKey] = i
	}
	for _, ws := range saved.WorkerSlots {
		slotHandle[ws.Slot] = ws.Handle
		currentCheckedIdx[ws.Slot] = -1
		if svc, ok := checkedOutBySlot[ws.Slot]; ok {
			if idx, exists := sliceIdxByService[svc]; exists {
				currentCheckedIdx[ws.Slot] = idx
			}
		}
	}
	for i := range saved.Slices {
		sl := saved.Slices[i]
		if sl.State != "checked" {
			continue
		}
		if _, valid := slotHandle[sl.WorkerSlot]; !valid {
			continue
		}
		if _, fromGit := checkedOutBySlot[sl.WorkerSlot]; fromGit {
			continue
		}
		cur := currentCheckedIdx[sl.WorkerSlot]
		if cur < 0 {
			currentCheckedIdx[sl.WorkerSlot] = i
			continue
		}
		prev := saved.Slices[cur]
		switch {
		case sl.LastCheckAt != nil && prev.LastCheckAt == nil:
			currentCheckedIdx[sl.WorkerSlot] = i
		case sl.LastCheckAt != nil && prev.LastCheckAt != nil && !sl.LastCheckAt.Before(*prev.LastCheckAt):
			currentCheckedIdx[sl.WorkerSlot] = i
		case sl.LastCheckAt == nil && prev.LastCheckAt == nil:
			currentCheckedIdx[sl.WorkerSlot] = i
		}
	}

	reopenSlice := func(sl *sliceAssignment, state string, slot int, handle, repairKind string) {
		sl.SliceCommit = ""
		sl.TreeDigest = ""
		sl.ProofDigest = ""
		sl.PendingBaseGen = nil
		sl.LastCheckPassed = nil
		sl.LastCheckAt = nil
		sl.BaseGeneration = saved.BaseGeneration
		sl.Read = false
		sl.RepairNoticeKind = repairKind
		sl.State = state
		sl.WorkerSlot = slot
		sl.WorkerHandle = handle
	}

	reopened := make([]bool, len(saved.Slices))
	// Pass 1: if a slot's currently checked-out slice is in reopenSet, keep it
	// assigned to that exact slot first so its worktree branch stays exclusive.
	for _, ws := range saved.WorkerSlots {
		idx := currentCheckedIdx[ws.Slot]
		if idx < 0 || !reopenSet[saved.Slices[idx].ServiceKey] {
			continue
		}
		reopenSlice(&saved.Slices[idx], "active", ws.Slot, ws.Handle, noticeKind)
		reopened[idx] = true
		slotBusy[ws.Slot] = true
	}
	// Pass 2: reopen remaining targeted slices, preferring their prior slot when
	// idle and otherwise placing them in "queued" with empty RepairNoticeKind so
	// claiming a queued slice later generates a fresh per-service wakeup digest.
	for i := range saved.Slices {
		if reopened[i] || !reopenSet[saved.Slices[i].ServiceKey] {
			continue
		}
		prevSlot := saved.Slices[i].WorkerSlot
		if h, valid := slotHandle[prevSlot]; valid && !slotBusy[prevSlot] {
			reopenSlice(&saved.Slices[i], "active", prevSlot, h, noticeKind)
			slotBusy[prevSlot] = true
		} else {
			reopenSlice(&saved.Slices[i], "queued", -1, "", "")
		}
		reopened[i] = true
	}
	// Pass 3: assign any remaining idle slots to still-queued reopened slices.
	for _, ws := range saved.WorkerSlots {
		if slotBusy[ws.Slot] {
			continue
		}
		for i := range saved.Slices {
			if saved.Slices[i].State == "queued" {
				saved.Slices[i].State = "active"
				saved.Slices[i].WorkerSlot = ws.Slot
				saved.Slices[i].WorkerHandle = ws.Handle
				saved.Slices[i].RepairNoticeKind = noticeKind
				slotBusy[ws.Slot] = true
				break
			}
		}
	}
	saved.AssembledCommit = ""
	saved.LastRepairedRunID = failed.Request.RunID
	return c.cards.saveOpenBuild(saved)
}
