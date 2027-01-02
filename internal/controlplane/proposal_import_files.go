// This file opens committed service source findings from an exact proposal.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane/internal/records"
	"github.com/goadesign/highbay/internal/importguard"
)

// proposalImportSelection binds the visible result and its authorized folder
// to the version of the proposal the owner selected.
type proposalImportSelection struct {
	target   adoptionTarget
	evidence proposalImportEvidence
}

// ListProposalImportFiles returns the committed paths named by the exact
// active proposal's inherited findings, one bounded page at a time.
func (c *ControlPlane) ListProposalImportFiles(
	ctx context.Context, p *genhighbay.ListProposalImportFilesPayload,
) (*genhighbay.ProposalImportFiles, error) {
	selected, err := c.selectProposalImports(ctx, p.ChangeID, p.RequestRevision, p.ExpectedCommit)
	if err != nil {
		return nil, err
	}
	issues, err := c.cards.proposalImportIssues(&selected.evidence)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(errors.New("the proposal's saved import findings could not be read"))
	}
	entries := make([]*genhighbay.ServiceImportPath, 0)
	byPath := make(map[string]*genhighbay.ServiceImportPath)
	for _, issue := range issues {
		category, _, err := serviceImportCategory(issue.Rule)
		if err != nil {
			return nil, genhighbay.MakeUnavailable(errors.New("the proposal contains an unknown import rule"))
		}
		entry := byPath[issue.File]
		if entry == nil {
			entry = &genhighbay.ServiceImportPath{Path: issue.File}
			byPath[issue.File] = entry
			entries = append(entries, entry)
		}
		if !slices.Contains(entry.Categories, category) {
			entry.Categories = append(entry.Categories, category)
		}
	}
	if p.Offset < 0 || p.Offset > len(entries) {
		return nil, genhighbay.MakeUnprocessable(errors.New("the requested page is outside these findings"))
	}
	return &genhighbay.ProposalImportFiles{
		Files: entries[p.Offset:min(len(entries), p.Offset+adoptionFilePageSize)], Offset: p.Offset, Total: len(entries),
	}, nil
}

// GetProposalImportFile verifies that the selected proposal names the file
// before reading its immutable committed text. It rechecks scope after I/O.
func (c *ControlPlane) GetProposalImportFile(
	ctx context.Context, p *genhighbay.GetProposalImportFilePayload,
) (*genhighbay.ProposalImportFile, error) {
	selected, err := c.selectProposalImports(ctx, p.ChangeID, p.RequestRevision, p.ExpectedCommit)
	if err != nil {
		return nil, err
	}
	if !fs.ValidPath(p.Path) || p.Path == "." || strings.ContainsRune(p.Path, 0) {
		return nil, genhighbay.MakeUnprocessable(errors.New("select a valid module-relative file path"))
	}
	issues, err := c.cards.proposalImportIssues(&selected.evidence)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(errors.New("the proposal's saved import findings could not be read"))
	}
	result := &genhighbay.ProposalImportFile{Path: p.Path}
	var imported []string
	for _, issue := range issues {
		if issue.File != p.Path {
			continue
		}
		category, policy, err := serviceImportCategory(issue.Rule)
		if err != nil {
			return nil, genhighbay.MakeUnavailable(errors.New("the proposal contains an unknown import rule"))
		}
		finding := &genhighbay.ServiceImportFinding{Category: category, Policy: policy}
		if issue.Imported == "" {
			finding.Refusal = genhighbay.NewServiceImportRefusalWholeFile(&genhighbay.RefusedFile{})
			finding.Message = "The proposed boundaries restrict this entire file."
		} else {
			finding.Refusal = genhighbay.NewServiceImportRefusalImport(&genhighbay.RefusedImport{Imported: issue.Imported})
			finding.Message = fmt.Sprintf("The proposed boundaries restrict the import of %s.", issue.Imported)
			imported = append(imported, issue.Imported)
		}
		result.Findings = append(result.Findings, finding)
	}
	if len(result.Findings) == 0 {
		return nil, genhighbay.MakeNotFound(errors.New("none of this proposal's inherited findings names this file"))
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	c.initGate.RLock()
	defer c.initGate.RUnlock()
	commit := string(p.ExpectedCommit)
	repo, prefix, err := c.resolveRevisionRepository(work, &selected.target, commit)
	if err != nil {
		return nil, err
	}
	source, err := committedServiceImportSource(work, repo, prefix, commit, p.Path, imported)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(errors.New("Highbay could not read this file from the proposal's repository commit"))
	}
	if current, err := c.selectProposalImports(ctx, p.ChangeID, p.RequestRevision, p.ExpectedCommit); err != nil {
		return nil, err
	} else if current.evidence != selected.evidence || !c.sameAdoptionTarget(current.target, selected.target) {
		return nil, genhighbay.MakeConflict(errors.New("the proposal's import evidence changed. Reopen the proposal"))
	}
	if text, ok := source.AsSource(); ok {
		result.Content = genhighbay.NewProposalImportSourceSource(text)
	} else {
		omission, _ := source.AsOmitted()
		result.Content = genhighbay.NewProposalImportSourceOmitted(omission)
	}
	return result, nil
}

// selectProposalImports admits the owner to the current pending revision and
// the exact committed module its saved evidence was prepared from.
func (c *ControlPlane) selectProposalImports(
	ctx context.Context, changeID, revision string, commit genhighbay.RepositoryCommit,
) (proposalImportSelection, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return proposalImportSelection{}, err
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	record, err := c.ownedCardWorkflow(c.team.Owner, changeID)
	if err != nil {
		return proposalImportSelection{}, err
	}
	active := record.latest()
	if active.card.Status != StatusNeedsConfirmation || active.card.RequestRevision != revision || active.baselineCommit != string(commit) {
		return proposalImportSelection{}, genhighbay.MakeConflict(errors.New("the current proposal or its repository commit changed. Reopen the proposal"))
	}
	review := active.architectureReview
	if review == nil || review.Inherited == nil {
		return proposalImportSelection{}, genhighbay.MakeNotFound(errors.New("the active proposal has no saved inherited import comparison"))
	}
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return proposalImportSelection{}, err
	}
	if !found || brief.Delivery == nil || brief.Delivery.DesignTarget == nil ||
		!c.sameAdoptionTarget(review.Target, *brief.Delivery.DesignTarget) {
		return proposalImportSelection{}, genhighbay.MakeConflict(errors.New("the proposal's repository scope changed. Reopen the proposal"))
	}
	return proposalImportSelection{target: review.Target, evidence: *review.Inherited}, nil
}

// proposalImportIssues reads the immutable source findings tied to this review.
func (s *cardStore) proposalImportIssues(ref *proposalImportEvidence) ([]importguard.SourceIssue, error) {
	issues, err := records.ReadEvidence[[]importguard.SourceIssue](s.files, ref.Issues)
	if err != nil {
		return nil, err
	}
	if len(*issues) != ref.Occurrences {
		return nil, errors.New("the saved proposal import findings do not match the review")
	}
	return *issues, nil
}
