// This file ties the owner's service import decision to a passing repository check.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/importguard"
)

// saveCheckedAdoption records only a summary in the workspace. The check owns
// the exact evidence, including the identities that a later build must match.
func (c *ControlPlane) saveCheckedAdoption(saved savedAdoption) error {
	if saved.Baseline.State == "passed" {
		findings, err := c.checkedServiceImports(saved.Baseline.OpID)
		if err != nil {
			return err
		}
		saved.ServiceImports = serviceImportSummary(findings)
	}
	return c.cards.saveAdoption(saved)
}

// serviceImportSummary groups findings in source order. The first file for
// each policy shows the owner what the rule means in this particular module.
func serviceImportSummary(findings []importguard.SourceFinding) *genhighbay.ServiceImportReview {
	if len(findings) == 0 {
		return nil
	}
	review := &genhighbay.ServiceImportReview{Total: len(findings)}
	groups := make(map[string]*genhighbay.ServiceImportGroup)
	for _, f := range findings {
		var policy string
		switch f.Rule {
		case importguard.RuleOtherService, importguard.RuleForeignGenerated:
			policy = "Imports of another service’s packages or generated types"
		case importguard.RuleModulePackage, importguard.RuleAuthoredDesign:
			policy = "Imports of shared module or design packages"
		case importguard.RuleDirectPulse:
			policy = "Direct Pulse imports"
		case importguard.RuleUnknownService:
			policy = "Go files outside a declared service"
		case importguard.RuleIgnoredSource:
			policy = "Imports from fixture or ignored folders"
		case importguard.RuleLooseClientSource, importguard.RuleUndeclaredClient, importguard.RuleClientLayout,
			importguard.RuleMockLayout, importguard.RuleInternalClientSource:
			policy = "Undeclared or misplaced client files"
		}
		group := groups[policy]
		if group == nil {
			group = &genhighbay.ServiceImportGroup{Policy: policy, File: f.File, Detail: f.Message}
			groups[policy] = group
			review.Groups = append(review.Groups, group)
		}
		group.Count++
	}
	return review
}

// reviewedAdoption reads the decision from the same manifest that authorized
// the request. A crash cannot leave permission behind for a request that never
// saved. A pre-check adoption strategy never authorizes leaving imports in place.
// The caller holds the card lock.
func (c *ControlPlane) reviewedAdoption() (savedAdoption, error) {
	saved, err := c.cards.loadAdoption()
	if err != nil || saved.ServiceImports == nil {
		return saved, err
	}
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, nil, nil)
	if err != nil {
		return savedAdoption{}, err
	}
	for _, brief := range briefs.pending {
		d := brief.Delivery
		if d == nil || d.Commit != saved.Baseline.Commit || d.Strategy == nil {
			continue
		}
		if *d.Strategy == "migrate_first" || (*d.Strategy == "leave_as_is" && d.ImportCheck == saved.Baseline.OpID) {
			saved.ImportDecision = *d.Strategy
			break
		}
	}
	return saved, nil
}

// approvedServiceImports returns only reviewed occurrences that still exist
// at the start of this build. A later build cannot bring back an import removed
// from the accepted project. A different checkout or unrelated history gets
// the ordinary strict check.
func (c *ControlPlane) approvedServiceImports(
	ctx context.Context, repo, prefix, projectCommit string,
) (issues []importguard.SourceIssue, retErr error) {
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
	_, root, err := openModuleRootWithIdentity(target.Directory, target.Device, target.Inode)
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
	findings, err := c.checkedServiceImports(saved.Baseline.OpID)
	if err != nil {
		return nil, err
	}
	if len(findings) != saved.ServiceImports.Total {
		return nil, fmt.Errorf("service import evidence for check %s is incomplete", saved.Baseline.OpID)
	}
	issues = make([]importguard.SourceIssue, len(findings))
	for i, finding := range findings {
		issues[i] = finding.SourceIssue
	}
	if reviewed == projectCommit {
		return issues, nil
	}
	// Only files changed since the review can lose occurrences. Read their
	// committed blobs directly so a check never needs a second project copy.
	diff, err := runGitRead(ctx, repo, "diff-tree", "-r", "-z", "--name-only",
		"--no-renames", "--ignore-submodules=none", reviewed, projectCommit, "--", cleanPrefixDir(prefix))
	if err != nil {
		return nil, fmt.Errorf("compare reviewed service files: %w", err)
	}
	changed := make(map[string][]importguard.SourceIssue)
	for name := range strings.SplitSeq(string(diff), "\x00") {
		if name != "" {
			changed[name] = nil
		}
	}
	kept := issues[:0]
	for _, issue := range issues {
		name := path.Join(prefix, issue.File)
		if group, ok := changed[name]; ok {
			changed[name] = append(group, issue)
		} else {
			kept = append(kept, issue)
		}
	}
	src := gitread.NewModuleSource(ctx, repo, prefix, projectCommit)
	defer func() { retErr = errors.Join(retErr, src.Close()) }()
	for _, name := range slices.Sorted(maps.Keys(changed)) {
		group := changed[name]
		if len(group) == 0 {
			continue
		}
		file, err := src.OpenFile(group[0].File)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(file)
		if err := errors.Join(err, file.Close()); err != nil {
			return nil, err
		}
		remaining, err := importguard.RemainingSourceIssues(group, data)
		if err != nil {
			return nil, err
		}
		kept = append(kept, remaining...)
	}
	return kept, nil
}
