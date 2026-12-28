// This file reads only source exceptions the person kept with an Agreement.
package controlplane

import (
	"context"
	"path/filepath"
	"slices"

	"github.com/goadesign/highbay/internal/importguard"
)

// acceptedArchitectureImports ties a confirmed review to its optional landed root.
type acceptedArchitectureImports struct {
	// review owns the exact earlier consent and the checked module.
	review *proposalArchitectureReview
	// landing is the commit a previous target reached on the project branch.
	landing string
}

// buildServiceImportDecisions combines existing repository consent with
// confirmed decisions for this target and earlier landings. The caller may
// defer a migration repair on an individual slice, but no approval grants a
// migration exception on the assembled candidate.
func (c *ControlPlane) buildServiceImportDecisions(
	ctx context.Context, repo, prefix, legacyBaseline string, target buildTarget,
) (approved, repairs []importguard.SourceIssue, err error) {
	known, err := c.approvedRepositoryImports(
		ctx, repo, prefix, legacyBaseline, target.ProjectCommit, target.Agreements,
	)
	if err != nil {
		return nil, nil, err
	}
	repairs, err = c.migrationSourceIssues(repo, prefix, target)
	if err != nil {
		return nil, nil, err
	}
	if len(repairs) > 0 && len(known) > 0 {
		repairSet := make(map[importguard.SourceIssue]bool, len(repairs))
		for _, issue := range repairs {
			repairSet[issue] = true
		}
		known = slices.DeleteFunc(known, func(issue importguard.SourceIssue) bool { return repairSet[issue] })
	}
	return known, repairs, nil
}

// approvedRepositoryImports gives a draft or Build the approvals applicable
// on its checkout. A Build can also use its own exact confirmed Agreements.
func (c *ControlPlane) approvedRepositoryImports(
	ctx context.Context, repo, prefix, legacyBaseline, commit string, agreements []buildAgreement,
) ([]importguard.SourceIssue, error) {
	known, err := c.approvedServiceImports(ctx, repo, prefix, legacyBaseline)
	if err != nil {
		return nil, err
	}
	return c.approvedArchitectureImports(ctx, repo, prefix, commit, agreements, known)
}

// approvedArchitectureImports adds only surviving occurrences. The same
// occurrence gains at most the largest approval across overlapping decisions.
func (c *ControlPlane) approvedArchitectureImports(
	ctx context.Context, repo, prefix, commit string, agreements []buildAgreement,
	known []importguard.SourceIssue,
) ([]importguard.SourceIssue, error) {
	accepted, err := c.acceptedArchitectureImports(agreements)
	if err != nil {
		return nil, err
	}
	counts := make(map[importguard.SourceIssue]int)
	for _, issue := range known {
		counts[issue]++
	}
	for _, approval := range accepted {
		review := approval.review
		if filepath.Join(repo, filepath.FromSlash(prefix)) != review.Target.Directory {
			continue
		}
		if approval.landing != "" {
			related, err := architectureCommitInHistory(ctx, repo, approval.landing, commit)
			if err != nil {
				return nil, err
			}
			if !related {
				continue
			}
		}
		reviewed := string(review.Target.Commit)
		related, err := architectureCommitInHistory(ctx, repo, reviewed, commit)
		if err != nil {
			return nil, err
		}
		if !related {
			continue
		}
		root, err := openSavedAdoptionRoot(review.Target)
		if err != nil {
			return nil, err
		}
		if err := root.Close(); err != nil {
			return nil, err
		}
		issues, err := c.cards.proposalImportIssues(review.Inherited)
		if err != nil {
			return nil, err
		}
		issues, err = sourceIssuesThroughHistory(ctx, repo, prefix, reviewed, commit, issues)
		if err != nil {
			return nil, err
		}
		kept := make(map[importguard.SourceIssue]int, len(issues))
		for _, issue := range issues {
			kept[issue]++
			if kept[issue] > counts[issue] {
				known = append(known, issue)
				counts[issue]++
			}
		}
	}
	return known, nil
}

// acceptedArchitectureImports selects approvals only from exact confirmed
// revisions that the target contains or that a recorded landing contains.
func (c *ControlPlane) acceptedArchitectureImports(agreements []buildAgreement) ([]acceptedArchitectureImports, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return nil, err
	}
	var accepted []acceptedArchitectureImports
	seen := make(map[buildAgreement]bool)
	collect := func(agreements []buildAgreement, landing string) error {
		for _, agreement := range agreements {
			if seen[agreement] {
				continue
			}
			// The same agreement may have landed on more than one branch.
			// Keep both landing paths until repository ancestry is known.
			if landing == "" {
				seen[agreement] = true
			}
			record, found, err := c.cards.loadWorkflow(agreement.ChangeID)
			if err != nil {
				return err
			}
			if !found {
				continue
			}
			revision, confirmed, err := record.confirmedAgreement(agreement.RequestRevision)
			if err != nil {
				return err
			}
			if !confirmed {
				continue
			}
			review := revision.architectureReview
			if review != nil && review.Kept && review.Inherited.Occurrences > 0 {
				accepted = append(accepted, acceptedArchitectureImports{review: review, landing: landing})
			}
		}
		return nil
	}
	if err := collect(agreements, ""); err != nil {
		return nil, err
	}
	for build, landed := range state.landedTargets {
		if build.Merge.Landing != nil {
			if err := collect(landed.Agreements, string(build.Merge.Landing.HeadCommit)); err != nil {
				return nil, err
			}
		}
	}
	return accepted, nil
}

// architectureCommitInHistory reports positive ancestry in the current
// repository. A commit absent from this repository grants no exceptions.
func architectureCommitInHistory(ctx context.Context, repo, before, current string) (bool, error) {
	if before == current {
		return true, nil
	}
	exists, err := commitExists(ctx, repo, before)
	if err != nil || !exists {
		return false, err
	}
	return buildCommitInHistory(ctx, repo, before, current)
}
