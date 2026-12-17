// This file lets the project owner list and open the files that the current
// baseline check's service source findings name, as that check read them.
package controlplane

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
)

// serviceImportFileEntry is one file in one rule family, in the order the
// check first found a finding for that file in that family.
type serviceImportFileEntry struct {
	category genhighbay.ServiceImportCategory
	policy   string
	file     string
}

// serviceImportFilePageSize bounds one page of the owner's file list.
const serviceImportFilePageSize = 100

// ListServiceImportFiles pages the files named by the findings of the baseline
// check the owner is reviewing, grouped by rule family. Families and their
// wording come from each finding's saved rule, never from stored display text.
func (c *ControlPlane) ListServiceImportFiles(
	ctx context.Context, p *genhighbay.ListServiceImportFilesPayload,
) (*genhighbay.ServiceImportFilePage, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	var offset int64
	if p.Cursor != nil {
		opID, start, err := decodeCursor(*p.Cursor)
		if err != nil || opID != p.OpID || start <= 0 {
			return nil, genhighbay.MakeUnprocessable(errors.New("the cursor is invalid or belongs to another check"))
		}
		offset = start
	}
	_, findings, err := c.serviceImportSelection(p.OpID, p.Commit)
	if err != nil {
		return nil, err
	}
	entries, totals, err := serviceImportFileEntries(findings)
	if err != nil {
		return nil, err
	}
	if offset >= int64(len(entries)) {
		return nil, genhighbay.MakeUnprocessable(errors.New("the cursor is past the end of this check's files"))
	}
	end := min(int(offset)+serviceImportFilePageSize, len(entries))
	page := &genhighbay.ServiceImportFilePage{OpID: p.OpID, Commit: p.Commit}
	for _, entry := range entries[offset:end] {
		if last := len(page.Groups) - 1; last >= 0 && page.Groups[last].Category == entry.category {
			page.Groups[last].Files = append(page.Groups[last].Files, entry.file)
			continue
		}
		page.Groups = append(page.Groups, &genhighbay.ServiceImportFileGroup{
			Category: entry.category, Policy: entry.policy, Total: totals[entry.category], Files: []string{entry.file},
		})
	}
	if end < len(entries) {
		page.NextCursor = new(encodeCursor(p.OpID, int64(end)))
	}
	return page, nil
}

// GetServiceImportFile returns one file's findings and its text at the commit
// the check tested. The path must be one the check's findings name, and a check
// that replaced the selected one while the file was read is a conflict.
func (c *ControlPlane) GetServiceImportFile(
	ctx context.Context, p *genhighbay.GetServiceImportFilePayload,
) (*genhighbay.ServiceImportFile, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	if !fs.ValidPath(p.Path) || p.Path == "." || strings.ContainsRune(p.Path, 0) {
		return nil, genhighbay.MakeUnprocessable(errors.New("select a valid module-relative file path"))
	}
	saved, findings, err := c.serviceImportSelection(p.OpID, p.Commit)
	if err != nil {
		return nil, err
	}
	result := &genhighbay.ServiceImportFile{OpID: p.OpID, Commit: p.Commit, Path: p.Path}
	var imported []string
	for _, finding := range findings {
		if finding.File != p.Path {
			continue
		}
		category, policy, err := serviceImportCategory(finding.Rule)
		if err != nil {
			return nil, err
		}
		item := &genhighbay.ServiceImportFinding{Category: category, Policy: policy, Message: finding.Message}
		if finding.Imported == "" {
			item.Refusal = genhighbay.NewServiceImportRefusalWholeFile(&genhighbay.RefusedFile{})
		} else {
			item.Refusal = genhighbay.NewServiceImportRefusalImport(&genhighbay.RefusedImport{Imported: finding.Imported})
			imported = append(imported, finding.Imported)
		}
		result.Findings = append(result.Findings, item)
	}
	if len(result.Findings) == 0 {
		return nil, genhighbay.MakeNotFound(errors.New("none of this check's findings names this path"))
	}

	// Read the file from the tested commit of the module the check selected.
	// A commit ID fixes the bytes, so no working tree is consulted.
	work, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_service_import_file")
	defer span.End()
	work, cancel := context.WithTimeout(work, layoutReadTimeout)
	defer cancel()
	content, err := checkedServiceImportSource(work, saved.BaselineTarget.Directory, string(p.Commit), p.Path, imported)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		refusal := errors.New("the file could not be read from the checked commit")
		span.RecordError(err)
		span.SetStatus(codes.Error, "read checked service import file")
		return nil, genhighbay.MakeUnavailable(refusal)
	}
	if reason, omitted := content.AsOmitted(); omitted {
		span.SetAttributes(attribute.String("highbay.service_imports.file_omitted", string(reason)))
	}
	if _, _, err := c.serviceImportSelection(p.OpID, p.Commit); err != nil {
		return nil, err
	}
	result.Content = content
	return result, nil
}

// serviceImportSelection loads the findings of the baseline check the owner
// selected. It refuses a check that is not the workspace's current one, and
// evidence whose count differs from the saved review, as reviewedSourceIssues does.
func (c *ControlPlane) serviceImportSelection(
	opID string, commit genhighbay.RepositoryCommit,
) (savedAdoption, []importguard.SourceFinding, error) {
	c.mu.RLock()
	saved, err := c.cards.loadAdoption()
	c.mu.RUnlock()
	if err != nil {
		return savedAdoption{}, nil, err
	}
	if saved.Baseline == nil || saved.ServiceImports == nil {
		return savedAdoption{}, nil, genhighbay.MakeNotFound(
			errors.New("the workspace has no passing baseline check with service source findings"))
	}
	if saved.Baseline.OpID != opID || saved.Baseline.Commit != commit {
		return savedAdoption{}, nil, genhighbay.MakeConflict(
			errors.New("a different baseline check replaced the one under review; open the current review again"))
	}
	findings, err := c.checkedServiceImports(opID)
	if err == nil && len(findings) != saved.ServiceImports.Total {
		err = errors.New("the check's saved findings do not match its review")
	}
	if err != nil {
		return savedAdoption{}, nil, genhighbay.MakeUnavailable(errors.New("the check's saved findings could not be read"))
	}
	return saved, findings, nil
}

// serviceImportFileEntries orders each family's files by their first finding,
// families by their first file, and counts each family's distinct files.
func serviceImportFileEntries(findings []importguard.SourceFinding) (
	[]serviceImportFileEntry, map[genhighbay.ServiceImportCategory]int, error,
) {
	var order []genhighbay.ServiceImportCategory
	families := make(map[genhighbay.ServiceImportCategory][]serviceImportFileEntry)
	seen := make(map[serviceImportFileEntry]bool)
	for _, finding := range findings {
		category, policy, err := serviceImportCategory(finding.Rule)
		if err != nil {
			return nil, nil, err
		}
		entry := serviceImportFileEntry{category: category, policy: policy, file: finding.File}
		if seen[entry] {
			continue
		}
		seen[entry] = true
		if _, found := families[category]; !found {
			order = append(order, category)
		}
		families[category] = append(families[category], entry)
	}
	entries := make([]serviceImportFileEntry, 0, len(seen))
	totals := make(map[genhighbay.ServiceImportCategory]int, len(order))
	for _, category := range order {
		entries = append(entries, families[category]...)
		totals[category] = len(families[category])
	}
	return entries, totals, nil
}

// checkedServiceImportSource reads file from the module at dir as commit holds
// it. Text that fits the inline limit comes back with the physical lines of
// every refused import; a larger or binary file comes back without text.
func checkedServiceImportSource(
	ctx context.Context, dir, commit, file string, imported []string,
) (genhighbay.CheckedSourceContent, error) {
	repo, prefix, err := resolveStarterRepo(ctx, dir)
	if err != nil {
		return genhighbay.CheckedSourceContent{}, err
	}
	name := path.Join(prefix, file)
	leaf, found, err := readCommittedLeaf(ctx, repo, commit, name)
	if err != nil {
		return genhighbay.CheckedSourceContent{}, err
	}
	if !found {
		return genhighbay.CheckedSourceContent{}, errors.New("the checked commit does not hold the file")
	}
	text, omitted, err := readCommittedText(ctx, repo, leaf, gitReadMaxOutput)
	if err != nil {
		return genhighbay.CheckedSourceContent{}, err
	}
	if omitted != "" {
		return genhighbay.NewCheckedSourceContentOmitted(omitted), nil
	}
	lines := []int{}
	for _, importPath := range slices.Compact(slices.Sorted(slices.Values(imported))) {
		found, err := importguard.ImportLines(file, text, importPath)
		if err != nil {
			return genhighbay.CheckedSourceContent{}, err
		}
		lines = append(lines, found...)
	}
	slices.Sort(lines)
	return genhighbay.NewCheckedSourceContentSource(&genhighbay.CheckedSource{
		Text: string(text), RefusedLines: slices.Compact(lines),
	}), nil
}
