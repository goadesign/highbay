// This file checks and publishes Git changes from accepted Studio base updates.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"go/version"
	"maps"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/testwriter"
)

// moduleDirective is one go.mod setting that a project owner writes and that
// dependency work must not change.
type moduleDirective struct {
	// key names what the directive sets, so two versions of a file can be
	// compared even when the value or reason changed.
	key string
	// text is the complete setting, with any reason or notice, as shown to an agent.
	text string
}

// queuedEditingBaseGenerations finds the saved base of each queued service
// that has an editing branch but no recorded pending base. The caller
// reserves publication so Highbay cannot assign or move those branches
// between this read and the saved transition.
func queuedEditingBaseGenerations(
	ctx context.Context, repo string, saved buildFile, targetSlices []sliceAssignment,
) (map[string]int, error) {
	refs := make(map[string]string)
	var patterns strings.Builder
	for _, slice := range targetSlices {
		if slice.State != "queued" || slice.PendingBaseGen != nil {
			continue
		}
		ref := "refs/heads/" + testwriter.SliceBranch(saved.Number, slice.ServiceKey)
		refs[ref] = slice.ServiceKey
		patterns.WriteString(ref)
		patterns.WriteByte('\n')
	}
	if len(refs) == 0 {
		return nil, nil
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	out, diagnostics, err := runGitReadWithDiagnostics(work, repo, strings.NewReader(patterns.String()),
		"for-each-ref", "--stdin", "--format=%(refname) %(objectname) %(objecttype)")
	if err != nil {
		return nil, fmt.Errorf("read queued Builder branches: %w", err)
	}
	if diagnostics != "" {
		return nil, fmt.Errorf("read queued Builder branches: %s", diagnostics)
	}
	known := make(map[string]int, len(saved.Slices))
	for _, slice := range saved.Slices {
		known[slice.ServiceKey] = slice.BaseGeneration
	}
	generations := make(map[string]int)
	for line := range strings.SplitSeq(string(out), "\n") {
		ref, details, _ := strings.Cut(line, " ")
		service, requested := refs[ref]
		if !requested {
			continue
		}
		tip, kind, _ := strings.Cut(details, " ")
		if kind != "commit" || !commitIDPattern.MatchString(tip) {
			return nil, fmt.Errorf("queued Builder branch %s does not point to a commit", ref)
		}
		generation, recorded := known[service]
		if !recorded {
			generation, err = reintroducedStudioBranchBase(work, repo, ref, tip, saved.BaseCommits)
			if err != nil {
				return nil, err
			}
		}
		generations[service] = generation
	}
	return generations, nil
}

// reintroducedStudioBranchBase finds the newest saved base the editing branch
// contains when a later agreement restores a service with a retained branch.
func reintroducedStudioBranchBase(
	ctx context.Context, repo, ref, tip string, bases map[int]string,
) (int, error) {
	for _, generation := range slices.Backward(slices.Sorted(maps.Keys(bases))) {
		contains, err := buildCommitInHistory(ctx, repo, bases[generation], tip)
		if err != nil {
			return 0, fmt.Errorf("read the editing base for %s: %w", ref, err)
		}
		if contains {
			return generation, nil
		}
	}
	return 0, fmt.Errorf("queued Builder branch %s does not contain a saved build base", ref)
}

// verifyPreservedGoModRequirements ensures an additive Studio slice
// update_dependencies transition preserves the module path, go version (no
// downgrades), toolchain choice, module deprecation notice, godebug, exclude,
// retract, tool, ignore, and exact replace directives (forbidding added,
// removed, altered, or duplicated replaces), and never drops or downgrades
// existing module requirements.
func verifyPreservedGoModRequirements(prevGoMod []byte, nextGoMod string) error {
	prevFile, err := modfile.Parse("go.mod", prevGoMod, nil)
	if err != nil {
		return fmt.Errorf("parse previous base go.mod: %w", err)
	}
	nextFile, err := modfile.Parse("go.mod", []byte(nextGoMod), nil)
	if err != nil {
		return genhighbay.MakeUnprocessable(fmt.Errorf("parse updated go.mod: %w", err))
	}
	if prevFile.Module != nil && (nextFile.Module == nil || nextFile.Module.Mod.Path != prevFile.Module.Mod.Path) {
		return genhighbay.MakeUnprocessable(errors.New(
			"update_dependencies on a Studio slice copy cannot change the module path",
		))
	}
	if prevFile.Go != nil {
		if nextFile.Go == nil {
			return genhighbay.MakeUnprocessable(errors.New(
				"update_dependencies on a Studio slice copy cannot remove the go version directive",
			))
		}
		if compareGoVersions(nextFile.Go.Version, prevFile.Go.Version) < 0 {
			return genhighbay.MakeUnprocessable(fmt.Errorf(
				"update_dependencies on a Studio slice copy cannot downgrade go version from %s to %s",
				prevFile.Go.Version, nextFile.Go.Version,
			))
		}
	}
	if name := toolchainName(prevFile); overridesCustomToolchain(prevFile, nextFile) {
		return genhighbay.MakeUnprocessable(fmt.Errorf(
			"update_dependencies on a Studio slice copy cannot raise the go version to %s, because Go would stop using "+
				"the project's custom toolchain %s. Use dependency versions that work with that toolchain. Only the "+
				"user can choose a newer one, for a later build after this one closes",
			nextFile.Go.Version, name,
		))
	}
	if !keepsToolchainChoice(prevFile, nextFile) {
		return genhighbay.MakeUnprocessable(fmt.Errorf(
			"update_dependencies on a Studio slice copy cannot change the toolchain directive from %q to %q",
			toolchainName(prevFile), toolchainName(nextFile),
		))
	}
	if err := verifyExactGoModDirectives(prevFile, nextFile); err != nil {
		return err
	}
	nextReq := make(map[string]string, len(nextFile.Require))
	for _, r := range nextFile.Require {
		if existing, ok := nextReq[r.Mod.Path]; !ok || semver.Compare(r.Mod.Version, existing) > 0 {
			nextReq[r.Mod.Path] = r.Mod.Version
		}
	}
	for _, r := range prevFile.Require {
		got, ok := nextReq[r.Mod.Path]
		if !ok {
			return genhighbay.MakeUnprocessable(fmt.Errorf(
				"update_dependencies on a Studio slice copy may only add runtime dependencies and cannot remove existing requirement %s %s (which may be used by sibling services)",
				r.Mod.Path, r.Mod.Version,
			))
		}
		if semver.IsValid(r.Mod.Version) && semver.IsValid(got) && semver.Compare(got, r.Mod.Version) < 0 {
			return genhighbay.MakeUnprocessable(fmt.Errorf(
				"update_dependencies on a Studio slice copy cannot downgrade existing requirement %s from %s to %s",
				r.Mod.Path, r.Mod.Version, got,
			))
		}
	}
	prevReplace := make(map[string]string, len(prevFile.Replace))
	for _, rep := range prevFile.Replace {
		key := rep.Old.Path + "@" + rep.Old.Version
		prevReplace[key] = rep.New.Path + "@" + rep.New.Version
	}
	nextReplace := make(map[string]string, len(nextFile.Replace))
	for _, rep := range nextFile.Replace {
		key := rep.Old.Path + "@" + rep.Old.Version
		if _, dup := nextReplace[key]; dup {
			return genhighbay.MakeUnprocessable(fmt.Errorf(
				"update_dependencies on a Studio slice copy cannot declare duplicate replace directive for %s",
				rep.Old.Path,
			))
		}
		nextReplace[key] = rep.New.Path + "@" + rep.New.Version
	}
	if len(nextReplace) != len(prevReplace) {
		for _, rep := range nextFile.Replace {
			key := rep.Old.Path + "@" + rep.Old.Version
			if _, existed := prevReplace[key]; !existed {
				return genhighbay.MakeUnprocessable(fmt.Errorf(
					"update_dependencies on a Studio slice copy cannot add replace directive for %s",
					rep.Old.Path,
				))
			}
		}
	}
	for _, rep := range prevFile.Replace {
		key := rep.Old.Path + "@" + rep.Old.Version
		want := rep.New.Path + "@" + rep.New.Version
		if nextReplace[key] != want {
			return genhighbay.MakeUnprocessable(fmt.Errorf(
				"update_dependencies on a Studio slice copy cannot alter existing replace directive for %s",
				rep.Old.Path,
			))
		}
	}
	return nil
}

// compareGoVersions compares two go.mod Go version strings ("1.24", "1.24rc1",
// "1.27.3") using stdlib go/version ordering.
func compareGoVersions(a, b string) int {
	ga := "go" + strings.TrimPrefix(a, "go")
	gb := "go" + strings.TrimPrefix(b, "go")
	return version.Compare(ga, gb)
}

// toolchainName returns the file's toolchain setting, or "" without one.
func toolchainName(file *modfile.File) string {
	if file.Toolchain == nil {
		return ""
	}
	return file.Toolchain.Name
}

// isCustomToolchain reports whether name is a Go version with a suffix, such
// as go1.27.3-corp. Go never selects that build from the go line alone.
func isCustomToolchain(name string) bool {
	return version.IsValid(name) && strings.Contains(name, "-")
}

// overridesCustomToolchain reports whether next raises the go version above a
// custom toolchain that previous could select. Go then uses a standard
// toolchain, even when next still holds the custom toolchain line.
func overridesCustomToolchain(previous, next *modfile.File) bool {
	name := toolchainName(previous)
	return isCustomToolchain(name) && next.Go != nil &&
		(previous.Go == nil || compareGoVersions(name, previous.Go.Version) >= 0) &&
		compareGoVersions(name, next.Go.Version) < 0
}

// redundantToolchain reports whether a toolchain line has no effect beside a go
// line with goVersion. When the go command adds a dependency, it deletes a line
// that is older than the go line or repeats it. For a standard name with a patch
// or prerelease number, Go then selects the same toolchain from the go line.
// Every other name must stay: "default" and custom names state a choice the go
// line can't, and Go looks for go1.27 under that name on a toolchain line but as
// go1.27.0 on a go line. Nothing is redundant without a name or a goVersion.
func redundantToolchain(name, goVersion string) bool {
	if !version.IsValid(name) || isCustomToolchain(name) || version.Lang(name) == name {
		return false
	}
	return name == "go"+goVersion || compareGoVersions(name, goVersion) < 0
}

// keepsToolchainChoice reports whether next holds previous's toolchain line, or
// omits one that next's go line makes redundant.
func keepsToolchainChoice(previous, next *modfile.File) bool {
	name := toolchainName(previous)
	if toolchainName(next) == name {
		return true
	}
	return next.Toolchain == nil && next.Go != nil && redundantToolchain(name, next.Go.Version)
}

// moduleDirectives reads the settings that must survive dependency work: the
// module's deprecation notice, the effective godebug values (the last value of
// a repeated key wins in Go), and every exclude, retract, tool and ignore
// directive. Its callers compare go, toolchain, require and replace themselves.
func moduleDirectives(file *modfile.File) []moduleDirective {
	var directives []moduleDirective
	if file.Module != nil && file.Module.Deprecated != "" {
		directives = append(directives, moduleDirective{
			key: "module", text: fmt.Sprintf("module notice %q", "Deprecated: "+file.Module.Deprecated),
		})
	}
	debug := make(map[string]string, len(file.Godebug))
	for _, entry := range file.Godebug {
		debug[entry.Key] = entry.Value
	}
	for _, name := range slices.Sorted(maps.Keys(debug)) {
		directives = append(directives, moduleDirective{
			key: "godebug " + name, text: "godebug " + name + "=" + debug[name],
		})
	}
	for _, entry := range file.Exclude {
		text := "exclude " + entry.Mod.Path + " " + entry.Mod.Version
		directives = append(directives, moduleDirective{key: text, text: text})
	}
	for _, entry := range file.Retract {
		key := "retract " + entry.Low
		if entry.Low != entry.High {
			key = "retract [" + entry.Low + ", " + entry.High + "]"
		}
		text := key
		if entry.Rationale != "" {
			text = fmt.Sprintf("%s with reason %q", key, entry.Rationale)
		}
		directives = append(directives, moduleDirective{key: key, text: text})
	}
	for _, entry := range file.Tool {
		text := "tool " + entry.Path
		directives = append(directives, moduleDirective{key: text, text: text})
	}
	for _, entry := range file.Ignore {
		text := "ignore " + modfile.AutoQuote(entry.Path)
		directives = append(directives, moduleDirective{key: text, text: text})
	}
	return directives
}

// verifyExactGoModDirectives ensures nextFile holds exactly the directives of
// prevFile, counting repeats, so additive slice updates cannot affect sibling
// services through anything but requirements. The refusal names one directive
// that differs, and a lost one before an added one.
func verifyExactGoModDirectives(prevFile, nextFile *modfile.File) error {
	extra := make(map[string]int)
	for _, directive := range moduleDirectives(nextFile) {
		extra[directive.text]++
	}
	for _, directive := range moduleDirectives(prevFile) {
		extra[directive.text]--
	}
	texts := slices.Sorted(maps.Keys(extra))
	for _, text := range texts {
		if extra[text] < 0 {
			return genhighbay.MakeUnprocessable(fmt.Errorf(
				"update_dependencies on a Studio slice copy cannot change or remove %s", text,
			))
		}
	}
	for _, text := range texts {
		if extra[text] > 0 {
			return genhighbay.MakeUnprocessable(fmt.Errorf(
				"update_dependencies on a Studio slice copy cannot add %s", text,
			))
		}
	}
	return nil
}

// publishPendingStudioBase serializes the immutable ref write with DropBuild,
// which records the refs that exist when the build is dropped.
func (c *ControlPlane) publishPendingStudioBase(
	ctx context.Context, repo, prefix, attemptID string, nextGen int,
) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, err := c.currentPendingStudioBase(attemptID, nextGen)
	if err != nil {
		return "", err
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	pending := saved.PendingBaseGen
	base, err := c.commitManifestBaseGeneration(
		work, repo, prefix, saved.CurrentBaseCommit(), saved.Number, nextGen, pending.GoMod, pending.GoSum,
	)
	if err == nil || pending.Target != nil {
		return base, err
	}
	// Git can publish the ref before an error or cancellation reaches us.
	// Only a successful exact ref listing can establish that it is absent.
	ref := "refs/heads/" + testwriter.BaseBranch(saved.Number, nextGen)
	names, readErr := runGitRead(work, repo, "for-each-ref", "--format=%(refname)", ref)
	if readErr == nil && !slices.Contains(strings.Split(string(names), "\n"), ref) {
		saved.PendingBaseGen = nil
		err = errors.Join(err, c.cards.saveOpenBuild(saved))
	}
	return "", err
}

// currentPendingStudioBase verifies the transition against the current build
// and its drop provenance. The caller holds c.mu until Git and the record
// changes it intends to make have finished.
func (c *ControlPlane) currentPendingStudioBase(attemptID string, nextGen int) (buildFile, error) {
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil {
		return buildFile{}, err
	}
	if !found || saved.AttemptID != attemptID || saved.PendingBaseGen == nil ||
		saved.PendingBaseGen.Generation != nextGen {
		return buildFile{}, genhighbay.MakeConflict(errors.New("The shared Studio base changed. Read the current assignment before retrying."))
	}
	active, err := c.activeBuildFound(saved, found)
	if err != nil {
		return buildFile{}, err
	}
	if !active {
		return buildFile{}, genhighbay.MakeNoBuild(errors.New("The user dropped this Studio build. Stop work on the dropped build."))
	}
	return saved, nil
}

// transplantAndRecheckSlice transplants sl.SliceCommit onto nextBaseCommit,
// verifies ownership and tests on the immutable commit object. Branches and
// worktrees stay available to the user while these checks run. The new target
// owns the service assignments and import review used by the recheck. stopped
// is the error of the slice's tests when their Go commands may still be
// running: the caller ends Build setup with it before saving any slice
// result, so the slice's Builder is never told to fix work the tests did not
// judge. The other steps read Git objects and run no Go command.
func (c *ControlPlane) transplantAndRecheckSlice(
	ctx context.Context,
	repo, prefix string,
	next buildTargetTransition,
	nextGen int,
	prevBaseCommit string,
	sl sliceAssignment,
	designDeps map[string]string,
) (_ transplantedSliceOutcome, stopped error) {
	nextBaseCommit := next.BaseCommit
	location, err := readStudioServiceLocation(ctx, repo, prefix, nextBaseCommit, sl.ServiceKey)
	if err != nil {
		return transplantedSliceOutcome{finding: fmt.Sprintf("Read the service's new build assignment: %v", err)}, nil
	}
	newCommit, conflict, err := testwriter.TransplantServiceOntoBase(
		ctx, repo, prefix, location.Implementation, prevBaseCommit, nextBaseCommit, sl.SliceCommit,
	)
	if err != nil || len(conflict) > 0 {
		msg := "Transplant onto updated base_generation conflicted; rebase and re-run check_project."
		if err != nil {
			msg = fmt.Sprintf("Transplant onto updated base_generation failed: %v", err)
		}
		return transplantedSliceOutcome{finding: msg, conflictPaths: conflict}, nil
	}
	entryDir, err := draftEntryAt(ctx, repo, prefix, nextBaseCommit)
	if err != nil {
		return transplantedSliceOutcome{finding: fmt.Sprintf("Read the agreed Goa package: %v", err)}, nil
	}
	changed, disallowed, treeDigest, err := testwriter.CheckSliceOwnedPaths(ctx, repo, prefix, nextBaseCommit, newCommit, entryDir, location)
	if err != nil {
		return transplantedSliceOutcome{finding: fmt.Sprintf("Check the transplanted slice's changed paths: %v", err)}, nil
	}
	if len(disallowed) > 0 {
		return transplantedSliceOutcome{finding: fmt.Sprintf(
			"Slice ownership check failed for service %q under base_generation g%d. The checked work must contain only "+
				"allowed changes %s. Preserve the existing work and run check_project again. Disallowed modified paths: %s.",
			sl.ServiceKey, nextGen, sliceChangeScope(location), strings.Join(disallowed, ", "),
		)}, nil
	}
	outcome := transplantedSliceOutcome{sliceCommit: newCommit, treeDigest: treeDigest}
	base := gitread.NewModuleSource(ctx, repo, prefix, nextBaseCommit)
	candidate := gitread.NewModuleSource(ctx, repo, prefix, newCommit)
	refusal, err := c.changedSliceDesignPackage(ctx, base, candidate, designDeps, location.Implementation, changed)
	if err := errors.Join(err, base.Close(), candidate.Close()); err != nil {
		outcome.finding = fmt.Sprintf("Check the transplanted slice's agreed design inputs: %v", err)
		return outcome, nil
	}
	if refusal != "" {
		outcome.finding = refusal
		return outcome, nil
	}
	if err := c.verifyExportedSliceTest(ctx, repo, prefix, next, newCommit, sl.ServiceKey, changed); err != nil {
		if goCommandsMayRun(err) {
			return transplantedSliceOutcome{}, err
		}
		outcome.finding = fmt.Sprintf("Slice %s failed checks under base_generation g%d: %v", sl.ServiceKey, nextGen, err)
		return outcome, nil
	}
	outcome.passed = true
	return outcome, nil
}

// retainTransplantedStudioSlice protects a passed commit before publishing its
// proof. Retry uses the actual retained commit's identity in the proof digest.
func retainTransplantedStudioSlice(
	ctx context.Context,
	repo string,
	build buildFile,
	generation int,
	base string,
	slice sliceAssignment,
	outcome transplantedSliceOutcome,
) (transplantedSliceOutcome, error) {
	commit, err := testwriter.RetainCheckedSlice(ctx, repo, testwriter.CheckedSlice{
		Number: build.Number, Attempt: build.AttemptID, Generation: generation,
		Service: slice.ServiceKey, Base: base, Commit: outcome.sliceCommit, Tree: outcome.treeDigest,
	})
	if err != nil {
		return transplantedSliceOutcome{}, err
	}
	outcome.sliceCommit = commit
	outcome.proofDigest = computeSliceProofDigest(
		build.AttemptID, generation, slice.ServiceKey, commit, outcome.treeDigest, "transplant",
	)
	return outcome, nil
}
