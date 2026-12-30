// This file checks immutable revision provenance against actual Git history.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/goadesign/highbay/internal/gitread"
)

// designHistory holds bounded immutable Git reads prepared outside state locks.
type designHistory struct {
	// start is a complete immutable original-folder snapshot; missing paths
	// were absent at the start, including paths first added in the draft.
	start madeFromStart
	// design is the head's design, even when head belongs to Start's history.
	design map[string]string
	// entryDir is the Goa package selected from that same head.
	entryDir string
	// repo and prefix identify the files in the observed project module.
	repo   string
	prefix string
	// versions contains the canonical snapshots in head's history after Start.
	versions map[string]map[string]string
	// gained records C5's incomparable history for each existing take.
	gained map[string]bool
}

// checkAgreedBuildGoMod checks the first target before it has any Builder
// dependencies to carry. Its staged go.mod comes directly from the Agreement.
func (s *cardStore) checkAgreedBuildGoMod(
	ctx context.Context, repo, prefix, commit, designCommit string, saved *madeFromSnapshot,
	review *savedDependencyReview,
) error {
	current, err := readCommittedGoMod(ctx, repo, prefix, commit)
	if err != nil {
		return genhighbay.MakeUnavailable(err)
	}
	agreed, err := readCommittedGoMod(ctx, filepath.Join(s.dir, designRepoName), "", designCommit)
	if err != nil {
		return genhighbay.MakeUnavailable(err)
	}
	return checkBuildGoMod(ctx, repo, prefix, commit, saved, review, current, agreed, agreed)
}

// checkBuildGoMod admits the reviewed project go.mod and the approved draft.
// A different file is safe only when it is byte-for-byte what the target
// stages after carrying earlier Builder requirements.
func checkBuildGoMod(
	ctx context.Context, repo, prefix, commit string, saved *madeFromSnapshot,
	review *savedDependencyReview, current, agreed, staged committedGoMod,
) error {
	if current == agreed || current == staged {
		return nil
	}
	reviewedCommit := saved.projectCommit()
	needsEarlierBasis := review == nil && saved.Start.ProjectCommit != reviewedCommit
	if commit == reviewedCommit && !needsEarlierBasis {
		return nil
	}
	reviewed, err := readCommittedGoMod(ctx, repo, prefix, reviewedCommit)
	if err != nil {
		return genhighbay.MakeUnavailable(err)
	}
	if current == reviewed {
		if !needsEarlierBasis {
			return nil
		}
		// Earlier draft reconciliation could advance its recorded basis
		// without carrying forward a committed exclusion.
		started, err := readCommittedGoMod(ctx, repo, prefix, saved.Start.ProjectCommit)
		if err != nil {
			return genhighbay.MakeUnavailable(err)
		}
		if current == started {
			return nil
		}
	}
	if current == reviewed {
		return genhighbay.MakeDesignChangedOutside(errors.New(dependencyComparisonNeedsRefresh))
	}
	return genhighbay.MakeDesignChangedOutside(fmt.Errorf(
		"go.mod in project commit %s changed outside this agreement. Ask the Architect to update the draft, refresh the design and propose a revision of this request before building.",
		commit,
	))
}

// checkDesignBase refuses a commit that would replace an outside fix or revert.
// Callers pass only the revision/build's immutable history, never the live list.
func checkDesignBase(ctx context.Context, dir, commit string, saved *madeFromSnapshot) error {
	if saved == nil {
		return genhighbay.MakeConflict(errors.New("The agreed revision records no design, so there is nothing to build from. Ask your coding agent to propose a revision from its draft, adopt it, then build."))
	}
	history, err := readDesignHistory(ctx, dir, commit, *saved, nil)
	if err != nil {
		return err
	}
	paths := designPaths(saved.Entries, history.design)
	for _, file := range paths {
		version := designFileVersion(history.design, file)
		if !history.current(file, version, saved.Entries[file]) {
			return genhighbay.MakeDesignChangedOutside(fmt.Errorf("%s in commit %s is not a version this revision was made from: it was changed outside Highbay. Commit the design change in the project folder, then ask your coding agent to call update_draft, refresh_story and revise_change; adopt the revision, then build.", file, commit))
		}
	}
	if base := saved.projectCommit(); base != "" && commit != "" && base != commit {
		baseline, entryDir, err := committedDesignAt(ctx, dir, history.repo, history.prefix, base)
		if err != nil {
			return err
		}
		before := gitread.NewModuleSource(ctx, history.repo, history.prefix, base)
		after := gitread.NewModuleSource(ctx, history.repo, history.prefix, commit)
		changed, err := changedEmbeddedDesignPaths(ctx, baseline, before, history.design, after, entryDir)
		if err := errors.Join(err, before.Close(), after.Close()); err != nil {
			return err
		}
		if len(changed) != 0 {
			return genhighbay.MakeDesignChangedOutside(fmt.Errorf(
				"Embedded design file %s changed outside this agreement. %s", changed[0], buildRevisionAction,
			))
		}
	}
	return nil
}

// gainedProjectCommits lists the selected commit's history outside the preceding
// project's history. A file query includes changes on each side of a merge.
func gainedProjectCommits(
	ctx context.Context, repo, head, before string, paths ...string,
) ([]string, error) {
	args := []string{"rev-list"}
	if len(paths) > 0 {
		args = append(args, "--full-history")
	}
	args = append(args, head)
	if before != "" {
		args = append(args, "--not", before)
	}
	if len(paths) > 0 {
		args = append(args, "--")
		args = append(args, paths...)
	}
	out, err := runGitRead(ctx, repo, args...)
	return strings.Fields(string(out)), err
}

// readDesignHistory reads one fixed head and its graph. Nothing executes from
// the repository. The existing Git owner bounds each output and the whole phase.
func readDesignHistory(
	ctx context.Context, dir, head string, saved madeFromSnapshot, taken map[string]madeFromTake,
) (designHistory, error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	h := designHistory{start: saved.Start, versions: map[string]map[string]string{}, gained: map[string]bool{}}
	if head == "" {
		return h, nil
	}
	repo, prefix, err := resolveStarterRepo(ctx, dir)
	if err != nil {
		return h, err
	}
	h.repo, h.prefix = repo, prefix
	h.design, h.entryDir, err = committedDesignAt(ctx, dir, repo, prefix, head)
	if err != nil {
		return h, err
	}
	// No commit can be gained when P is still S. In particular, do not read
	// the potentially enormous ancestry that this generation excludes.
	if head == saved.Start.ProjectCommit {
		return h, nil
	}
	commits, err := gainedProjectCommits(ctx, repo, head, saved.Start.ProjectCommit)
	if err != nil {
		return h, err
	}
	for _, commit := range commits {
		if commit == head {
			h.versions[commit] = h.design
			continue
		}
		design, err := committedHistoryDesign(ctx, dir, repo, prefix, commit)
		if err != nil {
			return h, err
		}
		h.versions[commit] = design
	}
	var boundary map[string]string
	if saved.Start.ProjectCommit != "" && len(taken) > 0 {
		boundary, err = committedHistoryDesign(ctx, dir, repo, prefix, saved.Start.ProjectCommit)
		if err != nil {
			return h, err
		}
	}
	for file, take := range taken {
		args := []string{"rev-list", head}
		if saved.Start.ProjectCommit != "" {
			args = append(args, "--not", saved.Start.ProjectCommit)
		}
		if take.ProjectCommit != "" {
			args = append(args, "--not", take.ProjectCommit)
		}
		gained, err := runGitRead(ctx, repo, args...)
		if err != nil {
			return h, err
		}
		// Only commits in the required post-S set can contribute a listed
		// version. Ancestry queries ask Git directly instead of fetching and
		// retaining all ancestors of S or of the take.
		holding := []string{}
		for commit, design := range h.versions {
			if designFileVersion(design, file) == take.Version {
				holding = append(holding, commit)
			}
		}
		if boundary != nil && designFileVersion(boundary, file) == take.Version {
			holding = append(holding, saved.Start.ProjectCommit)
		}
		for _, commit := range strings.Fields(string(gained)) {
			design, found := h.versions[commit]
			if !found {
				continue
			}
			version := designFileVersion(design, file)
			at, listed := enteredVersion(saved.Entries[file], version)
			if !listed || version == take.Version || at >= take.Entered {
				continue
			}
			descends := false
			for _, ancestor := range holding {
				yes, err := buildCommitInHistory(ctx, repo, ancestor, commit)
				if err != nil {
					return h, err
				}
				if yes {
					descends = true
					break
				}
			}
			if !descends {
				// The holding commit can precede S. Ask only this path's
				// relevant change history at the would-be gained commit,
				// rather than enumerating the excluded repository ancestry.
				descends, err = ancestorHeldDesignVersion(ctx, repo, commit, prefix+file, take.Version)
				if err != nil {
					return h, err
				}
			}
			if !descends {
				h.gained[file] = true
				break
			}
		}
	}
	return h, nil
}

// ancestorHeldDesignVersion answers C5's remaining per-file witness question.
// Change commits and their immediate parents cover every version that path
// held, including absence before an addition and after a deletion. Git's fixed
// format never includes commit messages, signatures or repository programs.
func ancestorHeldDesignVersion(ctx context.Context, repo, commit, file, version string) (bool, error) {
	out, err := runGitRead(ctx, repo, "log", "--no-show-signature", "--format=%H %P", "--full-history", commit, "--", file)
	if err != nil {
		return false, err
	}
	seen := map[string]bool{}
	for _, candidate := range strings.Fields(string(out)) {
		if seen[candidate] {
			continue
		}
		seen[candidate] = true
		if !commitIDPattern.MatchString(candidate) {
			return false, errors.New("Git returned an invalid file-history commit")
		}
		kind, err := gitEntry(ctx, repo, candidate, file)
		if err != nil {
			return false, err
		}
		if kind == gitMissing {
			if version == absentDesignVersion {
				return true, nil
			}
			continue
		}
		if kind != gitRegularFile {
			continue
		}
		text, err := runGitRead(ctx, repo, "cat-file", "blob", candidate+":"+file)
		if err != nil {
			return false, err
		}
		canonical, parseErr := designversion.Canonical(file, string(text))
		if parseErr == nil && designversion.Version(file, canonical) == version {
			return true, nil
		}
	}
	return false, nil
}

// committedHistoryDesign leaves malformed historical Go as a nonmatching raw
// version. A repaired current commit remains usable; real Git/safety errors
// still fail the read. The current commit uses strict committedDesignAt.
func committedHistoryDesign(ctx context.Context, dir, repo, prefix, commit string) (map[string]string, error) {
	files, err := committedDesignFiles(ctx, repo, prefix, commit)
	if err != nil {
		return nil, err
	}
	for file, text := range files {
		if canonical, parseErr := designversion.Canonical(file, text); parseErr == nil {
			files[file] = canonical
		}
	}
	return files, nil
}

// current compares entry order, including a committed revert to an older version.
func (h designHistory) current(file, version string, entries []madeFromVersion) bool {
	entered, found := enteredVersion(entries, version)
	if !found && version == absentDesignVersion && h.start.FolderVersions[file] == "" {
		entered, found = h.start.Write, true
	}
	if !found {
		return false
	}
	for _, design := range h.versions {
		other, listed := enteredVersion(entries, designFileVersion(design, file))
		if listed && other > entered {
			return false
		}
	}
	return true
}

// base follows C1: the latest entered history version, else the immutable
// original folder version, compared with the latest outside take.
func (h designHistory) base(file string, list madeFromRecord) string {
	base := list.Start.FolderVersions[file]
	if base == "" {
		base = absentDesignVersion
	}
	entered, listed := enteredVersion(list.Entries[file], base)
	if !listed && base == absentDesignVersion {
		entered = list.Start.Write
	}
	found := false
	for _, design := range h.versions {
		version := designFileVersion(design, file)
		at, listed := enteredVersion(list.Entries[file], version)
		if listed && (!found || at > entered) {
			base, entered, found = version, at, true
		}
	}
	if take, ok := list.Taken[file]; ok && take.Entered > entered {
		base = take.Version
	}
	return base
}

// enteredVersion reads the current entry of one distinct listed version.
func enteredVersion(entries []madeFromVersion, version string) (uint64, bool) {
	for _, entry := range entries {
		if entry.Version == version {
			return entry.Entered, true
		}
	}
	return 0, false
}

// designFileVersion preserves absence separately from an empty (invalid) Go file.
func designFileVersion(design map[string]string, file string) string {
	if text, ok := design[file]; ok {
		return designversion.Version(file, text)
	}
	return absentDesignVersion
}

// changedAuthoredDesignPaths lists every design file whose presence or authored
// content differs between expected and actual. Validated Highbay generated
// blocks carried inside docs/design/*.md do not mark a file changed, while any
// authored edit, addition, or removal does.
func changedAuthoredDesignPaths(expected, actual map[string]string) []string {
	var changed []string
	for _, file := range designPaths(nil, expected, actual) {
		if designFileVersion(expected, file) != designFileVersion(actual, file) {
			changed = append(changed, file)
		}
	}
	return changed
}

// designPaths gives every known file a deterministic place in updates/refusals.
func designPaths(entries map[string][]madeFromVersion, designs ...map[string]string) []string {
	paths := map[string]bool{}
	for file := range entries {
		paths[file] = true
	}
	for _, design := range designs {
		for file := range design {
			paths[file] = true
		}
	}
	return slices.Sorted(maps.Keys(paths))
}
