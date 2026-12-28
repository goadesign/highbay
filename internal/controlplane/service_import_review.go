// This file ties the owner's service import decision to a passing repository check.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/importguard"
)

// serviceImportReviewChanged asks the owner to reopen superseded review evidence.
const serviceImportReviewChanged = "the service import review changed; reopen it in Discover"

// saveCheckedAdoption records only a summary in the workspace and returns what
// it saved. The check owns the exact evidence, including the identities that a
// later build must match. A pass whose commit holds a Go file the import scan
// cannot parse becomes the setup failure a fresh check records; the check's own
// output stays as it was.
func (c *ControlPlane) saveCheckedAdoption(saved savedAdoption) (savedAdoption, error) {
	if saved.Baseline.State == "passed" {
		scan, err := c.baselineImports(saved)
		if unparsable := (*importguard.UnparsableSourceError)(nil); errors.As(err, &unparsable) {
			failed := *saved.Baseline
			failed.State, failed.Message = "setup_failed", new(incompleteImportReview(err).Error())
			failed.FailureReason = new(genhighbay.BaselineFailureReason("service_imports_unreadable"))
			saved.Baseline = &failed
			return saved, c.cards.saveAdoption(saved)
		}
		if err != nil {
			return savedAdoption{}, err
		}
		saved.ImportScan = scan.Outcome
		saved.ImportCheckFailure = nil
		if saved.ServiceImports, err = serviceImportSummary(scan.Findings); err != nil {
			return savedAdoption{}, err
		}
	}
	return saved, c.cards.saveAdoption(saved)
}

// serviceImportSummary groups findings in source order. The first file for
// each rule family shows the owner what the rule means in this particular
// module. A migration assigns each repair to the service that owns its file, so
// a file no service owns makes migration unavailable for this review. Such a
// file counts once, even when a design no service owns has several refused
// imports. A rule without a family is an error, never an unnamed group.
func serviceImportSummary(findings []importguard.SourceFinding) (*genhighbay.ServiceImportReview, error) {
	if len(findings) == 0 {
		return nil, nil
	}
	review := &genhighbay.ServiceImportReview{Total: len(findings)}
	groups := make(map[genhighbay.ServiceImportCategory]*genhighbay.ServiceImportGroup)
	var unowned *genhighbay.ServiceFilesWithoutOwner
	unownedFiles := make(map[string]bool)
	for _, f := range findings {
		if f.Service == "" && !unownedFiles[f.File] {
			unownedFiles[f.File] = true
			if unowned == nil {
				unowned = &genhighbay.ServiceFilesWithoutOwner{File: f.File}
			}
			unowned.Count++
		}
		category, policy, err := serviceImportCategory(f.Rule)
		if err != nil {
			return nil, err
		}
		group := groups[category]
		if group == nil {
			group = &genhighbay.ServiceImportGroup{Policy: policy, File: f.File, Detail: f.Message}
			groups[category] = group
			review.Groups = append(review.Groups, group)
		}
		group.Count++
	}
	if unowned == nil {
		review.Migration = genhighbay.NewBoundaryMigrationAvailable(&genhighbay.MigrationAvailable{})
	} else {
		review.Migration = genhighbay.NewBoundaryMigrationUnownedFiles(unowned)
	}
	return review, nil
}

// serviceImportCategory places a saved finding's rule in the family the owner
// reviews and returns that family's wording. The workspace summary, the file
// list and the opened file all call it, so their groups and words agree.
func serviceImportCategory(rule importguard.SourceRule) (genhighbay.ServiceImportCategory, string, error) {
	switch rule {
	case importguard.RuleOtherService, importguard.RuleForeignGenerated:
		return "other_service", "Imports of another service’s packages or generated types", nil
	case importguard.RuleModulePackage, importguard.RuleAuthoredDesign:
		return "shared_package", "Imports of shared module or design packages", nil
	case importguard.RuleDirectPulse:
		return "direct_pulse", "Direct Pulse imports", nil
	case importguard.RuleUnknownService:
		return "outside_service", "Go files outside a declared service", nil
	case importguard.RuleIgnoredSource:
		return "ignored_source", "Imports from fixture or ignored folders", nil
	case importguard.RuleLooseClientSource, importguard.RuleUndeclaredClient, importguard.RuleClientLayout,
		importguard.RuleMockLayout, importguard.RuleInternalClientSource:
		return "client_files", "Undeclared or misplaced client files", nil
	}
	return "", "", fmt.Errorf("service source rule %q has no review family", rule)
}

// reviewedAdoption reads the decision from the same manifest that authorized
// the request. A crash cannot leave permission behind for a request that never
// saved. A pre-check adoption strategy never authorizes leaving imports in place,
// and migrate first decides the review only while a migration can assign every
// finding: a choice saved before the check found files without an owner
// leaves the review pending. A failed check never provided a reviewed set.
// A successful rerun with findings needs a decision on its own operation.
// The caller holds the card lock.
func (c *ControlPlane) reviewedAdoption() (savedAdoption, error) {
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return saved, err
	}
	saved.ImportGeneration, _, err = c.readServiceImportGeneration(saved)
	if err != nil || saved.ServiceImports == nil || saved.Baseline == nil || saved.Baseline.State != "passed" {
		return saved, err
	}
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, nil, nil)
	if err != nil {
		return savedAdoption{}, err
	}
	starts, err := c.migrationAuthorizationsFor(briefs.pending)
	if err != nil {
		return savedAdoption{}, err
	}
	start, err := activeMigration(starts)
	if err != nil {
		return savedAdoption{}, err
	}
	if start.standalone != nil && c.sameAdoptionTarget(start.binding.Target, saved.BaselineTarget) &&
		migrationBlocker(saved.ServiceImports) == nil &&
		(!saved.Rerun || start.importCheck() == saved.Baseline.OpID) {
		saved.ImportDecision = "migrate_first"
		return saved, nil
	}
	for _, brief := range briefs.pending {
		d := brief.Delivery
		if d == nil || d.Strategy == nil {
			continue
		}
		if briefNeedsMigration(brief) && c.rerunMigrationStep(d.Migration, d.ImportCheck, saved) != "" {
			saved.ImportDecision = ""
			return saved, nil
		}
		// Start recorded the exact check the owner reviewed. Continue after
		// a drawing review can move delivery while that check stays the same.
		kept := *d.Strategy == "leave_as_is" && d.ImportCheck == saved.Baseline.OpID
		migrating := d.Commit == saved.Baseline.Commit && briefNeedsMigration(brief) &&
			c.sameAdoptionTarget(d.Migration.Target, saved.BaselineTarget) &&
			migrationBlocker(saved.ServiceImports) == nil &&
			(!saved.Rerun || d.ImportCheck == saved.Baseline.OpID)
		if kept || migrating {
			saved.ImportDecision = *d.Strategy
			if !saved.Rerun {
				break
			}
		}
	}
	return saved, nil
}

// approvedServiceImports returns only reviewed occurrences that still exist
// at the start of this build. A later build cannot bring back an import removed
// from the accepted project. A different checkout or unrelated history gets
// the ordinary strict check. An accepted file that the current rules judge
// differently keeps exactly the issues they find in the reviewed project (see
// importguard.ReviewedDesignIssues).
func (c *ControlPlane) approvedServiceImports(
	ctx context.Context, repo, prefix, projectCommit string,
) ([]importguard.SourceIssue, error) {
	c.mu.RLock()
	saved, err := c.reviewedAdoption()
	c.mu.RUnlock()
	if err != nil || saved.ImportDecision != "leave_as_is" {
		return nil, err
	}
	target := saved.BaselineTarget
	if filepath.Join(repo, filepath.FromSlash(prefix)) != target.Directory {
		return nil, nil
	}
	root, err := openSavedAdoptionRoot(target)
	if err != nil {
		return nil, err
	}
	if err := root.Close(); err != nil {
		return nil, err
	}
	reviewed := string(target.Commit)
	if reviewed != projectCommit {
		related, err := buildCommitInHistory(ctx, repo, reviewed, projectCommit)
		if err != nil || !related {
			return nil, err
		}
	}
	issues, err := c.reviewedSourceIssues(saved)
	if err != nil || len(issues) == 0 {
		return nil, err
	}
	kept, err := sourceIssuesThroughHistory(ctx, repo, prefix, reviewed, projectCommit, issues)
	if err != nil {
		return nil, err
	}
	return currentReviewedIssues(ctx, repo, prefix, reviewed, kept)
}

// sourceIssuesThroughHistory keeps only occurrences that have remained in
// the same committed paths throughout the selected ancestry. The caller has
// already established that projectCommit descends from reviewed.
func sourceIssuesThroughHistory(
	ctx context.Context, repo, prefix, reviewed, projectCommit string, issues []importguard.SourceIssue,
) (_ []importguard.SourceIssue, retErr error) {
	if reviewed == projectCommit || len(issues) == 0 {
		return issues, nil
	}
	// Every version of a reviewed file between the review and this build can
	// remove occurrences: a removal that a later commit restores, and one on a
	// side branch merged since, still ends the approval. One log over the
	// ancestry path names each version and one reader reads each blob once.
	files := make(map[string][]importguard.SourceIssue)
	for _, issue := range issues {
		name := path.Join(prefix, issue.File)
		files[name] = append(files[name], issue)
	}
	names := slices.Sorted(maps.Keys(files))
	args := append([]string{
		"log", "--full-history", "--ancestry-path", "--diff-merges=first-parent", "--format=", "--raw", "-z",
		"--no-abbrev", "--no-renames", "--ignore-submodules=none", reviewed + ".." + projectCommit, "--",
	}, names...)
	history, err := runGitRead(ctx, repo, args...)
	if err != nil {
		return nil, fmt.Errorf("read reviewed service file history: %w", err)
	}
	versions, err := reviewedFileVersions(history, files)
	if err != nil {
		return nil, err
	}
	blobs := gitread.NewBlobReader(ctx, repo)
	defer func() { retErr = errors.Join(retErr, blobs.Close()) }()
	kept := make([]importguard.SourceIssue, 0, len(issues))
	for _, name := range names {
		group := files[name]
		for _, version := range versions[name] {
			if len(group) == 0 {
				break
			}
			if version.mode != "100644" && version.mode != "100755" {
				// Deleted, or replaced by a link or submodule: nothing survives.
				group = nil
				break
			}
			blob, err := blobs.Open(version.oid)
			if err != nil {
				return nil, err
			}
			data, err := io.ReadAll(blob)
			if err := errors.Join(err, blob.Close()); err != nil {
				return nil, err
			}
			group = importguard.RemainingSourceIssues(group, data)
		}
		kept = append(kept, group...)
	}
	return kept, nil
}

// currentReviewedIssues restates reviewed issues whose files are unchanged
// since the review in the current import rules. It reads the reviewed project
// at its own commit, so a later commit cannot widen the approval.
func currentReviewedIssues(
	ctx context.Context, repo, prefix, reviewed string, issues []importguard.SourceIssue,
) ([]importguard.SourceIssue, error) {
	source := gitread.NewModuleSource(ctx, repo, prefix, reviewed)
	issues, err := importguard.ReviewedDesignIssues(issues, source, func() (string, error) {
		return draftEntryAt(ctx, repo, prefix, reviewed)
	})
	return issues, errors.Join(err, source.Close())
}

// reviewedSourceIssues returns the service-source issues the reviewed
// baseline check recorded. Missing evidence returns none, so every check stays
// strict. Evidence whose count differs from the reviewed total, or that cannot
// be read, is an error and never narrows the check.
func (c *ControlPlane) reviewedSourceIssues(saved savedAdoption) ([]importguard.SourceIssue, error) {
	findings, err := c.checkedServiceImports(saved.Baseline.OpID)
	if err != nil {
		return nil, err
	}
	if len(findings) == 0 {
		return nil, nil
	}
	if saved.ServiceImports == nil || len(findings) != saved.ServiceImports.Total {
		return nil, fmt.Errorf("service import evidence for check %s is incomplete", saved.Baseline.OpID)
	}
	issues := make([]importguard.SourceIssue, len(findings))
	for i, finding := range findings {
		issues[i] = finding.SourceIssue
	}
	return issues, nil
}

// reviewedFileVersion is one committed state of a reviewed file: its mode and
// blob ID after a commit on the ancestry path changed it.
type reviewedFileVersion struct {
	mode, oid string
}

// reviewedFileVersions parses `git log --raw -z` output into the distinct
// versions of each reviewed file. Each record is ":<old mode> <new mode>
// <old ID> <new ID> <status>" followed by one path, both NUL-terminated.
// A path outside files or a malformed record is an error, never skipped.
func reviewedFileVersions(
	history []byte, files map[string][]importguard.SourceIssue,
) (map[string][]reviewedFileVersion, error) {
	versions := make(map[string][]reviewedFileVersion)
	fields := strings.Split(string(history), "\x00")
	for i := 0; i < len(fields); i++ {
		record := strings.TrimLeft(fields[i], "\n")
		if record == "" {
			continue
		}
		meta := strings.Fields(strings.TrimPrefix(record, ":"))
		if !strings.HasPrefix(record, ":") || len(meta) != 5 || i+1 >= len(fields) {
			return nil, fmt.Errorf("unexpected reviewed file history record %q", record)
		}
		i++
		name := fields[i]
		if _, reviewed := files[name]; !reviewed {
			return nil, fmt.Errorf("reviewed file history names unrequested path %q", name)
		}
		version := reviewedFileVersion{mode: meta[1], oid: meta[3]}
		if !slices.Contains(versions[name], version) {
			versions[name] = append(versions[name], version)
		}
	}
	return versions, nil
}
